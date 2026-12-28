package service

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"agenterm/internal/protocol"
	"context"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestCreateClientInvitationTimeout(t *testing.T) {
	for _, tc := range []struct {
		name string
		args map[string]any
		want time.Duration
	}{
		{"default", map[string]any{}, 15 * time.Minute},
		{"default multi-device", map[string]any{"multi_device": true}, 15 * time.Minute},
		{"custom", map[string]any{"timeout_seconds": 60}, time.Minute},
		{"custom multi-device", map[string]any{"timeout_seconds": 120, "multi_device": true}, 2 * time.Minute},
		{"longer than default", map[string]any{"timeout_seconds": 1200}, 20 * time.Minute},
		{"minimum", map[string]any{"timeout_seconds": 1}, time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newMultiHarness(t, 0)
			before := time.Now()
			created := h.call(t, "admin-test", "create_client", tc.args, false).(map[string]any)
			after := time.Now()
			token := deviceTokenFromControl(created["control_token"].(string))
			h.s.mu.Lock()
			ownerExpiry := h.s.clientOwners[h.s.tokens[token]].expires
			h.s.mu.Unlock()
			if ownerExpiry.Before(before.Add(tc.want)) || ownerExpiry.After(after.Add(tc.want)) {
				t.Fatalf("token expiry %s, want lifetime %s", ownerExpiry, tc.want)
			}
			expires := displayDeadline(t, created["display_text"].(string))
			if !expires.Equal(ownerExpiry.Truncate(time.Second)) {
				t.Fatalf("invitation deadline %v differs from runtime expiry %v", expires, ownerExpiry)
			}
			if !strings.Contains(created["display_text"].(string), fmt.Sprintf("Invitation validity: %d seconds", int64(tc.want/time.Second))) {
				t.Fatalf("display does not show configured lifetime and deadline: %v", created["display_text"])
			}
			// A pending credential is usable until its deadline.
			h.s.mu.Lock()
			h.s.cleanupTokensLocked(ownerExpiry.Add(-time.Nanosecond))
			_, retained := h.s.tokens[token]
			h.s.cleanupTokensLocked(ownerExpiry)
			remaining := len(h.s.shortCodes) + len(h.s.tokens) + len(h.s.clientOwners)
			h.s.mu.Unlock()
			if !retained || remaining != 0 {
				t.Fatalf("expiry cleanup: retained before=%v remaining at deadline=%d", retained, remaining)
			}
			if !isMulti(tc.args) {
				code := displayShortCode(t, created["display_text"].(string))
				for i, suffix := range []string{"", ".sh", ".cmd", ".ps1"} {
					w := httptest.NewRecorder()
					r := httptest.NewRequest(http.MethodGet, "/c/"+code+suffix, nil)
					// Check expiration independently of the per-address guessing limit.
					r.RemoteAddr = fmt.Sprintf("192.0.2.%d:1234", i+1)
					h.s.installWrapper(installerTestTag).ServeHTTP(w, r)
					if w.Code != http.StatusUnauthorized {
						t.Fatalf("expired installer %q: HTTP %d", suffix, w.Code)
					}
				}
			}
		})
	}
}

func isMulti(args map[string]any) bool { value, _ := args["multi_device"].(bool); return value }

func TestCreateClientRejectsInvalidTimeout(t *testing.T) {
	h := newMultiHarness(t, 0)
	for _, value := range []any{0, -1, 1.5, "60", maxInvitationTimeoutSeconds + 1} {
		h.call(t, "admin-test", "create_client", map[string]any{"timeout_seconds": value}, true)
	}
	h.s.mu.Lock()
	defer h.s.mu.Unlock()
	if len(h.s.tokens)+len(h.s.shortCodes)+len(h.s.clientOwners) != 0 {
		t.Fatal("invalid timeout created credentials")
	}
}

func TestCreateClientTimeoutSchema(t *testing.T) {
	h := newMultiHarness(t, 0)
	checkCreateClientTimeoutSchema(t, connectMCPClient(t, h, "admin-test"), "900")
}

func checkCreateClientTimeoutSchema(t *testing.T, admin *mcp.ClientSession, wantDefault string) {
	t.Helper()
	listed, err := admin.ListTools(context.Background(), &mcp.ListToolsParams{})
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range listed.Tools {
		if tool.Name != "create_client" {
			continue
		}
		data, _ := json.Marshal(tool.InputSchema)
		var schema struct {
			Required   []string
			Properties map[string]struct {
				Type, Description string
				Default           json.RawMessage
				Enum              []string
				Minimum, Maximum  int64
			}
		}
		if err := json.Unmarshal(data, &schema); err != nil {
			t.Fatal(err)
		}
		timeout := schema.Properties["timeout_seconds"]
		if timeout.Type != "integer" || !strings.Contains(timeout.Description, wantDefault) || string(timeout.Default) != wantDefault || timeout.Minimum != 1 || timeout.Maximum != maxInvitationTimeoutSeconds {
			t.Fatalf("incorrect timeout schema: %s", data)
		}
		mode := schema.Properties["connection_mode"]
		if mode.Type != "string" || mode.Description == "" || string(mode.Default) != `""` ||
			!slices.Equal(mode.Enum, []string{"", "temporary"}) {
			t.Fatalf("incorrect connection mode schema: %s", data)
		}
		multiDevice := schema.Properties["multi_device"]
		if multiDevice.Type != "boolean" || multiDevice.Description == "" || string(multiDevice.Default) != "false" {
			t.Fatalf("incorrect multi-device schema: %s", data)
		}
		for _, required := range schema.Required {
			if required == "timeout_seconds" || required == "multi_device" || required == "connection_mode" {
				t.Fatalf("%s must be optional", required)
			}
		}
		return
	}
	t.Fatal("create_client tool missing")
}

func TestCreateClientWithMoreThanThousandTokens(t *testing.T) {
	s := &runtimeState{enableShortCode: true, clientURL: "wss://example.com/agenterm/client", tokens: make(map[string]string)}
	for i := 0; i < 1000; i++ {
		s.tokens[fmt.Sprintf("existing-%d", i)] = "secret"
	}
	if _, err := s.createClient(""); err != nil {
		t.Fatalf("creating a client with 1000 existing tokens failed: %v", err)
	}
	if got := len(s.tokens); got != 1001 {
		t.Fatalf("got %d tokens, want 1001", got)
	}
}

func TestCreateClientDisplayText(t *testing.T) {
	t.Setenv("AGENTERM_LANG", "zh-CN")
	s := &runtimeState{enableShortCode: true, adminKey: "admin-test", clientURL: "wss://example.com/agenterm/client"}
	server := httptest.NewServer(s.routes(installerTestTag, nil))
	defer server.Close()
	h := &multiHarness{s: s, ts: server}
	result := h.call(t, "admin-test", "create_client", map[string]any{}, false).(map[string]any)
	display := result["display_text"].(string)
	token := deviceTokenFromControl(result["control_token"].(string))
	code := displayShortCode(t, display)
	if !regexp.MustCompile(`^[a-z0-9]{6}$`).MatchString(code) {
		t.Fatalf("invalid invitation code: %q", code)
	}
	tokenBlock := "Connection token / short code ( " + code + " ):\n```\n" + token + "\n```"
	for _, part := range []string{"How to connect:\n1.", "\n2.", "\n3.", "If Agenterm is already installed,"} {
		if !strings.Contains(display, part) {
			t.Fatalf("display missing %q: %s", part, display)
		}
	}
	if !strings.HasSuffix(display, "Invitation validity: 900 seconds (expires at "+displayDeadline(t, display).Format(time.DateTime)+" UTC).") {
		t.Fatalf("unexpected validity footer: %s", display)
	}
	sections := strings.Split(display, "\n\n")
	commands := installCommands(token, code)
	if len(sections) != 8 || sections[0] != "Windows one-click connection command (PowerShell):\n```\n"+commands.PowerShell+"\n```" ||
		sections[1] != "Windows one-click connection command (CMD):\n```\n"+commands.CMD+"\n```" ||
		sections[2] != "macOS / Linux one-click connection command:\n```\n"+commands.Shell+"\n```" || sections[3] != tokenBlock ||
		sections[4] != "Browser invitation link:\nAgenterm invites you to a remote assistance session (open the invitation link in a computer browser): "+browserInvitationURL(token, code) {
		t.Fatalf("incorrect connection instructions order or line breaks: %s", display)
	}
	if strings.ContainsAny(display, "*\r\x1b") || strings.Contains(display, "%!") || strings.Contains(display, "Multi-device mode:") {
		t.Fatalf("unexpected formatting or multi-device notice: %s", display)
	}
	decoded, _ := protocol.Decode(token)
	for suffix, command := range map[string]string{".sh": commands.Shell, ".cmd": commands.CMD, ".ps1": commands.PowerShell} {
		if !strings.Contains(command, "https://example.com/agenterm/c/"+code+suffix) || strings.Contains(command, decoded.Secret) || strings.Contains(command, "Agenterm_") || strings.Contains(command, "/downloads/") {
			t.Fatalf("invalid %s command in display: %s", suffix, command)
		}
	}
}

func TestInstallCommandsForPublicHost(t *testing.T) {
	s := &runtimeState{clientURL: "wss://agenterm.net/client"}
	result, err := s.createClient("")
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := protocol.Decode(result["client_token"].(string))
	if err != nil {
		t.Fatal(err)
	}
	base := "https://agenterm.net/c/" + decoded.Secret
	commands := installCommands(result["client_token"].(string), "")
	if want := "irm " + base + ".ps1|iex"; commands.PowerShell != want {
		t.Fatalf("PowerShell command = %q, want %q", commands.PowerShell, want)
	}
	shell, windows := commands.Shell, commands.CMD
	if want := "curl -fL " + base + ".sh|sh"; shell != want {
		t.Fatalf("shell command = %q, want %q", shell, want)
	}
	if !strings.Contains(windows, `curl.exe -q -gfL --url "`+base+`.cmd"`) || strings.ContainsAny(windows, "|\r\n") || strings.Contains(strings.ToLower(windows), "powershell") {
		t.Fatalf("unexpected Windows CMD launcher: %q", windows)
	}

}

func TestCreateClientDisplayLocalesAndModes(t *testing.T) {
	for _, lang := range []string{"zh-CN", "en"} {
		for _, multi := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/multi=%t", lang, multi), func(t *testing.T) {
				t.Setenv("AGENTERM_LANG", lang)
				h := newMultiHarness(t, 0)
				admin := connectMCPClient(t, h, "admin-test")
				result, err := admin.CallTool(context.Background(), &mcp.CallToolParams{Name: "create_client", Arguments: map[string]any{"multi_device": multi, "timeout_seconds": 120}})
				if err != nil || result.IsError {
					t.Fatalf("create_client: %v %v", result, err)
				}
				display, control := readInvitation(t, result)
				token := deviceTokenFromControl(control)
				link := displayInvitationLink(t, display)
				var code string
				if multi {
					if link != browserInvitationURL(token, "") || strings.Contains(display, "short code ( ") || strings.Contains(display, "or short code above") {
						t.Fatal("multi-device output includes a short code")
					}
				} else {
					code = displayShortCode(t, display)
					expected := "Connection token / short code ( " + code + " ):\n```\n" + token + "\n```\n\nBrowser invitation link:\nAgenterm invites you to a remote assistance session (open the invitation link in a computer browser): " + browserInvitationURL(token, code)
					if !strings.Contains(display, expected) {
						t.Fatal("short code is not directly after the token")
					}
					if !strings.Contains(display, "open the browser invitation link above or run one command that matches your terminal.") || !strings.Contains(display, "enter the connection token or short code above.") {
						t.Fatal("short-code connection instructions are missing")
					}
					if strings.Contains(display, "Client connection address (single use") {
						t.Fatal("obsolete short-code URL section remains in display text")
					}
				}
				commands := installCommands(token, code)
				if !strings.HasPrefix(display, "Windows one-click connection command (PowerShell):\n```\n"+commands.PowerShell+"\n```\n\nWindows one-click connection command (CMD):\n```\n"+commands.CMD+"\n```\n\n") || !strings.Contains(display, "How to connect:\n1.") || !strings.Contains(display, "Invitation validity: 120 seconds") || strings.ContainsAny(display, "*\r\x1b") || strings.Contains(display, "%!") {
					t.Fatalf("invalid English connection instructions: %s", display)
				}
				sections := strings.Split(display, "\n\n")
				if (!multi && len(sections) != 8) || (multi && (len(sections) != 9 || !strings.HasPrefix(sections[8], "Multi-device mode:"))) || strings.Contains(display, "Multi-device mode:") != multi {
					t.Fatalf("incorrect multi-device notice: %s", display)
				}
			})
		}
	}
}

func TestManagementCreatesAndUsesClient(t *testing.T) {
	s := &runtimeState{enableShortCode: true, adminKey: "admin-test", tokens: map[string]string{}, clients: map[string]*client{}}
	mux := http.NewServeMux()
	mux.HandleFunc("/agenterm/mcp", s.mcp)
	ts := httptest.NewServer(mux)
	defer ts.Close()
	s.clientURL = "ws" + ts.URL[4:] + "/agenterm/client"
	call := func(auth, name, args string) (int, map[string]any) {
		t.Helper()
		body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"` + name + `","arguments":` + args + `}}`
		req, _ := http.NewRequest("POST", ts.URL+"/agenterm/mcp", bytes.NewBufferString(body))
		setMCPHeaders(req)
		req.Header.Set("Authorization", "Bearer "+auth)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		if res.StatusCode != 200 {
			return res.StatusCode, nil
		}
		var payload struct {
			Result mcp.CallToolResult `json:"result"`
		}
		if err := json.NewDecoder(res.Body).Decode(&payload); err != nil {
			t.Fatal(err)
		}
		value, err := decodeToolResult(name, &payload.Result)
		if err != nil {
			t.Fatal(err)
		}
		result := value.(map[string]any)
		result["isError"] = payload.Result.IsError
		return res.StatusCode, result
	}
	if status, _ := call("wrong", "create_client", `{}`); status != 401 {
		t.Fatalf("unauthorized: %d", status)
	}
	_, created := call("admin-test", "create_client", `{}`)
	if created["isError"] != false {
		t.Fatalf("create: %v", created)
	}
	control := created["control_token"].(string)
	status, denied := call(control, "create_client", `{}`)
	if status != http.StatusBadRequest {
		t.Fatalf("client may create: status=%d %v", status, denied)
	}
	_, missing := call("admin-test", "list_client", `{}`)
	if missing["isError"] != true {
		t.Fatalf("missing client accepted: %v", missing)
	}
	args, _ := json.Marshal(map[string]any{"control_token": control})
	_, waited := call("admin-test", "list_client", string(args))
	if len(waited["clients"].([]any)) != 0 {
		t.Fatalf("wait: %v", waited)
	}
	_, old := call(control, "list_client", `{}`)
	if len(old["clients"].([]any)) != 0 {
		t.Fatalf("client token compatibility: %v", old)
	}
}

func TestManagementAuthenticationModes(t *testing.T) {
	for i := 0; i < 100; i++ {
		key := randomManagementKey()
		if len(key) != 10 {
			t.Fatalf("key length: %q", key)
		}
		for _, c := range key {
			if !(c >= 'a' && c <= 'z') && !(c >= '0' && c <= '9') {
				t.Fatalf("invalid key: %q", key)
			}
		}
	}
	for _, tc := range []struct {
		name       string
		noPassword bool
		header     string
		want       int
	}{
		{"password required", false, "", 401},
		{"anonymous management", true, "", 200},
		{"invalid credential", true, "Bearer invalid", 401},
		{"explicit management key", false, "Bearer test-key", 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &runtimeState{enableShortCode: true, adminKey: "test-key", noPassword: tc.noPassword}
			req := httptest.NewRequest("POST", "/agenterm/mcp", bytes.NewBufferString(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
			setMCPHeaders(req)
			if tc.header != "" {
				req.Header.Set("Authorization", tc.header)
			}
			rr := httptest.NewRecorder()
			s.mcp(rr, req)
			if rr.Code != tc.want {
				t.Fatalf("status %d: %s", rr.Code, rr.Body.String())
			}
			if tc.want == 200 && !bytes.Contains(rr.Body.Bytes(), []byte(`"create_client"`)) {
				t.Fatalf("management tool missing: %s", rr.Body.String())
			}
		})
	}
}

func TestCreateClientMCPWithShortCodesDisabled(t *testing.T) {
	h := newMultiHarness(t, 0)
	h.s.enableShortCode = false
	admin := connectMCPClient(t, h, "admin-test")
	result, err := admin.CallTool(context.Background(), &mcp.CallToolParams{Name: "create_client", Arguments: map[string]any{}})
	if err != nil || result.IsError {
		t.Fatalf("create_client: %v %v", result, err)
	}
	display, control := readInvitation(t, result)
	token := deviceTokenFromControl(control)
	if displayInvitationLink(t, display) != browserInvitationURL(token, "") || strings.Contains(display, "short code ( ") {
		t.Fatal("invalid invitation with short codes disabled")
	}
}
