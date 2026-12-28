package service

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const testMCPVersion = "2026-07-28"

func setMCPHeaders(r *http.Request) {
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "application/json, text/event-stream")
	r.Header.Set("MCP-Protocol-Version", testMCPVersion)
	if r.Body == nil {
		return
	}
	body, _ := io.ReadAll(r.Body)
	_ = r.Body.Close()
	var request map[string]any
	if json.Unmarshal(body, &request) == nil {
		params, _ := request["params"].(map[string]any)
		if params == nil {
			params = make(map[string]any)
			request["params"] = params
		}
		if method, ok := request["method"].(string); ok {
			r.Header.Set("Mcp-Method", method)
		}
		if name, ok := params["name"].(string); ok {
			r.Header.Set("Mcp-Name", name)
		}
		if request["method"] == "initialize" {
			if version, ok := params["protocolVersion"].(string); ok {
				r.Header.Set("MCP-Protocol-Version", version)
			}
		} else {
			params["_meta"] = map[string]any{
				"io.modelcontextprotocol/protocolVersion":    testMCPVersion,
				"io.modelcontextprotocol/clientInfo":         map[string]any{"name": "agenterm-tests", "version": "0.3.0"},
				"io.modelcontextprotocol/clientCapabilities": map[string]any{},
			}
		}
		body, _ = json.Marshal(request)
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	r.ContentLength = int64(len(body))
}

func invitationParts(result *mcp.CallToolResult) (string, string, error) {
	if result.IsError || result.StructuredContent != nil || len(result.Content) != 1 {
		return "", "", fmt.Errorf("create_client must return one text block without structured content")
	}
	block, ok := result.Content[0].(*mcp.TextContent)
	if !ok {
		return "", "", fmt.Errorf("missing invitation text")
	}
	a := block.Annotations
	if a == nil || len(a.Audience) != 1 || a.Audience[0] != "assistant" || a.Priority != 1 {
		return "", "", fmt.Errorf("invitation result must target only the assistant with priority 1")
	}
	header, display, found := strings.Cut(block.Text, "\n\n--- INVITATION ---\n")
	if !found || display == "" || strings.Contains(display, "--- INVITATION ---") {
		return "", "", fmt.Errorf("expected a single boundary before the invitation")
	}
	_, control, ok := strings.Cut(header, "\ncontrol_token: ")
	_, key, valid := strings.Cut(control, ":")
	if !ok || !valid || key == "" || strings.ContainsAny(control, " \t\r\n") || strings.Contains(display, key) {
		return "", "", fmt.Errorf("invalid control credential or key exposed in invitation")
	}
	return display, control, nil
}

func readInvitation(t *testing.T, result *mcp.CallToolResult) (string, string) {
	t.Helper()
	display, control, err := invitationParts(result)
	if err != nil {
		t.Fatal(err)
	}
	return display, control
}

func displayDeadline(t *testing.T, display string) time.Time {
	t.Helper()
	_, suffix, _ := strings.Cut(display, "(expires at ")
	timestamp, _, _ := strings.Cut(suffix, " UTC).")
	deadline, err := time.Parse(time.DateTime, timestamp)
	if err != nil {
		t.Fatalf("invalid invitation deadline: %v", err)
	}
	return deadline
}

func decodeToolResult(name string, result *mcp.CallToolResult) (any, error) {
	if name == "create_client" && !result.IsError {
		display, control, err := invitationParts(result)
		if err != nil {
			return nil, err
		}
		return map[string]any{"display_text": display, "control_token": control}, nil
	}
	if len(result.Content) != 1 {
		return nil, fmt.Errorf("missing tool result")
	}
	if !result.IsError && result.StructuredContent != nil {
		return result.StructuredContent, nil
	}
	text := result.Content[0].(*mcp.TextContent).Text
	var value any
	err := json.Unmarshal([]byte(text), &value)
	if err != nil && result.IsError {
		return map[string]any{"error": text}, nil
	}
	return value, err
}
