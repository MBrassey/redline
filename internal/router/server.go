package router

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"redline/internal/hw"
)

type instance struct {
	plan Plan
	cmd  *exec.Cmd
	port int
	used time.Time
	busy int
	done chan struct{} // closed once the process has exited
}

// Port is the loopback port of the model's llama-server.
func (i *instance) Port() int { return i.port }

// Router owns the running llama-server processes.
type Router struct {
	Vault   string
	Bin     string        // llama-server path for the chosen backend
	Compat  string        // unpacked C runtime for hosts that cannot run Bin natively
	CPUBin  string        // fallback when a GPU backend refuses to start
	Alt     func() string // Vulkan build for a card whose driver is older than the CUDA build
	Profile hw.Profile
	Models  []Model

	checked sync.Once
	loading sync.Mutex
	mu      sync.Mutex
	live    map[string]*instance
	broken  map[string]bool // failed to load this run, so auto skips them
	next    int
}

func New(vault, bin, cpuBin string, p hw.Profile, ms []Model) *Router {
	return &Router{Vault: vault, Bin: bin, CPUBin: cpuBin, Profile: p, Models: ms, live: map[string]*instance{}, broken: map[string]bool{}, next: 18100}
}

func (r *Router) loaded() map[string]bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	m := map[string]bool{}
	for id := range r.live {
		m[id] = true
	}
	return m
}

// Resolve accepts "auto", "auto:fast", "auto:deep" or a concrete model id.
func (r *Router) Resolve(name, prompt string, hasImage bool) (Choice, error) {
	r.checkGPUs()
	role := Classify(prompt, hasImage)
	if name == "" || strings.HasPrefix(name, "auto") {
		mode := "auto"
		if _, m, ok := strings.Cut(name, ":"); ok {
			mode = m
		}
		return Choose(r.working(), r.Vault, r.Profile, role, mode, r.loaded())
	}
	for _, m := range r.Models {
		if m.ID == name {
			if m.Embed {
				return Choice{}, fmt.Errorf("model %s makes embeddings; use /v1/embeddings, or auto for chat", name)
			}
			if !m.Installed(r.Vault) {
				return Choice{}, fmt.Errorf("model %s is not on this drive", name)
			}
			pl, ok := Fit(m, r.Profile)
			if !ok {
				return Choice{}, fmt.Errorf("model %s does not fit in this machine's memory", name)
			}
			return Choice{pl, role, "requested explicitly"}, nil
		}
	}
	return Choice{}, fmt.Errorf("unknown model %s", name)
}

func (r *Router) working() []Model {
	r.mu.Lock()
	defer r.mu.Unlock()
	var ms []Model
	for _, m := range r.Models {
		if !r.broken[m.ID] {
			ms = append(ms, m)
		}
	}
	return ms
}

// Acquire routes a request and loads its model. An automatic choice that will not
// load, such as a damaged file, gives way to the next best model.
func (r *Router) Acquire(ctx context.Context, name, prompt string, hasImage bool) (Choice, *instance, error) {
	for {
		ch, err := r.Resolve(name, prompt, hasImage)
		if err != nil {
			return ch, nil, err
		}
		in, err := r.Ensure(ctx, ch.Plan)
		if err == nil {
			return ch, in, nil
		}
		if (name != "" && !strings.HasPrefix(name, "auto")) || ctx.Err() != nil {
			return ch, nil, err
		}
		log.Printf("%s would not load (%v); trying the next model", ch.Plan.Model.ID, err)
		r.mu.Lock()
		r.broken[ch.Plan.Model.ID] = true
		r.mu.Unlock()
	}
}

// claim takes a running instance of id, dropping one that has crashed, usually
// out of VRAM, so it loads again. The caller holds r.mu.
func (r *Router) claim(id string) *instance {
	in, ok := r.live[id]
	if !ok {
		return nil
	}
	select {
	case <-in.done:
		delete(r.live, id)
		return nil
	default:
	}
	in.used = time.Now()
	in.busy++
	return in
}

// Ensure returns a ready instance with a claim on it, so it cannot be evicted
// mid-answer; callers must Release it. Loads are serialized, but the status page
// and already-loaded models stay responsive while one is in progress.
func (r *Router) Ensure(ctx context.Context, pl Plan) (*instance, error) {
	r.mu.Lock()
	in := r.claim(pl.Model.ID)
	r.mu.Unlock()
	if in != nil {
		return in, nil
	}
	r.loading.Lock()
	defer r.loading.Unlock()
	r.mu.Lock()
	if in := r.claim(pl.Model.ID); in != nil {
		r.mu.Unlock()
		return in, nil
	}
	for _, v := range victims(r.live, pl, r.Profile) {
		r.stop(v)
	}
	r.mu.Unlock()
	bin := r.Bin
	if pl.NGL == 0 && r.CPUBin != "" {
		bin = r.CPUBin
	}
	in, err := r.start(ctx, pl, bin)
	if err != nil && r.CPUBin != "" && bin != r.CPUBin && needGB(pl.Model) <= r.Profile.AvailGB {
		// Only when it fits: a model loaded past RAM gets the OOM killer, not a slow answer.
		log.Printf("GPU backend failed (%v); retrying on CPU", err)
		pl.NGL, pl.Split, pl.Where = 0, "", "CPU (GPU backend failed)"
		in, err = r.start(ctx, pl, r.CPUBin)
	}
	if err != nil {
		return nil, err
	}
	in.busy = 1
	r.mu.Lock()
	r.live[pl.Model.ID] = in
	r.mu.Unlock()
	return in, nil
}

// victims picks the idle instances to stop, oldest first, so pl fits. Cards are
// budgeted apart from RAM: plenty of free RAM does not make room on a full card,
// and a load that fails there lands on the CPU at a tenth of the speed.
func victims(live map[string]*instance, pl Plan, p hw.Profile) []*instance {
	budget := p.AvailGB + p.VRAMGB()*0.9
	used, gpu := 0.0, 0.0
	var idle, out []*instance
	for _, in := range live {
		used += in.plan.Model.SizeGB
		gpu += in.plan.gpuGB()
		if in.busy == 0 {
			idle = append(idle, in)
		}
	}
	card := 0.0
	if len(p.GPUs) > 0 {
		card = cardGB(p)
	}
	sort.Slice(idle, func(i, j int) bool { return idle[i].used.Before(idle[j].used) })
	for (used+pl.Model.SizeGB*1.1 > budget || (pl.NGL > 0 && gpu+pl.gpuGB() > card)) && len(idle) > 0 {
		v := idle[0]
		idle = idle[1:]
		out = append(out, v)
		used -= v.plan.Model.SizeGB
		gpu -= v.plan.gpuGB()
	}
	return out
}

// Release returns a claim taken by Ensure.
func (r *Router) Release(in *instance) {
	r.mu.Lock()
	in.busy--
	in.used = time.Now()
	r.mu.Unlock()
}

// stop returns only after the process is gone: the next model needs its VRAM.
func (r *Router) stop(in *instance) {
	if in.cmd.Process != nil {
		in.cmd.Process.Kill()
		<-in.done
	}
	delete(r.live, in.plan.Model.ID)
}

func (r *Router) StopAll() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, in := range r.live {
		r.stop(in)
	}
}

func (r *Router) start(ctx context.Context, pl Plan, bin string) (*instance, error) {
	port := r.next
	r.next++
	if pl.NGL == 0 {
		pl.Split = ""
	}
	args := []string{"-m", pl.Model.Path(r.Vault), "--host", "127.0.0.1", "--port", fmt.Sprint(port),
		"-c", fmt.Sprint(pl.Ctx), "-t", fmt.Sprint(pl.Threads), "--jinja", "--no-webui"}
	// A partial offload leaves -ngl unset so llama-server's own fitter sizes it
	// from free card memory. Our layer count is only an estimate, and a Gemma 31B
	// sized by it overflowed a T4 once context, graph, and vision were added.
	if pl.NGL == 0 || pl.NGL >= pl.Model.Layers {
		args = append(args, "-ngl", fmt.Sprint(pl.NGL))
		if pl.Split != "" {
			args = append(args, "--tensor-split", pl.Split)
		}
	}
	if pl.Model.Embed {
		// One input must fit in one batch, or llama-server rejects it.
		args = append(args, "--embeddings", "--pooling", "mean", "-b", fmt.Sprint(pl.Ctx), "-ub", fmt.Sprint(pl.Ctx))
	}
	if pl.Model.MMProj != "" {
		// A missing vision file costs image input, never the model itself.
		if mp := filepath.Join(r.Vault, "models", pl.Model.ID, pl.Model.MMProj); fileExists(mp) {
			args = append(args, "--mmproj", mp)
		}
	}
	cmd := r.command(bin, args)
	logf, _ := os.Create(filepath.Join(os.TempDir(), "redline-"+pl.Model.ID+".log"))
	cmd.Stdout, cmd.Stderr = logf, logf
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	dead := make(chan error, 1)
	done := make(chan struct{})
	go func() {
		err := cmd.Wait()
		close(done)
		dead <- err
	}()
	in := &instance{plan: pl, cmd: cmd, port: port, used: time.Now(), done: done}
	deadline := time.After(10 * time.Minute) // a big model off USB is genuinely this slow
	for {
		select {
		case err := <-dead:
			return nil, fmt.Errorf("llama-server exited: %v (see %s)", err, logf.Name())
		case <-deadline:
			cmd.Process.Kill()
			return nil, fmt.Errorf("model load timed out")
		case <-ctx.Done():
			cmd.Process.Kill()
			return nil, ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
		resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/health", port))
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == 200 {
				return in, nil
			}
		}
	}
}

// command builds the process for bin. Backends load their ggml plugins from
// beside the binary. When the host lacks a library or has too old a glibc, the
// bundled loader runs it against the bundled C runtime instead.
func (r *Router) command(bin string, args []string) *exec.Cmd {
	dir := filepath.Dir(bin)
	// CUDA otherwise numbers cards fastest first, not in nvidia-smi's order, and
	// --tensor-split shares would land on the wrong cards.
	env := append(os.Environ(), "LD_LIBRARY_PATH="+dir, "CUDA_DEVICE_ORDER=PCI_BUS_ID")
	probe := exec.Command(bin, "--version")
	probe.Dir, probe.Env = dir, env
	cmd := exec.Command(bin, args...)
	if r.Compat != "" && probe.Run() != nil {
		log.Printf("host C runtime unusable for %s; using the bundled one", filepath.Base(bin))
		loader := filepath.Join(r.Compat, "ld-linux-x86-64.so.2")
		cmd = exec.Command(loader, append([]string{"--library-path", dir + ":" + r.Compat, bin}, args...)...)
	}
	cmd.Dir, cmd.Env = dir, env
	return cmd
}

// checkGPUs corrects the profile against what the backend can really reach, once,
// before the first plan. A build whose GPU plugin cannot load, from a missing
// library or a driver older than its CUDA, still starts and reports healthy while
// ignoring -ngl, so only asking it tells the two apart.
func (r *Router) checkGPUs() {
	r.checked.Do(func() {
		if len(r.Profile.GPUs) == 0 || r.Bin == "" {
			return
		}
		devs := r.devices(r.Bin)
		if len(devs) == 0 && r.Alt != nil {
			if alt := r.Alt(); alt != "" {
				if devs = r.devices(alt); len(devs) > 0 {
					log.Printf("CUDA build sees no device, so the driver is likely too old for it; using Vulkan")
					r.Bin, r.Profile.Backend = alt, "vulkan"
				}
			}
		}
		switch {
		case len(devs) == 0:
			log.Printf("GPU backend sees no device (driver too old for it, or a library is missing); using the CPU")
			r.Profile.Backend, r.Profile.GPUs = "cpu", nil
		case len(devs) < len(r.Profile.GPUs):
			r.Profile.GPUs = r.Profile.GPUs[:len(devs)] // CUDA_VISIBLE_DEVICES hid some; a longer split is an error
		}
		if len(devs) > 0 {
			log.Printf("GPU devices: %s", strings.Join(devs, ", "))
		}
	})
}

func (r *Router) devices(bin string) []string {
	out, _ := r.command(bin, []string{"--list-devices"}).CombinedOutput()
	return parseDevices(string(out))
}

func parseDevices(out string) []string {
	var devs []string
	_, list, ok := strings.Cut(out, "Available devices:")
	if !ok {
		return nil
	}
	for _, l := range strings.Split(list, "\n") {
		if strings.Contains(l, "llvmpipe") {
			continue // Mesa's software renderer is a CPU in disguise
		}
		if name, _, ok := strings.Cut(strings.TrimSpace(l), ":"); ok && name != "" {
			devs = append(devs, name)
		}
	}
	return devs
}

// Message is the subset of the OpenAI chat schema the router must look inside.
type Message struct {
	Role    string `json:"role"`
	Content any    `json:"content"`
}

func Inspect(ms []Message) (prompt string, hasImage bool) {
	for i := len(ms) - 1; i >= 0; i-- {
		if ms[i].Role != "user" {
			continue
		}
		switch c := ms[i].Content.(type) {
		case string:
			return c, false
		case []any:
			var b strings.Builder
			for _, p := range c {
				if m, ok := p.(map[string]any); ok {
					if m["type"] == "image_url" {
						hasImage = true
					}
					if t, ok := m["text"].(string); ok {
						b.WriteString(t)
					}
				}
			}
			return b.String(), hasImage
		}
	}
	return "", false
}

// MergeSystem folds every system message into one at the start. Clients such as
// Project NOMAD send retrieved context as a later system message, and the Qwen and
// Gemma chat templates reject any system message that is not first (Ollama merges
// them silently, which is why those clients work there).
func MergeSystem(ms []any) []any {
	var sys []string
	var rest []any
	for _, m := range ms {
		mm, ok := m.(map[string]any)
		if !ok || mm["role"] != "system" {
			rest = append(rest, m)
			continue
		}
		switch c := mm["content"].(type) {
		case string:
			sys = append(sys, c)
		case []any:
			for _, p := range c {
				if pm, ok := p.(map[string]any); ok {
					if t, ok := pm["text"].(string); ok {
						sys = append(sys, t)
					}
				}
			}
		}
	}
	if len(sys) == 0 {
		return ms
	}
	merged := map[string]any{"role": "system", "content": strings.Join(sys, "\n\n")}
	return append([]any{merged}, rest...)
}

// SetThinking turns the thinking controls other clients send into llama-server's
// chat_template_kwargs.enable_thinking, which is the only one it obeys. OpenAI's
// reasoning_effort ("none" or "minimal" means off) and Ollama's think are both
// honored. With no signal, thinking is on only for auto:deep, as documented, because
// a small model left thinking can spend its whole token budget before answering.
func SetThinking(req map[string]any, model string) {
	kw, _ := req["chat_template_kwargs"].(map[string]any)
	if kw == nil {
		kw = map[string]any{}
	}
	if _, set := kw["enable_thinking"]; set {
		return
	}
	on := model == "auto:deep"
	if e, ok := req["reasoning_effort"].(string); ok {
		on = e != "none" && e != "minimal"
	} else if t, ok := req["think"].(bool); ok {
		on = t
	} else if t, ok := req["think"].(string); ok {
		on = t != "" && t != "false" && t != "none"
	}
	delete(req, "think")
	kw["enable_thinking"] = on
	req["chat_template_kwargs"] = kw
}

// ServeChat is /v1/chat/completions: routes, rewrites model, reverse-proxies
// so streaming and every OpenAI parameter pass through untouched.
func (r *Router) ServeChat(w http.ResponseWriter, q *http.Request) {
	body, err := io.ReadAll(q.Body)
	if err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	var req map[string]any
	if err := json.Unmarshal(body, &req); err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	var msgs struct {
		Model    string    `json:"model"`
		Messages []Message `json:"messages"`
	}
	json.Unmarshal(body, &msgs)
	prompt, img := Inspect(msgs.Messages)
	ch, in, err := r.Acquire(q.Context(), msgs.Model, prompt, img)
	if err != nil {
		writeErr(w, 503, err)
		return
	}
	defer r.Release(in)
	req["model"] = ch.Plan.Model.ID
	if ms, ok := req["messages"].([]any); ok {
		req["messages"] = MergeSystem(ms)
	}
	SetThinking(req, msgs.Model)
	out, _ := json.Marshal(req)
	w.Header().Set("X-Redline-Model", ch.Plan.Model.ID)
	w.Header().Set("X-Redline-Reason", ch.Reason)
	u, _ := url.Parse(fmt.Sprintf("http://127.0.0.1:%d", in.port))
	p := httputil.NewSingleHostReverseProxy(u)
	p.FlushInterval = -1
	q2 := q.Clone(q.Context())
	q2.Body = io.NopCloser(bytes.NewReader(out))
	q2.ContentLength = int64(len(out))
	p.ServeHTTP(w, q2)
}

// EmbedModel is the installed embedding model, if any.
func (r *Router) EmbedModel() (Model, bool) {
	for _, m := range r.Models {
		if m.Embed && m.Installed(r.Vault) {
			return m, true
		}
	}
	return Model{}, false
}

// ServeEmbeddings is /v1/embeddings. Callers name their own embedding model
// (Project NOMAD asks for nomic-embed-text:v1.5), so the name is ignored and the
// drive's embedding model answers. It runs on the CPU: it is small, and keeping
// it off the card leaves all VRAM to the chat model.
func (r *Router) ServeEmbeddings(w http.ResponseWriter, q *http.Request) {
	m, ok := r.EmbedModel()
	if !ok {
		writeErr(w, 503, fmt.Errorf("no embedding model on this drive; run redline fetch --only model-%s", "nomic-embed-text-v1.5"))
		return
	}
	body, err := io.ReadAll(q.Body)
	if err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	var req map[string]any
	if err := json.Unmarshal(body, &req); err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	threads := r.Profile.Cores
	if threads > 8 || threads < 1 {
		threads = 8
	}
	pl := Plan{Model: m, NGL: 0, Threads: threads, Ctx: m.Ctx, Where: "CPU"}
	in, err := r.Ensure(q.Context(), pl)
	if err != nil {
		writeErr(w, 503, err)
		return
	}
	defer r.Release(in)
	req["model"] = m.ID
	out, _ := json.Marshal(req)
	u, _ := url.Parse(fmt.Sprintf("http://127.0.0.1:%d", in.port))
	q2 := q.Clone(q.Context())
	q2.URL.Path = "/v1/embeddings"
	q2.Body = io.NopCloser(bytes.NewReader(out))
	q2.ContentLength = int64(len(out))
	httputil.NewSingleHostReverseProxy(u).ServeHTTP(w, q2)
}

func (r *Router) ServeModels(w http.ResponseWriter, _ *http.Request) {
	type row struct {
		ID           string   `json:"id"`
		Object       string   `json:"object"`
		Capabilities []string `json:"capabilities"`
	}
	// Ollama-style capability names: Project NOMAD reads them to decide whether to
	// offer the thinking switch and image input.
	chat := []string{"completion", "tools", "thinking"}
	data := []row{{"auto", "model", chat}, {"auto:fast", "model", chat}, {"auto:deep", "model", chat}}
	for _, m := range r.Models {
		// Embedding models are listed too: Project NOMAD finds its embedder by name here.
		if !m.Installed(r.Vault) {
			continue
		}
		caps := chat
		switch {
		case m.Embed:
			caps = []string{"embedding"}
		case m.MMProj != "" && fileExists(filepath.Join(r.Vault, "models", m.ID, m.MMProj)):
			caps = append(append([]string{}, chat...), "vision")
		}
		data = append(data, row{m.ID, "model", caps})
	}
	// Without this header OpenAI SDK clients read the body as text and see no models.
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"object": "list", "data": data})
}

// Status reports what is on the drive and how each model would run here.
func (r *Router) Status() map[string]any {
	r.checkGPUs()
	type row struct {
		ID, Title string
		SizeGB    float64
		Installed bool
		Fits      bool
		Where     string
		EstTPS    float64
		Loaded    bool
	}
	lo := r.loaded()
	var rows []row
	for _, m := range r.Models {
		pl, fit := Fit(m, r.Profile)
		rows = append(rows, row{m.ID, m.Title, m.SizeGB, m.Installed(r.Vault), fit, pl.Where, pl.EstTPS, lo[m.ID]})
	}
	return map[string]any{"hardware": r.Profile, "models": rows}
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func writeErr(w http.ResponseWriter, code int, err error) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"message": err.Error(), "type": "redline"}})
}
