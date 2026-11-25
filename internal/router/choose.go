// Package router is Redline's built-in OpenRouter: one OpenAI-compatible
// endpoint that picks the best installed model this hardware can actually run,
// then starts, offloads, and swaps llama-server instances to serve it.
package router

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"

	"redline/internal/hw"
)

type Model struct {
	ID       string         `json:"id"`
	Title    string         `json:"title"`
	Repo     string         `json:"repo"`
	File     string         `json:"file"`
	MMProj   string         `json:"mmproj,omitempty"`
	SizeGB   float64        `json:"size_gb"`
	ActiveGB float64        `json:"active_gb"` // weights actually read per token (lower for MoE)
	Ctx      int            `json:"ctx"`
	Layers   int            `json:"layers"`
	License  string         `json:"license"`
	Scores   map[string]int `json:"scores"`
	Priority int            `json:"priority"`
	Multi    bool           `json:"multi,omitempty"`      // File is a directory of split parts
	Open     bool           `json:"uncensored,omitempty"` // refusals removed (abliterated); preferred over the stock build
	Embed    bool           `json:"embed,omitempty"`      // text embedding model: served on /v1/embeddings, never chosen for chat
}

// Path resolves the model on disk; for split models that is the first shard.
func (m Model) Path(vault string) string {
	dir := filepath.Join(vault, "models", m.ID)
	if !m.Multi {
		return filepath.Join(dir, m.File)
	}
	parts, _ := filepath.Glob(filepath.Join(dir, "*-00001-of-*.gguf"))
	if len(parts) > 0 {
		return parts[0]
	}
	return ""
}

func (m Model) Installed(vault string) bool {
	p := m.Path(vault)
	if p == "" {
		return false
	}
	st, err := os.Stat(p)
	if err != nil || st.Size() == 0 {
		return false
	}
	// A part-copied drive leaves truncated weights. SizeGB also counts the vision
	// file, and a split model's first shard is only part of it.
	return m.Multi || float64(st.Size()) >= m.SizeGB*1e9*0.75
}

// Plan is one concrete way to run a model on this machine.
type Plan struct {
	Model   Model   `json:"model"`
	NGL     int     `json:"ngl"`
	Split   string  `json:"tensor_split,omitempty"`
	Threads int     `json:"threads"`
	Ctx     int     `json:"ctx"`
	EstTPS  float64 `json:"est_tps"`
	Where   string  `json:"where"`
}

const (
	cpuEfficiency = 0.75 // bandwidth realised as tokens; measured on a 9950X with Qwen 3.5 4B
	bwPerThread   = 6.0  // GB/s of memory bandwidth one inference thread can use
	kvOverheadGB  = 1.0
	moeActive     = 0.58 // catalog ActiveGB reads high on a GPU: 35B-A3B behaved like 3.5 GB, not 6, on four cards
	densePartial  = 0.6  // a dense model on both sides of the bus also pays for transfers; T4 with Gemma 31B
)

// gpuActive is the weights a token reads on a GPU.
func gpuActive(m Model) float64 {
	if m.ActiveGB < m.SizeGB/2 {
		return m.ActiveGB * moeActive
	}
	return m.ActiveGB
}

// cardBW approximates one card's usable bandwidth in GB/s. Memory size tracks
// bus width but misses clocks: an L4 and an A10G both hold 24 GB and differ by
// 1.7x, which the power limit explains. Fitted to T4, L4, A10G, and H100 runs,
// and within 13% on each. See docs/gpu-tests.md.
func cardBW(g hw.GPU) float64 {
	bw := 40 + 9*g.VRAMGB
	if g.Watts > 0 {
		bw = math.Sqrt(bw * (110 + 1.05*g.Watts))
	}
	return bw
}

// gpuBW is the speed of the whole set. Layers are pipelined, so a token crosses
// each card in turn and more cards add room, not speed: an A10G ran Gemma 12B at
// 56.4 tok/s alone and 56.1 split across four. Each card's share follows its
// memory, as --tensor-split assigns it.
func gpuBW(p hw.Profile) float64 {
	total, t := p.VRAMGB(), 0.0
	for _, g := range p.GPUs {
		t += g.VRAMGB / total / cardBW(g)
	}
	if t == 0 {
		return 0
	}
	return 1 / t
}

// threads stops where memory saturates: past that point extra threads only
// contend. Measured 12.5 tok/s at 8 threads and 12.3 at 16 on dual-channel DDR5,
// while a many-channel server keeps scaling.
func threads(p hw.Profile) int {
	n := int(p.MemBWGBs/bwPerThread + 0.5)
	if n < 2 {
		n = 2
	}
	if p.Cores > 0 && n > p.Cores {
		n = p.Cores
	}
	return n
}

// needGB is a model's working size: weights plus context. It matched nvidia-smi
// within 5% on an L4 and a T4.
func needGB(m Model) float64 {
	return m.SizeGB*1.05 + kvOverheadGB*float64(m.Ctx)/16384
}

// cardGB is the memory a model may take across the cards.
func cardGB(p hw.Profile) float64 {
	if p.Backend == "metal" {
		return p.GPUs[0].VRAMGB
	}
	return p.VRAMGB() * 0.92
}

// gpuGB estimates what the plan holds on the cards.
func (pl Plan) gpuGB() float64 {
	frac := 1.0
	if pl.Model.Layers > 0 && pl.NGL < pl.Model.Layers {
		frac = float64(pl.NGL) / float64(pl.Model.Layers)
	}
	return needGB(pl.Model) * frac
}

// Fit decides how, and whether, a model runs on p. ctx scales down before a
// model is rejected, because a tight context beats no model at all.
func Fit(m Model, p hw.Profile) (Plan, bool) {
	pl := Plan{Model: m, Threads: threads(p), Ctx: m.Ctx}
	cpuTPS := p.MemBWGBs * cpuEfficiency / m.ActiveGB
	need := needGB(m)
	vram := cardGB(p)
	switch {
	case vram > 0 && need <= vram:
		pl.NGL, pl.Where = 999, fmt.Sprintf("%d GPU", len(p.GPUs))
		pl.EstTPS = gpuBW(p) / gpuActive(m)
	case need <= p.AvailGB+vram*0.9:
		frac := 0.0
		if vram > 0 {
			frac = (vram - 1) / (m.SizeGB * 1.05)
		}
		if frac < 0.2 {
			frac = 0 // a sliver on GPU costs more in transfers than it saves
		}
		pl.NGL = int(frac * float64(m.Layers))
		pl.Where = "CPU"
		// A partial offload is limited by the slower half.
		pl.EstTPS = p.MemBWGBs * cpuEfficiency / (m.ActiveGB * (1 - frac))
		if pl.NGL > 0 {
			pl.Where = fmt.Sprintf("GPU+CPU (~%d/%d layers)", pl.NGL, m.Layers)
			pl.EstTPS *= densePartial
			if m.ActiveGB < m.SizeGB/2 {
				// MoE is the exception: llama-server's fitter leaves experts that
				// are rarely read in RAM, so the card still sets the pace.
				pl.EstTPS = gpuBW(p) / gpuActive(m) * frac
			}
			pl.EstTPS = math.Max(pl.EstTPS, cpuTPS)
		}
	default:
		return pl, false
	}
	// Measurements outrank estimates. An old or thermally limited card can lose
	// to the CPU, and only a real run reveals it.
	if gpu, ok := Measured(m.ID, true); ok && pl.NGL > 0 {
		pl.EstTPS = gpu
		if cpu, ok := Measured(m.ID, false); ok {
			cpuTPS = cpu
		}
		if cpuTPS > gpu*1.15 && need <= p.AvailGB {
			pl.NGL, pl.Where, pl.EstTPS = 0, "CPU (faster than GPU here)", cpuTPS
		}
	} else if cpu, ok := Measured(m.ID, false); ok && pl.NGL == 0 {
		pl.EstTPS = cpu
	}
	if len(p.GPUs) > 1 && pl.NGL > 0 {
		parts := make([]string, len(p.GPUs))
		for i, g := range p.GPUs {
			parts[i] = fmt.Sprintf("%.0f", g.VRAMGB)
		}
		pl.Split = strings.Join(parts, ",")
	}
	return pl, true
}

var (
	reCode = regexp.MustCompile(`(?i)\b(code|coding|script|compile|compiler|python|rust (?:code|program|crate|struct)|golang|java|typescript|javascript|c\+\+|kernel module|kubernetes|k8s|docker|terraform|ansible|nginx|bash|sql|regex|api|firmware|solidity|smart contract|blockchain node|consensus|bgp|ospf|vlan|iptables|nftables|wireguard|zfs|ceph|raid|dockerfile|systemd|makefile|segfault|stack trace)\b`)
	reMed  = regexp.MustCompile(`(?i)\b(wound|bleed|bleeding|fracture|burn|infection|fever|antibiotic|dose|dosage|suture|tourniquet|sepsis|snakebite|hypothermia|frostbite|radiation sickness|pregnan|childbirth|cpr|stroke|heart attack|shock|anaphyla|dehydrat|surgery|amputat|medicine|symptom)\w*\b`)
)

// Classify maps a prompt to a role. It must be instant: the alternative, asking
// a small model first, costs a laptop seconds on every message.
func Classify(prompt string, hasImage bool) string {
	switch {
	case hasImage:
		return "vision"
	case reMed.MatchString(prompt): // first: the code role drops the sources-only rule
		return "medical"
	case reCode.MatchString(prompt):
		return "code"
	}
	return "general"
}

// Mode trades quality against wait: auto keeps a chat responsive, deep accepts
// a long think when the answer matters more than the time.
var minTPS = map[string]float64{"fast": 15, "auto": 6, "deep": 1}

type Choice struct {
	Plan   Plan   `json:"plan"`
	Role   string `json:"role"`
	Reason string `json:"reason"`
}

// Choose ranks installed models for role. Ties go to the model that is already
// loaded, since a swap off a thumb drive can cost a minute.
func Choose(ms []Model, vault string, p hw.Profile, role, mode string, loaded map[string]bool) (Choice, error) {
	floor, ok := minTPS[mode]
	if !ok {
		floor = minTPS["auto"]
	}
	type cand struct {
		plan  Plan
		score int
	}
	var all, quick []cand
	for _, m := range ms {
		if m.Embed || !m.Installed(vault) {
			continue
		}
		pl, fits := Fit(m, p)
		if !fits {
			continue
		}
		s := m.Scores[role]
		if s == 0 {
			if role == "vision" {
				continue
			}
			s = m.Scores["general"]
		}
		// An uncensored build beats its stock twin, and a loaded model beats a
		// swap, but neither outranks a real step in quality.
		s *= 4
		if m.Open {
			s += 2
		}
		if loaded[m.ID] {
			s++
		}
		c := cand{pl, s}
		all = append(all, c)
		if pl.EstTPS >= floor {
			quick = append(quick, c)
		}
	}
	pool := quick
	note := ""
	if len(pool) == 0 {
		if len(all) == 0 {
			return Choice{}, fmt.Errorf("no installed model fits %s (%.0f GB RAM free, %.0f GB VRAM) for role %q", runtime.GOOS, p.AvailGB, p.VRAMGB(), role)
		}
		pool, note = all, " (below speed target, nothing faster is installed)"
		sort.Slice(pool, func(i, j int) bool { return pool[i].plan.EstTPS > pool[j].plan.EstTPS })
		pool = pool[:1]
	}
	sort.SliceStable(pool, func(i, j int) bool {
		if pool[i].score != pool[j].score {
			return pool[i].score > pool[j].score
		}
		return pool[i].plan.EstTPS > pool[j].plan.EstTPS
	})
	best := pool[0].plan
	return Choice{best, role, fmt.Sprintf("%s for %s on %s, about %.0f tok/s%s", best.Model.Title, role, best.Where, best.EstTPS, note)}, nil
}
