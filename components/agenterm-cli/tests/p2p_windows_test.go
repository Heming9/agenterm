package interop

import (
	"agenterm/internal/p2p"
	"agenterm/internal/protocol"
	"archive/tar"
	"archive/zip"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ulikunitz/xz"
)

// Exercise the installed temporary Windows client, the production bootstrap
// scripts and real native DataChannels. Only signaling/downloads use HTTP;
// file payloads must pass directly between the two native helpers.
func TestRustCLIP2PWindowsTemporaryRoundTrip(t *testing.T) {
	system32 := filepath.Join(os.Getenv("SystemRoot"), "System32")
	t.Setenv("PATH", system32+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Run("windows-powershell-default", func(t *testing.T) {
		t.Setenv("PSModulePath", filepath.Join(system32, "WindowsPowerShell", "v1.0", "Modules"))
		testRustCLIP2PWindowsTemporaryRoundTrip(t)
	})
	t.Run("inherited-powershell7", func(t *testing.T) {
		pwsh, err := exec.LookPath("pwsh.exe")
		if err != nil {
			t.Skip("PowerShell 7 is not installed")
		}
		output, err := exec.Command(pwsh, "-NoLogo", "-NoProfile", "-NonInteractive", "-Command", "[Console]::Write($env:PSModulePath)").Output()
		if err != nil {
			t.Fatal(err)
		}
		modulePath := strings.TrimSpace(string(output))
		if modulePath == "" {
			t.Fatal("PowerShell 7 returned no module path")
		}
		t.Setenv("PSModulePath", modulePath)
		t.Log("starting the client with PowerShell 7's inherited module path")
		testRustCLIP2PWindowsTemporaryRoundTrip(t)
	})
}

func testRustCLIP2PWindowsTemporaryRoundTrip(t *testing.T) {
	clientPath, helperPath := os.Getenv("AGENTERM_RUST_CLI"), os.Getenv("AGENTERM_P2P_CLI")
	if clientPath == "" || helperPath == "" {
		t.Skip("set AGENTERM_RUST_CLI and AGENTERM_P2P_CLI to the native Windows executables")
	}
	client, err := os.ReadFile(clientPath)
	if err != nil {
		t.Fatal(err)
	}
	installer, err := os.MkdirTemp("", "agenterm-assistance.")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(installer) })
	installed := filepath.Join(installer, "agenterm-client-cli-windows-amd64.exe")
	if err := os.WriteFile(installed, client, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGENTERM_RUST_CLI", installed)
	var f *fixture
	t.Cleanup(func() {
		if t.Failed() && f != nil {
			t.Logf("client output:\n%s\n%s", f.stdout.String(), f.stderr.String())
		}
	})
	f = newFixture(t, false, "temporary")

	helper, err := os.ReadFile(helperPath)
	if err != nil {
		t.Fatal(err)
	}
	checksum := sha256.Sum256(helper)
	name := "p2p-cli-windows-amd64.exe"
	manifest := p2p.Manifest{Version: "0.1.2", Artifacts: []p2p.Artifact{{
		Platform: "windows", Arch: "amd64", File: name, SHA256: hex.EncodeToString(checksum[:]),
	}}}
	var archive bytes.Buffer
	compressed, err := xz.NewWriter(&archive)
	if err != nil {
		t.Fatal(err)
	}
	packed := tar.NewWriter(compressed)
	if err := packed.WriteHeader(&tar.Header{Name: "p2p-cli.exe", Size: int64(len(helper)), Mode: 0700}); err != nil {
		t.Fatal(err)
	}
	if _, err := packed.Write(helper); err != nil {
		t.Fatal(err)
	}
	if err := packed.Close(); err != nil {
		t.Fatal(err)
	}
	if err := compressed.Close(); err != nil {
		t.Fatal(err)
	}
	archiveHash := sha256.Sum256(archive.Bytes())
	var zipArchive bytes.Buffer
	zipped := zip.NewWriter(&zipArchive)
	entry, err := zipped.Create("p2p-cli.exe")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := entry.Write(helper); err != nil {
		t.Fatal(err)
	}
	if err := zipped.Close(); err != nil {
		t.Fatal(err)
	}
	zipHash := sha256.Sum256(zipArchive.Bytes())
	session, agentToken, clientToken := hex.EncodeToString(randomBytes(16)), hex.EncodeToString(randomBytes(32)), hex.EncodeToString(randomBytes(32))
	mailbox := map[string][]byte{}
	registered := make(chan struct{})
	var mu sync.Mutex
	var once sync.Once
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Serve only native assets and SDP, never the test payload.
		switch r.URL.Path {
		case "/p2p/downloads/" + name:
			w.Write(helper)
			return
		case "/p2p/downloads/" + strings.TrimSuffix(name, ".exe") + ".zip":
			w.Write(zipArchive.Bytes())
			return
		case "/p2p/downloads/" + strings.TrimSuffix(name, ".exe") + ".zip.sha256":
			fmt.Fprintf(w, "%x", zipHash)
			return
		case "/p2p/downloads/" + strings.TrimSuffix(name, ".exe") + ".tar.xz":
			w.Write(archive.Bytes())
			return
		case "/p2p/downloads/" + strings.TrimSuffix(name, ".exe") + ".tar.xz.sha256":
			fmt.Fprintf(w, "%x", archiveHash)
			return
		}
		token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if token != agentToken && token != clientToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		remote := token == clientToken
		prefix := "/v1/" + session + "/"
		if !strings.HasPrefix(r.URL.Path, prefix) {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		kind := strings.TrimPrefix(r.URL.Path, prefix)
		if kind == "register" && r.Method == http.MethodPost {
			id := "agent-local"
			if remote {
				id = "client-local"
				once.Do(func() { close(registered) })
			}
			json.NewEncoder(w).Encode(map[string]any{"client_id": id, "offerer": !remote, "stun": "none"})
			return
		}
		if kind != "offer" && kind != "answer" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		switch r.Method {
		case http.MethodGet:
			if data := mailbox[kind]; data != nil {
				w.Write(data)
			} else {
				w.WriteHeader(http.StatusNoContent)
			}
		case http.MethodPut:
			if (kind == "offer") == remote {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 128<<10))
			if err != nil || !json.Valid(data) {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			mailbox[kind] = data
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	defer server.Close()
	config := func(token string) []byte {
		data, err := json.Marshal(map[string]any{"signal_url": server.URL, "session": session, "token": token,
			"bind_ip": "127.0.0.1", "timeout_seconds": 30})
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	remoteConfig := config(clientToken)
	_, remoteScript := p2p.Scripts(manifest, server.URL, nil, true, false)
	_, stopScript := p2p.Scripts(manifest, server.URL, remoteConfig, true, true)
	launch := protocol.Message{Type: "p2p_start", ID: "local-roundtrip", P2P: &protocol.P2PLaunch{
		Script: remoteScript, StopScript: stopScript, ConfigBase64: base64.StdEncoding.EncodeToString(remoteConfig),
	}}
	if err := f.peer.WriteJSON(launch); err != nil {
		t.Fatal(err)
	}
	select {
	case <-registered:
	case <-time.After(20 * time.Second):
		t.Fatal("temporary client's native helper did not register")
	}
	matches, err := filepath.Glob(filepath.Join(installer, "agenterm-p2p-*"))
	if err != nil || len(matches) != 1 {
		t.Fatalf("expected one isolated temporary P2P workspace: %v %v", matches, err)
	}
	workspace := matches[0]
	t.Log("temporary installer bootstrap registered successfully")

	localRoot := t.TempDir()
	agentState := filepath.Join(localRoot, "agent-state")
	env := append(os.Environ(), "LOCALAPPDATA="+localRoot, "P2P_CLI_STATE_DIR="+agentState)
	_, agentScript := p2p.Scripts(manifest, server.URL, config(agentToken), false, false)
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	// The Agent executes its script in its own shell. The remote client's
	// internal Windows PowerShell child is the compatibility boundary under test.
	agentShell := "powershell.exe"
	if pwsh, err := exec.LookPath("pwsh.exe"); err == nil {
		agentShell = pwsh
	}
	command := exec.CommandContext(ctx, agentShell, "-NoProfile", "-NonInteractive", "-Command", agentScript)
	command.Env = env
	var bootstrapStderr bytes.Buffer
	command.Stderr = &bootstrapStderr
	output, err := command.Output()
	var started struct{ Executable string }
	if err != nil || json.Unmarshal(output, &started) != nil || started.Executable == "" {
		t.Fatalf("local bootstrap failed: %v %s %s", err, output, bootstrapStderr.String())
	}
	cli := func(args ...string) []byte {
		t.Helper()
		cmd := exec.CommandContext(ctx, started.Executable, args...)
		cmd.Env = env
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		data, err := cmd.Output()
		if err != nil {
			t.Fatalf("p2p-cli %s: %v %s %s", args[0], err, data, stderr.String())
		}
		return data
	}
	t.Cleanup(func() {
		cmd := exec.Command(started.Executable, "stop")
		cmd.Env = env
		_ = cmd.Run()
	})
	for deadline := time.Now().Add(12 * time.Second); ; {
		var status struct {
			State string
			Path  struct{ Kind, Transport string }
		}
		if err := json.Unmarshal(cli("status"), &status); err == nil && status.State == "connected" && status.Path.Kind != "" {
			if status.Path.Kind != "loopback" || status.Path.Transport != "udp" {
				t.Fatalf("expected a direct loopback UDP DataChannel: %+v", status)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("native P2P connection did not become connected")
		}
		time.Sleep(50 * time.Millisecond)
	}
	source := filepath.Join(localRoot, "中文 源文件.bin")
	received, recalled := filepath.Join(localRoot, "received.bin"), filepath.Join(localRoot, "recalled.bin")
	payload := randomBytes(8*1024*1024 + 3)
	wantHash := sha256.Sum256(payload)
	if err := os.WriteFile(source, payload, 0600); err != nil {
		t.Fatal(err)
	}
	for _, pair := range [][2]string{{"agent-local:" + source, "client-local:" + received}, {"client-local:" + received, "agent-local:" + recalled}} {
		var receipt struct {
			SHA256            string
			ReceiverCommitted bool `json:"receiver_committed"`
		}
		if err := json.Unmarshal(cli("cp", pair[0], pair[1]), &receipt); err != nil || !receipt.ReceiverCommitted || receipt.SHA256 != hex.EncodeToString(wantHash[:]) {
			t.Fatalf("invalid transfer receipt: %+v %v", receipt, err)
		}
	}
	for _, path := range []string{received, recalled} {
		data, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(data, payload) {
			t.Fatalf("received file changed: %s %v", path, err)
		}
	}
	t.Logf("direct UDP round trip: %d bytes each way; SHA-256 %x", len(payload), wantHash)
	cli("stop")
	waitForP2PRemoval(t, filepath.Join(agentState, "daemon.json"))
	waitForP2PRemoval(t, workspace)
	t.Log("both helpers stopped and temporary workspace was removed")
}

func randomBytes(size int) []byte {
	data := make([]byte, size)
	if _, err := rand.Read(data); err != nil {
		panic(err)
	}
	return data
}
