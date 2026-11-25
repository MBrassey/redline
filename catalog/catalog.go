// Package catalog embeds the model ladder and content manifests in the binary.
package catalog

import (
	"embed"
	"encoding/json"
	"io/fs"
)

//go:embed models.json
var Models []byte

//go:embed content.json
var Content []byte

//go:embed extra
var extra embed.FS

// Extra returns the raw item lists from extra/*.json. Each topic owns one file,
// so a source can be added without touching the core manifest.
func Extra() []json.RawMessage {
	var out []json.RawMessage
	files, _ := fs.Glob(extra, "extra/*.json")
	for _, f := range files {
		if b, err := extra.ReadFile(f); err == nil {
			out = append(out, b)
		}
	}
	return out
}
