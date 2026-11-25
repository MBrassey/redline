package main

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// cacheRoot is where binaries land: a thumb drive is usually exFAT, which has
// no execute bit, and is often mounted noexec, so nothing runs from the drive.
func cacheRoot() string {
	d, err := os.UserCacheDir()
	if err != nil {
		d = os.TempDir()
	}
	return filepath.Join(d, "redline")
}

// llamaArchives names the archive set for a platform and backend, in unpack order.
func llamaArchives(backend string) []string {
	key := runtime.GOOS + "/" + runtime.GOARCH
	switch key {
	case "linux/amd64":
		switch backend {
		case "cuda":
			return []string{"llama-*-ubuntu-cuda-13.4-x64.tar.gz", "cudart-llama-*-ubuntu-cuda-13.4-x64.tar.gz"}
		case "vulkan":
			return []string{"llama-*-ubuntu-vulkan-x64.tar.gz"}
		}
		return []string{"llama-*-ubuntu-x64.tar.gz"}
	case "linux/arm64":
		return []string{"llama-*-ubuntu-arm64.tar.gz"}
	case "darwin/arm64":
		return []string{"llama-*-macos-arm64.tar.gz"}
	case "darwin/amd64":
		return []string{"llama-*-macos-x64.tar.gz"}
	case "windows/amd64":
		switch backend {
		case "cuda":
			return []string{"llama-*-win-cuda-13.4-x64.zip", "cudart-llama-bin-win-cuda-13.4-x64.zip"}
		case "vulkan":
			return []string{"llama-*-win-vulkan-x64.zip"}
		}
		return []string{"llama-*-win-cpu-x64.zip"}
	}
	return nil
}

func kiwixArchive() string {
	return map[string]string{
		"linux/amd64":   "kiwix-tools_linux-x86_64-musl-*.tar.gz",
		"linux/arm64":   "kiwix-tools_linux-aarch64-musl-*.tar.gz",
		"windows/amd64": "kiwix-tools_win-x86_64-*.zip",
		"darwin/arm64":  "kiwix-tools_macos-arm64-*.tar.gz",
		"darwin/amd64":  "kiwix-tools_macos-x86_64-*.tar.gz",
	}[runtime.GOOS+"/"+runtime.GOARCH]
}

// provision unpacks archives into the cache once and finds the named binary.
func provision(dir string, patterns []string, label, bin string) (string, error) {
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	dst := filepath.Join(cacheRoot(), label)
	if !exists(filepath.Join(dst, ".ready")) {
		os.RemoveAll(dst)
		for _, p := range patterns {
			hits, _ := filepath.Glob(filepath.Join(dir, p))
			if len(hits) == 0 {
				return "", fmt.Errorf("%s not on this drive", p)
			}
			if err := unpack(hits[len(hits)-1], dst); err != nil {
				return "", err
			}
		}
		os.WriteFile(filepath.Join(dst, ".ready"), nil, 0o644)
	}
	var found string
	filepath.WalkDir(dst, func(p string, d os.DirEntry, e error) error {
		if e == nil && !d.IsDir() && d.Name() == bin {
			found = p
		}
		return nil
	})
	if found == "" {
		return "", fmt.Errorf("%s missing from %s", bin, label)
	}
	if err := gather(dst, filepath.Dir(found)); err != nil {
		return "", err
	}
	return found, nil
}

// gather moves files from other archives beside the binary. The CUDA runtime
// unpacks into its own folder, but the backend plugin only searches its own, and
// without it llama-server starts anyway and quietly stays on the CPU. It runs
// on every start so a cache unpacked before this existed repairs itself.
func gather(dst, home string) error {
	var strays []string
	filepath.WalkDir(dst, func(p string, d os.DirEntry, e error) error {
		if e == nil && !d.IsDir() && d.Name() != ".ready" && !strings.HasPrefix(p, home+string(os.PathSeparator)) {
			strays = append(strays, p)
		}
		return nil
	})
	for _, p := range strays {
		if err := os.Rename(p, filepath.Join(home, filepath.Base(p))); err != nil {
			return err
		}
	}
	return nil
}

func unpack(archive, dst string) error {
	if strings.HasSuffix(archive, ".zip") {
		return unzip(archive, dst)
	}
	return untar(archive, dst)
}

func safeJoin(dst, name string) (string, error) {
	p := filepath.Join(dst, name)
	root := filepath.Clean(dst)
	if p != root && !strings.HasPrefix(p, root+string(os.PathSeparator)) {
		return "", fmt.Errorf("archive entry escapes target: %s", name)
	}
	return p, nil
}

func untar(archive, dst string) error {
	f, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		p, err := safeJoin(dst, h.Name)
		if err != nil {
			return err
		}
		switch h.Typeflag {
		case tar.TypeDir:
			os.MkdirAll(p, 0o755)
		case tar.TypeSymlink:
			os.MkdirAll(filepath.Dir(p), 0o755)
			os.Remove(p)
			if err := os.Symlink(h.Linkname, p); err != nil && !os.IsExist(err) {
				return err
			}
		case tar.TypeReg:
			os.MkdirAll(filepath.Dir(p), 0o755)
			o, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, os.FileMode(h.Mode)|0o600)
			if err != nil {
				return err
			}
			_, err = io.Copy(o, tr)
			o.Close()
			if err != nil {
				return err
			}
		}
	}
}

func unzip(archive, dst string) error {
	z, err := zip.OpenReader(archive)
	if err != nil {
		return err
	}
	defer z.Close()
	for _, f := range z.File {
		p, err := safeJoin(dst, f.Name)
		if err != nil {
			return err
		}
		if f.FileInfo().IsDir() {
			os.MkdirAll(p, 0o755)
			continue
		}
		os.MkdirAll(filepath.Dir(p), 0o755)
		r, err := f.Open()
		if err != nil {
			return err
		}
		o, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
		if err != nil {
			r.Close()
			return err
		}
		_, err = io.Copy(o, r)
		o.Close()
		r.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

func exists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}
