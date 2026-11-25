// Package web is the single origin everything is reached through: the OpenAI
// API, cited answers, the library, maps, and the embedded interface.
package web

import (
	"bufio"
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/protomaps/go-pmtiles/pmtiles"

	"redline/internal/places"
	"redline/internal/rag"
	"redline/internal/router"
)

//go:embed ui
var uiFS embed.FS

type Server struct {
	Vault    string
	Assets   string // unpacked map fonts and sprites
	KiwixURL string
	Router   *router.Router
	RAG      *rag.Retriever
	Places   *places.Gazetteer
}

func (s *Server) Handler() http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("/v1/chat/completions", s.Router.ServeChat)
	m.HandleFunc("/v1/models", s.Router.ServeModels)
	m.HandleFunc("/v1/embeddings", s.Router.ServeEmbeddings)
	m.HandleFunc("/api/status", func(w http.ResponseWriter, _ *http.Request) {
		st := s.Router.Status()
		st["library"] = s.KiwixURL != ""
		st["places"] = s.Places != nil
		st["maps"] = exists(filepath.Join(s.Vault, "maps", "streets.pmtiles"))
		st["terrain"] = exists(filepath.Join(s.Vault, "maps", "terrain.pmtiles"))
		writeJSON(w, st)
	})
	m.HandleFunc("/api/ask", s.ask)
	m.HandleFunc("/api/search", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, s.RAG.Search(r.Context(), r.URL.Query().Get("q"), 12))
	})
	m.HandleFunc("/api/places", s.places)
	m.HandleFunc("/api/nearby", s.nearby)
	m.Handle("/library/", http.StripPrefix("/library/", http.FileServer(http.Dir(filepath.Join(s.Vault, "library")))))
	if s.Assets != "" {
		m.Handle("/assets/", http.StripPrefix("/assets/", http.FileServer(http.Dir(s.Assets))))
	}
	if s.KiwixURL != "" {
		u, _ := url.Parse(s.KiwixURL)
		p := httputil.NewSingleHostReverseProxy(&url.URL{Scheme: u.Scheme, Host: u.Host})
		m.Handle("/kiwix/", p)
	}
	s.tiles(m)
	ui, _ := fs.Sub(uiFS, "ui")
	m.Handle("/", http.FileServer(http.FS(ui)))
	return m
}

func (s *Server) tiles(m *http.ServeMux) {
	dir := filepath.Join(s.Vault, "maps")
	logger := log.New(os.Stderr, "tiles ", 0)
	ts, err := pmtiles.NewServer("file:///"+strings.TrimPrefix(filepath.ToSlash(dir), "/"), "", logger, 128, "")
	if err != nil {
		return
	}
	ts.Start()
	m.HandleFunc("/tiles/", func(w http.ResponseWriter, r *http.Request) {
		code, hdr, data := ts.Get(r.Context(), strings.TrimPrefix(r.URL.Path, "/tiles"))
		for k, v := range hdr {
			w.Header().Set(k, v)
		}
		w.WriteHeader(code)
		w.Write(data)
	})
}

func (s *Server) places(w http.ResponseWriter, r *http.Request) {
	if s.Places == nil {
		writeJSON(w, []places.Place{})
		return
	}
	writeJSON(w, s.Places.Search(r.URL.Query().Get("q"), 20))
}

func (s *Server) nearby(w http.ResponseWriter, r *http.Request) {
	if s.Places == nil {
		writeJSON(w, []places.Place{})
		return
	}
	q := r.URL.Query()
	lat, _ := strconv.ParseFloat(q.Get("lat"), 64)
	lon, _ := strconv.ParseFloat(q.Get("lon"), 64)
	writeJSON(w, s.Places.Nearby(lat, lon, q.Get("cat"), 25))
}

type askReq struct {
	Q       string           `json:"q"`
	Model   string           `json:"model"`
	History []router.Message `json:"history"`
}

// ask streams a cited answer. Sources go out first and on their own, so even if
// no model can run on this machine the reader still gets the evidence.
func (s *Server) ask(w http.ResponseWriter, r *http.Request) {
	var in askReq
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	fl, _ := w.(http.Flusher)
	send := func(ev string, v any) {
		b, _ := json.Marshal(v)
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev, b)
		if fl != nil {
			fl.Flush()
		}
	}
	sources := s.RAG.Search(r.Context(), in.Q, 6)
	send("sources", sources)
	ch, err := s.Router.Resolve(in.Model, in.Q, false)
	if err != nil {
		send("error", err.Error())
		return
	}
	send("route", ch) // before the load, which can take minutes off a USB drive
	first := ch.Plan.Model.ID
	ch, inst, err := s.Router.Acquire(r.Context(), in.Model, in.Q, false)
	if err != nil {
		send("error", err.Error())
		return
	}
	defer s.Router.Release(inst)
	if ch.Plan.Model.ID != first {
		send("route", ch)
	}
	msgs := []router.Message{{Role: "system", Content: rag.Prompt(sources, ch.Role)}}
	msgs = append(msgs, in.History...)
	msgs = append(msgs, router.Message{Role: "user", Content: in.Q})
	answer, err := s.stream(r.Context(), inst.Port(), ch, msgs, in.Model == "auto:deep", send)
	if err != nil {
		send("error", err.Error())
	}
	// Code is full of numbers no source needs to contain; auditing it is only noise.
	if ch.Role != "code" {
		figures, cites := rag.Audit(answer, sources)
		send("audit", map[string]any{"figures": figures, "cites": cites})
	}
	send("done", true)
}

func (s *Server) stream(ctx context.Context, port int, ch router.Choice, msgs []router.Message, think bool, send func(string, any)) (string, error) {
	// A model caught in a repetition loop would otherwise run until the battery
	// dies. These caps sit well past any useful answer.
	limit := 1500
	if ch.Role == "code" {
		limit = 4000
	}
	body, _ := json.Marshal(map[string]any{
		"model": ch.Plan.Model.ID, "messages": msgs, "stream": true, "temperature": 0.2,
		"max_tokens": limit, "repeat_penalty": 1.1,
		"chat_template_kwargs": map[string]any{"enable_thinking": think},
		"timings_per_token":    true,
	})
	q, _ := http.NewRequestWithContext(ctx, "POST", fmt.Sprintf("http://127.0.0.1:%d/v1/chat/completions", port), bytes.NewReader(body))
	q.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(q)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return "", fmt.Errorf("model server: %s", resp.Status)
	}
	var answer strings.Builder
	var tps float64
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	for sc.Scan() {
		l, ok := strings.CutPrefix(sc.Text(), "data: ")
		if !ok || l == "[DONE]" {
			continue
		}
		var d struct {
			Choices []struct {
				Delta struct {
					Content string `json:"content"`
				} `json:"delta"`
			} `json:"choices"`
			Timings *struct {
				TPS float64 `json:"predicted_per_second"`
			} `json:"timings"`
		}
		if json.Unmarshal([]byte(l), &d) != nil {
			continue
		}
		if len(d.Choices) > 0 && d.Choices[0].Delta.Content != "" {
			answer.WriteString(d.Choices[0].Delta.Content)
			send("token", d.Choices[0].Delta.Content)
		}
		if d.Timings != nil {
			tps = d.Timings.TPS
			send("speed", tps)
		}
	}
	router.Observe(ch.Plan, tps)
	return answer.String(), sc.Err()
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

func exists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}
