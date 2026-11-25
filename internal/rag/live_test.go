package rag

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"
)

// TestLiveRetrieval prints what a built index returns for questions in
// RL_QUERIES (separated by "|"). It runs only when RL_DB names an index.
func TestLiveRetrieval(t *testing.T) {
	db := os.Getenv("RL_DB")
	if db == "" {
		t.Skip("set RL_DB to a library.db")
	}
	r := Open(os.Getenv("RL_KIWIX"), db)
	for _, q := range splitBar(os.Getenv("RL_QUERIES")) {
		wt, rare := r.weights(context.Background(), Terms(q))
		fmt.Printf("== %s\n   terms=%v\n   wt=%v rare=%v\n", q, Terms(q), wt, rare)
		t0 := time.Now()
		ps := r.Search(context.Background(), q, 8)
		fmt.Printf("   %.1fs\n", time.Since(t0).Seconds())
		for _, p := range ps {
			fmt.Printf("  %5.2f %-18s %.60s | %.70s\n", p.Score, p.Source, p.Title, p.Text)
		}
	}
}

func splitBar(s string) []string {
	var out []string
	start := 0
	for i := 0; i <= len(s); i++ {
		if i == len(s) || s[i] == '|' {
			if i > start {
				out = append(out, s[start:i])
			}
			start = i + 1
		}
	}
	return out
}
