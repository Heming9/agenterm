package p2p

import (
	"agenterm/internal/targz"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestManifestRejectsTamperingAndScriptsKeepCredentialsScoped(t *testing.T) {
	root := t.TempDir()
	name, _ := Filename("linux", "amd64")
	payload := []byte("archive")
	hash := sha256.Sum256(payload)
	manifest := Manifest{Version: "0.1.0", Artifacts: []Artifact{{Platform: "linux", Arch: "amd64", File: name, SHA256: hex.EncodeToString(hash[:])}}}
	encoded, _ := json.Marshal(manifest)
	os.WriteFile(filepath.Join(root, "manifest.json"), encoded, 0600)
	os.WriteFile(filepath.Join(root, name), payload, 0600)
	if _, err := Load(root); err != nil {
		t.Fatal(err)
	}
	config := []byte(`{"session":"0123456789abcdef0123456789abcdef","token":"private-test-token"}`)
	sh, cmd := Scripts(manifest, "https://example.test/custom", config, false, false)
	if !strings.Contains(sh, "https://example.test/custom/p2p/downloads/") {
		t.Fatal("missing P2P download URL prefix")
	}
	stopSh, stopCMD := Scripts(manifest, "https://example.test/custom", config, false, true)
	if strings.Contains(stopSh, "private-test-token") || strings.Contains(stopCMD, "private-test-token") || !strings.Contains(stopSh, "--session '0123456789abcdef0123456789abcdef'") {
		t.Fatal("stop script must be scoped without an access token")
	}
	if runtime.GOOS != "windows" {
		for _, script := range []string{sh, stopSh} {
			command := exec.Command("/bin/sh", "-n")
			command.Stdin = strings.NewReader(script)
			if out, err := command.CombinedOutput(); err != nil {
				t.Fatalf("shell syntax: %v %s", err, out)
			}
		}
	}
	_, remote := Scripts(manifest, "https://example.test/custom", nil, true, false)
	placeholder := regexp.MustCompile("@[A-Z0-9_]+@")
	for _, script := range []string{sh, cmd, stopSh, stopCMD, remote} {
		if marker := placeholder.FindString(script); marker != "" {
			t.Fatalf("unresolved bootstrap placeholder %s", marker)
		}
		if !strings.Contains(script, ".tar.gz") || strings.Contains(script, ".tar.xz") || strings.Contains(script, ".zip") {
			t.Fatal("expected gzip-only bootstrap")
		}
	}
	for _, script := range []string{stopCMD, remote} {
		for _, fragment := range []string{"powershell", base64.StdEncoding.EncodeToString(config)[:64]} {
			if strings.Contains(strings.ToLower(script), strings.ToLower(fragment)) {
				t.Fatalf("unexpected placeholder, interpreter or credentials in CMD script")
			}
		}
	}
	if !strings.Contains(cmd, base64.StdEncoding.EncodeToString(config)[:64]) || !strings.Contains(remote, "start --config - --foreground") || !strings.Contains(stopCMD, "stop --session \"0123456789abcdef0123456789abcdef\"") {
		t.Fatal("incomplete CMD bootstrap")
	}

	os.WriteFile(filepath.Join(root, name), []byte("changed"), 0600)
	if _, err := Load(root); err == nil {
		t.Fatal("tampered component accepted")
	}
	manifest.Artifacts[0].File = "../outside"
	encoded, _ = json.Marshal(manifest)
	os.WriteFile(filepath.Join(root, "manifest.json"), encoded, 0600)
	if _, err := Load(root); err == nil {
		t.Fatal("path traversal accepted")
	}
}

func TestP2PBootstrapCMDPreservesNativeJSONInput(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("requires cmd.exe and a Windows executable")
	}
	root := filepath.Join(t.TempDir(), "P2P 中文 & 100%!")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(root, "main.go")
	if err := os.WriteFile(source, []byte(`package main
import ("encoding/json"; "fmt"; "io"; "os")
func main() {
    data, err := io.ReadAll(os.Stdin)
    if err != nil || !json.Valid(data) { fmt.Fprintln(os.Stderr, "invalid UTF-8 JSON input"); os.Exit(1) }
    foreground := len(os.Args) == 5 && os.Args[4] == "--foreground"
    json.NewEncoder(os.Stdout).Encode(map[string]any{"config": json.RawMessage(data), "foreground": foreground})
}
`), 0600); err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(root, "fixture.exe")
	if output, err := exec.Command("go", "build", "-o", binary, source).CombinedOutput(); err != nil {
		t.Fatalf("build fixture: %v %s", err, output)
	}
	payload, err := os.ReadFile(binary)
	if err != nil {
		t.Fatal(err)
	}
	hash := sha256.Sum256(payload)
	expected := hex.EncodeToString(hash[:])
	name, err := Filename(runtime.GOOS, runtime.GOARCH)
	if err != nil {
		t.Fatal(err)
	}
	manifest := Manifest{Version: "test-1", Artifacts: []Artifact{{Platform: runtime.GOOS, Arch: runtime.GOARCH, File: name, SHA256: expected}}}
	// Start cold, then reuse the verified executable in the second launch.
	base := "/p2p/downloads/" + strings.TrimSuffix(name, ".exe")
	files := map[string][]byte{base + ".exe": payload}
	packed, err := targz.Single("p2p-cli.exe", payload)
	if err != nil {
		t.Fatal(err)
	}
	files[base+".tar.gz"] = packed
	files[base+".tar.gz.sha256"] = fmt.Appendf(nil, "%x\n", sha256.Sum256(packed))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if data, ok := files[r.URL.Path]; ok {
			w.Write(data)
			return
		}
		http.NotFound(w, r)
	}))
	defer server.Close()
	t.Setenv("NO_PROXY", "127.0.0.1")
	t.Setenv("LOCALAPPDATA", root)
	t.Setenv("TEMP", root)
	t.Setenv("RANDOM", "spoofed")
	t.Setenv("CD", "not the workspace")
	t.Setenv("AGENTERM_P2P_CONFIG_B64", "unexpected")
	t.Setenv("PATH", filepath.Join(os.Getenv("SystemRoot"), "System32"))
	config := []byte(`{"session":"0123456789abcdef0123456789abcdef","token":"private-test-token","label":"配置输入"}`)
	for _, foreground := range []bool{false, true} {
		t.Run(fmt.Sprintf("foreground=%v", foreground), func(t *testing.T) {
			dir := t.TempDir()
			_, statErr := os.Stat(filepath.Join(root, "agenterm", "p2p-cli", "test-1-"+expected, "p2p-cli.exe"))
			embedded := config
			if foreground {
				embedded = nil
				if err := os.WriteFile(filepath.Join(dir, "config.json"), config, 0600); err != nil {
					t.Fatal(err)
				}
			}
			_, script := Scripts(manifest, server.URL, embedded, foreground, false)
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			if err := os.WriteFile(filepath.Join(dir, "start.cmd"), []byte(script), 0600); err != nil {
				t.Fatal(err)
			}
			command := exec.CommandContext(ctx, "cmd.exe", "/d", "/q", "/c", "start.cmd")
			command.Dir = dir
			if !foreground {
				// The operator may start the background script from a WOW64 prompt.
				command.Env = append(os.Environ(), "PROCESSOR_ARCHITECTURE=x86", "PROCESSOR_ARCHITEW6432="+strings.ToUpper(runtime.GOARCH))
			}
			var stderr bytes.Buffer
			command.Stderr = &stderr
			output, err := command.Output()
			if err != nil {
				t.Fatalf("bootstrap: %v %s %s", err, output, stderr.String())
			}
			if workspaces, err := filepath.Glob(filepath.Join(root, "agenterm-p2p-*")); err != nil || len(workspaces) != 0 {
				t.Fatalf("bootstrap did not remove credential workspace: %v %v", workspaces, err)
			}
			if strings.Contains(stderr.String(), "AGENTERM_P2P_STAGE=download") != os.IsNotExist(statErr) {
				t.Fatalf("unexpected cache behavior: %s", stderr.String())
			}
			if bytes.Contains(stderr.Bytes(), []byte("private-test-token")) {
				t.Fatal("bootstrap disclosed negotiation token")
			}
			var result struct {
				Config     map[string]string `json:"config"`
				Foreground bool              `json:"foreground"`
			}
			if err := json.Unmarshal(output, &result); err != nil || result.Config["label"] != "配置输入" || result.Foreground != foreground {
				t.Fatalf("native input changed: %s (%v)", output, err)
			}
		})
	}
}

func TestCMDURLQuoting(t *testing.T) {
	manifest := Manifest{Version: "test", Artifacts: []Artifact{{Platform: "windows", Arch: "amd64", File: "p2p-cli-windows-amd64.exe", SHA256: strings.Repeat("f", 64)}}}
	_, script := Scripts(manifest, "https://example.test/custom%20folder/!&()", nil, true, false)
	if !strings.Contains(script, "https://example.test/custom%%20folder/!&()/p2p/downloads/p2p-cli-windows-amd64.exe") {
		t.Fatal("CMD URL quoting lost escaped path")
	}
}
