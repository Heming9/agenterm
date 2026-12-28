package service

import (
	"agenterm/internal/protocol"
	"agenterm/internal/version"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestHTTPErrorHeaders(t *testing.T) {
	h := newMultiHarness(t, 0)
	token := h.create(t, false)
	decoded, err := protocol.Decode(token)
	if err != nil {
		t.Fatal(err)
	}
	for _, check := range []struct {
		method, path, version string
		status                int
		code, allow           string
	}{
		{"HEAD", "/c/aaaaaa", "", 401, protocol.InvalidInvitation, ""},
		{"GET", "/client", "", 401, protocol.Unauthorized, ""},
		{"HEAD", "/c/" + decoded.Secret, "99.0.0", 426, protocol.ClientVersionIncompatible, ""},
		{"POST", "/c/" + decoded.Secret, "99.0.0", 426, protocol.ClientVersionIncompatible, ""},
		{"PUT", "/c/aaaaaa", "", 405, protocol.MethodNotAllowed, "GET, HEAD, POST"},
		{"POST", "/p2p/downloads/unavailable", "", 405, protocol.MethodNotAllowed, "GET, HEAD"},
	} {
		r, err := http.NewRequest(check.method, h.ts.URL+"/agenterm"+check.path, nil)
		if err != nil {
			t.Fatal(err)
		}
		if check.version != "" {
			r.Header.Set(version.Header, check.version)
		}
		response, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		response.Body.Close()
		if response.StatusCode != check.status || response.Header.Get(protocol.ErrorCodeHeader) != check.code ||
			response.Header.Get("Cache-Control") != "no-store" || response.Header.Get("Allow") != check.allow {
			t.Fatalf("%s %s: status=%d headers=%v", check.method, check.code, response.StatusCode, response.Header)
		}
		if check.status == 401 && response.Header.Get("WWW-Authenticate") == "" {
			t.Fatal("401 lacks a challenge")
		}
		if check.status == 426 && response.Header.Get(version.Header) != version.Protocol {
			t.Fatal("426 lacks the accepted client protocol version")
		}
	}

	w := httptest.NewRecorder()
	writeControlError(w, authControlError(http.StatusTooManyRequests, &authWaitError{wait: 2100 * time.Millisecond}))
	if w.Header().Get(protocol.ErrorCodeHeader) != protocol.AuthRateLimited || w.Header().Get("Retry-After") != "3" {
		t.Fatalf("wrong authentication cooldown headers: %v", w.Header())
	}
	w = httptest.NewRecorder()
	writeControlError(w, &runtimeCompatibilityError{Instance: "private-test-instance", Runtime: runtimeIdentity{PID: 12345}})
	if w.Header().Get(protocol.ErrorCodeHeader) != protocol.RuntimeIncompatible ||
		strings.Contains(w.Body.String(), "private-test-instance") || strings.Contains(w.Body.String(), "12345") {
		t.Fatal("runtime recovery details escaped the local UI")
	}
}

func TestMCPReasonCodesAcrossToolsAndTerminalRPC(t *testing.T) {
	p2pTestAssets(t)
	h := newMultiHarness(t, 0)
	token := h.create(t, false)
	admin := connectMCPClient(t, h, "admin-test")
	credential, _ := h.controls.Load(token)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	call := func(name, reason string, args map[string]any, structured bool) {
		t.Helper()
		args["control_token"] = credential
		result, err := admin.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil || result == nil || !result.IsError || result.Meta[mcpErrorCodeKey] != reason ||
			(result.StructuredContent != nil) != structured {
			t.Fatalf("%s want %s: %v %+v", name, reason, err, result)
		}
	}
	call("execute_command", protocol.ClientDisconnected, map[string]any{"command": "example"}, false)
	call("p2p_transfer_start", protocol.ClientDisconnected, map[string]any{}, true)
	call("close_client", protocol.ClientNotFound, map[string]any{"client_ids": []string{"zzz999"}}, false)
	call("p2p_transfer_start", protocol.ClientNotFound, map[string]any{"client_id": "zzz999"}, true)
	call("session_read", protocol.InvalidRequest, map[string]any{"session_id": ""}, false)

	ws, _ := h.connect(t, token, "coded terminal")
	deviceDone := make(chan error, 1)
	go func() {
		nextCall := func() (incoming protocol.Message, err error) {
			for {
				if err := ws.ReadJSON(&incoming); err != nil || incoming.Type == "api_call" {
					return incoming, err
				}
			}
		}
		for _, reason := range []string{protocol.SessionNotFound, protocol.RequestQueueFull, "", protocol.RuntimeIncompatible} {
			incoming, err := nextCall()
			if err != nil {
				deviceDone <- err
				return
			}
			reply := protocol.Message{Type: "api_result", ID: incoming.ID, ErrorCode: reason, Error: "device diagnostic"}
			if err := ws.WriteJSON(reply); err != nil {
				deviceDone <- err
				return
			}
		}
		incoming, err := nextCall()
		if err != nil {
			deviceDone <- err
			return
		}
		deviceDone <- ws.WriteJSON(protocol.Message{Type: "api_result", ID: incoming.ID, Data: json.RawMessage(
			`{"status":"closed","command_id":"command","output":"","next_cursor":0,"has_more":false,"exit_code":7}`,
		)})
	}()
	call("execute_command", protocol.CapabilityUnsupported, map[string]any{"command": "echo never", "setup": map[string]any{"shell": "cmd"}}, false)
	call("session_read", protocol.SessionNotFound, map[string]any{"session_id": "absent"}, false)
	call("execute_command", protocol.RequestQueueFull, map[string]any{"command": "example"}, false)
	call("session_read", protocol.ClientOperationFailed, map[string]any{"session_id": "legacy"}, false)
	call("session_read", protocol.ClientOperationFailed, map[string]any{"session_id": "unknown-reason"}, false)

	result, err := admin.CallTool(ctx, &mcp.CallToolParams{Name: "execute_command", Arguments: map[string]any{
		"control_token": credential, "command": "exit 7",
	}})
	if err != nil || !result.IsError || result.Meta[mcpErrorCodeKey] != nil || result.StructuredContent == nil {
		t.Fatalf("shell exit was reclassified as an API error: %v %+v", err, result)
	}
	if err := <-deviceDone; err != nil {
		t.Fatal(err)
	}
}
