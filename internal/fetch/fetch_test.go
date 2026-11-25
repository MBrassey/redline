package fetch

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// serve hosts body with an ETag, honoring Range and If-Range.
func serve(body, etag *string) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", *etag)
		var off int
		if _, err := fmt.Sscanf(r.Header.Get("Range"), "bytes=%d-", &off); err != nil || r.Header.Get("If-Range") != *etag {
			w.Write([]byte(*body))
			return
		}
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", off, len(*body)-1, len(*body)))
		w.WriteHeader(206)
		w.Write([]byte((*body)[off:]))
	}))
}

func TestPullResumesSameFile(t *testing.T) {
	body, etag := "hello world", `"a"`
	s := serve(&body, &etag)
	defer s.Close()
	part := filepath.Join(t.TempDir(), "f.partial")
	os.WriteFile(part, []byte("hello"), 0o644)
	os.WriteFile(part+tagSuffix, []byte(etag), 0o644)
	if err := (&Runner{}).pull(s.URL, part); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(part); string(b) != body {
		t.Fatalf("got %q", b)
	}
}

func TestPullRestartsChangedFile(t *testing.T) {
	body, etag := "a different file", `"b"`
	s := serve(&body, &etag)
	defer s.Close()
	part := filepath.Join(t.TempDir(), "f.partial")
	os.WriteFile(part, []byte("hello"), 0o644)
	os.WriteFile(part+tagSuffix, []byte(`"a"`), 0o644)
	if err := (&Runner{}).pull(s.URL, part); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(part); string(b) != body {
		t.Fatalf("spliced: %q", b)
	}
}

func TestPullRejectsWrongRange(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Range", "bytes 0-4/5")
		w.WriteHeader(206)
		w.Write([]byte("wrong"))
	}))
	defer s.Close()
	part := filepath.Join(t.TempDir(), "f.partial")
	os.WriteFile(part, []byte("hello"), 0o644)
	err := (&Runner{}).pull(s.URL, part)
	if err == nil || !strings.Contains(err.Error(), "Content-Range") {
		t.Fatalf("err = %v", err)
	}
}
