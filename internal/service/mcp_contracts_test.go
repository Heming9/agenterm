package service

import (
	"agenterm/internal/protocol"
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestCreateClientReportsConnectionLimit(t *testing.T) {
	h := newMultiHarness(t, 1)
	h.connect(t, h.create(t, true), "occupies slot")
	admin := connectMCPClient(t, h, "admin-test")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	result, err := admin.CallTool(ctx, &mcp.CallToolParams{Name: "create_client", Arguments: map[string]any{}})
	if err != nil || result == nil {
		t.Fatalf("quota rejection did not return a tool result: %v", err)
	}
	if !result.IsError || result.Meta[mcpErrorCodeKey] != protocol.ConnectionLimitReached || result.StructuredContent != nil || len(result.Content) != 1 {
		t.Fatalf("unexpected quota rejection: %+v", result)
	}
	if message, ok := result.Content[0].(*mcp.TextContent); !ok || message.Text != serverText("client.ip.limit.reached") {
		t.Fatal("quota rejection did not keep its human-readable explanation")
	}
}

func TestMCPNullArgumentsApplyDefaults(t *testing.T) {
	h := newMultiHarness(t, 0)
	created := h.call(t, "admin-test", "create_client", nil, false).(map[string]any)
	token := deviceTokenFromControl(created["control_token"].(string))
	listed := h.call(t, token, "list_client", nil, false).(map[string]any)
	if clients, ok := listed["clients"].([]any); !ok || len(clients) != 0 {
		t.Fatalf("null arguments did not use default listing options: %v", listed)
	}
}

func TestAllToolResultsMatchPublishedContracts(t *testing.T) {
	p2pTestAssets(t)
	h := newMultiHarness(t, 0)
	admin := connectMCPClient(t, h, "admin-test")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	listed, err := admin.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	schemas := make(map[string]*jsonschema.Resolved)
	for _, tool := range listed.Tools {
		if tool.Annotations == nil {
			t.Fatalf("%s missing behavior annotations", tool.Name)
		}
		if tool.Name == "create_client" {
			if tool.OutputSchema != nil {
				t.Fatal("create_client must not declare an output schema")
			}
			continue
		}
		data, err := json.Marshal(tool.OutputSchema)
		if err != nil {
			t.Fatal(err)
		}
		var schema jsonschema.Schema
		if err := json.Unmarshal(data, &schema); err != nil || (len(schema.Properties) == 0 && len(schema.OneOf) == 0) {
			t.Fatalf("%s has no concrete result schema: %s %v", tool.Name, data, err)
		}
		if tool.Name == "execute_command" || tool.Name == "session_read" {
			expected := []string{"session_id", "command_id", "status", "output", "next_cursor", "has_more"}
			if tool.Name == "execute_command" {
				expected = expected[1:]
			}
			if len(schema.Properties) != 10 || schema.Properties["error_code"] == nil || len(schema.Required) != len(expected) {
				t.Fatalf("%s result is not compact: %s", tool.Name, data)
			}
			for _, field := range expected {
				found := false
				for _, required := range schema.Required {
					if field == required {
						found = true
					}
				}
				if !found {
					t.Fatalf("%s missing required %s", tool.Name, field)
				}
			}
			if !reflect.DeepEqual(schema.Properties["status"].Enum, []any{"running", "idle", "closed"}) {
				t.Fatalf("%s has wrong states", tool.Name)
			}
			if !reflect.DeepEqual(schema.Properties["truncated"].Enum, []any{true}) {
				t.Fatalf("%s permits a redundant false truncation field", tool.Name)
			}
		}
		if tool.Name == "list_client" && (len(schema.Properties) != 1 || schema.Properties["clients"] == nil) {
			t.Fatalf("redundant device list fields: %s", data)
		}
		if tool.Name == "session_list" {
			entry := schema.Properties["sessions"].Items
			if entry.Ref != "" {
				entry = schema.Defs[strings.TrimPrefix(entry.Ref, "#/$defs/")]
			}
			if len(entry.Properties) != 8 || len(entry.Required) != 6 || entry.Properties["shell"] == nil {
				t.Fatalf("session list is not compact: %s", data)
			}
			if !reflect.DeepEqual(entry.Properties["status"].Enum, []any{"running", "idle", "closed"}) {
				t.Fatalf("inconsistent list states: %s", data)
			}
		}
		var checkDescriptions func(*jsonschema.Schema)
		checkDescriptions = func(s *jsonschema.Schema) {
			if s == nil {
				return
			}
			for name, property := range s.Properties {
				if property.Description == "" || strings.HasPrefix(property.Description, "mcp.result.") {
					t.Errorf("%s output %s has no description", tool.Name, name)
				}
				checkDescriptions(property)
			}
			checkDescriptions(s.Items)
			for _, branch := range s.OneOf {
				checkDescriptions(branch)
			}
			for _, definition := range s.Defs {
				checkDescriptions(definition)
			}
		}
		checkDescriptions(&schema)
		if strings.Contains(string(data), `"terminal_name"`) {
			t.Fatalf("%s still publishes terminal_name", tool.Name)
		}
		if strings.Contains(string(data), `"next_action"`) {
			t.Fatalf("%s still publishes next_action", tool.Name)
		}
		if tool.Name == "session_list" && (!tool.Annotations.ReadOnlyHint || !tool.Annotations.IdempotentHint) {
			t.Fatal("session_list must be read-only and idempotent")
		}
		if tool.Name == "session_control" {
			if tool.Annotations.ReadOnlyHint || tool.Annotations.IdempotentHint || tool.Annotations.DestructiveHint == nil || !*tool.Annotations.DestructiveHint {
				t.Fatalf("%s has incorrect mutation annotations", tool.Name)
			}
		}
		resolved, err := schema.Resolve(nil)
		if err != nil {
			t.Fatal(err)
		}
		schemas[tool.Name] = resolved
	}
	seen := map[string]bool{}
	call := func(name string, args map[string]any) map[string]any {
		t.Helper()
		result, err := admin.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil || result.IsError {
			t.Fatalf("%s: %v %v", name, result, err)
		}
		if name == "create_client" {
			display, control := readInvitation(t, result)
			if !strings.HasPrefix(display, "Windows one-click connection command (PowerShell):\n") {
				t.Fatal("create_client must preserve the invitation after the private header")
			}
			seen[name] = true
			return map[string]any{"control_token": control}
		}
		data, err := json.Marshal(result.StructuredContent)
		if err != nil {
			t.Fatal(err)
		}
		var structured, text map[string]any
		if err := json.Unmarshal(data, &structured); err != nil {
			t.Fatal(err)
		}
		if len(result.Content) != 1 {
			t.Fatalf("%s must return one text block", name)
		}
		content := result.Content[0].(*mcp.TextContent).Text
		if json.Unmarshal([]byte(content), &text) != nil || !reflect.DeepEqual(structured, text) {
			t.Fatalf("%s text and structured results differ", name)
		}
		if err := schemas[name].Validate(structured); err != nil {
			t.Fatalf("%s violates its result schema: %v", name, err)
		}
		if _, exists := structured["next_action"]; exists {
			t.Fatalf("%s still returns next_action", name)
		}
		if name == "execute_command" || name == "session_read" {
			if name != "execute_command" || structured["session_id"] != nil {
				assertCompactReadResult(t, structured)
			}
		}
		seen[name] = true
		return structured
	}
	created := call("create_client", map[string]any{})
	control := created["control_token"].(string)
	token := deviceTokenFromControl(control)
	for _, invalid := range []map[string]any{{"client_token": control}, {"device_token": token}, {"control_token": token}} {
		result, err := admin.CallTool(ctx, &mcp.CallToolParams{Name: "list_client", Arguments: invalid})
		if err == nil && !result.IsError {
			t.Fatal("list_client accepted a legacy field or a device credential")
		}
	}
	h.controls.Store(token, control)
	call("list_client", map[string]any{"control_token": control})
	waited := call("list_client", map[string]any{"control_token": control, "wait_ms": 20})
	if len(waited) != 1 || len(waited["clients"].([]any)) != 0 {
		t.Fatalf("unexpected connection timeout result: %v", waited)
	}
	ws, clientID := h.connect(t, token, "schema device")
	setP2PTestArch(h, clientID)
	go serveTestDevice(ws, "schema", nil, nil)
	call("p2p_transfer_start", map[string]any{"control_token": control, "client_id": clientID})
	connected := call("list_client", map[string]any{"control_token": control, "wait_ms": 300000})
	if len(connected) != 1 || len(connected["clients"].([]any)) != 1 {
		t.Fatalf("unexpected 300-second connection check result: %v", connected)
	}
	for _, wait := range []int{-1, 300001} {
		h.call(t, token, "list_client", map[string]any{"wait_ms": wait}, true)
	}
	call("execute_command", map[string]any{"control_token": control, "command": "example"})
	started := call("execute_command", map[string]any{"setup": map[string]any{"session_id": random()}, "wait_ms": 0, "control_token": control, "command": "interactive"})
	id := started["session_id"].(string)
	call("session_read", map[string]any{"control_token": control, "session_id": id})
	call("session_control", map[string]any{"action": "input", "control_token": control, "session_id": id, "input": "yes\n"})
	call("session_list", map[string]any{"control_token": control})
	call("session_control", map[string]any{"action": "interrupt", "control_token": control, "session_id": id})
	call("session_control", map[string]any{"action": "eof", "control_token": control, "session_id": id})
	stopped := call("session_control", map[string]any{"action": "stop", "control_token": control, "session_id": id})
	// This fake device reports a normal exit, not cancellation. The server must
	// expose that distinction even though a stop request preceded completion.
	if stopped["status"] != "closed" || stopped["exit_code"] != float64(0) {
		t.Fatal(stopped)
	}
	call("session_read", map[string]any{"control_token": control, "session_id": id})
	call("session_control", map[string]any{"action": "stop", "control_token": control, "session_id": id})
	call("close_client", map[string]any{"control_token": control, "client_ids": []string{clientID}})
	if len(seen) != 8 {
		t.Fatalf("validated %d tools", len(seen))
	}
}
