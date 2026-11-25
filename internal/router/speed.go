package router

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// The speed book remembers real tokens per second on this machine, so routing
// improves with use instead of trusting a formula forever.
var (
	speedMu   sync.Mutex
	speedBook map[string]float64
)

func speedPath() string {
	d, err := os.UserCacheDir()
	if err != nil {
		d = os.TempDir()
	}
	return filepath.Join(d, "redline", "speed.json")
}

func speedKey(id string, gpu bool) string { return fmt.Sprintf("%s|gpu=%v", id, gpu) }

// A record expires: routing stops choosing a model measured slow, so without
// expiry one busy afternoon would keep a machine off its best model for good.
const speedTTL = 7 * 24 * time.Hour

var now = time.Now

func atKey(k string) string { return k + "|at" }

func loadSpeed() {
	if speedBook != nil {
		return
	}
	speedBook = map[string]float64{}
	if b, err := os.ReadFile(speedPath()); err == nil {
		json.Unmarshal(b, &speedBook)
	}
	for k := range speedBook { // a book written before records carried a time
		if !strings.HasSuffix(k, "|at") {
			if _, ok := speedBook[atKey(k)]; !ok {
				speedBook[atKey(k)] = float64(now().Unix())
			}
		}
	}
}

// fresh reports a record and whether it is recent enough to trust. A clock
// that went backwards (no network to set it) counts as recent.
func fresh(k string) (float64, bool) {
	v, ok := speedBook[k]
	if !ok {
		return 0, false
	}
	at, ok := speedBook[atKey(k)]
	if !ok {
		return v, true
	}
	return v, now().Sub(time.Unix(int64(at), 0)) < speedTTL
}

// twin is the same model's stock or uncensored build.
func twin(id string) string {
	if t, ok := strings.CutSuffix(id, "-abl"); ok {
		return t
	}
	return id + "-abl"
}

// Measured returns the recorded speed for a model on or off the GPU. A build
// with no record borrows its twin's: they run alike, and comparing a measured
// model with an estimate for its twin would pick the twin on a formula alone.
func Measured(id string, gpu bool) (float64, bool) {
	speedMu.Lock()
	defer speedMu.Unlock()
	loadSpeed()
	v, ok := fresh(speedKey(id, gpu))
	if !ok {
		v, ok = fresh(speedKey(twin(id), gpu))
	}
	return v, ok
}

// Observe folds a finished answer's speed into the book.
func Observe(pl Plan, tps float64) {
	if tps <= 0 {
		return
	}
	speedMu.Lock()
	defer speedMu.Unlock()
	loadSpeed()
	k := speedKey(pl.Model.ID, pl.NGL > 0)
	if old, ok := fresh(k); ok {
		tps = 0.7*old + 0.3*tps
	}
	speedBook[k] = tps
	speedBook[atKey(k)] = float64(now().Unix())
	if b, err := json.Marshal(speedBook); err == nil {
		os.MkdirAll(filepath.Dir(speedPath()), 0o755)
		os.WriteFile(speedPath(), b, 0o644)
	}
}
