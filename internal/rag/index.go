package rag

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
)

// reOutdatedNote is a playbook line naming advice it retires, such as
// <!-- outdated: (?i)loosen the tourniquet every -->. Retrieval removes the
// sentences that match from every other source.
var reOutdatedNote = regexp.MustCompile(`(?m)^<!--\s*outdated:\s*(.+?)\s*-->\n?`)

// BuildIndex turns library/ into a page-level FTS5 index, so answers can cite
// the exact PDF page. Scanned PDFs yield no text and are reported for OCR.
func BuildIndex(libDir, out string) error {
	os.Remove(out)
	db, err := sql.Open("sqlite", out)
	if err != nil {
		return err
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE VIRTUAL TABLE pages USING fts5(doc UNINDEXED, title, page UNINDEXED, kind UNINDEXED, text, tokenize='porter unicode61')`); err != nil {
		return err
	}
	if _, err := db.Exec(`CREATE TABLE outdated(pattern TEXT, doc TEXT)`); err != nil {
		return err
	}
	tx, _ := db.Begin()
	ins, _ := tx.Prepare(`INSERT INTO pages VALUES (?,?,?,?,?)`)
	old, _ := tx.Prepare(`INSERT INTO outdated VALUES (?,?)`)
	var docs, pages, scanned int
	seen := map[[32]byte]string{} // collections often ship the same book twice
	err = filepath.WalkDir(libDir, func(p string, d os.DirEntry, e error) error {
		if e != nil || d.IsDir() {
			return e
		}
		rel, _ := filepath.Rel(libDir, p)
		title := strings.ReplaceAll(strings.TrimSuffix(strings.TrimSuffix(d.Name(), filepath.Ext(p)), "-OCR"), "-", " ")
		kind := "doc"
		if strings.HasPrefix(rel, "playbooks"+string(filepath.Separator)) {
			kind = "playbook"
			if head, _, ok := strings.Cut(readHead(p), "\n"); ok {
				title = strings.TrimLeft(head, "# ")
			}
		}
		var chunks []string
		switch strings.ToLower(filepath.Ext(p)) {
		case ".pdf":
			o, err := exec.Command("pdftotext", "-layout", "-enc", "UTF-8", p, "-").Output()
			if err != nil {
				fmt.Printf("  skip %s: %v\n", rel, err)
				return nil
			}
			chunks = strings.Split(string(o), "\f")
			if len(bytes.TrimSpace(o)) < 200 {
				if _, err := os.Stat(strings.TrimSuffix(p, filepath.Ext(p)) + "-OCR.pdf"); err == nil {
					return nil
				}
				fmt.Printf("  NEEDS OCR %s\n", rel)
				scanned++
				return nil
			}
			if first, dup := seen[sha256.Sum256(o)]; dup {
				fmt.Printf("  duplicate %s of %s\n", rel, first)
				return nil
			}
			seen[sha256.Sum256(o)] = rel
		case ".md", ".txt", ".json":
			b, _ := os.ReadFile(p)
			text := string(b)
			if kind == "playbook" {
				for _, m := range reOutdatedNote.FindAllStringSubmatch(text, -1) {
					if _, err := regexp.Compile(m[1]); err != nil {
						return fmt.Errorf("%s: outdated pattern %q: %v", rel, m[1], err)
					}
					old.Exec(m[1], rel)
				}
				text = reOutdatedNote.ReplaceAllString(text, "")
			}
			chunks = sections(text)
		default:
			return nil
		}
		docs++
		for i, c := range chunks {
			if len(strings.TrimSpace(c)) < 40 {
				continue
			}
			ins.Exec(rel, title, i+1, kind, c)
			pages++
		}
		return nil
	})
	if err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	_, err = db.Exec(`INSERT INTO pages(pages) VALUES('optimize')`)
	fmt.Printf("indexed %d documents, %d pages (%d need OCR)\n", docs, pages, scanned)
	return err
}

func readHead(p string) string {
	b, _ := os.ReadFile(p)
	return string(b)
}

// sections splits Markdown at headings so a playbook retrieves section by section.
func sections(s string) []string {
	var out []string
	var cur strings.Builder
	for _, l := range strings.Split(s, "\n") {
		if strings.HasPrefix(l, "#") && cur.Len() > 0 {
			out = append(out, cur.String())
			cur.Reset()
		}
		cur.WriteString(l + "\n")
	}
	return append(out, cur.String())
}
