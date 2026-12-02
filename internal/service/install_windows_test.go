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
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestPowerShellInvitationInstaller(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("requires Windows PowerShell and a Windows executable")
	}
	for _, shell := range []struct{ name, command string }{
		{"windows-powershell", "powershell.exe"},
		{"powershell-core", "pwsh.exe"},
		{"windows-powershell-32bit", filepath.Join(os.Getenv("SystemRoot"), "SysWOW64", "WindowsPowerShell", "v1.0", "powershell.exe")},
	} {
		t.Run(shell.name, func(t *testing.T) {
			if _, err := exec.LookPath(shell.command); err != nil {
				t.Skipf("%s is not installed", shell.command)
			}
			testPowerShellInvitationInstaller(t, shell.command)
		})
	}
}

func testPowerShellInvitationInstaller(t *testing.T, shell string) {
	t.Helper()
	root := t.TempDir()
	name := "agenterm-client-cli-windows-" + runtime.GOARCH + ".exe"
	source := filepath.Join(root, "main.go")
	if err := os.WriteFile(source, []byte(`package main
import ("fmt"; "os"; "strconv")
func main() { args := append(os.Args[1:], "", ""); if args[0] == "-version" { version := os.Getenv("AGENTERM_TEST_CLIENT_VERSION"); if version == "" { version = "0.20.17" }; fmt.Println(version); return }; fmt.Printf("arg=%s token=%s lang=%s\n", args[0], args[1], os.Getenv("AGENTERM_LANG")); code, _ := strconv.Atoi(os.Getenv("AGENTERM_TEST_CLIENT_EXIT")); os.Exit(code) }
`), 0o600); err != nil {
		t.Fatal(err)
	}
	build := exec.Command("go", "build", "-o", filepath.Join(root, name), source)
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build fixture: %v\n%s", err, out)
	}
	client, err := os.ReadFile(filepath.Join(root, name))
	if err != nil {
		t.Fatal(err)
	}
	archive := strings.TrimSuffix(name, ".exe") + ".tar.xz"
	for filename, data := range installerFixture(t, client) {
		if err := os.WriteFile(filepath.Join(root, filename), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	state := &runtimeState{}
	var archiveRequests, manifestRequests, probeRequests, zipRequests, rawRequests atomic.Int32
	var lastDownload atomic.Value
	lastDownload.Store("")
	var mux http.Handler
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == protocol.ClientPath {
			probeRequests.Add(1)
		}
		if strings.HasSuffix(r.URL.Path, "/"+archive) {
			archiveRequests.Add(1)
		}
		if strings.HasSuffix(r.URL.Path, ".tar.xz") || strings.HasSuffix(r.URL.Path, ".zip") || strings.HasSuffix(r.URL.Path, ".exe") {
			lastDownload.Store(r.URL.Path)
		}
		if strings.HasSuffix(r.URL.Path, "/"+strings.TrimSuffix(name, ".exe")+".zip") {
			zipRequests.Add(1)
		}
		if strings.HasSuffix(r.URL.Path, "/"+name) {
			rawRequests.Add(1)
		}
		if strings.HasSuffix(r.URL.Path, "/SHA256SUMS") {
			manifestRequests.Add(1)
		}
		mux.ServeHTTP(w, r)
	}))
	defer ts.Close()
	state.clientURL = "ws" + strings.TrimPrefix(ts.URL, "http") + protocol.ClientPath
	mux = state.routes(installerTestTag, os.DirFS(root))
	issued, err := state.createClient("")
	if err != nil {
		t.Fatal(err)
	}
	_, command := installCommands(issued["client_token"].(string), "")
	forcedFormat := ""
	customPrefix := ""
	withoutRuntimeInformation := false
	runWithInput := func(input string) (string, error) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		prefix := ""
		if forcedFormat != "" {
			hidden := `$Name -eq 'tar.exe'`
			if forcedFormat == "raw" {
				hidden += ` -or $Name -eq 'Expand-Archive'`
			}
			prefix = `function Get-Command { [CmdletBinding()] param([string]$Name); if (` + hidden + `) { return }; Microsoft.PowerShell.Core\Get-Command @PSBoundParameters }; `
		}
		// Execute the returned launcher's inner command in this PowerShell.
		// Starting another process would discard the fallback command overrides.
		script, ok := strings.CutPrefix(command, `powershell -NoP "`)
		if !ok || !strings.HasSuffix(script, `"`) {
			t.Fatalf("unexpected PowerShell launcher: %s", command)
		}
		script = strings.TrimSuffix(script, `"`)
		if withoutRuntimeInformation {
			// Model a .NET Framework installation without OSArchitecture. An
			// unavailable static property on System.Object returns null in 5.1.
			script = strings.Replace(script, "|iex", `|ForEach-Object { $_.Replace('[System.Runtime.InteropServices.RuntimeInformation]', '[System.Object]') }|iex`, 1)
		}
		cmd := exec.CommandContext(ctx, shell, "-NoProfile", "-NonInteractive", "-Command", "[Console]::OutputEncoding = [System.Text.UTF8Encoding]::new(); "+customPrefix+prefix+script+`; Write-Output ("restored-lang=" + $env:AGENTERM_LANG)`)
		// CI runs under PowerShell 7. Let Windows PowerShell construct its own
		// module path instead of trying to load the inherited PowerShell 7 modules.
		for _, value := range os.Environ() {
			if !strings.HasPrefix(strings.ToUpper(value), "PSMODULEPATH=") {
				cmd.Env = append(cmd.Env, value)
			}
		}
		cmd.Env = append(cmd.Env, "APPDATA="+filepath.Join(root, "roaming"), "AGENTERM_LANG=zh-CN")
		cmd.Stdin = strings.NewReader(input)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	run := func() (string, error) { return runWithInput("") }
	if out, err := run(); err != nil || !strings.Contains(out, "正在下载客户端") ||
		!strings.Contains(out, "arg=-token token="+issued["client_token"].(string)) || strings.Contains(out, "选择授权方式") {
		t.Fatalf("first run: %v\n%s", err, out)
	}
	cache := filepath.Join(root, "roaming")
	if _, err := os.Stat(cache); !os.IsNotExist(err) {
		t.Fatalf("bootstrap should not create a persistent install: %v", err)
	}
	cached := filepath.Join(cache, "Agenterm", "cli", fmt.Sprintf("agenterm-cli-%x.exe", sha256.Sum256(client)))
	if err := os.MkdirAll(filepath.Dir(cached), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cached, client, 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := run(); err != nil || !strings.Contains(out, "本地客户端校验通过，跳过下载") {
		t.Fatalf("reuse: %v\n%s", err, out)
	}
	downloads := func() int32 { return archiveRequests.Load() + zipRequests.Load() + rawRequests.Load() }
	if downloads() != 1 {
		t.Fatalf("cache not reused: downloads=%d", downloads())
	}
	customPrefix = "$env:AGENTERM_LANG = 'en'; $env:AGENTERM_TEST_CLIENT_VERSION = '0.20.12'; "
	if out, err := run(); err == nil || !strings.Contains(out, "0.20.17 or newer is required") || strings.Contains(out, "arg=-token") {
		t.Fatalf("old client must not receive any credentials: %v\n%s", err, out)
	}
	customPrefix = `[Threading.Thread]::CurrentThread.CurrentUICulture = 'en-US'; [Threading.Thread]::CurrentThread.CurrentCulture = 'zh-CN'; $env:AGENTERM_LANG = 'auto'; `
	if out, err := run(); err != nil || !strings.Contains(out, "lang=en") || !strings.Contains(out, "restored-lang=auto") {
		t.Fatalf("display language differs from regional format: %v\n%s", err, out)
	}
	customPrefix = `[Threading.Thread]::CurrentThread.CurrentUICulture = 'en-US'; $env:AGENTERM_LANG = 'zh-CN'; `
	if out, err := run(); err != nil || !strings.Contains(out, "lang=zh-CN") || !strings.Contains(out, "restored-lang=zh-CN") {
		t.Fatalf("explicit language override: %v\n%s", err, out)
	}
	customPrefix = ""
	customPrefix = `$env:AGENTERM_TEST_CLIENT_EXIT = '7'; `
	if out, err := run(); err == nil {
		t.Fatalf("client failure returned success: %s", out)
	} else if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 7 {
		t.Fatalf("client exit code not propagated: %v\n%s", err, out)
	}
	customPrefix = ""
	if err := os.WriteFile(cached, []byte("corrupted"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := run(); err != nil || !strings.Contains(out, "正在下载客户端") || downloads() != 2 {
		t.Fatalf("corrupt cache: %v\n%s", err, out)
	}
	withoutRuntimeInformation = true
	if out, err := run(); err != nil || !strings.Contains(out, "arg=-token token="+issued["client_token"].(string)) {
		t.Fatalf("installer requires unavailable RuntimeInformation API: %v\n%s", err, out)
	}
	withoutRuntimeInformation = false
	forcedFormat = "raw"
	for _, tc := range []struct {
		name, process, native, want string
	}{
		{"native-amd64", "AMD64", "", "amd64"},
		{"native-arm64", "ARM64", "", "arm64"},
		{"wow64-amd64", "x86", "AMD64", "amd64"},
		{"wow64-arm64", "x86", "ARM64", "arm64"},
		{"amd64-on-arm64", "AMD64", "ARM64", "arm64"},
		{"case-insensitive", "amd64", "", "amd64"},
		{"unsupported-x86", "x86", "", ""},
		{"unsupported-native", "AMD64", "unknown", ""},
		{"missing-architecture", "", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// The fixture executable is native to the test host in both archives;
			// these cases exercise installer selection, not ARM64 emulation.
			customPrefix = fmt.Sprintf("$env:PROCESSOR_ARCHITECTURE = '%s'; $env:PROCESSOR_ARCHITEW6432 = '%s'; $env:AGENTERM_LANG = 'en'; ", tc.process, tc.native)
			if err := os.WriteFile(cached, []byte("corrupted"), 0600); err != nil {
				t.Fatal(err)
			}
			lastDownload.Store("")
			before := manifestRequests.Load()
			out, err := run()
			if tc.want == "" {
				if err == nil || !strings.Contains(out, "Unsupported architecture") || manifestRequests.Load() != before || strings.Contains(out, "arg=-token") {
					t.Fatalf("unsupported architecture must fail before download: %v\n%s", err, out)
				}
				return
			}
			if err != nil || !strings.HasSuffix(lastDownload.Load().(string), "/agenterm-client-cli-windows-"+tc.want+".exe") || !strings.Contains(out, "arg=-token token="+issued["client_token"].(string)) {
				t.Fatalf("expected %s download, got %s: %v\n%s", tc.want, lastDownload.Load(), err, out)
			}
		})
	}
	customPrefix = ""
	for _, choice := range []struct {
		format string
		count  *atomic.Int32
	}{{"zip", &zipRequests}, {"raw", &rawRequests}} {
		forcedFormat = choice.format
		before := choice.count.Load()
		if err := os.WriteFile(cached, []byte("corrupted"), 0600); err != nil {
			t.Fatal(err)
		}
		if out, err := run(); err != nil || !strings.Contains(out, "arg=-token token="+issued["client_token"].(string)) || choice.count.Load() != before+1 {
			t.Fatalf("%s fallback failed: %v %s", choice.format, err, out)
		}
	}
	forcedFormat = ""
	state.mu.Lock()
	state.clientOwners[state.tokens[issued["client_token"].(string)]].expires = time.Now().Add(-time.Second)
	state.mu.Unlock()
	state.mu.Lock()
	state.cleanupTokensLocked(time.Now())
	state.mu.Unlock()
	token, err := protocol.Decode(issued["client_token"].(string))
	if err != nil {
		t.Fatal(err)
	}
	response := httptest.NewRecorder()
	state.testFrontend().installWrapper(installerTestTag).ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/c/"+token.Secret+".ps1", nil))
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("expired installer status: %d", response.Code)
	}
	if out, err := run(); strings.Contains(out, "arg=-token") || strings.Contains(out, "连接进度") {
		t.Fatalf("expired token should reject installer: %v\n%s", err, out)
	}
}
