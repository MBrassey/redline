package rag

import (
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

type opdsFeed struct {
	Entries []struct {
		Title string `xml:"title"`
		Tags  string `xml:"tags"`
		Links []struct {
			Href string `xml:"href,attr"`
			Type string `xml:"type,attr"`
		} `xml:"link"`
	} `xml:"entry"`
}

var (
	reDBRow = regexp.MustCompile(`'ti': '(.*?)', 'dsc'.*?'fp': \[(.*?)\]`)
	reFile  = regexp.MustCompile(`'([^']+\.pdf)'`)
	reSafe  = regexp.MustCompile(`[^\pL\pN]+`)
)

// Ingest lifts PDFs out of collections that ship without a full-text index.
// They read fine in the Library tab but are invisible to search, and those are
// the prepper collections an answer needs most.
func Ingest(kiwix, libDir string) (saved int, skipped []string) {
	resp, err := http.Get(kiwix + "/catalog/v2/entries?count=5000")
	if err != nil {
		return 0, []string{err.Error()}
	}
	defer resp.Body.Close()
	var f opdsFeed
	if err := xml.NewDecoder(resp.Body).Decode(&f); err != nil {
		return 0, []string{err.Error()}
	}
	root, _ := url.Parse(kiwix)
	origin := root.Scheme + "://" + root.Host
	for _, e := range f.Entries {
		if !strings.Contains(e.Tags, "_ftindex:no") {
			continue
		}
		var content string
		for _, l := range e.Links {
			if l.Type == "text/html" {
				content = strings.Replace(l.Href, "/catalog/", "/content/", 1)
			}
		}
		if content == "" {
			continue
		}
		db, err := fetchBytes(origin + content + "/database.js")
		if err != nil {
			skipped = append(skipped, e.Title+": no document list")
			continue
		}
		dir := filepath.Join(libDir, "collections", slug(e.Title))
		os.MkdirAll(dir, 0o755)
		for _, row := range reDBRow.FindAllStringSubmatch(string(db), -1) {
			title := strings.ReplaceAll(row[1], `\'`, "'")
			for i, fp := range reFile.FindAllStringSubmatch(row[2], -1) {
				name := slug(title)
				if i > 0 {
					name = fmt.Sprintf("%s-%d", name, i+1)
				}
				out := filepath.Join(dir, name+".pdf")
				if _, err := os.Stat(out); err == nil {
					continue
				}
				if err := savePDF(origin+content, fp[1], out); err != nil {
					skipped = append(skipped, title+": "+err.Error())
					continue
				}
				saved++
			}
		}
	}
	return saved, skipped
}

func slug(s string) string {
	s = strings.Trim(reSafe.ReplaceAllString(s, "-"), "-")
	if len(s) > 80 {
		s = s[:80]
	}
	return s
}

func fetchBytes(u string) ([]byte, error) {
	r, err := http.Get(u)
	if err != nil {
		return nil, err
	}
	defer r.Body.Close()
	if r.StatusCode != 200 {
		return nil, fmt.Errorf("%s", r.Status)
	}
	return io.ReadAll(r.Body)
}

// savePDF tries the layouts these collections use for their documents.
func savePDF(base, name, out string) error {
	for _, dir := range []string{"files/", "", "documents/", "pdf/"} {
		r, err := http.Get(base + "/" + dir + url.PathEscape(name))
		if err != nil {
			return err
		}
		if r.StatusCode != 200 {
			r.Body.Close()
			continue
		}
		f, err := os.Create(out)
		if err != nil {
			r.Body.Close()
			return err
		}
		_, err = io.Copy(f, r.Body)
		f.Close()
		r.Body.Close()
		return err
	}
	return fmt.Errorf("%s not found", name)
}
