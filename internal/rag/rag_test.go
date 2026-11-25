package rag

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
)

func TestAuditFlagsInventedFigures(t *testing.T) {
	ps := []Passage{{Title: "Canning", Text: "dial gauge 12 psi for 2,001 to 4,000 ft; 130 mg daily"}}
	fig, cites := Audit("Use 12 psi [1]. Take 260 mg. The 2006 model at 4000 ft [7].", ps)
	if want := []string{"260", "2006"}; !reflect.DeepEqual(fig, want) {
		t.Fatalf("figures = %v, want %v", fig, want)
	}
	if want := []string{"[7]"}; !reflect.DeepEqual(cites, want) {
		t.Fatalf("cites = %v, want %v", cites, want)
	}
}

func TestAuditPassesSupportedAnswer(t *testing.T) {
	ps := []Passage{{Text: "130 mg daily for adults"}}
	if fig, cites := Audit("1. Take 130 mg daily [1].", ps); len(fig)+len(cites) != 0 {
		t.Fatalf("false alarm: %v %v", fig, cites)
	}
}

func TestQueriesBroadenFromStrict(t *testing.T) {
	q := queries([]string{"nigori", "sake", "scratch"}, nil, nil)
	if q[0] != "nigori sake scratch" {
		t.Fatalf("first query should be strictest: %v", q)
	}
	found := false
	for _, s := range q {
		if s == "sake" {
			found = true
		}
	}
	if !found {
		t.Fatalf("single-term fallback missing: %v", q)
	}
}

func TestExpansionDoesNotDiluteRelevance(t *testing.T) {
	terms := Terms("nigori sake")
	on := windows("nigori sake is cloudy", terms, nil, expand(terms), 1)
	off := windows("koji rice moto", terms, nil, expand(terms), 1)
	if len(off) != 0 {
		t.Fatalf("passage with only related terms should not score: %v", off)
	}
	if len(on) != 1 {
		t.Fatalf("direct match missed: %v", on)
	}
}

func TestPlaybookKeepsItsFollowingSteps(t *testing.T) {
	idx := filepath.Join(t.TempDir(), "i.db")
	db, err := sql.Open("sqlite", idx)
	if err != nil {
		t.Fatal(err)
	}
	db.Exec(`CREATE VIRTUAL TABLE pages USING fts5(doc UNINDEXED, title, page UNINDEXED, kind UNINDEXED, text)`)
	for i, txt := range []string{"priority order for fallout", "get inside now", "stay 24 hours", "seal food"} {
		db.Exec(`INSERT INTO pages VALUES ('playbooks/a.md','Plan',?,'playbook',?)`, i+1, txt)
	}
	db.Close()
	r := Open("", idx)
	ps := r.Search(context.Background(), "fallout warning", 6)
	if len(ps) < 3 || !strings.Contains(ps[1].Text, "get inside") || !strings.Contains(ps[2].Text, "stay 24") {
		t.Fatalf("following steps missing: %+v", ps)
	}
}

func TestCanningIsNotAStopWord(t *testing.T) {
	for q, want := range map[string]bool{
		"How do I can green beans at home?":         true,
		"Can I can tomatoes in a water bath?":       true,
		"Can I run a propane heater in my shelter?": false,
		"You can use bleach to disinfect water":     false,
	} {
		got := false
		for _, w := range Terms(q) {
			got = got || w == "canning"
		}
		if got != want {
			t.Errorf("%q: canning=%v, want %v", q, got, want)
		}
	}
}

func TestRedactRetiredAdvice(t *testing.T) {
	res := []*regexp.Regexp{
		regexp.MustCompile(`(?i)\b(loosen|release|slacken)\w*\b[^.]{0,40}\btourniquet\b[^.]{0,80}\bevery\b`),
		regexp.MustCompile(`(?i)\bconstrict(ing|ion) band`),
	}
	in := "Apply it high and tight. In a buddy system, however, the buddy can release the tourniquet pressure every 10 to 15 minutes for 1 or 2 minutes. Mark the time. (1) Place a constricting band above the bite."
	got := redact(in, res)
	for _, bad := range []string{"10 to 15", "constricting"} {
		if strings.Contains(got, bad) {
			t.Errorf("kept %q: %s", bad, got)
		}
	}
	for _, keep := range []string{"Apply it high and tight.", "Mark the time."} {
		if !strings.Contains(got, keep) {
			t.Errorf("lost %q: %s", keep, got)
		}
	}
}

func TestKeystoneLeadsWithSubjectPlaybook(t *testing.T) {
	terms := []string{"planning", "corn", "disease", "risk", "prevent"}
	wt := map[string]float64{"planning": 0.6, "corn": 1.8, "disease": 0.9, "risk": 0.8, "prevent": 0.9}
	rare := map[string]bool{"corn": true}
	manual := Passage{Source: "CDC.pdf p.3", Link: "/a", Text: "planning disease risk prevent", Score: 5}
	kitchen := Passage{Source: playbookSource, Link: "/b", Text: "Nixtamal tortillas: cook field corn with lime. This prevents pellagra.", Score: 2}
	out := keystone([]Passage{manual, kitchen}, []Passage{manual, kitchen}, terms, wt, rare, 8)
	if len(out) != 2 || out[0].Link != "/b" {
		t.Fatalf("playbook on the subject should lead: %+v", out)
	}
}

func TestKeystoneIgnoresCommonWords(t *testing.T) {
	terms := []string{"find", "direction", "stick", "sun", "compass"}
	wt := map[string]float64{"find": 0.5, "direction": 0.8, "stick": 1.1, "sun": 1.2, "compass": 1.6}
	rare := map[string]bool{"compass": true}
	manual := Passage{Source: "FM.pdf p.9", Link: "/a", Text: "shadow stick sun compass direction", Score: 9}
	tourniquet := Passage{Source: playbookSource, Link: "/b", Text: "Twist a stick as a windlass. Find the bleeding.", Score: 1}
	out := keystone([]Passage{manual}, []Passage{manual, tourniquet}, terms, wt, rare, 8)
	if len(out) != 1 || out[0].Link != "/a" {
		t.Fatalf("a playbook matching only common words must not be added: %+v", out)
	}
}

func TestBookFiltersBatchAndSkipMultilingual(t *testing.T) {
	var cat strings.Builder
	cat.WriteString(`<feed>`)
	for i := 0; i < 170; i++ {
		fmt.Fprintf(&cat, `<entry><id>urn:uuid:id%d</id><language>eng</language></entry>`, i)
	}
	cat.WriteString(`<entry><id>urn:uuid:ted</id><language>eng,fra</language></entry>`)
	cat.WriteString(`<entry><id>urn:uuid:dict</id><name>wiktionary_en_all</name><language>eng</language></entry></feed>`)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, cat.String()) }))
	defer srv.Close()
	r := Open(srv.URL, "")
	fs := r.bookFilters(context.Background())
	if len(fs) != 3 || strings.Count(fs[0], "books.id=") != booksPerSearch || strings.Count(fs[2], "books.id=") != 170-2*booksPerSearch {
		t.Fatalf("batches: %d", len(fs))
	}
	if strings.Contains(strings.Join(fs, ""), "ted") {
		t.Fatal("a multilingual book makes Kiwix refuse the whole search")
	}
	if strings.Contains(strings.Join(fs, ""), "dict") {
		t.Fatal("dictionary entries crowd out answers")
	}
}

func TestListingSkipsIndexPages(t *testing.T) {
	for _, title := range []string{"questions/tagged/tempeh", "questions_page=37", "Highest Voted Questions", "Newest Questions"} {
		if !listing(title) {
			t.Errorf("%q should be skipped", title)
		}
	}
	for _, title := range []string{"How do I make tempeh?", "Questions about B12"} {
		if listing(title) {
			t.Errorf("%q should be kept", title)
		}
	}
}
