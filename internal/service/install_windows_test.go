package service

import (
	"agenterm/internal/protocol"
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func TestCMDInvitationInstaller(t *testing.T) {
	root := t.TempDir()
	tmp := filepath.Join(root, "temp folder & (test)")
	if err := os.Mkdir(tmp, 0700); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(root, "main.go")
	if err := os.WriteFile(source, []byte(`package main
import ("fmt"; "os"; "strconv")
func main() {
    if os.Args[1] == "-version" {
        version := os.Getenv("AGENTERM_TEST_CLIENT_VERSION")
        if version == "" { version = "0.22.0" }
        fmt.Println(version)
        return
    }
    var input string
    fmt.Scanln(&input)
    fmt.Printf("arg=%s token=%s input=%s lang=%s\n", os.Args[1], os.Args[2], input, os.Getenv("AGENTERM_LANG"))
    code, _ := strconv.Atoi(os.Getenv("AGENTERM_TEST_CLIENT_EXIT"))
    os.Exit(code)
}
`), 0600); err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(root, "test.exe")
	if out, err := exec.Command("go", "build", "-o", exe, source).CombinedOutput(); err != nil {
		t.Fatalf("build fixture: %v\n%s", err, out)
	}
	client, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	for name, data := range installerFixture(t, client) {
		if err := os.WriteFile(filepath.Join(root, name), data, 0600); err != nil {
			t.Fatal(err)
		}
	}

	var count atomic.Int32
	var lastDownload atomic.Value
	var corrupt atomic.Bool
	var mux http.Handler
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".exe") || strings.HasSuffix(r.URL.Path, ".tar.gz") {
			lastDownload.Store(r.URL.Path)
			count.Add(1)
			if corrupt.Load() {
				_, _ = w.Write([]byte("corrupt"))
				return
			}
		}
		mux.ServeHTTP(w, r)
	}))
	defer ts.Close()
	state := &runtimeState{clientURL: "ws" + strings.TrimPrefix(ts.URL, "http") + protocol.ClientPath}
	mux = state.routes(installerTestTag, os.DirFS(root))
	issued, err := state.createClient("")
	if err != nil {
		t.Fatal(err)
	}
	token := issued["client_token"].(string)
	commands := installCommands(token, "")
	launcher := commands.CMD
	cache := filepath.Join(root, "roaming")
	run := func(command string, env ...string) (string, error) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "cmd.exe")
		// Pass the complete prompt line without Go's standard argv quote escaping.
		cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: `cmd.exe /d /q /v:off /c ` + command}
		if command == launcher {
			// The short launcher reads consent from CON while CMD reads the pipe.
			cmd = exec.CommandContext(ctx, "conhost.exe")
			cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: `conhost.exe --headless --width 240 --height 40 cmd.exe /d /q /v:off /c "` + command + `"`}
		}
		cmd.Dir = root
		cmd.Env = append(os.Environ(), "APPDATA="+cache, "TEMP="+tmp, "TMP="+tmp, "AGENTERM_LANG=en", "NO_PROXY=127.0.0.1")
		for _, override := range env {
			key, value, _ := strings.Cut(override, "=")
			filtered := cmd.Env[:0]
			for _, entry := range cmd.Env {
				name, _, _ := strings.Cut(entry, "=")
				if !strings.EqualFold(name, key) {
					filtered = append(filtered, entry)
				}
			}
			cmd.Env = filtered
			// Match SET "NAME=": an empty override removes the variable.
			if value != "" {
				cmd.Env = append(cmd.Env, override)
			}
		}
		if command == launcher {
			// Keep the console input open until the client exits. Conhost treats
			// an input EOF as a request to close the pseudoconsole and its child.
			input, err := cmd.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			defer input.Close()
			if _, err := input.Write([]byte("answer\r\n")); err != nil {
				t.Fatal(err)
			}
		} else {
			cmd.Stdin = strings.NewReader("answer\r\n")
		}
		out, err := cmd.CombinedOutput()
		if entries, e := os.ReadDir(tmp); e != nil || len(entries) != 0 {
			t.Fatalf("temporary files leaked: %v %v\n%s", entries, e, out)
		}
		return string(out), err
	}
	target := "arg=-token token=" + token + " input=answer"
	if out, err := run(launcher); err != nil || count.Load() != 1 || !strings.Contains(out, target+" lang=en") {
		t.Fatalf("launcher lost stdin or failed: %v\n%s", err, out)
	}
	// Check the host decoder against the actual compressed fixture.
	suffix := ".exe"
	sys := filepath.Join(os.Getenv("SystemRoot"), "System32")
	const member = "agenterm-client-cli-windows-amd64.exe"
	archive := filepath.Join(root, strings.TrimSuffix(member, ".exe")+".tar.gz")
	probe := exec.Command(filepath.Join(sys, "tar.exe"), "-xzOf", archive, member)
	probe.Dir = sys
	probe.Env = append(os.Environ(), "PATH="+sys)
	if probe.Run() == nil {
		suffix = ".tar.gz"
	}
	if !strings.HasSuffix(lastDownload.Load().(string), suffix) {
		t.Fatalf("unexpected cold download: %s", lastDownload.Load())
	}
	if _, err := os.Stat(cache); !os.IsNotExist(err) {
		t.Fatalf("unexpected persistent install: %v", err)
	}
	cached := filepath.Join(cache, "Agenterm", "cli", fmt.Sprintf("agenterm-cli-%x.exe", sha256.Sum256(client)))
	if err := os.MkdirAll(filepath.Dir(cached), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cached, client, 0600); err != nil {
		t.Fatal(err)
	}
	if out, err := run(launcher, "AGENTERM_LANG=zh-CN"); err != nil || count.Load() != 1 || !strings.Contains(out, target+" lang=zh-CN") || !strings.Contains(out, "本地客户端校验通过") {
		t.Fatalf("cache or translation failure: %v\n%s", err, out)
	}
	for _, name := range []string{"powershell.exe", "pwsh.exe"} {
		t.Run(name, func(t *testing.T) {
			if _, err := exec.LookPath(name); err != nil {
				t.Skip("PowerShell is optional on CMD-only systems")
			}
			line := name + ` -NoProfile -NonInteractive -Command "` + commands.PowerShell + `; exit $LASTEXITCODE"`
			out, err := run(line, "AGENTERM_TEST_CLIENT_EXIT=7")
			if err == nil || err.(*exec.ExitError).ExitCode() != 7 || !strings.Contains(out, target+" lang=en") || count.Load() != 1 {
				t.Fatalf("PowerShell launcher lost stdin, exit status or cache: %v\n%s", err, out)
			}
		})
	}
	// A standalone script propagates the CLI's exit code directly. The
	// interactive launcher ends with a separate temporary directory cleanup.
	credential, _ := protocol.Decode(token)
	w := httptest.NewRecorder()
	state.testFrontend().installWrapper(installerTestTag).ServeHTTP(w, httptest.NewRequest("GET", "/c/"+credential.Secret+".cmd", nil))
	if err := os.WriteFile(filepath.Join(root, "test.cmd"), w.Body.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	if out, err := run("test.cmd", "AGENTERM_TEST_CLIENT_EXIT=7"); err == nil || err.(*exec.ExitError).ExitCode() != 7 || !strings.Contains(out, target) {
		t.Fatalf("client exit lost: %v\n%s", err, out)
	}
	for _, bad := range []string{"0.21.99", "0.22", "0.22.0-beta"} {
		if out, err := run("test.cmd", "AGENTERM_TEST_CLIENT_VERSION="+bad); err == nil || strings.Contains(out, "arg=-token") || !strings.Contains(out, "0.22.0 or newer is required") {
			t.Fatalf("unsupported client version %s: %v\n%s", bad, err, out)
		}
	}
	if err := os.WriteFile(cached, []byte("corrupt cache"), 0600); err != nil {
		t.Fatal(err)
	}
	// Exercise the missing-tar branch without altering the host installation.
	raw := strings.ReplaceAll(w.Body.String(), `\tar.exe`, `\missing-tar.exe`)
	if err := os.WriteFile(filepath.Join(root, "raw.cmd"), []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	if out, err := run("raw.cmd"); err != nil || !strings.Contains(out, target) || !strings.HasSuffix(lastDownload.Load().(string), ".exe") {
		t.Fatalf("raw fallback: %v\n%s", err, out)
	}
	corrupt.Store(true)
	for _, tc := range []struct{ script, message string }{
		{"raw.cmd", "Client checksum mismatch"}, {"test.cmd", "Archive checksum mismatch"},
	} {
		if suffix == ".exe" && tc.script == "test.cmd" {
			continue
		}
		before := count.Load()
		out, err := run(tc.script)
		if err == nil || count.Load() != before+1 || strings.Contains(out, "arg=-token") || !strings.Contains(out, tc.message) {
			t.Fatalf("%s checksum rejection: %v\n%s", tc.script, err, out)
		}
	}
	corrupt.Store(false)
	if suffix != ".exe" {
		// A valid archive digest must never replace the executable pin.
		sums := filepath.Join(root, "SHA256SUMS")
		original, err := os.ReadFile(sums)
		if err != nil {
			t.Fatal(err)
		}
		bad := strings.ReplaceAll(string(original), fmt.Sprintf("%x", sha256.Sum256(client)), strings.Repeat("0", 64))
		if err := os.WriteFile(sums, []byte(bad), 0600); err != nil {
			t.Fatal(err)
		}
		if out, err := run("test.cmd"); err == nil || !strings.Contains(out, "Client checksum mismatch") || strings.Contains(out, target) {
			t.Fatalf("executable pin was ignored: %v\n%s", err, out)
		}
		if err := os.WriteFile(sums, original, 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct{ process, native, want string }{
		{"amd64", "", "amd64"}, {"ARM64", "", "arm64"}, {"x86", "AMD64", "amd64"}, {"AMD64", "ARM64", "arm64"}, {"x86", "", ""}, {"x86", "unknown", ""},
	} {
		lastDownload.Store("")
		out, err := run("test.cmd", "PROCESSOR_ARCHITECTURE="+tc.process, "PROCESSOR_ARCHITEW6432="+tc.native)
		if tc.want == "" {
			if err == nil || !strings.Contains(out, "Unsupported architecture") || lastDownload.Load() != "" {
				t.Fatalf("architecture %+v: %v\n%s", tc, err, out)
			}
		} else if err != nil || !strings.Contains(out, target) || !strings.HasSuffix(lastDownload.Load().(string), "/agenterm-client-cli-windows-"+tc.want+suffix) {
			t.Fatalf("architecture %+v: %v\n%s", tc, err, out)
		}
	}
	state.mu.Lock()
	state.revokeTokensLocked(map[string]bool{credential.Secret: true})
	state.mu.Unlock()
	if out, _ := run(launcher); strings.Contains(out, "arg=-token") {
		t.Fatal("revoked invitation launched a client")
	}
}
