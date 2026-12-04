package service

import (
	"agenterm/internal/protocol"
	"context"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestP2PFailureReturnsStructuredRedactedDiagnostic(t *testing.T) {
	p2pTestAssets(t)
	h := newMultiHarness(t, 0)
	token := h.create(t, false)
	ws, id := h.connect(t, token, "diagnostic failure")
	setP2PTestArch(h, id)
	private := make(chan []string, 1)
	go func() {
		for {
			var message protocol.Message
			if ws.ReadJSON(&message) != nil {
				return
			}
			if message.Type != "p2p_start" {
				continue
			}
			decoded, _ := base64.StdEncoding.DecodeString(message.P2P.ConfigBase64)
			var config map[string]any
			_ = json.Unmarshal(decoded, &config)
			credential := config["token"].(string)
			private <- []string{credential, message.P2P.ConfigBase64}
			code := 1
			output := strings.Repeat("progress\n", 3000) + "Get-FileHash unavailable\n" + credential + "\n" + message.P2P.ConfigBase64 + "\n" + token
			_ = ws.WriteJSON(protocol.Message{Type: "p2p_done", ID: "unrelated-command", P2PDiagnostic: &protocol.P2PDiagnostic{Stage: "download", Message: "must be ignored"}})
			_ = ws.WriteJSON(protocol.Message{Type: "p2p_done", ID: message.ID, P2PDiagnostic: &protocol.P2PDiagnostic{
				Stage: "verify_binary", Message: "hash command failed " + credential, ExitCode: &code, OutputTail: output,
			}})
		}
	}()
	admin := connectMCPClient(t, h, "admin-test")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	control, _ := h.controls.Load(token)
	result, err := admin.CallTool(ctx, &mcp.CallToolParams{Name: "p2p_transfer_start", Arguments: map[string]any{"control_token": control, "client_id": id}})
	if err != nil || !result.IsError {
		t.Fatalf("expected a tool error with diagnostic: %v %v", result, err)
	}
	encoded, err := json.Marshal(result.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	var out p2pStartResult
	if err := json.Unmarshal(encoded, &out); err != nil {
		t.Fatal(err)
	}
	if out.State != "failed" || out.Retryable || out.Diagnostic == nil || out.Diagnostic.Stage != "verify_binary" || out.Diagnostic.ExitCode == nil || *out.Diagnostic.ExitCode != 1 {
		t.Fatalf("missing structured failure: %s", encoded)
	}
	if !out.Diagnostic.OutputTruncated || len(out.Diagnostic.OutputTail) > p2pOutputLimit || !strings.Contains(out.Diagnostic.OutputTail, "Get-FileHash unavailable") {
		t.Fatalf("output was not bounded or lost the actual error: %s", encoded)
	}
	text := result.Content[0].(*mcp.TextContent).Text
	for _, secret := range append(<-private, token) {
		if strings.Contains(string(encoded), secret) || strings.Contains(text, secret) {
			t.Fatal("bootstrap credentials leaked")
		}
	}
	if out.ShellScript != "" || out.PowershellScript != "" {
		t.Fatal("failure must not return negotiation scripts")
	}
	var structured any
	_ = json.Unmarshal(encoded, &structured)
	schemaData, _ := json.Marshal(toolDefinition("p2p_transfer_start", "mcp.p2p.transfer.start", nil).OutputSchema)
	var schema jsonschema.Schema
	_ = json.Unmarshal(schemaData, &schema)
	resolved, err := schema.Resolve(nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := resolved.Validate(structured); err != nil {
		t.Fatalf("failure violates published schema: %v", err)
	}
}

func TestP2PPendingIsRetryableAndContainsNoScripts(t *testing.T) {
	out := p2pFailureResult(&protocol.P2PDiagnostic{Stage: "remote_registration", Message: "still initializing"}, true)
	if out.State != "initializing" || !out.Retryable || out.ShellScript != "" || out.PowershellScript != "" {
		t.Fatal(out)
	}
}

func TestP2PDiagnosticSanitizerRejectsUnknownStagesAndGenericCredentials(t *testing.T) {
	room := &p2pRoom{}
	out := sanitizeP2PDiagnostic(&runtimeState{}, room, &protocol.P2PDiagnostic{
		Stage: "untrusted stage text", Message: `{"token":"unknown-private-value"} Bearer unknown-bearer Agenterm_fake-private-token`,
	})
	if out.Stage != "remote_bootstrap" || strings.Contains(out.Message, "unknown-private-value") || strings.Contains(out.Message, "unknown-bearer") || strings.Contains(out.Message, "Agenterm_") {
		t.Fatal(out)
	}
}
