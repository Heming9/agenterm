package service

import (
	"agenterm/internal/protocol"
	terminal "agenterm/internal/terminalapi"
	"agenterm/internal/version"
	"context"
	"encoding/base64"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestClientListOmitsStatusAndPreservesHeartbeatLatency(t *testing.T) {
	h := newMultiHarness(t, 0)
	token := h.create(t, true)
	ws, id := h.connect(t, token, "measured device")
	_, unmeasuredID := h.connect(t, token, "unmeasured device")
	check := func() {
		t.Helper()
		for _, wait := range []int{0, 20000} {
			out := h.call(t, token, "list_client", map[string]any{"wait_ms": wait}, false).(map[string]any)
			clients := out["clients"].([]any)
			if len(clients) != 2 {
				t.Fatalf("expected two clients: %v", out)
			}
			if len(out) != 1 || out["status"] != nil {
				t.Fatalf("wait status changed: %v", out)
			}
			for _, entry := range clients {
				info := entry.(map[string]any)
				switch info["client_id"] {
				case id, unmeasuredID:
				default:
					t.Fatalf("unexpected client: %v", info)
				}
				if _, exists := info["status"]; exists {
					t.Fatalf("redundant device status: %v", info)
				}
			}
		}
	}
	// Neither peer reads Ping frames yet, so no RTT has been measured.
	check()
	respond := ws.PingHandler()
	ws.SetPingHandler(func(payload string) error {
		time.Sleep(10 * time.Millisecond)
		return respond(payload)
	})
	if err := ws.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	var message protocol.Message
	if err := ws.ReadJSON(&message); err != nil {
		t.Fatal(err)
	}
	if message.Type != "latency" || message.LatencyMS < 10 {
		t.Fatalf("unexpected heartbeat measurement: %+v", message)
	}
	check()
}

func TestExecutionShellAvailableBeforeFirstCommand(t *testing.T) {
	h := newMultiHarness(t, 0)
	token := h.create(t, false)
	connectExecutionClient(t, h, token)
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	hostname, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	binary, err := rustClientBinary()
	if err != nil {
		t.Fatal(err)
	}
	versionCommand := exec.Command(binary, "-version")
	versionCommand.Env = append(os.Environ(), "AGENTERM_SKIP_LINK_REGISTRATION=1")
	reportedVersion, err := versionCommand.Output()
	if err != nil {
		t.Fatal(err)
	}
	clientVersion := strings.TrimSpace(string(reportedVersion))
	for _, wait := range []int{0, 20000} {
		out := h.call(t, token, "list_client", map[string]any{"wait_ms": wait}, false).(map[string]any)
		clients := out["clients"].([]any)
		if len(clients) != 1 {
			t.Fatalf("expected one client: %v", out)
		}
		entry := clients[0].(map[string]any)
		info := entry["client_info"].(map[string]any)
		supported, ok := info["supported_shells"].([]any)
		if !ok || info["shell"] != nil {
			t.Fatalf("unexpected shell metadata: %v", info)
		}
		if runtime.GOOS == "windows" {
			if info["default_shell"] != "powershell" || !slices.Contains(supported, "cmd") || !slices.Contains(supported, "powershell") {
				t.Fatalf("unexpected Windows shells: %v", info)
			}
		} else if info["default_shell"] != "sh" || len(supported) != 0 {
			t.Fatalf("expected only SHELL=/bin/sh from the test environment: %v", info)
		}
		if info["hostname"] != hostname || info["platform"] != runtime.GOOS || info["arch"] != runtime.GOARCH || info["default_cwd"] != cwd {
			t.Fatalf("reported environment differs from client: %v", info)
		}
		if info["client_version"] != clientVersion {
			t.Fatalf("reported client version: %v, want %q", info, clientVersion)
		}
		if entry["client_id"] == "" || entry["connected_at"] == "" {
			t.Fatalf("missing connection metadata: %v", entry)
		}
		for _, field := range []string{"hostname", "platform", "arch", "default_shell", "supported_shells", "default_cwd", "client_version"} {
			if _, exists := entry[field]; exists {
				t.Fatalf("environment field %s outside client_info", field)
			}
		}
	}
	// The shell is available without running any discovery command remotely.
	session := connectMCPClient(t, h, token)
	result, isError := callExecution(t, session, map[string]any{"command": "echo shell-ready"})
	if isError || !strings.Contains(result.Output, "shell-ready") {
		t.Fatalf("first command failed: %+v", result)
	}
}

func TestExecutionShellMetadataThroughMCP(t *testing.T) {
	for _, tc := range []struct {
		name, platform, shell, supported, wantDefault string
		wantSupported                                 []any
	}{
		{"Windows", "windows", "powershell", "cmd, powershell,cmd,unknown", "powershell", []any{"cmd", "powershell"}},
		{"CMD only", "windows", "cmd", "cmd", "cmd", []any{"cmd"}},
		{"Unix", "darwin", "zsh", "cmd,powershell", "zsh", []any{}},
		{"no selection", "linux", "bash", "", "bash", []any{}},
		{"unknown", "windows", "bad name", "invalid", "", []any{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newMultiHarness(t, 0)
			token := h.create(t, false)
			decoded, _ := protocol.Decode(token)
			ws, _, err := websocket.DefaultDialer.Dial(decoded.ConnectionURL(), http.Header{
				"Authorization": {"Bearer " + decoded.Secret}, version.Header: {version.Protocol},
				protocol.PlatformHeader: {tc.platform}, protocol.DefaultShellHeader: {tc.shell},
				protocol.SupportedShellsHeader: {tc.supported}, protocol.ClientAPIHeader: {terminal.APIVersion},
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { ws.Close() })
			out := h.call(t, "admin-test", "list_client", map[string]any{"control_token": token, "wait_ms": 20000}, false).(map[string]any)
			clients := out["clients"].([]any)
			if len(clients) != 1 {
				t.Fatal(out)
			}
			info := clients[0].(map[string]any)["client_info"].(map[string]any)
			supported, ok := info["supported_shells"].([]any)
			if !ok || !slices.Equal(supported, tc.wantSupported) || info["default_shell"] != tc.wantDefault || info["shell"] != nil {
				t.Fatalf("unexpected shell metadata: %v", info)
			}

			go serveAPI(wrapTestDevice(ws), testAPI{execute: func(_ context.Context, r terminal.ExecuteRequest) (terminal.Output, error) {
				return terminal.Output{Status: "closed", CommandID: "cmd1", Output: r.Setup.Shell, ExitCode: new(0)}, nil
			}})
			for _, shell := range []string{"cmd", "powershell"} {
				allowed := slices.Contains(tc.wantSupported, any(shell))
				result := h.call(t, token, "execute_command", map[string]any{"command": "echo hi", "setup": map[string]any{"shell": shell}}, !allowed)
				if allowed && result.(map[string]any)["output"] != shell {
					t.Fatalf("shell lost in transit: %v", result)
				}
			}
		})
	}
}

func TestClientDefaultCwdMetadataThroughMCP(t *testing.T) {
	peerVersion := "1.2.3"
	for _, tc := range []struct{ name, value, want string }{
		{"unicode and spaces", `C:\用户\working directory`, `C:\用户\working directory`},
		{"long path", "/" + strings.Repeat("working/", 40), "/" + strings.Repeat("working/", 40)},
		{"control characters", "/work\ninvalid", ""},
		{"invalid UTF-8", "\xff", ""},
		{"oversized", strings.Repeat("w", 4097), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newMultiHarness(t, 0)
			token := h.create(t, false)
			decoded, _ := protocol.Decode(token)
			ws, _, err := websocket.DefaultDialer.Dial(decoded.ConnectionURL(), http.Header{
				"Authorization": {"Bearer " + decoded.Secret}, version.Header: {version.Protocol}, version.ReleaseHeader: {peerVersion},
				protocol.ArchHeader:       {"arm64"},
				protocol.DefaultCwdHeader: {base64.RawURLEncoding.EncodeToString([]byte(tc.value))},
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { ws.Close() })
			out := h.call(t, token, "list_client", map[string]any{}, false).(map[string]any)
			clients := out["clients"].([]any)
			if len(clients) != 1 {
				t.Fatalf("expected one client: %v", out)
			}
			info := clients[0].(map[string]any)["client_info"].(map[string]any)
			if info["arch"] != "arm64" || info["default_cwd"] != tc.want || info["client_version"] != peerVersion {
				t.Fatalf("client environment: %v, want cwd %q", info, tc.want)
			}
		})
	}
}
