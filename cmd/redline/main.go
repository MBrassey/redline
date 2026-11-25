// Redline is an offline survival and rebuild system: one binary that wakes up on
// any machine, sizes itself to the hardware, and serves everything it knows.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"redline/catalog"
	"redline/internal/fetch"
	"redline/internal/hw"
	"redline/internal/places"
	"redline/internal/rag"
	"redline/internal/router"
	"redline/internal/web"
)

func models() []router.Model {
	var ms []router.Model
	if err := json.Unmarshal(catalog.Models, &ms); err != nil {
		log.Fatal(err)
	}
	return ms
}

func defaultVault() string {
	if v := os.Getenv("REDLINE_VAULT"); v != "" {
		return v
	}
	if e, err := os.Executable(); err == nil {
		// <vault>/runtime/bin/redline
		v := filepath.Dir(filepath.Dir(filepath.Dir(e)))
		if exists(filepath.Join(v, "models")) {
			return v
		}
	}
	return "vault"
}

func main() {
	log.SetFlags(0)
	cmd := "up"
	args := os.Args[1:]
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		cmd, args = args[0], args[1:]
	}
	fl := flag.NewFlagSet(cmd, flag.ExitOnError)
	vault := fl.String("vault", defaultVault(), "vault directory")
	port := fl.Int("port", 8088, "web port")
	lan := fl.Bool("lan", false, "serve the local network so other devices can connect")
	noOpen := fl.Bool("no-browser", false, "do not open a browser")
	budget := fl.String("budget", "1TB", "drive budget, e.g. 256GB, 1TB")
	maxPri := fl.Int("max-pri", 9, "highest catalog priority to include")
	workers := fl.Int("workers", 3, "parallel downloads")
	only := fl.String("only", "", "comma-separated catalog id prefixes to fetch")
	dry := fl.Bool("dry-run", false, "print the plan only")
	check := fl.Bool("check", false, "test every source without downloading")
	fl.Parse(args)
	*vault, _ = filepath.Abs(*vault)
	switch cmd {
	case "up":
		up(*vault, *port, *lan, *noOpen)
	case "hw":
		hwReport(*vault)
	case "fetch":
		stock(*vault, *budget, *maxPri, *workers, *only, *dry, *check)
	case "index":
		if url, kill := startKiwix(*vault); url != "" {
			n, skipped := rag.Ingest(url, filepath.Join(*vault, "library"))
			kill()
			fmt.Printf("lifted %d documents out of unindexed collections\n", n)
			for _, s := range skipped {
				fmt.Println("  skipped:", s)
			}
		}
		if err := rag.BuildIndex(filepath.Join(*vault, "library"), filepath.Join(*vault, "library.db")); err != nil {
			log.Fatal(err)
		}
	case "places":
		pbfs, _ := filepath.Glob(filepath.Join(*vault, "maps", "osm", "*.osm.pbf"))
		if err := places.Build(filepath.Join(*vault, "maps", "places.db"), pbfs); err != nil {
			log.Fatal(err)
		}
	case "verify":
		ok, bad := fetch.Verify(*vault)
		fmt.Printf("%d files verified, %d damaged\n", ok, len(bad))
		for _, b := range bad {
			fmt.Println("  DAMAGED", b)
		}
		if len(bad) > 0 {
			os.Exit(1)
		}
	default:
		fmt.Println("usage: redline [up|hw|fetch|index|places|verify] [flags]")
		os.Exit(2)
	}
}

func hwReport(vault string) {
	p := hw.Detect()
	fmt.Printf("%s/%s  %d cores  %.0f GB RAM (%.0f free)  %.0f GB/s memory  backend %s\n", p.OS, p.Arch, p.Cores, p.RAMGB, p.AvailGB, p.MemBWGBs, p.Backend)
	for _, g := range p.GPUs {
		fmt.Printf("  GPU %s  %.0f GB\n", g.Name, g.VRAMGB)
	}
	fmt.Printf("\n%-20s %8s  %-5s %-24s %s\n", "MODEL", "SIZE", "HERE", "RUNS ON", "EST TOK/S")
	for _, m := range models() {
		pl, fit := router.Fit(m, p)
		here := "-"
		if m.Installed(vault) {
			here = "yes"
		}
		if !fit {
			fmt.Printf("%-20s %6.1fGB  %-5s does not fit\n", m.ID, m.SizeGB, here)
			continue
		}
		fmt.Printf("%-20s %6.1fGB  %-5s %-24s %.1f\n", m.ID, m.SizeGB, here, pl.Where, pl.EstTPS)
	}
	for _, role := range []string{"general", "code", "medical", "vision"} {
		if c, err := router.Choose(models(), vault, p, role, "auto", nil); err == nil {
			fmt.Printf("\nroute %-8s %s", role, c.Reason)
		}
	}
	fmt.Println()
}

func parseBytes(s string) float64 {
	s = strings.ToUpper(strings.TrimSpace(s))
	mult := 1.0
	switch {
	case strings.HasSuffix(s, "TB"):
		mult, s = 1000, s[:len(s)-2]
	case strings.HasSuffix(s, "GB"):
		s = s[:len(s)-2]
	}
	v, _ := strconv.ParseFloat(s, 64)
	// Drives advertise decimal bytes and formatting costs space; keep a margin.
	return v * mult * 0.9
}

func stock(vault, budget string, maxPri, workers int, only string, dry, check bool) {
	var c fetch.Catalog
	if err := json.Unmarshal(catalog.Content, &c); err != nil {
		log.Fatal(err)
	}
	items := append(fetch.ModelItems(models()), c.Items...)
	for _, raw := range catalog.Extra() {
		var more []fetch.Item
		if err := json.Unmarshal(raw, &more); err != nil {
			log.Fatalf("catalog: %v", err)
		}
		items = append(items, more...)
	}
	if only != "" {
		var f []fetch.Item
		for _, it := range items {
			for _, p := range strings.Split(only, ",") {
				if strings.HasPrefix(it.ID, p) {
					f = append(f, it)
				}
			}
		}
		items = f
	}
	keep, skip := fetch.Fit(items, parseBytes(budget), maxPri)
	sum := map[int]float64{}
	total := 0.0
	for _, it := range keep {
		sum[it.Pri] += it.GB
		total += it.GB
	}
	fmt.Printf("plan for %s: %d items, %.0f GB\n", budget, len(keep), total)
	for p := 1; p <= 5; p++ {
		if sum[p] > 0 {
			fmt.Printf("  priority %d: %.0f GB\n", p, sum[p])
		}
	}
	for _, it := range skip {
		if it.GB > 1 {
			fmt.Printf("  left out: %s (%.0f GB)\n", it.ID, it.GB)
		}
	}
	if dry {
		return
	}
	r := &fetch.Runner{Vault: vault, Tag: c.LlamaTag, Log: func(f string, a ...any) { log.Printf(time.Now().Format("15:04:05 ")+f, a...) }}
	if check {
		n, bad := r.Check(keep)
		fmt.Printf("sources reachable: %.0f GB, %d failing\n", float64(n)/1e9, len(bad))
		for _, b := range bad {
			fmt.Println("  ", b)
		}
		return
	}
	failed := r.Run(context.Background(), keep, workers)
	fmt.Printf("\nfinished with %d failures\n", len(failed))
	for _, f := range failed {
		fmt.Println("  ", f)
	}
}

func up(vault string, port int, lan, noOpen bool) {
	if !exists(vault) {
		log.Fatalf("no vault at %s", vault)
	}
	// Claim the port before starting anything, so a busy port cannot strand children.
	host := "127.0.0.1"
	if lan {
		host = "0.0.0.0"
	}
	ln, port, err := listen(host, port)
	if err != nil {
		log.Fatal(err)
	}
	p := hw.Detect()
	log.Printf("REDLINE  %s/%s  %d cores  %.0f GB RAM  %.0f GB VRAM  backend %s", p.OS, p.Arch, p.Cores, p.RAMGB, p.VRAMGB(), p.Backend)
	if hw.NVIDIAWithoutDriver(p) {
		log.Printf("NVIDIA GPU found but no driver is loaded, so it is unused. Install one from %s", filepath.Join(vault, "hardware", "nvidia"))
	}
	llamaDir := filepath.Join(vault, "runtime", "llama")
	cpu, err := provision(llamaDir, llamaArchives("cpu"), "llama-"+runtime.GOOS+"-"+runtime.GOARCH+"-cpu", "llama-server")
	if err != nil {
		log.Printf("no CPU model runtime: %v", err)
	}
	bin := cpu
	if p.Backend == "cuda" || p.Backend == "vulkan" {
		if b, err := provision(llamaDir, llamaArchives(p.Backend), "llama-"+runtime.GOOS+"-"+runtime.GOARCH+"-"+p.Backend, "llama-server"); err == nil {
			bin = b
		} else {
			log.Printf("GPU runtime unavailable, using CPU: %v", err)
			p.Backend, p.GPUs = "cpu", nil
		}
	}
	rt := router.New(vault, bin, cpu, p, models())
	if p.Backend == "cuda" {
		rt.Alt = func() string {
			b, err := provision(llamaDir, llamaArchives("vulkan"), "llama-"+runtime.GOOS+"-"+runtime.GOARCH+"-vulkan", "llama-server")
			if err != nil {
				log.Printf("no Vulkan runtime: %v", err)
				return ""
			}
			return b
		}
	}
	if runtime.GOOS == "linux" && runtime.GOARCH == "amd64" {
		rt.Compat = unpackCompat(vault)
	}
	defer rt.StopAll()

	kiwixURL, kill := startKiwix(vault)
	defer kill()
	s := &web.Server{Vault: vault, KiwixURL: kiwixURL, Router: rt,
		RAG:    rag.Open(kiwixURL, filepath.Join(vault, "library.db")),
		Places: places.Open(filepath.Join(vault, "maps", "places.db")),
		Assets: assets(vault)}

	url := fmt.Sprintf("http://127.0.0.1:%d", port)
	log.Printf("ready: %s", url)
	if lan {
		for _, a := range lanAddrs() {
			log.Printf("on the network: http://%s:%d", a, port)
		}
	}
	if !noOpen {
		openBrowser(url)
	}
	srv := &http.Server{Handler: s.Handler()}
	go srv.Serve(ln)
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
	<-stop
	srv.Close()
}

// listen takes the requested port or the next free one nearby.
func listen(host string, port int) (net.Listener, int, error) {
	var last error
	for p := port; p < port+20; p++ {
		ln, err := net.Listen("tcp", fmt.Sprintf("%s:%d", host, p))
		if err == nil {
			return ln, p, nil
		}
		last = err
	}
	return nil, 0, last
}

func unpackCompat(vault string) string {
	a := filepath.Join(vault, "runtime", "compat", "compat-linux-amd64.tar.gz")
	if !exists(a) {
		return ""
	}
	dst := filepath.Join(cacheRoot(), "compat-linux-amd64")
	if !exists(filepath.Join(dst, ".ready")) {
		os.RemoveAll(dst)
		if err := unpack(a, dst); err != nil {
			log.Printf("bundled C runtime: %v", err)
			return ""
		}
		os.WriteFile(filepath.Join(dst, ".ready"), nil, 0o644)
	}
	return dst
}

func assets(vault string) string {
	a := filepath.Join(vault, "maps", "assets", "basemaps-assets.tar.gz")
	if !exists(a) {
		return ""
	}
	dst := filepath.Join(cacheRoot(), "map-assets")
	if !exists(filepath.Join(dst, ".ready")) {
		os.RemoveAll(dst)
		if err := unpack(a, dst); err != nil {
			log.Printf("map assets: %v", err)
			return ""
		}
		os.WriteFile(filepath.Join(dst, ".ready"), nil, 0o644)
	}
	return filepath.Join(dst, "basemaps-assets-main")
}

func startKiwix(vault string) (string, func()) {
	nop := func() {}
	zims, _ := filepath.Glob(filepath.Join(vault, "zim", "*.zim"))
	if len(zims) == 0 {
		return "", nop
	}
	pat := kiwixArchive()
	if pat == "" {
		log.Printf("no library reader for this platform; PDFs and maps still work")
		return "", nop
	}
	bin, err := provision(filepath.Join(vault, "runtime", "kiwix"), []string{pat}, "kiwix-"+runtime.GOOS+"-"+runtime.GOARCH, "kiwix-serve")
	if err != nil {
		log.Printf("library reader: %v", err)
		return "", nop
	}
	// A fresh port each launch: a stale reader left by a crash must never answer
	// for this one with an out-of-date library.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		log.Printf("library reader: %v", err)
		return "", nop
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	args := append([]string{"--port", strconv.Itoa(port), "--address", "127.0.0.1", "--urlRootLocation", "/kiwix", "--skipInvalid",
		"--threads", strconv.Itoa(min(max(runtime.NumCPU()/2, 4), 16))}, zims...)
	// Its own log: a crash leaves the reason here instead of nowhere.
	logf := io.Discard
	if d, err := os.UserCacheDir(); err == nil {
		os.MkdirAll(filepath.Join(d, "redline"), 0o755)
		if f, err := os.OpenFile(filepath.Join(d, "redline", "kiwix.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644); err == nil {
			logf = f
		}
	}
	launch := func() (*exec.Cmd, chan error, error) {
		c := exec.Command(bin, args...)
		c.Stdout, c.Stderr = logf, logf
		if err := c.Start(); err != nil {
			return nil, nil, err
		}
		ch := make(chan error, 1)
		go func() { ch <- c.Wait() }()
		return c, ch, nil
	}
	cmd, exited, err := launch()
	if err != nil {
		log.Printf("library reader: %v", err)
		return "", nop
	}
	url := fmt.Sprintf("http://127.0.0.1:%d/kiwix", port)
wait:
	for i := 0; i < 240; i++ {
		select {
		case err := <-exited:
			log.Printf("library reader stopped: %v", err)
			return "", nop
		default:
		}
		if r, err := http.Get(url + "/"); err == nil {
			r.Body.Close()
			break wait
		}
		time.Sleep(250 * time.Millisecond)
	}
	log.Printf("library: %d collections", len(zims))
	// kiwix-serve 3.8 has segfaulted under load (2026-11-03, not reproduced
	// on demand). Bring it back on the same port, so the search and the
	// library viewer keep working without a restart.
	var mu sync.Mutex
	stopping := false
	done, quit := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for restarts := 1; ; restarts++ {
			err := <-exited
			mu.Lock()
			if stopping {
				mu.Unlock()
				return
			}
			log.Printf("library reader exited (%v); restarting", err)
			mu.Unlock()
			select { // back off a crash loop
			case <-time.After(time.Duration(min(restarts, 30)) * time.Second):
			case <-quit:
				return
			}
			mu.Lock()
			if stopping {
				mu.Unlock()
				return
			}
			c, ch, err := launch()
			if err != nil {
				log.Printf("library reader: %v", err)
				mu.Unlock()
				return
			}
			cmd, exited = c, ch
			mu.Unlock()
		}
	}()
	return url, func() {
		mu.Lock()
		stopping = true
		close(quit)
		cmd.Process.Kill()
		mu.Unlock()
		<-done
	}
}

func lanAddrs() []string {
	var out []string
	as, _ := net.InterfaceAddrs()
	for _, a := range as {
		if n, ok := a.(*net.IPNet); ok && !n.IP.IsLoopback() && n.IP.To4() != nil {
			out = append(out, n.IP.String())
		}
	}
	return out
}

func openBrowser(u string) {
	switch runtime.GOOS {
	case "darwin":
		exec.Command("open", u).Start()
	case "windows":
		exec.Command("rundll32", "url.dll,FileProtocolHandler", u).Start()
	default:
		exec.Command("xdg-open", u).Start()
	}
}
