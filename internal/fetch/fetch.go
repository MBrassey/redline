// Package fetch stocks the vault: it fits the catalog to a drive size, resolves
// always-moving sources to exact files, then downloads with resume and verifies.
package fetch

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"redline/internal/router"
)

type Item struct {
	ID       string   `json:"id"`
	Kind     string   `json:"kind"`
	Pri      int      `json:"pri"`
	GB       float64  `json:"gb"`
	Dest     string   `json:"dest"`
	URL      string   `json:"url"`
	Mirrors  []string `json:"mirrors"`
	Name     string   `json:"name"`
	Prefix   string   `json:"prefix"`
	Repo     string   `json:"repo"`
	Index    string   `json:"index"`
	Re       string   `json:"re"`
	Deep     string   `json:"deep"`
	All      bool     `json:"all"`
	LastOnly int      `json:"lastonly"`
	BBox     string   `json:"bbox"`
	MaxZoom  int      `json:"maxzoom"`
	Replaces string   `json:"replaces"`
}

type Catalog struct {
	LlamaTag string `json:"llama_tag"`
	Items    []Item `json:"items"`
}

// Models become plain catalog items so one budget governs everything.
func ModelItems(ms []router.Model) []Item {
	var out []Item
	for _, m := range ms {
		out = append(out, Item{ID: "model-" + m.ID, Kind: "hf", Pri: m.Priority, GB: m.SizeGB, Repo: m.Repo, Name: m.File, Dest: "models/" + m.ID, Prefix: m.MMProj})
	}
	return out
}

// Fit selects items by priority until budgetGB is spent. Later, heavier items
// are skipped rather than stopping the walk, so small drives still fill up, and
// an item with Replaces evicts its lighter twin once there is room for both.
func Fit(items []Item, budgetGB float64, maxPri int) (keep, skip []Item) {
	sort.SliceStable(items, func(i, j int) bool { return items[i].Pri < items[j].Pri })
	chosen := map[string]*Item{}
	used := 0.0
	for i := range items {
		it := &items[i]
		if it.Pri > maxPri {
			skip = append(skip, *it)
			continue
		}
		freed := 0.0
		if o, ok := chosen[it.Replaces]; ok {
			freed = o.GB
		}
		if used+it.GB-freed > budgetGB {
			skip = append(skip, *it)
			continue
		}
		if freed > 0 {
			skip = append(skip, *chosen[it.Replaces])
			delete(chosen, it.Replaces)
			used -= freed
		}
		chosen[it.ID] = it
		used += it.GB
	}
	for i := range items {
		if _, ok := chosen[items[i].ID]; ok {
			keep = append(keep, items[i])
		}
	}
	return
}

type File struct {
	URLs   []string
	Path   string // relative to vault
	Size   int64
	SHA256 string
}

type Runner struct {
	Vault string
	Tag   string
	Log   func(string, ...any)

	client *http.Client
	zims   []string
	once   sync.Once
	sums   sync.Mutex
}

const ua = "Mozilla/5.0 (X11; Linux x86_64) redline-vault/1.0"

func (r *Runner) get(u string) ([]byte, error) {
	q, _ := http.NewRequest("GET", u, nil)
	q.Header.Set("User-Agent", ua)
	c := &http.Client{Timeout: 3 * time.Minute}
	resp, err := c.Do(q)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("%s: %s", u, resp.Status)
	}
	return io.ReadAll(resp.Body)
}

func (r *Runner) kiwixCatalog() []string {
	r.once.Do(func() {
		b, err := r.get("https://library.kiwix.org/catalog/v2/entries?count=6000&lang=eng")
		if err != nil {
			r.Log("kiwix catalog: %v", err)
			return
		}
		var f struct {
			Entries []struct {
				Links []struct {
					Href string `xml:"href,attr"`
					Type string `xml:"type,attr"`
				} `xml:"link"`
			} `xml:"entry"`
		}
		xml.Unmarshal(b, &f)
		for _, e := range f.Entries {
			for _, l := range e.Links {
				if l.Type == "application/x-zim" {
					r.zims = append(r.zims, strings.TrimSuffix(l.Href, ".meta4"))
				}
			}
		}
		sort.Strings(r.zims)
	})
	return r.zims
}

// Resolve expands one catalog item into exact downloadable files.
func (r *Runner) Resolve(it Item) ([]File, error) {
	dest := it.Dest
	switch it.Kind {
	case "hf":
		return r.resolveHF(it)
	case "zim", "zimset":
		var hits []string
		for _, u := range r.kiwixCatalog() {
			if strings.HasPrefix(path.Base(u), it.Prefix) {
				hits = append(hits, u)
			}
		}
		if len(hits) == 0 {
			return nil, fmt.Errorf("no ZIM named %s*", it.Prefix)
		}
		if it.Kind == "zim" {
			hits = hits[len(hits)-1:]
		}
		var fs []File
		for _, u := range hits {
			f := File{URLs: []string{u}, Path: "zim/" + path.Base(u)}
			if b, err := r.get(u + ".sha256"); err == nil {
				if w := strings.Fields(string(b)); len(w) > 0 {
					f.SHA256 = w[0]
				}
			}
			fs = append(fs, f)
		}
		return fs, nil
	case "git":
		name := strings.ReplaceAll(it.Repo, "/", "-") + ".tar.gz"
		return []File{{URLs: []string{"https://codeload.github.com/" + it.Repo + "/tar.gz/HEAD"}, Path: dest + "/" + name}}, nil
	case "extract":
		return nil, nil
	}
	if it.Index != "" {
		return r.resolveIndex(it)
	}
	u := strings.ReplaceAll(it.URL, "{tag}", r.Tag)
	name := it.Name
	if name == "" {
		name = path.Base(strings.SplitN(u, "?", 2)[0])
	}
	return []File{{URLs: append([]string{u}, it.Mirrors...), Path: dest + "/" + name}}, nil
}

func (r *Runner) resolveHF(it Item) ([]File, error) {
	b, err := r.get("https://huggingface.co/api/models/" + it.Repo + "/tree/main?recursive=true")
	if err != nil {
		return nil, err
	}
	var tree []struct {
		Path string `json:"path"`
		Size int64  `json:"size"`
		LFS  struct {
			OID  string `json:"oid"`
			Size int64  `json:"size"`
		} `json:"lfs"`
	}
	if err := json.Unmarshal(b, &tree); err != nil {
		return nil, err
	}
	var fs []File
	for _, t := range tree {
		// Name ending in "/" means every shard in that directory.
		match := t.Path == it.Name || (strings.HasSuffix(it.Name, "/") && strings.HasPrefix(t.Path, it.Name)) || (it.Prefix != "" && t.Path == it.Prefix)
		if !match {
			continue
		}
		fs = append(fs, File{URLs: []string{"https://huggingface.co/" + it.Repo + "/resolve/main/" + t.Path},
			Path: it.Dest + "/" + path.Base(t.Path), Size: t.LFS.Size, SHA256: t.LFS.OID})
	}
	if len(fs) == 0 {
		return nil, fmt.Errorf("%s not found in %s", it.Name, it.Repo)
	}
	return fs, nil
}

func (r *Runner) resolveIndex(it Item) ([]File, error) {
	b, err := r.get(it.Index)
	if err != nil {
		return nil, err
	}
	re := regexp.MustCompile(it.Re)
	hits := unique(re.FindAllString(string(b), -1))
	if len(hits) == 0 {
		return nil, fmt.Errorf("nothing matches %s at %s", it.Re, it.Index)
	}
	base := it.Index[:strings.LastIndex(it.Index, "/")+1]
	if it.Deep != "" {
		sub := base + strings.TrimPrefix(hits[len(hits)-1], `href="`)
		sub = strings.TrimSuffix(sub, "/") + "/"
		b, err := r.get(sub)
		if err != nil {
			return nil, err
		}
		m := unique(regexp.MustCompile(it.Deep).FindAllString(string(b), -1))
		if len(m) == 0 {
			return nil, fmt.Errorf("nothing matches %s at %s", it.Deep, sub)
		}
		base, hits = sub, m[len(m)-1:]
	} else if it.LastOnly > 0 && len(hits) > it.LastOnly {
		hits = hits[len(hits)-it.LastOnly:]
	} else if !it.All {
		hits = hits[len(hits)-1:]
	}
	var fs []File
	for _, h := range hits {
		name := strings.ReplaceAll(path.Base(h), "%20", "-")
		fs = append(fs, File{URLs: []string{base + h}, Path: it.Dest + "/" + name})
	}
	return fs, nil
}

func unique(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
}

// Download fetches one file, resuming a partial, and verifies before publishing
// it under its final name: a file that exists in the vault is a file that's whole.
func (r *Runner) Download(f File) error {
	final := filepath.Join(r.Vault, f.Path)
	if st, err := os.Stat(final); err == nil && (f.Size == 0 || st.Size() == f.Size) {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(final), 0o755); err != nil {
		return err
	}
	part := final + ".partial"
	var last error
	for _, u := range f.URLs {
		for try := 1; try <= 6; try++ {
			if last = r.pull(u, part); last == nil {
				break
			}
			if errors.Is(last, errFatal) {
				break
			}
			time.Sleep(time.Duration(try*try) * 5 * time.Second)
		}
		if last == nil {
			break
		}
	}
	if last != nil {
		return last
	}
	if err := checkPDF(f.Path, part); err != nil {
		os.Remove(part)
		return err
	}
	sum, err := fileSHA(part)
	if err != nil {
		return err
	}
	if f.SHA256 != "" && !strings.EqualFold(sum, f.SHA256) {
		os.Remove(part)
		return fmt.Errorf("checksum mismatch for %s", f.Path)
	}
	if err := os.Rename(part, final); err != nil {
		return err
	}
	os.Remove(part + tagSuffix)
	return r.record(sum, f.Path)
}

var errFatal = errors.New("not retryable")

const (
	tagSuffix = ".tag.partial" // validator of the file a partial came from
	stallTime = 2 * time.Minute
)

type readFunc func([]byte) (int, error)

func (f readFunc) Read(p []byte) (int, error) { return f(p) }

func (r *Runner) pull(u, part string) error {
	var off int64
	if st, err := os.Stat(part); err == nil {
		off = st.Size()
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stall := time.AfterFunc(stallTime, cancel)
	defer stall.Stop()
	q, _ := http.NewRequestWithContext(ctx, "GET", u, nil)
	q.Header.Set("User-Agent", ua)
	if off > 0 {
		q.Header.Set("Range", fmt.Sprintf("bytes=%d-", off))
		// A file that changed since the partial began comes back whole.
		if b, err := os.ReadFile(part + tagSuffix); err == nil {
			q.Header.Set("If-Range", string(b))
		}
	}
	resp, err := http.DefaultClient.Do(q)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	flags := os.O_CREATE | os.O_WRONLY
	switch resp.StatusCode {
	case 206:
		var start int64
		if _, err := fmt.Sscanf(resp.Header.Get("Content-Range"), "bytes %d-", &start); err != nil || start != off {
			os.Remove(part)
			return fmt.Errorf("%s: bad Content-Range %q", u, resp.Header.Get("Content-Range"))
		}
		flags |= os.O_APPEND
	case 200:
		flags |= os.O_TRUNC
		tag := resp.Header.Get("ETag")
		if tag == "" || strings.HasPrefix(tag, "W/") {
			tag = resp.Header.Get("Last-Modified")
		}
		os.Remove(part + tagSuffix)
		if tag != "" {
			os.WriteFile(part+tagSuffix, []byte(tag), 0o644)
		}
	case 416:
		return nil // already complete
	case 403, 404, 410:
		return fmt.Errorf("%w: %s %s", errFatal, u, resp.Status)
	default:
		return fmt.Errorf("%s: %s", u, resp.Status)
	}
	o, err := os.OpenFile(part, flags, 0o644)
	if err != nil {
		return err
	}
	defer o.Close()
	_, err = io.Copy(o, readFunc(func(p []byte) (int, error) {
		stall.Reset(stallTime)
		return resp.Body.Read(p)
	}))
	return err
}

// checkPDF catches error pages served with a 200 under a .pdf name.
func checkPDF(name, p string) error {
	if !strings.EqualFold(path.Ext(name), ".pdf") {
		return nil
	}
	f, err := os.Open(p)
	if err != nil {
		return err
	}
	defer f.Close()
	head := make([]byte, 1024)
	n, _ := io.ReadFull(f, head)
	if !bytes.Contains(head[:n], []byte("%PDF-")) {
		return fmt.Errorf("%s is not a PDF", name)
	}
	return nil
}

func fileSHA(p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func (r *Runner) record(sum, rel string) error {
	r.sums.Lock()
	defer r.sums.Unlock()
	f, err := os.OpenFile(filepath.Join(r.Vault, "SHA256SUMS"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = fmt.Fprintf(f, "%s  %s\n", sum, rel)
	return err
}

// Extract cuts a region from a planet PMTiles file over HTTP range requests.
func (r *Runner) Extract(it Item) error {
	out := filepath.Join(r.Vault, it.Dest, it.Name)
	if _, err := os.Stat(out); err == nil {
		return nil
	}
	os.MkdirAll(filepath.Dir(out), 0o755)
	src := it.URL
	if strings.Contains(src, "{protomaps}") {
		b, err := r.get("https://build-metadata.protomaps.dev/builds.json")
		if err != nil {
			return err
		}
		var builds []struct {
			Key string `json:"key"`
		}
		if err := json.Unmarshal(b, &builds); err != nil || len(builds) == 0 {
			return fmt.Errorf("protomaps builds: %v", err)
		}
		src = "https://build.protomaps.com/" + builds[len(builds)-1].Key
	}
	tool := filepath.Join(r.Vault, "runtime", "tools", "pmtiles")
	if _, err := os.Stat(tool); err != nil {
		a := filepath.Join(r.Vault, "runtime", "tools", "go-pmtiles_1.31.2_Linux_x86_64.tar.gz")
		if o, err := exec.Command("tar", "xzf", a, "-C", filepath.Dir(tool), "pmtiles").CombinedOutput(); err != nil {
			return fmt.Errorf("unpack pmtiles: %s", o)
		}
	}
	cmd := exec.Command(tool, "extract", src, out+".partial", "--bbox="+it.BBox, fmt.Sprintf("--maxzoom=%d", it.MaxZoom), "--download-threads=8")
	var eb bytes.Buffer
	cmd.Stderr = &eb
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("extract: %v: %s", err, tail(eb.String()))
	}
	return os.Rename(out+".partial", out)
}

func tail(s string) string {
	if len(s) > 300 {
		return s[len(s)-300:]
	}
	return s
}

// Run stocks the vault. One failed source never stops the rest; failures are
// collected and returned so the operator sees exactly what is missing.
func (r *Runner) Run(ctx context.Context, items []Item, workers int) []string {
	type job struct {
		it Item
		f  File
	}
	ch := make(chan job)
	var mu sync.Mutex
	var failed []string
	fail := func(id string, err error) {
		mu.Lock()
		failed = append(failed, fmt.Sprintf("%s: %v", id, err))
		mu.Unlock()
		r.Log("FAIL %s: %v", id, err)
	}
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range ch {
				t0 := time.Now()
				if err := r.Download(j.f); err != nil {
					fail(j.it.ID, err)
					continue
				}
				r.Log("ok   %-60s %s", j.f.Path, time.Since(t0).Round(time.Second))
			}
		}()
	}
	for _, it := range items {
		if it.Kind == "extract" {
			continue // needs the pmtiles tool from the first wave
		}
		fs, err := r.Resolve(it)
		if err != nil {
			fail(it.ID, err)
			continue
		}
		for _, f := range fs {
			ch <- job{it, f}
		}
	}
	close(ch)
	wg.Wait()
	for _, it := range items {
		if it.Kind == "extract" {
			r.Log("extract %s", it.Name)
			if err := r.Extract(it); err != nil {
				fail(it.ID, err)
			}
		}
	}
	return failed
}

// Check resolves every item and asks each source for its size, downloading
// nothing, so a dead link shows up before a long download rather than during it.
func (r *Runner) Check(items []Item) (bytesTotal int64, failed []string) {
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, 12)
	c := &http.Client{Timeout: 45 * time.Second}
	for _, it := range items {
		if it.Kind == "extract" {
			continue
		}
		fs, err := r.Resolve(it)
		if err != nil {
			failed = append(failed, fmt.Sprintf("%s: %v", it.ID, err))
			continue
		}
		for _, f := range fs {
			wg.Add(1)
			go func() {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()
				n, err := probe(c, f)
				mu.Lock()
				defer mu.Unlock()
				if err != nil {
					failed = append(failed, fmt.Sprintf("%s: %v", it.ID, err))
					return
				}
				bytesTotal += n
			}()
		}
	}
	wg.Wait()
	sort.Strings(failed)
	return
}

func probe(c *http.Client, f File) (int64, error) {
	if f.Size > 0 {
		return f.Size, nil
	}
	var last error
	for _, u := range f.URLs {
		q, _ := http.NewRequest("GET", u, nil)
		q.Header.Set("User-Agent", ua)
		q.Header.Set("Range", "bytes=0-0")
		resp, err := c.Do(q)
		if err != nil {
			last = err
			continue
		}
		resp.Body.Close()
		if resp.StatusCode != 200 && resp.StatusCode != 206 {
			last = fmt.Errorf("%s: %s", u, resp.Status)
			continue
		}
		var a, b, total int64
		if _, err := fmt.Sscanf(resp.Header.Get("Content-Range"), "bytes %d-%d/%d", &a, &b, &total); err == nil {
			return total, nil
		}
		return resp.ContentLength, nil
	}
	return 0, last
}

// Verify re-hashes the vault against SHA256SUMS; flash storage does rot.
func Verify(vault string) (ok int, bad []string) {
	b, err := os.ReadFile(filepath.Join(vault, "SHA256SUMS"))
	if err != nil {
		return 0, []string{err.Error()}
	}
	for _, l := range strings.Split(string(b), "\n") {
		f := strings.SplitN(l, "  ", 2)
		if len(f) != 2 {
			continue
		}
		s, err := fileSHA(filepath.Join(vault, f[1]))
		if err != nil || s != f[0] {
			bad = append(bad, f[1])
			continue
		}
		ok++
	}
	return
}
