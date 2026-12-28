package components

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"testing/fstest"
)

func unpackDownload(t *testing.T, data []byte, member string) []byte {
	t.Helper()
	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	h, err := tr.Next()
	if err != nil || h.Name != member || h.Mode != 0755 || h.Typeflag != tar.TypeReg {
		t.Fatal("unexpected gzip member", err)
	}
	b, err := io.ReadAll(tr)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = tr.Next(); err != io.EOF {
		t.Fatal("extra gzip member", err)
	}
	if _, err = io.Copy(io.Discard, gz); err != nil {
		t.Fatal(err)
	}
	return b
}

func TestDownloadsOfferCompressedAndRawSourcesWithoutWritingArchives(t *testing.T) {
	for _, component := range []string{"agenterm-client-cli", "p2p-cli"} {
		for _, platform := range []string{"linux", "macos", "windows"} {
			t.Run(component+"/"+platform, func(t *testing.T) {
				root := t.TempDir()
				base := component + "-" + platform + "-arm64"
				name, member := base, base
				if component == "p2p-cli" {
					member = "p2p-cli"
				}
				if platform == "windows" {
					name += ".exe"
					member += ".exe"
				}
				raw := []byte("native executable bytes\n")
				if err := os.WriteFile(filepath.Join(root, name), raw, 0600); err != nil {
					t.Fatal(err)
				}
				downloads := Downloads(os.DirFS(root), component)
				archive := base + ".tar.gz"
				for _, file := range []string{name, archive} {
					data, err := fs.ReadFile(downloads, file)
					if err != nil {
						t.Fatal(err)
					}
					payload := data
					if file == archive {
						payload = unpackDownload(t, data, member)
					}
					if !bytes.Equal(payload, raw) {
						t.Fatalf("%s changed source", file)
					}
					hash, err := fs.ReadFile(downloads, file+".sha256")
					if err != nil || string(hash) != fmt.Sprintf("%x\n", sha256.Sum256(data)) {
						t.Fatalf("incorrect checksum for %s: %v", file, err)
					}
					again, err := fs.ReadFile(downloads, file)
					if err != nil || !bytes.Equal(again, data) {
						t.Fatalf("%s changed on second request: %v", file, err)
					}
				}
				files, err := os.ReadDir(root)
				if err != nil || len(files) != 1 || files[0].Name() != name {
					t.Fatal("download persisted derived archives", err)
				}
				for _, bad := range []string{
					"../" + name, `..\outside`, `C:\outside`, "other-component-linux-arm64.tar.gz",
					base + ".tar.xz", base + ".tar.xz.sha256", base + ".zip", base + ".zip.sha256",
					base + ".exe.tar.gz", base + ".7z", name + ".sha256.sha256",
				} {
					if _, err := fs.ReadFile(downloads, bad); err == nil {
						t.Fatalf("invalid download accepted: %s", bad)
					}
				}
			})
		}
	}
}

type countedFS struct {
	fs.FS
	mu    sync.Mutex
	reads int
	name  string
}

func (f *countedFS) Open(name string) (fs.File, error) {
	if name == f.name {
		f.mu.Lock()
		f.reads++
		f.mu.Unlock()
	}
	return f.FS.Open(name)
}
func TestParallelDownloadRequestsPackOnce(t *testing.T) {
	source := &countedFS{FS: fstest.MapFS{"p2p-cli-linux-amd64": &fstest.MapFile{Data: bytes.Repeat([]byte("binary"), 1000)}}, name: "p2p-cli-linux-amd64"}
	downloads := Downloads(source, "p2p-cli")
	var group sync.WaitGroup
	for range 12 {
		group.Add(1)
		go func() {
			defer group.Done()
			if _, err := fs.ReadFile(downloads, "p2p-cli-linux-amd64.tar.gz"); err != nil {
				t.Error(err)
			}
		}()
	}
	group.Wait()
	source.mu.Lock()
	defer source.mu.Unlock()
	if source.reads != 1 {
		t.Fatalf("packed %d times for concurrent requests", source.reads)
	}
}
