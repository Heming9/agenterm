package service

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestSessionEOFKeepsWindowsOutputReadable(t *testing.T) {
	h := newMultiHarness(t, 0)
	token := h.create(t, false)
	connectExecutionClient(t, h, token)
	start := h.call(t, token, "execute_command", map[string]any{"setup": map[string]any{"session_id": random()}, "wait_ms": 0,
		"command": "sort.exe\necho after-eof",
	}, false).(map[string]any)
	id := start["session_id"].(string)
	h.call(t, token, "session_control", map[string]any{"action": "interrupt", "session_id": id}, true)
	h.call(t, token, "session_control", map[string]any{"action": "input", "session_id": id, "input": "beta\r\nalpha\r\n"}, false)
	if out := h.call(t, token, "session_control", map[string]any{"action": "eof", "session_id": id}, false).(map[string]any); out["ok"] != true {
		t.Fatal(out)
	}
	var cursor float64
	var output strings.Builder
	for {
		r := h.call(t, token, "session_read", map[string]any{"session_id": id, "cursor": cursor, "wait_ms": 1000, "max_bytes": 16}, false).(map[string]any)
		cursor = r["next_cursor"].(float64)
		output.WriteString(r["output"].(string))
		if r["status"] == "closed" && r["has_more"] == false {
			if r["exit_code"] != float64(0) || !strings.Contains(output.String(), "alpha\r\nbeta") || !strings.Contains(output.String(), "after-eof") {
				t.Fatalf("EOF closed output or canceled execution: %v output=%q", r, output.String())
			}
			break
		}
	}
}

func TestSessionWindowsShellSelection(t *testing.T) {
	h := newMultiHarness(t, 0)
	token := h.create(t, false)
	connectExecutionClient(t, h, token)
	session := connectMCPClient(t, h, token)
	parent := t.TempDir()
	dir := filepath.Join(parent, "中文 folder")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	clients := h.call(t, token, "list_client", nil, false).(map[string]any)["clients"].([]any)
	info := clients[0].(map[string]any)["client_info"].(map[string]any)
	hasPS := slices.Contains(info["supported_shells"].([]any), "powershell")
	if info["default_shell"] != "cmd" {
		t.Fatalf("unexpected Windows default: %v", info)
	}
	ids := []string{"batch"}
	t.Cleanup(func() {
		for _, id := range ids {
			h.call(t, token, "session_control", map[string]any{"action": "stop", "session_id": id}, false)
		}
	})
	first, failed := callExecution(t, session, map[string]any{
		"setup":   map[string]any{"shell": "cmd", "session_id": "batch", "cwd": parent, "env": map[string]string{"AGENTERM_TEST_DIR": "中文 folder"}},
		"command": "cd /d \"%AGENTERM_TEST_DIR%\"\nset \"AGENTERM_TEST_SHELL=你好\"\nexit /b 7",
	})
	if !failed || first.Status != "idle" || first.ExitCode == nil || *first.ExitCode != 7 {
		t.Fatalf("batch exit status: %+v", first)
	}
	if hasPS {
		ps, failed := callExecution(t, session, map[string]any{
			"setup":   map[string]any{"shell": "powershell", "session_id": "ps"},
			"command": "$env:AGENTERM_TEST_SHELL='separate'; Write-Output $env:AGENTERM_TEST_SHELL",
		})
		if failed || ps.Status != "idle" || strings.TrimSpace(ps.Output) != "separate" {
			t.Fatalf("PowerShell session: %+v", ps)
		}
		ids = append(ids, "ps")
	} else {
		h.call(t, token, "execute_command", map[string]any{
			"setup":   map[string]any{"shell": "powershell", "session_id": "ps"},
			"command": "echo never",
		}, true)
	}
	reused, failed := callExecution(t, session, map[string]any{
		"session_id": "batch", "command": "echo %AGENTERM_TEST_SHELL%\ncd\nexit /b 0",
	})
	if failed || reused.Status != "idle" || !strings.Contains(reused.Output, "你好") || !executionOutputHasDirectory(reused.Output, dir) {
		t.Fatalf("CMD lost its environment or working directory: %+v", reused)
	}
	items := h.call(t, token, "session_list", nil, false).(map[string]any)["sessions"].([]any)
	shells := map[string]string{}
	for _, item := range items {
		entry := item.(map[string]any)
		shells[entry["session_id"].(string)] = entry["shell"].(string)
	}
	if shells["batch"] != "cmd" || len(shells) != len(ids) || (hasPS && shells["ps"] != "powershell") {
		t.Fatalf("unexpected session shells: %v", shells)
	}
}
