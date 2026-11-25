package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestGatherPutsCudaRuntimeBesideServer(t *testing.T) {
	dst := t.TempDir()
	home := filepath.Join(dst, "llama-b1")
	cudart := filepath.Join(dst, "cudart-llama-b1", "libcudart.so.13")
	for _, f := range []string{filepath.Join(dst, ".ready"), filepath.Join(home, "llama-server"), cudart} {
		os.MkdirAll(filepath.Dir(f), 0o755)
		os.WriteFile(f, nil, 0o644)
	}
	if err := gather(dst, home); err != nil {
		t.Fatal(err)
	}
	if !exists(filepath.Join(home, "libcudart.so.13")) {
		t.Fatal("runtime not moved beside the server")
	}
	if !exists(filepath.Join(dst, ".ready")) {
		t.Fatal("marker above the server was moved")
	}
}

func TestSafeJoinRejectsEscapes(t *testing.T) {
	dst := filepath.Join(t.TempDir(), "out")
	if _, err := safeJoin(dst, "../evil"); err == nil {
		t.Fatal("escape was allowed")
	}
	for _, ok := range []string{"./", "a/b.so"} {
		if _, err := safeJoin(dst, ok); err != nil {
			t.Fatalf("%q rejected: %v", ok, err)
		}
	}
}
