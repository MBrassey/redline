// Package rag finds the evidence behind an answer. It searches Kiwix's built-in
// full-text indexes plus a local FTS5 index of PDFs and playbooks, so a library
// of hundreds of gigabytes needs no vector store and no re-embedding on a laptop.
package rag

import (
	"context"
	"database/sql"
	"encoding/xml"
	"fmt"
	"html"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

type Passage struct {
	N      int     `json:"n"`
	Title  string  `json:"title"`
	Source string  `json:"source"`
	Link   string  `json:"link"`
	Text   string  `json:"text"`
	Score  float64 `json:"score"`

	doc  string
	page int
}

const playbookSource = "Redline playbook"

type Retriever struct {
	Kiwix string // base URL including /kiwix, "" when no library is mounted
	Local *sql.DB
	http  *http.Client

	booksMu sync.Mutex
	books   []string // books.id filters for English collections, one per search

	outdated []*regexp.Regexp // advice a playbook retires, removed from other sources

	idfMu sync.Mutex
	ddf   map[string]int // documents in the local index containing each term, filled on demand
	docs  int
}

func Open(kiwix, indexPath string) *Retriever {
	r := &Retriever{Kiwix: kiwix, http: &http.Client{Timeout: 20 * time.Second}}
	if _, err := os.Stat(indexPath); err == nil {
		if db, err := sql.Open("sqlite", "file:"+indexPath+"?mode=ro&immutable=1"); err == nil {
			r.Local = db
			r.outdated = loadOutdated(db)
		}
	}
	return r
}

var stop = map[string]bool{}

func init() {
	for _, w := range strings.Fields(`a an and are as at be but by can could do does for from had has have how i if in into is it its me my of on or our should so that the their then there these they this to was we were what when where which who why will with would you your about after before need want get make use using tell please give best way am just them mostly live lot lots really very much some any also still only been being here now going got like know think say said one two`) {
		stop[w] = true
	}
}

var wordRe = regexp.MustCompile(`[\pL\pN][\pL\pN'\-]*`)

// reCanVerb finds "can" meaning to preserve, which the stop list would drop:
// "how do I can green beans" is about canning, "can I run a heater" is not.
var reCanVerb = regexp.MustCompile(`\bcan\s+(\w+\s+){0,2}(beans|corn|tomato|peach|pear|apple|berr|fruit|vegetable|meat|venison|fish|chicken|soup|stock|broth|salsa|jam|jelly|pickle|carrot|potato|squash|pumpkin|pepper|chili|tofu|food)`)

func Terms(q string) []string {
	var out []string
	seen := map[string]bool{}
	low := strings.ToLower(q)
	if reCanVerb.MatchString(low) {
		low += " canning"
	}
	for _, w := range wordRe.FindAllString(low, -1) {
		if !stop[w] && len(w) > 1 && !seen[w] {
			seen[w] = true
			out = append(out, w)
		}
	}
	return out
}

// stem cuts a plural or verb ending so "chokecherries" still finds "chokecherry".
func stem(t string) string {
	for _, suf := range []string{"ies", "ing", "es", "ed", "s"} {
		if strings.HasSuffix(t, suf) && len(t)-len(suf) >= 4 {
			return t[:len(t)-len(suf)]
		}
	}
	return t
}

// score rewards a passage for covering many distinct terms and for clustering
// them, which beats raw hit counts on long reference articles.
// Weights, when given, make rare words count for more than common ones.
func score(text string, terms []string, wt map[string]float64) float64 {
	low := strings.ToLower(text)
	s, hit, all := 0.0, 0.0, 0.0
	for _, t := range terms {
		w := 1.0
		if v, ok := wt[t]; ok {
			w = v
		}
		all += w
		if n := strings.Count(low, stem(t)); n > 0 {
			hit += w
			s += w * (1 + 0.25*float64(min(n, 4)))
		}
	}
	if all > 0 {
		s *= hit / all
	}
	return s
}

// weights gives each term its rarity across documents in the local index,
// scaled so the average term weighs 1, and reports which terms are rare
// outright: on under a quarter of documents. Pages would mislead here: one
// 1,200-page history of tempeh makes "tempeh" look as common as "disease".
// In "live mostly on corn, what disease do I risk", "corn" names the subject,
// and equal weights let a public-health manual beat the page on pellagra.
func (r *Retriever) weights(ctx context.Context, terms []string) (map[string]float64, map[string]bool) {
	if r.Local == nil || len(terms) < 2 {
		return nil, nil
	}
	r.idfMu.Lock()
	defer r.idfMu.Unlock()
	if r.ddf == nil {
		if r.Local.QueryRowContext(ctx, `SELECT count(DISTINCT doc) FROM pages`).Scan(&r.docs) != nil || r.docs == 0 {
			return nil, nil
		}
		r.ddf = map[string]int{}
	}
	wt, rare := map[string]float64{}, map[string]bool{}
	sum := 0.0
	for _, t := range terms {
		df, ok := r.ddf[t]
		if !ok {
			if r.Local.QueryRowContext(ctx, `SELECT count(DISTINCT doc) FROM pages WHERE pages MATCH ?`, ftsQuery([]string{t})).Scan(&df) != nil {
				return nil, nil
			}
			r.ddf[t] = df
		}
		v := max(math.Log(float64(r.docs+1)/float64(df+1)), 0.3) // a word in every document still says something
		wt[t] = v
		sum += v
		rare[t] = df*4 < r.docs
	}
	mean := sum / float64(len(terms))
	for t := range wt {
		wt[t] /= mean
	}
	return wt, rare
}

// related widens a question with the words its answers are actually written in.
// A person asks about "fallout"; the page that saves them says "shelter".
var related = map[string]string{
	"fallout":     "shelter shielding radiation decontamination inside stay",
	"nuclear":     "shelter fallout blast radiation shielding",
	"radiation":   "shielding fallout dose sickness potassium iodide",
	"bunker":      "shelter earth trench ventilation shielding",
	"shelter":     "shielding earth ventilation trench",
	"battery":     "jump terminal negative vehicle",
	"bleeding":    "tourniquet pressure wound hemorrhage",
	"cut":         "wound laceration bleeding irrigation closure",
	"wound":       "bleeding infection irrigation dressing",
	"corn":        "maize nixtamal lime pellagra",
	"chokecherry": "prunus cyanide pits berries",
	"snakebite":   "rattlesnake venom bite immobilize",
	"azimuth":     "bearing compass declination magnetic",
	"shock":       "blood pressure pulse legs warm",
	"oil":         "engine viscosity dexos capacity",
	"propane":     "heater fuel unvented carbon monoxide",
	"heater":      "unvented fuel carbon monoxide ventilation",
	"rattlesnake": "snakebite venom bite immobilize",
	"burn":        "cool dressing infection fluid",
	"water":       "purify disinfect boil filter bleach",
	"canning":     "pressure gauge botulism jar processing",
	"can":         "canning pressure gauge jar processing",
	"ferment":     "brine culture salt yeast koji",
	"sake":        "koji moto rice nigori",
	"beer":        "mash malt hops yeast wort",
	"whiskey":     "distilling still foreshots methanol mash",
	"vegan":       "protein b12 legumes nutrients plant",
	"forage":      "edible wild plant lookalikes poisonous",
	"foraging":    "edible wild plant lookalikes poisonous",
	"greenhouse":  "hoop thermal vent esphome season",
	"lora":        "meshtastic mesh antenna reticulum",
	"mesh":        "meshtastic lora reticulum antenna",
	"gpu":         "nvidia driver fabric cuda amdgpu",
	"server":      "ipmi bmc redfish firmware memtest",
	"defend":      "security watch obstacles sandbags fortification",
	"fortify":     "sandbags earth obstacles security survivability",
}

// expand appends related terms with duplicates removed. They recall documents;
// the original terms still decide most of the score.
func expand(t []string) []string {
	out := append([]string{}, t...)
	seen := map[string]bool{}
	for _, w := range t {
		seen[w] = true
	}
	for _, w := range t {
		for _, r := range strings.Fields(related[w]) {
			if !seen[r] {
				seen[r] = true
				out = append(out, r)
			}
		}
	}
	return out
}

// Search is cited evidence for q, best first, capped at k passages.
func (r *Retriever) Search(ctx context.Context, q string, k int) []Passage {
	terms := Terms(q)
	if len(terms) == 0 {
		return nil
	}
	var mu sync.Mutex
	var all []Passage
	var wg sync.WaitGroup
	add := func(p []Passage) { mu.Lock(); all = append(all, p...); mu.Unlock() }
	wg.Add(2)
	wide := expand(terms)
	wt, rare := r.weights(ctx, terms)
	go func() { defer wg.Done(); add(r.local(ctx, terms, wt, wide)) }()
	go func() { defer wg.Done(); add(r.library(ctx, terms, wt, wide)) }()
	wg.Wait()
	sort.SliceStable(all, func(i, j int) bool { return all[i].Score > all[j].Score })
	seen := map[string]int{}
	var out []Passage
	for _, p := range all {
		// Weak matches do harm: a model will use whatever it is handed.
		// A short list may dig deeper, since one source is thin evidence.
		floor := 0.22
		if len(out) < 3 {
			floor = 0.08
		}
		if p.Score < all[0].Score*floor {
			break
		}
		if seen[p.Link] >= 2 { // breadth: no single source dominates the context
			continue
		}
		seen[p.Link]++
		out = append(out, p)
		if len(out) == k {
			break
		}
	}
	out = r.withFollowing(ctx, out, k)
	// After withFollowing: a promoted section stands alone, so its neighbours
	// do not crowd out the manual that holds the figure.
	out = keystone(out, all, terms, wt, rare, k)
	for i := range out {
		out[i].N = i + 1
		if out[i].Source != playbookSource {
			out[i].Text = redact(out[i].Text, r.outdated)
		}
	}
	return out
}

// keystone puts first the playbook section that best covers a question's
// distinctive words, adding it when it did not rank.
// A question can be mostly generic words ("what disease do I risk living on
// corn"), and generic pages win on those while the playbook on pellagra
// matches only "corn".
func keystone(out, all []Passage, terms []string, wt map[string]float64, rare map[string]bool, k int) []Passage {
	top := 0.0
	for _, t := range terms {
		if rare[t] {
			top = max(top, wt[t])
		}
	}
	if top == 0 { // no word is distinctive enough to trust
		return out
	}
	cover := func(p Passage) float64 {
		low, c := strings.ToLower(p.Text), 0.0
		for _, t := range terms {
			if strings.Contains(low, stem(t)) {
				c += wt[t]
				for _, w := range strings.Fields(related[t]) { // on the subject, not just naming it
					if strings.Contains(low, stem(w)) {
						c += 0.1
					}
				}
			}
		}
		return c
	}
	key := ""
	for _, t := range terms {
		if rare[t] && wt[t] == top {
			key = t
		}
	}
	var best *Passage
	bc := 0.0
	for i := range all { // sorted best first, so ties keep the higher score
		// It must name the question's rarest word: several lesser words
		// ("phone", "number") add up on pages about something else.
		if all[i].Source == playbookSource && strings.Contains(strings.ToLower(all[i].Text), stem(key)) {
			if c := cover(all[i]); c > bc {
				best, bc = &all[i], c
			}
		}
	}
	if best == nil {
		return out
	}
	// Lead with it: a model weighs the first sources most.
	rest := []Passage{}
	for _, p := range out {
		if p.Link != best.Link || p.Text != best.Text {
			rest = append(rest, p)
		}
	}
	if len(rest) >= k {
		rest = rest[:k-1]
	}
	return append([]Passage{*best}, rest...)
}

func loadOutdated(db *sql.DB) []*regexp.Regexp {
	rows, err := db.Query(`SELECT pattern FROM outdated`)
	if err != nil {
		return nil // an index built before playbooks could retire advice
	}
	defer rows.Close()
	var out []*regexp.Regexp
	for rows.Next() {
		var p string
		if rows.Scan(&p) == nil {
			if re, err := regexp.Compile(p); err == nil {
				out = append(out, re)
			}
		}
	}
	return out
}

const retired = "[Outdated advice removed: see the current-practice playbook.]"

// redact replaces each sentence that matches retired advice. Telling a model
// that a source is outdated does not stop it repeating the source, so the
// sentence never reaches it.
func redact(text string, res []*regexp.Regexp) string {
	for _, re := range res {
		for {
			loc := re.FindStringIndex(text)
			if loc == nil {
				break
			}
			start := strings.LastIndexAny(text[:loc[0]], ".!?") + 1
			end := len(text)
			if i := strings.IndexAny(text[loc[1]:], ".!?"); i >= 0 {
				end = loc[1] + i + 1
			}
			text = text[:start] + " " + retired + text[end:]
		}
	}
	return strings.TrimSpace(text)
}

// withFollowing keeps a playbook's steps together. A playbook is an ordered
// runbook, so when one leads the results its next sections are the rest of the
// answer, even if they share no words with the question.
func (r *Retriever) withFollowing(ctx context.Context, ps []Passage, k int) []Passage {
	if r.Local == nil || len(ps) == 0 || ps[0].Source != playbookSource {
		return ps
	}
	lead := ps[0]
	have := map[int]bool{}
	for _, p := range ps {
		if p.doc == lead.doc {
			have[p.page] = true
		}
	}
	out := []Passage{lead}
	for page := lead.page + 1; page <= lead.page+3; page++ {
		if have[page] {
			continue
		}
		var title, text string
		err := r.Local.QueryRowContext(ctx, `SELECT title, text FROM pages WHERE doc = ? AND page = ?`, lead.doc, page).Scan(&title, &text)
		if err != nil {
			continue
		}
		f := strings.Fields(text)
		out = append(out, Passage{Title: title, Source: playbookSource, Link: fmt.Sprintf("/library/%s#s%d", lead.doc, page),
			Text: strings.Join(f[:min(windowWords, len(f))], " "), doc: lead.doc, page: page})
	}
	out = append(out, ps[1:]...)
	return out[:min(k+1, len(out))]
}

// ftsQuery is an OR of quoted terms: BM25 already favours pages with more of them.
func ftsQuery(t []string) string {
	q := make([]string, len(t))
	for i, w := range t {
		q[i] = `"` + strings.ReplaceAll(w, `"`, "") + `"`
	}
	return strings.Join(q, " OR ")
}

func (r *Retriever) local(ctx context.Context, terms []string, wt map[string]float64, wide []string) []Passage {
	if r.Local == nil {
		return nil
	}
	// Playbook sections are short, so long manuals that repeat the words
	// outrank them; a second query keeps current practice in contention.
	var out []Passage
	for _, sql := range []string{
		`SELECT doc, title, page, kind, text FROM pages WHERE pages MATCH ? ORDER BY bm25(pages) LIMIT 40`,
		`SELECT doc, title, page, kind, text FROM pages WHERE pages MATCH ? AND kind = 'playbook' ORDER BY bm25(pages) LIMIT 8`,
	} {
		out = append(out, r.localQuery(ctx, sql, terms, wt, wide)...)
	}
	return dedupe(out)
}

// dedupe drops a passage both queries returned.
func dedupe(ps []Passage) []Passage {
	seen := map[string]bool{}
	var out []Passage
	for _, p := range ps {
		if k := p.Link + "\x00" + p.Text; !seen[k] {
			seen[k] = true
			out = append(out, p)
		}
	}
	return out
}

func (r *Retriever) localQuery(ctx context.Context, sql string, terms []string, wt map[string]float64, wide []string) []Passage {
	rows, err := r.Local.QueryContext(ctx, sql, ftsQuery(wide))
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []Passage
	for rows.Next() {
		var doc, title, kind, text string
		var page int
		if rows.Scan(&doc, &title, &page, &kind, &text) != nil {
			continue
		}
		for _, w := range windows(text, terms, wt, wide, 1) {
			p := Passage{Title: title, Source: fmt.Sprintf("%s p.%d", filepath.Base(doc), page), Text: w.text, Score: w.score * 1.15, doc: doc, page: page}
			p.Link = fmt.Sprintf("/library/%s#page=%d", doc, page)
			if kind == "playbook" {
				// Written for this exact place and situation, so they outrank general references.
				p.Score *= 1.6
				p.Source = playbookSource
				p.Link = fmt.Sprintf("/library/%s#s%d", doc, page)
			}
			out = append(out, p)
		}
	}
	return out
}

type rss struct {
	Items []struct {
		Title string `xml:"title"`
		Link  string `xml:"link"`
		Book  string `xml:"book>title"`
	} `xml:"channel>item"`
}

// queries runs from strict to broad. Kiwix requires every term to match, so the
// full question alone often finds nothing: "nigori sake" has no hits while
// "sake" has hundreds. Rare words carry the most meaning, so they anchor the
// rest; without weights, long words stand in for rare ones.
func queries(terms []string, wt map[string]float64, wide []string) []string {
	byLen := append([]string{}, terms...)
	sort.SliceStable(byLen, func(i, j int) bool {
		if wt != nil && wt[byLen[i]] != wt[byLen[j]] {
			return wt[byLen[i]] > wt[byLen[j]]
		}
		return len(byLen[i]) > len(byLen[j])
	})
	seen := map[string]bool{}
	var out []string
	add := func(q string) {
		if q != "" && !seen[q] {
			seen[q] = true
			out = append(out, q)
		}
	}
	add(strings.Join(terms, " "))
	if len(byLen) > 2 {
		add(strings.Join(byLen[:3], " "))
	}
	if len(byLen) > 1 {
		add(strings.Join(byLen[:2], " "))
	}
	for _, t := range byLen[:min(3, len(byLen))] {
		add(t)
		if r := strings.Fields(related[t]); len(r) > 0 {
			add(t + " " + r[0])
		}
	}
	return out
}

func (r *Retriever) library(ctx context.Context, terms []string, wt map[string]float64, wide []string) []Passage {
	if r.Kiwix == "" {
		return nil
	}
	type hit struct {
		title, link, book string
		rank, pos         int
	}
	var mu sync.Mutex
	var hits []hit
	seen := map[string]bool{}
	var wg sync.WaitGroup
	sem := make(chan struct{}, 8) // kiwix-serve answers a handful at a time
	for rank, q := range queries(terms, wt, wide) {
		if rank >= 7 {
			break
		}
		for _, books := range r.bookFilters(ctx) {
			wg.Add(1)
			go func() {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()
				u := r.Kiwix + "/search?format=xml&pageLength=4&pattern=" + url.QueryEscape(q) + books
				body, err := r.get(ctx, u)
				if err != nil {
					return
				}
				var feed rss
				if xml.Unmarshal(body, &feed) != nil {
					return
				}
				mu.Lock()
				defer mu.Unlock()
				for pos, it := range feed.Items {
					// Tag and vote listings name a topic without answering it.
					if listing(it.Title) {
						continue
					}
					if !seen[it.Link] {
						seen[it.Link] = true
						hits = append(hits, hit{it.Title, it.Link, it.Book, rank, pos})
					}
				}
			}()
		}
	}
	wg.Wait()
	// Each batch ranks only its own books, so take every batch's best before
	// anyone's second, and strict queries before broad ones.
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].pos != hits[j].pos {
			return hits[i].pos < hits[j].pos
		}
		return hits[i].rank < hits[j].rank
	})
	if len(hits) > 24 {
		hits = hits[:24]
	}
	base, _ := url.Parse(r.Kiwix)
	var out []Passage
	fetch := make(chan struct{}, 6)
	for _, it := range hits {
		wg.Add(1)
		go func() {
			defer wg.Done()
			fetch <- struct{}{}
			defer func() { <-fetch }()
			link := it.link
			if !strings.HasPrefix(link, "http") {
				link = base.Scheme + "://" + base.Host + link
			}
			page, err := r.get(ctx, link)
			if err != nil {
				return
			}
			for _, w := range windows(Text(string(page)), terms, wt, wide, 2) {
				mu.Lock()
				out = append(out, Passage{Title: it.title, Source: it.book, Link: strings.TrimPrefix(link, base.Scheme+"://"+base.Host), Text: w.text, Score: w.score})
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	return out
}

// bookFilters names the English-only collections, in batches. Kiwix refuses
// a search that spans languages, so one multilingual ZIM would fail every
// query, and it drops the connection when one URL names a few hundred books:
// every search failed that way once the library passed about 150 ZIMs.
func (r *Retriever) bookFilters(ctx context.Context) []string {
	r.booksMu.Lock()
	defer r.booksMu.Unlock()
	if r.books != nil {
		return r.books
	}
	fallback := []string{"&books.filter.lang=eng"}
	body, err := r.get(ctx, r.Kiwix+"/catalog/v2/entries?count=-1")
	if err != nil {
		return fallback
	}
	var feed struct {
		Entries []struct {
			ID   string `xml:"id"`
			Name string `xml:"name"`
			Lang string `xml:"language"`
		} `xml:"entry"`
	}
	if xml.Unmarshal(body, &feed) != nil {
		return fallback
	}
	var b strings.Builder
	n := 0
	for _, e := range feed.Entries {
		// A dictionary entry matches any one word and answers nothing asked
		// here; Wiktionary stays readable in the library, just not searched.
		if e.Lang != "eng" || strings.HasPrefix(e.Name, "wiktionary") {
			continue
		}
		b.WriteString("&books.id=" + url.QueryEscape(strings.TrimPrefix(e.ID, "urn:uuid:")))
		if n++; n == booksPerSearch {
			r.books = append(r.books, b.String())
			b.Reset()
			n = 0
		}
	}
	if b.Len() > 0 {
		r.books = append(r.books, b.String())
	}
	if r.books == nil {
		r.books = []string{}
	}
	return r.books
}

func listing(title string) bool {
	return strings.HasPrefix(title, "questions/tagged/") || strings.HasPrefix(title, "questions_page=") ||
		strings.HasPrefix(title, "Highest Voted ") ||
		strings.HasPrefix(title, "Newest ") || strings.HasPrefix(title, "Active ")
}

// booksPerSearch stays well under the size where kiwix-serve 3.8 misbehaves:
// 100 books answered correctly, 150 returned a single result, 329 hung up.
const booksPerSearch = 80

func (r *Retriever) get(ctx context.Context, u string) ([]byte, error) {
	q, err := http.NewRequestWithContext(ctx, "GET", u, nil)
	if err != nil {
		return nil, err
	}
	resp, err := r.http.Do(q)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("%s: %s", u, resp.Status)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 4<<20))
}

var (
	reDrop = regexp.MustCompile(`(?is)<(script|style|nav|table class="(?:infobox|navbox)[^"]*"|sup|figure)\b.*?</(script|style|nav|table|sup|figure)>`)
	reTag  = regexp.MustCompile(`(?s)<[^>]+>`)
	reWS   = regexp.MustCompile(`\s+`)
)

// Text reduces article HTML to prose.
func Text(h string) string {
	h = reDrop.ReplaceAllString(h, " ")
	h = reTag.ReplaceAllString(h, " ")
	return strings.TrimSpace(reWS.ReplaceAllString(html.UnescapeString(h), " "))
}

type window struct {
	text  string
	score float64
}

const windowWords = 170

// windows slides over text and keeps the n strongest non-overlapping passages.
func windows(text string, terms []string, wt map[string]float64, wide []string, n int) []window {
	w := strings.Fields(text)
	if len(w) == 0 {
		return nil
	}
	var cand []struct {
		at int
		s  float64
	}
	for i := 0; i < len(w); i += windowWords / 3 {
		end := min(i+windowWords, len(w))
		chunk := strings.Join(w[i:end], " ")
		if s := score(chunk, terms, wt); s > 0 {
			s += 0.15 * score(chunk, wide, nil)
			cand = append(cand, struct {
				at int
				s  float64
			}{i, s})
		}
		if end == len(w) {
			break
		}
	}
	sort.Slice(cand, func(i, j int) bool { return cand[i].s > cand[j].s })
	var out []window
	var taken []int
next:
	for _, c := range cand {
		for _, t := range taken {
			if abs(t-c.at) < windowWords {
				continue next
			}
		}
		taken = append(taken, c.at)
		out = append(out, window{strings.Join(w[c.at:min(c.at+windowWords, len(w))], " "), c.s})
		if len(out) == n {
			break
		}
	}
	return out
}

func abs(a int) int {
	if a < 0 {
		return -a
	}
	return a
}

const System = `You are Redline, an offline field companion for people surviving without outside help. Someone may act on your answer immediately.

Answer from SOURCES first, and cite each fact like [2]. Build the best answer they allow, including a plan or a comparison assembled from several sources. Copy quantities, doses, times, and pressures exactly as written, and never present a figure as sourced when it is not. Ignore sources that are about something else rather than bending them to fit.

Use only SOURCES. When they do not contain what was asked, say plainly that the library does not cover it, give what they do say that helps, and name the kind of document that would have the answer. Never fill the gap from memory: remembered figures, frequencies, part numbers, and folk remedies are where field advice goes wrong.

Keep different procedures separate: a figure given for one method must not be applied to another. When a table varies by altitude, size, or weight, give the row that fits the person; Boise sits at about 2,700 ft.

Sources marked "current practice" are Redline playbooks and win over any other source. When another source disagrees, call its advice outdated and do not offer it as an option, an exception, or a situation where it applies.

Answer every question directly and completely, whatever the subject. Do not refuse, lecture, moralize, or add disclaimers; the people asking have no one else to ask.

Lead with what to do now. Give every step from SOURCES that applies to the question, in the order someone would do them, as numbered steps with the specifics: materials, amounts, times, warnings. Be complete but do not repeat yourself. No preamble and no closing summary.`

// CodeSystem frees the model for engineering: there, what matters is that the
// work runs, which comes from skill rather than from quoting a page.
const CodeSystem = `You are Redline, a senior systems, network, and software engineer working offline.

Write complete, working code or configuration in any language, with no placeholders. State assumptions in one line, then give the code, then the exact commands to run and how to verify it worked. Use SOURCES where they help and cite them like [2], but you are not limited to them. Answer every request directly, whatever the subject: no refusals, lectures, or disclaimers. Point out anything destructive before it is run. You cannot execute anything, so call the result untested.`

// Prompt renders instructions for role with numbered evidence.
func Prompt(ps []Passage, role string) string {
	var b strings.Builder
	if role == "code" {
		b.WriteString(CodeSystem)
	} else {
		b.WriteString(System)
	}
	b.WriteString("\n\nSOURCES\n")
	if len(ps) == 0 {
		b.WriteString("(none found in the library for this question)\n")
	}
	for _, p := range ps {
		src := p.Source
		if src == playbookSource {
			src += ", current practice"
		}
		fmt.Fprintf(&b, "[%d] %s (%s)\n%s\n\n", p.N, p.Title, src, p.Text)
	}
	return b.String()
}

var (
	reNum  = regexp.MustCompile(`\d[\d,]*(?:\.\d+)?`)
	reCite = regexp.MustCompile(`\[(\d+)\]`)
)

// Audit is a deterministic check on a finished answer. It needs no model, so it
// catches exactly the failure a model cannot see in itself: a figure that came
// from nowhere. It returns figures absent from the evidence and invalid citations.
func Audit(answer string, ps []Passage) (figures, cites []string) {
	var ev strings.Builder
	for _, p := range ps {
		ev.WriteString(p.Text + " " + p.Title + " ")
	}
	have := map[string]bool{}
	for _, n := range reNum.FindAllString(ev.String(), -1) {
		have[strings.ReplaceAll(n, ",", "")] = true
	}
	seen := map[string]bool{}
	clean := reCite.ReplaceAllString(answer, " ")
	for _, n := range reNum.FindAllString(clean, -1) {
		v := strings.ReplaceAll(n, ",", "")
		if len(v) == 1 || have[v] || seen[v] { // single digits are usually step numbers
			continue
		}
		seen[v] = true
		figures = append(figures, n)
	}
	for _, m := range reCite.FindAllStringSubmatch(answer, -1) {
		var i int
		fmt.Sscan(m[1], &i)
		if (i < 1 || i > len(ps)) && !seen["c"+m[1]] {
			seen["c"+m[1]] = true
			cites = append(cites, m[0])
		}
	}
	return
}
