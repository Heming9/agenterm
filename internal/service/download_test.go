package service

import (
	"agenterm/internal/components"
	"bytes"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

func installerFixture(t *testing.T, client []byte) map[string][]byte {
	t.Helper()
	source := make(fstest.MapFS)
	for _, platform := range []string{"macos", "linux", "windows"} {
		for _, arch := range []string{"amd64", "arm64"} {
			name := fmt.Sprintf("agenterm-client-cli-%s-%s", platform, arch)
			if platform == "windows" {
				name += ".exe"
			}
			source[name] = &fstest.MapFile{Data: client}
		}
	}
	assets, err := components.BuildClientDownloads(source)
	if err != nil {
		t.Fatal(err)
	}
	for name, file := range source {
		assets[name] = file.Data
	}
	return assets
}

func TestGeneratedReleaseDownloads(t *testing.T) {
	assets := installerFixture(t, []byte(strings.Repeat("client output\n", 100)))
	source := make(fstest.MapFS)
	for name, data := range assets {
		if !strings.HasSuffix(name, ".tar.gz") {
			source[name] = &fstest.MapFile{Data: data}
		}
	}
	h := downloadHandler("v1.2.3", source)
	for name, data := range assets {
		t.Run(name, func(t *testing.T) {
			for _, method := range []string{"GET", "HEAD"} {
				r := httptest.NewRequest(method, "/downloads/v1.2.3/"+name, nil)
				w := httptest.NewRecorder()
				h.ServeHTTP(w, r)
				if w.Code != 200 || w.Header().Get("Content-Length") != fmt.Sprint(len(data)) {
					t.Fatalf("%s: status %d, headers %v", method, w.Code, w.Header())
				}
				if method == "GET" && !bytes.Equal(w.Body.Bytes(), data) || method == "HEAD" && w.Body.Len() != 0 {
					t.Fatalf("incorrect %s body", method)
				}
			}
			if name != "SHA256SUMS" {
				r := httptest.NewRequest("GET", "/downloads/v1.2.3/"+name+".sha256", nil)
				w := httptest.NewRecorder()
				h.ServeHTTP(w, r)
				if w.Code != 200 || w.Body.String() != fmt.Sprintf("%x\n", sha256.Sum256(data)) {
					t.Errorf("download checksum differs for %s", name)
				}
			}
			r := httptest.NewRequest("GET", "/downloads/v1.2.3/"+name, nil)
			r.Header.Set("Range", "bytes=1-4")
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != http.StatusPartialContent || !bytes.Equal(w.Body.Bytes(), data[1:5]) {
				t.Fatalf("Range: status %d, body %q", w.Code, w.Body.Bytes())
			}
		})
	}
}

func TestReleaseDownloads(t *testing.T) {
	assets := fstest.MapFS{
		"agenterm-client-cli-linux-amd64.tar.gz": {Data: []byte("archive")},
		"SHA256SUMS":                             {Data: []byte("manifest")},
		"README.txt":                             {Data: []byte("private build note")},
	}
	h := downloadHandler("v1.2.3", assets)
	for _, tc := range []struct {
		path   string
		status int
	}{
		{"/downloads/v1.2.3/install.sh", 200},
		{"/downloads/v1.2.3/install.cmd", 200},
		{"/downloads/v1.2.3/install.ps1", 404},
		{"/downloads/v1.2.3/SHA256SUMS", 200},
		{"/downloads/v1.2.3/agenterm-client-cli-linux-amd64.tar.gz", 200},
		{"/downloads/v1.2.3/agenterm-client-cli-linux-amd64.tar.xz", 404},
		{"/downloads/v1.2.3/agenterm-client-cli-windows-arm64.zip", 404},
		{"/downloads/v1.2.3/agenterm-client-cli-windows-arm64.exe.tar.gz", 404},
		{"/downloads/v1.2.3/agenterm-client-cli-linux-amd64", 404},
		{"/downloads/v1.2.3/README.txt", 404},
		{"/downloads/v1.2.3/", 404},
		{"/downloads/v1.2.3/../SHA256SUMS", 404},
		{"/downloads/v0.0.1/install.sh", 404},
	} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", tc.path, nil))
		if w.Code != tc.status {
			t.Fatalf("%s: status=%d", tc.path, w.Code)
		}
		if tc.status == 200 && strings.Contains(tc.path, "install.") {
			// Project attribution may link to GitHub; downloads must stay local.
			if !strings.Contains(w.Body.String(), ".tar.gz") || strings.Contains(w.Body.String(), ".tar.xz") || strings.Contains(w.Body.String(), ".zip") || strings.Contains(w.Body.String(), "@RELEASE_TAG@") || strings.Contains(w.Body.String(), "github.com/Heming9/agenterm/releases/download/") || strings.Contains(w.Body.String(), "raw.githubusercontent.com") || !strings.Contains(w.Body.String(), "v1.2.3") {
				t.Fatalf("script not self-contained: %s", tc.path)
			}
		}
	}
	r := httptest.NewRequest("GET", "/downloads/v1.2.3/agenterm-client-cli-linux-amd64.tar.gz", nil)
	r.Header.Set("Range", "bytes=0-2")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusPartialContent || w.Body.String() != "arc" {
		t.Fatalf("range download: %d %q", w.Code, w.Body.String())
	}
	for _, method := range []string{"HEAD", "POST"} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(method, "/downloads/v1.2.3/SHA256SUMS", nil))
		if method == "HEAD" && (w.Code != 200 || w.Body.Len() != 0) || method == "POST" && w.Code != 405 {
			t.Fatalf("method %s: %d %q", method, w.Code, w.Body.String())
		}
	}
	w = httptest.NewRecorder()
	downloadHandler("", assets).ServeHTTP(w, httptest.NewRequest("GET", "/downloads//install.sh", nil))
	if w.Code != 404 {
		t.Fatalf("development server exposed installer: %d", w.Code)
	}
}

func TestDirectClientDownloads(t *testing.T) {
	targets := []struct{ path, name string }{
		{"windows/amd64", "agenterm-client-cli-windows-amd64.exe"},
		{"windows/arm64", "agenterm-client-cli-windows-arm64.exe"},
		{"macos/amd64", "agenterm-client-cli-macos-amd64"},
		{"macos/arm64", "agenterm-client-cli-macos-arm64"},
		{"linux/amd64", "agenterm-client-cli-linux-amd64"},
		{"linux/arm64", "agenterm-client-cli-linux-arm64"},
	}
	source := fstest.MapFS{}
	for _, target := range targets {
		source[target.name] = &fstest.MapFile{Data: []byte("client binary for " + target.path)}
	}
	s := &runtimeState{clientURL: "wss://example.test/tools/remote/client"}
	handler := s.routes("v1.2.3", source)
	const base = "/tools/remote/downloads/client/"
	for _, target := range targets {
		t.Run(target.path, func(t *testing.T) {
			want := source[target.name].Data
			for _, method := range []string{http.MethodGet, http.MethodHead} {
				w := httptest.NewRecorder()
				handler.ServeHTTP(w, httptest.NewRequest(method, base+target.path, nil))
				if w.Code != http.StatusOK || w.Header().Get("Content-Disposition") != fmt.Sprintf("attachment; filename=%q", target.name) ||
					w.Header().Get("Content-Length") != fmt.Sprint(len(want)) || w.Header().Get("Cache-Control") != "no-store" {
					t.Fatalf("%s status %d, headers %v", method, w.Code, w.Header())
				}
				if method == http.MethodGet && !bytes.Equal(w.Body.Bytes(), want) || method == http.MethodHead && w.Body.Len() != 0 {
					t.Fatalf("incorrect %s body", method)
				}
			}
		})
	}
	for _, tc := range []struct {
		method, path string
		status       int
	}{
		{http.MethodGet, base + "android/arm64", http.StatusNotFound},
		{http.MethodGet, base + "linux/386", http.StatusNotFound},
		{http.MethodGet, base + "linux/amd64/SHA256SUMS", http.StatusNotFound},
		{http.MethodGet, "/downloads/client/windows/amd64", http.StatusNotFound},
		{http.MethodPost, base + "windows/amd64", http.StatusMethodNotAllowed},
	} {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, nil))
		if w.Code != tc.status {
			t.Errorf("%s %s: got %d, want %d", tc.method, tc.path, w.Code, tc.status)
		}
	}
}
