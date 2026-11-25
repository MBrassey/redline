package router

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"redline/catalog"
	"redline/internal/hw"
)

func ladder() []Model {
	mk := func(id string, gb float64, general, code int) Model {
		return Model{ID: id, SizeGB: gb, ActiveGB: gb, Ctx: 16384, Layers: 40, Scores: map[string]int{"general": general, "code": code}}
	}
	return []Model{mk("small", 2.7, 5, 5), mk("mid", 7, 8, 7), mk("big", 22, 9, 10), mk("huge", 200, 13, 14)}
}

func pick(t *testing.T, p hw.Profile) string {
	t.Helper()
	best, score := "", -1
	for _, m := range ladder() {
		pl, ok := Fit(m, p)
		if ok && pl.EstTPS >= minTPS["auto"] && m.Scores["general"] > score {
			best, score = m.ID, m.Scores["general"]
		}
	}
	return best
}

func TestScalesFromLaptopToBlackwell(t *testing.T) {
	cases := []struct {
		name string
		p    hw.Profile
		want string
	}{
		{"8GB laptop", hw.Profile{Cores: 4, AvailGB: 6, MemBWGBs: 25, Backend: "cpu"}, "small"},
		{"32GB laptop", hw.Profile{Cores: 8, AvailGB: 26, MemBWGBs: 60, Backend: "cpu"}, "mid"},
		{"dual Blackwell", hw.Profile{Cores: 64, AvailGB: 700, MemBWGBs: 300, Backend: "cuda",
			GPUs: []hw.GPU{{Vendor: "nvidia", VRAMGB: 180}, {Vendor: "nvidia", VRAMGB: 180}}}, "huge"},
	}
	for _, c := range cases {
		if got := pick(t, c.p); got != c.want {
			t.Errorf("%s: picked %q, want %q", c.name, got, c.want)
		}
	}
}

func TestMoreCardsAddRoomNotSpeed(t *testing.T) {
	a10 := hw.GPU{Vendor: "nvidia", VRAMGB: 22.5, Watts: 300}
	one := gpuBW(hw.Profile{GPUs: []hw.GPU{a10}})
	four := gpuBW(hw.Profile{GPUs: []hw.GPU{a10, a10, a10, a10}})
	if d := math.Abs(one - four); d > 0.01 {
		t.Errorf("one card %.0f, four cards %.0f", one, four)
	}
	mixed := gpuBW(hw.Profile{GPUs: []hw.GPU{a10, {VRAMGB: 22.5, Watts: 72}}})
	if mixed >= one {
		t.Errorf("a slow card must drag the pipeline down: %.0f vs %.0f", mixed, one)
	}
}

func TestCardBandwidthMatchesMeasurements(t *testing.T) {
	for _, c := range []struct {
		name     string
		g        hw.GPU
		measured float64 // mean of Qwen 3.5 4B and Gemma 12B, tok/s * active GB
	}{
		{"T4", hw.GPU{VRAMGB: 15, Watts: 70}, 170},
		{"L4", hw.GPU{VRAMGB: 22.5, Watts: 72}, 214},
		{"A10G", hw.GPU{VRAMGB: 22.5, Watts: 300}, 367},
		{"H100", hw.GPU{VRAMGB: 79.6, Watts: 700}, 853},
	} {
		if r := cardBW(c.g) / c.measured; r < 0.85 || r > 1.15 {
			t.Errorf("%s estimate is %.2fx the measurement", c.name, r)
		}
	}
}

func TestPartialOffloadEstimates(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	speedBook = nil
	t4 := hw.Profile{Cores: 2, AvailGB: 14, MemBWGBs: 23, Backend: "cuda", GPUs: []hw.GPU{{Vendor: "nvidia", VRAMGB: 15, Watts: 70}}}
	l4 := hw.Profile{Cores: 2, AvailGB: 14, MemBWGBs: 31, Backend: "cuda", GPUs: []hw.GPU{{Vendor: "nvidia", VRAMGB: 22.5, Watts: 72}}}
	moe := Model{ID: "moe", SizeGB: 23.03, ActiveGB: 6, Ctx: 32768, Layers: 40}
	dense := Model{ID: "dense", SizeGB: 19.52, ActiveGB: 18.32, Ctx: 32768, Layers: 60}
	for _, c := range []struct {
		name     string
		m        Model
		p        hw.Profile
		measured float64
	}{{"35B on T4", moe, t4, 22.7}, {"35B on L4", moe, l4, 61.4}, {"31B on T4", dense, t4, 1.4}} {
		pl, ok := Fit(c.m, c.p)
		if !ok || pl.NGL == 0 || pl.NGL >= c.m.Layers {
			t.Fatalf("%s: plan %+v ok=%v", c.name, pl, ok)
		}
		if r := pl.EstTPS / c.measured; r < 0.7 || r > 1.3 {
			t.Errorf("%s estimate %.1f is %.2fx the measured %.1f", c.name, pl.EstTPS, r, c.measured)
		}
	}
}

func TestSplitAcrossCards(t *testing.T) {
	p := hw.Profile{Cores: 64, AvailGB: 700, Backend: "cuda", GPUs: []hw.GPU{{VRAMGB: 180}, {VRAMGB: 90}}}
	pl, ok := Fit(ladder()[3], p)
	if !ok || pl.NGL != 999 || pl.Split != "180,90" {
		t.Fatalf("plan = %+v ok=%v", pl, ok)
	}
}

func TestThreadsFollowMemoryBandwidth(t *testing.T) {
	if n := threads(hw.Profile{Cores: 16, MemBWGBs: 47}); n != 8 {
		t.Errorf("desktop threads = %d, want 8", n)
	}
	if n := threads(hw.Profile{Cores: 64, MemBWGBs: 400}); n != 64 {
		t.Errorf("server threads = %d, want 64", n)
	}
}

func TestEvictsWhenCardIsFullDespiteFreeRAM(t *testing.T) {
	big := &instance{plan: Plan{Model: Model{ID: "big", SizeGB: 23, Ctx: 32768, Layers: 40}, NGL: 32}, used: time.Unix(1, 0)}
	small := &instance{plan: Plan{Model: Model{ID: "small", SizeGB: 2.7, Ctx: 12288, Layers: 32}, NGL: 999}, used: time.Unix(2, 0)}
	next := Plan{Model: Model{ID: "next", SizeGB: 7.3, Ctx: 16384, Layers: 40}, NGL: 999}
	p := hw.Profile{AvailGB: 180, Backend: "cuda", GPUs: []hw.GPU{{VRAMGB: 22.5}}}
	live := map[string]*instance{"big": big, "small": small}
	v := victims(live, next, p)
	if len(v) != 1 || v[0] != big {
		t.Fatalf("victims = %d, want only the oldest", len(v))
	}
	big.busy = 1
	if v := victims(live, next, p); len(v) != 1 || v[0] != small {
		t.Fatalf("a busy model was evicted: %d", len(v))
	}
	if v := victims(map[string]*instance{"small": small}, next, p); len(v) != 0 {
		t.Fatalf("stopped a model that shares the card fine: %d", len(v))
	}
}

func TestParseDevices(t *testing.T) {
	out := "load_backend: loaded CUDA backend\nAvailable devices:\n  CUDA0: NVIDIA L4 (22528 MiB, 22000 MiB free)\n  CUDA1: NVIDIA L4 (22528 MiB, 22000 MiB free)\n"
	if d := parseDevices(out); len(d) != 2 || d[1] != "CUDA1" {
		t.Errorf("devices = %q", d)
	}
	if d := parseDevices("Available devices:\n  (none)\n"); len(d) != 0 {
		t.Errorf("none parsed as %q", d)
	}
}

func TestClassify(t *testing.T) {
	for q, want := range map[string]string{
		"write a python script": "code", "how do I stop bleeding": "medical", "best crops for Idaho": "general",
		"infected bug bite with fever": "medical", "how do I remove rust from a bolt": "general", "fix this rust code": "code",
	} {
		if got := Classify(q, false); got != want {
			t.Errorf("%q = %s, want %s", q, got, want)
		}
	}
	if Classify("what plant is this", true) != "vision" {
		t.Error("image should route to vision")
	}
}

func TestFallsBackWhenGPUIsMeasuredSlower(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	speedBook = nil
	m := Model{ID: "slow-gpu", SizeGB: 5, ActiveGB: 5, Ctx: 16384, Layers: 32}
	p := hw.Profile{Cores: 16, AvailGB: 90, MemBWGBs: 45, Backend: "vulkan", GPUs: []hw.GPU{{Vendor: "amd", VRAMGB: 8}}}
	Observe(Plan{Model: m, NGL: 999}, 4.2)
	pl, ok := Fit(m, p)
	if !ok || pl.NGL != 0 {
		t.Fatalf("expected a move to CPU, got %+v", pl)
	}
	speedBook = nil
}

func fakeBin(t *testing.T, name, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestOldDriverFallsBackToVulkan(t *testing.T) {
	r := New(t.TempDir(), fakeBin(t, "cuda", "echo 'Available devices:'"), "", hw.Profile{Backend: "cuda",
		GPUs: []hw.GPU{{Vendor: "nvidia", VRAMGB: 8}}}, nil)
	alt := fakeBin(t, "vulkan", "echo 'Available devices:'; echo '  Vulkan0: GTX 1080 (8192 MiB)'")
	r.Alt = func() string { return alt }
	r.checkGPUs()
	if r.Bin != alt || r.Profile.Backend != "vulkan" || len(r.Profile.GPUs) != 1 {
		t.Fatalf("bin %s, backend %s, %d GPUs", r.Bin, r.Profile.Backend, len(r.Profile.GPUs))
	}
}

func TestSoftwareRendererIsNotAGPU(t *testing.T) {
	if d := parseDevices("Available devices:\n  Vulkan0: llvmpipe (LLVM 19)\n"); len(d) != 0 {
		t.Fatalf("devices = %v", d)
	}
}

func TestTruncatedWeightsAreNotInstalled(t *testing.T) {
	v := t.TempDir()
	m := Model{ID: "m", File: "m.gguf", SizeGB: 0.000001}
	os.MkdirAll(filepath.Join(v, "models", "m"), 0o755)
	os.WriteFile(m.Path(v), make([]byte, 100), 0o644)
	if m.Installed(v) {
		t.Error("a 100 byte file passed as 1 MB of weights")
	}
	os.WriteFile(m.Path(v), make([]byte, 1000), 0o644)
	if !m.Installed(v) {
		t.Error("a whole file failed")
	}
}

func TestAutoSkipsModelThatWillNotLoad(t *testing.T) {
	v := t.TempDir()
	mk := func(id string, score int) Model {
		m := Model{ID: id, File: "m.gguf", SizeGB: 0.000001, ActiveGB: 1, Ctx: 512, Scores: map[string]int{"general": score}}
		os.MkdirAll(filepath.Join(v, "models", id), 0o755)
		os.WriteFile(m.Path(v), make([]byte, 1000), 0o644)
		return m
	}
	bin := fakeBin(t, "llama", "exit 1")
	r := New(v, bin, "", hw.Profile{AvailGB: 8, MemBWGBs: 40, Cores: 4, Backend: "cpu"}, []Model{mk("good", 5), mk("bad", 9)})
	_, _, err := r.Acquire(context.Background(), "auto", "hello", false)
	if err == nil {
		t.Fatal("nothing can load, yet Acquire succeeded")
	}
	if !r.broken["bad"] || !r.broken["good"] {
		t.Fatalf("broken = %v", r.broken)
	}
	_, _, err = r.Acquire(context.Background(), "good", "hello", false)
	if err == nil || errors.Is(err, context.Canceled) {
		t.Fatalf("explicit model err = %v", err)
	}
}

func TestPrefersUncensoredTwin(t *testing.T) {
	v := t.TempDir()
	mk := func(id string, score int, open bool) Model {
		m := Model{ID: id, File: "m.gguf", SizeGB: 0.000001, ActiveGB: 1, Ctx: 512, Scores: map[string]int{"general": score}, Open: open}
		os.MkdirAll(filepath.Join(v, "models", id), 0o755)
		os.WriteFile(m.Path(v), make([]byte, 1000), 0o644)
		return m
	}
	ms := []Model{mk("stock", 8, false), mk("stock-abl", 8, true), mk("better", 9, false)}
	p := hw.Profile{AvailGB: 8, MemBWGBs: 40, Cores: 4, Backend: "cpu"}
	if c, _ := Choose(ms[:2], v, p, "general", "auto", map[string]bool{"stock": true}); c.Plan.Model.ID != "stock-abl" {
		t.Errorf("chose %s over the uncensored twin", c.Plan.Model.ID)
	}
	if c, _ := Choose(ms, v, p, "general", "auto", map[string]bool{"stock-abl": true}); c.Plan.Model.ID != "better" {
		t.Errorf("chose %s over a better model", c.Plan.Model.ID)
	}
}

// The uncensored build wins only where eval/ measured it as accurate as stock.
func TestAutoFollowsMeasuredAccuracy(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	speedBook = nil
	defer func() { speedBook = nil }()
	var ms []Model
	if err := json.Unmarshal(catalog.Models, &ms); err != nil {
		t.Fatal(err)
	}
	by := map[string]Model{}
	v := t.TempDir()
	for _, m := range ms {
		m.SizeGB, m.ActiveGB, m.Multi = 0.000001, 1, false
		m.File = "m.gguf"
		os.MkdirAll(filepath.Join(v, "models", m.ID), 0o755)
		os.WriteFile(m.Path(v), make([]byte, 1000), 0o644)
		by[m.ID] = m
	}
	p := hw.Profile{AvailGB: 8, MemBWGBs: 40, Cores: 4, Backend: "cpu"}
	for stock, want := range map[string]string{
		"qwen3.5-2b":      "qwen3.5-2b",
		"qwen3.5-4b":      "qwen3.5-4b",
		"qwen3.5-9b":      "qwen3.5-9b",
		"gemma-4-e4b":     "gemma-4-e4b",
		"gemma-4-12b":     "gemma-4-12b",
		"gemma-4-31b":     "gemma-4-31b",
		"qwen3.6-27b":     "qwen3.6-27b-abl",
		"qwen3.6-35b-a3b": "qwen3.6-35b-a3b-abl",
	} {
		for _, role := range []string{"general", "medical", "code"} {
			c, err := Choose([]Model{by[stock], by[stock+"-abl"]}, v, p, role, "auto", nil)
			if err != nil || c.Plan.Model.ID != want {
				t.Errorf("%s %s: chose %s, %v", stock, role, c.Plan.Model.ID, err)
			}
		}
	}
	if c, _ := Choose([]Model{by["qwen3.5-4b"], by["qwen3.5-9b"]}, v, p, "general", "auto", nil); c.Plan.Model.ID != "qwen3.5-4b" {
		t.Errorf("chose %s: 9B measured no better than 4B", c.Plan.Model.ID)
	}
	big := []Model{by["gemma-4-31b"], by["gemma-4-31b-abl"], by["qwen3.6-35b-a3b-abl"]}
	if c, _ := Choose(big, v, p, "general", "auto", nil); c.Plan.Model.ID != "qwen3.6-35b-a3b-abl" {
		t.Errorf("chose %s: Gemma 4 31B measured below the 35B", c.Plan.Model.ID)
	}
}

func TestTwinsShareMeasuredSpeed(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	speedBook = map[string]float64{speedKey("m", false): 4}
	defer func() { speedBook = nil }()
	if v, ok := Measured("m-abl", false); !ok || v != 4 {
		t.Errorf("twin read %v, %v", v, ok)
	}
}

func TestSlowRecordExpires(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	speedBook = nil
	defer func() { speedBook, now = nil, time.Now }()
	start := time.Now()
	now = func() time.Time { return start }
	Observe(Plan{Model: Model{ID: "m"}}, 2)
	if v, ok := Measured("m", false); !ok || v != 2 {
		t.Fatalf("fresh record read %v, %v", v, ok)
	}
	now = func() time.Time { return start.Add(speedTTL + time.Hour) }
	if _, ok := Measured("m", false); ok {
		t.Fatal("a week-old slow record still steers routing")
	}
	Observe(Plan{Model: Model{ID: "m"}}, 20)
	if v, _ := Measured("m", false); v != 20 {
		t.Fatalf("expired record blended into a new one: %v", v)
	}
}

func TestEmbedModelNeverChosenForChat(t *testing.T) {
	dir := t.TempDir()
	write := func(id, file string, gb float64) {
		os.MkdirAll(filepath.Join(dir, "models", id), 0o755)
		f, _ := os.Create(filepath.Join(dir, "models", id, file))
		f.Truncate(int64(gb * 1e9))
		f.Close()
	}
	write("emb", "e.gguf", 0.15)
	ms := []Model{{ID: "emb", File: "e.gguf", SizeGB: 0.15, ActiveGB: 0.15, Ctx: 2048, Layers: 12, Scores: map[string]int{"general": 9}, Embed: true}}
	p := hw.Profile{Cores: 8, AvailGB: 30, MemBWGBs: 60, Backend: "cpu"}
	if _, err := Choose(ms, dir, p, "general", "auto", nil); err == nil {
		t.Fatal("an embedding model was chosen for chat")
	}
	r := New(dir, "", "", p, ms)
	if m, ok := r.EmbedModel(); !ok || m.ID != "emb" {
		t.Fatalf("EmbedModel = %v, %v", m.ID, ok)
	}
	if _, err := r.Resolve("emb", "hello", false); err == nil {
		t.Fatal("chat was routed to an embedding model by name")
	}
}

func TestModelsListIsJSONAndIncludesEmbedder(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "models", "emb"), 0o755)
	f, _ := os.Create(filepath.Join(dir, "models", "emb", "e.gguf"))
	f.Truncate(150e6)
	f.Close()
	r := New(dir, "", "", hw.Profile{}, []Model{{ID: "emb", File: "e.gguf", SizeGB: 0.15, Embed: true}})
	rec := httptest.NewRecorder()
	r.ServeModels(rec, httptest.NewRequest("GET", "/v1/models", nil))
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Fatalf("Content-Type = %q", ct)
	}
	var out struct{ Data []struct{ ID string } }
	json.Unmarshal(rec.Body.Bytes(), &out)
	found := false
	for _, d := range out.Data {
		found = found || d.ID == "emb"
	}
	if !found {
		t.Fatal("the embedding model is missing from /v1/models")
	}
}

func TestMergeSystemPutsOneSystemMessageFirst(t *testing.T) {
	in := []any{
		map[string]any{"role": "system", "content": "rules"},
		map[string]any{"role": "user", "content": "q1"},
		map[string]any{"role": "assistant", "content": "a1"},
		map[string]any{"role": "system", "content": "context"},
		map[string]any{"role": "user", "content": "q2"},
	}
	out := MergeSystem(in)
	if len(out) != 4 {
		t.Fatalf("got %d messages", len(out))
	}
	first := out[0].(map[string]any)
	if first["role"] != "system" || first["content"] != "rules\n\ncontext" {
		t.Fatalf("first = %v", first)
	}
	for _, m := range out[1:] {
		if m.(map[string]any)["role"] == "system" {
			t.Fatal("a system message was left after the first")
		}
	}
	if last := out[3].(map[string]any); last["content"] != "q2" {
		t.Fatalf("order changed: %v", last)
	}
	plain := []any{map[string]any{"role": "user", "content": "hi"}}
	if got := MergeSystem(plain); len(got) != 1 {
		t.Fatal("a conversation without system messages changed")
	}
}

func TestSetThinking(t *testing.T) {
	cases := []struct {
		req   map[string]any
		model string
		want  bool
	}{
		{map[string]any{}, "auto", false},
		{map[string]any{}, "auto:deep", true},
		{map[string]any{"reasoning_effort": "none"}, "auto:deep", false},
		{map[string]any{"reasoning_effort": "medium"}, "auto", true},
		{map[string]any{"think": true}, "auto", true},
		{map[string]any{"think": "medium"}, "auto", true},
		{map[string]any{"chat_template_kwargs": map[string]any{"enable_thinking": true}, "reasoning_effort": "none"}, "auto", true},
	}
	for i, c := range cases {
		SetThinking(c.req, c.model)
		got := c.req["chat_template_kwargs"].(map[string]any)["enable_thinking"]
		if got != c.want {
			t.Errorf("case %d: enable_thinking = %v, want %v", i, got, c.want)
		}
		if _, left := c.req["think"]; left {
			t.Errorf("case %d: think was passed through to llama-server", i)
		}
	}
}
