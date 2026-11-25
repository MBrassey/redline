// Package hw profiles the machine Redline wakes up on. Everything downstream
// (model choice, GPU offload, thread count) is derived from this profile.
package hw

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

type GPU struct {
	Vendor string  `json:"vendor"` // nvidia | amd | intel | apple
	Name   string  `json:"name"`
	VRAMGB float64 `json:"vram_gb"`
	Watts  float64 `json:"watts,omitempty"` // board power limit, where the driver reports it
}

type Profile struct {
	OS       string  `json:"os"`
	Arch     string  `json:"arch"`
	Threads  int     `json:"threads"`
	Cores    int     `json:"cores"`
	RAMGB    float64 `json:"ram_gb"`
	AvailGB  float64 `json:"avail_gb"`
	AVX2     bool    `json:"avx2"`
	MemBWGBs float64 `json:"mem_bw_gbs"`
	GPUs     []GPU   `json:"gpus"`
	Backend  string  `json:"backend"` // cpu | vulkan | cuda | metal
}

// VRAMGB is the combined memory of the GPUs the chosen backend will drive.
func (p Profile) VRAMGB() float64 {
	t := 0.0
	for _, g := range p.GPUs {
		t += g.VRAMGB
	}
	return t
}

func Detect() Profile {
	p := Profile{OS: runtime.GOOS, Arch: runtime.GOARCH, Threads: runtime.NumCPU()}
	p.Cores = p.Threads
	switch runtime.GOOS {
	case "linux":
		linuxCPUMem(&p)
		p.GPUs = append(p.GPUs, linuxAMDIntel()...)
	case "darwin":
		darwin(&p)
	case "windows":
		windows(&p)
	}
	p.GPUs = append(nvidia(), p.GPUs...)
	p.GPUs = usable(p.GPUs)
	p.Backend = backend(p)
	p.MemBWGBs = memBandwidth(p.Cores)
	return p
}

// NVIDIAWithoutDriver reports a card that is present but not usable yet.
func NVIDIAWithoutDriver(p Profile) bool {
	if runtime.GOOS != "linux" || p.Backend == "cuda" {
		return false
	}
	vs, _ := filepath.Glob("/sys/bus/pci/devices/*/vendor")
	for _, v := range vs {
		if id, err := os.ReadFile(v); err == nil && strings.TrimSpace(string(id)) == "0x10de" {
			return true
		}
	}
	return false
}

// usable drops integrated graphics: they share system RAM, so offloading to
// them buys little and risks the driver falling over. One backend drives every
// card, so NVIDIA's CUDA build cannot reach an AMD or Intel card beside it.
func usable(in []GPU) []GPU {
	var out, nv []GPU
	for _, g := range in {
		if g.Vendor == "apple" || g.VRAMGB >= 4 {
			out = append(out, g)
			if g.Vendor == "nvidia" {
				nv = append(nv, g)
			}
		}
	}
	if len(nv) > 0 {
		return nv
	}
	return out
}

func backend(p Profile) string {
	if len(p.GPUs) == 0 {
		return "cpu"
	}
	switch p.GPUs[0].Vendor {
	case "nvidia":
		return "cuda"
	case "apple":
		return "metal"
	}
	return "vulkan" // AMD and Intel: needs only the stock Mesa or vendor driver
}

func nvidia() []GPU {
	out, err := exec.Command("nvidia-smi", "--query-gpu=name,memory.total,power.max_limit", "--format=csv,noheader,nounits").Output()
	if err != nil {
		return nil
	}
	return parseNvidiaSMI(string(out))
}

func parseNvidiaSMI(out string) []GPU {
	var gs []GPU
	for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
		f := strings.Split(l, ",")
		if len(f) != 3 {
			continue
		}
		mb, _ := strconv.ParseFloat(strings.TrimSpace(f[1]), 64)
		w, _ := strconv.ParseFloat(strings.TrimSpace(f[2]), 64) // [N/A] on some boards reads as 0
		gs = append(gs, GPU{"nvidia", strings.TrimSpace(f[0]), mb / 1024, w})
	}
	return gs
}

func linuxCPUMem(p *Profile) {
	if f, err := os.Open("/proc/meminfo"); err == nil {
		defer f.Close()
		s := bufio.NewScanner(f)
		for s.Scan() {
			var k string
			var v float64
			fmt.Sscanf(s.Text(), "%s %f", &k, &v)
			switch k {
			case "MemTotal:":
				p.RAMGB = v / (1 << 20)
			case "MemAvailable:":
				p.AvailGB = v / (1 << 20)
			}
		}
	}
	if b, err := os.ReadFile("/proc/cpuinfo"); err == nil {
		p.AVX2 = strings.Contains(string(b), " avx2 ")
		files, _ := filepath.Glob("/sys/devices/system/cpu/cpu[0-9]*/topology/core_id")
		ids := map[string]bool{}
		for _, c := range files {
			d := filepath.Dir(c)
			a, _ := os.ReadFile(c)
			b, _ := os.ReadFile(filepath.Join(d, "physical_package_id"))
			ids[string(a)+"/"+string(b)] = true
		}
		if len(ids) > 0 {
			p.Cores = len(ids)
		}
	}
}

func linuxAMDIntel() []GPU {
	var gs []GPU
	cards, _ := filepath.Glob("/sys/class/drm/card[0-9]*/device/vendor")
	for _, v := range cards {
		dev := filepath.Dir(v)
		id, _ := os.ReadFile(v)
		vendor := map[string]string{"0x1002": "amd", "0x8086": "intel"}[strings.TrimSpace(string(id))]
		if vendor == "" {
			continue
		}
		vram := 0.0
		if b, err := os.ReadFile(filepath.Join(dev, "mem_info_vram_total")); err == nil {
			n, _ := strconv.ParseFloat(strings.TrimSpace(string(b)), 64)
			vram = n / (1 << 30)
		}
		gs = append(gs, GPU{Vendor: vendor, Name: vendor + " " + filepath.Base(filepath.Dir(dev)), VRAMGB: vram})
	}
	return gs
}

func darwin(p *Profile) {
	get := func(k string) string {
		b, _ := exec.Command("sysctl", "-n", k).Output()
		return strings.TrimSpace(string(b))
	}
	mem, _ := strconv.ParseFloat(get("hw.memsize"), 64)
	p.RAMGB = mem / (1 << 30)
	p.AvailGB = p.RAMGB * 0.8
	if c, err := strconv.Atoi(get("hw.perflevel0.physicalcpu")); err == nil && c > 0 {
		p.Cores = c
	}
	if runtime.GOARCH == "arm64" {
		// Metal may wire roughly three quarters of unified memory.
		p.GPUs = []GPU{{Vendor: "apple", Name: get("machdep.cpu.brand_string"), VRAMGB: p.RAMGB * 0.75}}
	}
}

func windows(p *Profile) {
	ps := func(q string) string {
		b, _ := exec.Command("powershell", "-NoProfile", "-Command", q).Output()
		return strings.TrimSpace(string(b))
	}
	tot, _ := strconv.ParseFloat(ps("(Get-CimInstance Win32_ComputerSystem).TotalPhysicalMemory"), 64)
	free, _ := strconv.ParseFloat(ps("(Get-CimInstance Win32_OperatingSystem).FreePhysicalMemory"), 64)
	p.RAMGB, p.AvailGB = tot/(1<<30), free/(1<<20)
	if c, err := strconv.Atoi(ps("(Get-CimInstance Win32_Processor | Measure-Object NumberOfCores -Sum).Sum")); err == nil && c > 0 {
		p.Cores = c
	}
	p.AVX2 = true
	// Win32_VideoController.AdapterRAM is 32 bits and stops at 4 GB, so ask the
	// driver's registry entry, which is 64 bits.
	list := ps(`Get-ItemProperty 'HKLM:\SYSTEM\CurrentControlSet\Control\Class\{4d36e968-e325-11ce-bfc1-08002be10318}\0*' -ErrorAction SilentlyContinue | ForEach-Object { "$($_.DriverDesc)|$($_.'HardwareInformation.qwMemorySize')" }`)
	for _, l := range strings.Split(list, "\n") {
		f := strings.Split(strings.TrimSpace(l), "|")
		if len(f) != 2 || f[0] == "" || strings.Contains(strings.ToLower(f[0]), "nvidia") {
			continue
		}
		n, _ := strconv.ParseFloat(f[1], 64)
		v := "intel"
		if strings.Contains(strings.ToLower(f[0]), "amd") || strings.Contains(strings.ToLower(f[0]), "radeon") {
			v = "amd"
		}
		p.GPUs = append(p.GPUs, GPU{Vendor: v, Name: f[0], VRAMGB: n / (1 << 30)})
	}
}

// memBandwidth measures multi-thread read speed. Weights must cross this bus
// once per token, so it is the honest predictor of CPU inference speed.
func memBandwidth(cores int) float64 {
	if cores > 8 {
		cores = 8 // past this point it saturates and only wastes startup time
	}
	const size = 256 << 20
	var total, sink uint64
	var mu sync.Mutex
	var wg sync.WaitGroup
	for i := 0; i < cores; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			buf := make([]uint64, size/8)
			for i := range buf {
				buf[i] = uint64(i)
			}
			t0 := time.Now()
			var n, s uint64
			for time.Since(t0) < 300*time.Millisecond {
				for _, v := range buf {
					s += v
				}
				n += size
			}
			mu.Lock()
			total += n
			sink += s
			mu.Unlock()
		}()
	}
	wg.Wait()
	_ = sink
	return float64(total) / 0.3 / 1e9
}
