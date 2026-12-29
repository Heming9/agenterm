package service

import (
	"agenterm/internal/i18n"
	"agenterm/internal/protocol"
	terminal "agenterm/internal/terminalapi"
	"agenterm/internal/version"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const mcpErrorCodeKey = "agenterm.net/error_code"

type mcpAuthKey struct{}
type mcpPrincipal struct {
	Admin  bool
	Secret string
	IP     string
}

// Authentication stays outside the SDK to enforce token lifetimes and device isolation.
func (s *frontend) mcp(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	principal, err := controlCall[mcpPrincipal](r.Context(), s.control, "authenticate", requestIdentity{Header: r.Header, RemoteAddr: r.RemoteAddr})
	if err != nil {
		writeControlError(w, err)
		return
	}
	s.mcpOnce.Do(func() {
		management, device := s.newMCPServer(true), s.newMCPServer(false)
		handler := mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server {
			if r.Context().Value(mcpAuthKey{}).(mcpPrincipal).Admin {
				return management
			}
			return device
		}, &mcp.StreamableHTTPOptions{
			Stateless: true, JSONResponse: true, MaxRequestBodyBytes: 1 << 20,
			PropagateRequestCancellation: true,
		})
		s.mcpHandler = http.NewCrossOriginProtection().Handler(handler)
	})
	s.mcpHandler.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), mcpAuthKey{}, principal)))
}

type targetArgs struct {
	ControlToken string `json:"control_token,omitempty"`
}

func (a targetArgs) targetToken() string { return a.ControlToken }

type listClientsArgs struct {
	targetArgs
	WaitMS int `json:"wait_ms,omitempty"`
}

// Legacy requests may still ask for 300 seconds. Bound each HTTP response;
// agents perform separate polls within their overall connection-wait budget.
const maxConnectionPollMS = 30000

type closeClientArgs struct {
	targetArgs
	ClientIDs []string `json:"client_ids,omitempty"`
}
type executeArgs struct {
	targetArgs
	ClientID string `json:"client_id,omitempty"`
	terminal.ExecuteRequest
}
type readSessionArgs struct {
	targetArgs
	ClientID string `json:"client_id,omitempty"`
	terminal.ReadRequest
}
type listSessionsArgs struct {
	targetArgs
	ClientID string `json:"client_id,omitempty"`
	Status   string `json:"status,omitempty"`
}

type sessionActionArgs struct {
	targetArgs
	ClientID string `json:"client_id,omitempty"`
	terminal.ControlRequest
}
type createClientArgs struct {
	MultiDevice    bool   `json:"multi_device,omitempty"`
	TimeoutSeconds int64  `json:"timeout_seconds,omitempty"`
	ConnectionMode string `json:"connection_mode,omitempty"`
}

func addTargetTool[In interface{ targetToken() string }, Out any](s *frontend, ms *mcp.Server, admin bool, name, description string, handle func(context.Context, string, In) (*mcp.CallToolResult, Out, error)) {
	schema, err := jsonschema.For[In](nil)
	if err != nil {
		panic(err)
	}
	if admin {
		schema.Required = append(schema.Required, "control_token")
	} else {
		delete(schema.Properties, "control_token")
	}
	descriptions := map[string]string{
		"control_token": "mcp.target.client.connection.token.required.when.authenticated.with",
		"client_id":     "mcp.client.id", "command": "mcp.shell.command",
		"client_ids": "mcp.client.ids",
		"setup":      "mcp.execution.setup",
		"session_id": "mcp.session.identifier", "cursor": "mcp.byte.cursor.initially.0",
		"wait_ms": "mcp.wait.up.to.this.many.milliseconds.for.output", "input": "mcp.input.bytes.as.text.e.g.yes.n",
		"max_bytes":  "mcp.session.max.bytes",
		"command_id": "mcp.execution.command.id",
		"action":     "mcp.session.control.action",
		"status":     "mcp.session.list.status",
	}
	for field, property := range schema.Properties {
		if key := descriptions[field]; key != "" {
			property.Description = serverText(key)
		}
		switch field {
		case "command", "session_id", "control_token":
			property.MinLength = new(1)
			if field == "session_id" {
				property.MaxLength = new(64)
			}
		case "client_id":
			property.Pattern = "^[a-z0-9]{6}$"
		case "client_ids":
			property.MinItems = new(1)
			property.UniqueItems = true
			property.Items.Pattern = "^[a-z0-9]{6}$"
		case "cursor":
			property.Minimum = new(float64(0))
		case "status":
			property.Enum = []any{"all", "live", "running", "idle", "closed"}
		case "max_bytes":
			property.Minimum, property.Maximum = new(float64(terminal.MinReadBytes)), new(float64(terminal.MaxReadBytes))
			property.Default, _ = json.Marshal(terminal.DefaultReadBytes)
		case "wait_ms":
			property.Minimum, property.Maximum, property.Default = new(float64(0)), new(float64(terminal.MaxWaitMS)), json.RawMessage("0")
			if name == "list_client" {
				property.Maximum = new(float64(300000))
				property.Description = serverText("mcp.wait.for.connection")
			}
			if name == "execute_command" {
				property.Default, _ = json.Marshal(terminal.DefaultWaitMS)
				property.Description = serverText("mcp.execution.wait")
			}
			if name == "session_control" {
				// A global default would also inject wait_ms into non-stop actions.
				property.Default = nil
				property.Description = serverText("mcp.stop.wait")
			}
		}
	}
	if name == "session_control" {
		schema.Properties["action"].Enum = []any{"input", "interrupt", "eof", "stop"}
		schema.OneOf = []*jsonschema.Schema{
			{Properties: map[string]*jsonschema.Schema{"action": {Enum: []any{"input"}}}, Required: []string{"input"}, Not: &jsonschema.Schema{Required: []string{"wait_ms"}}},
			{Properties: map[string]*jsonschema.Schema{"action": {Enum: []any{"interrupt", "eof"}}}, Not: &jsonschema.Schema{AnyOf: []*jsonschema.Schema{{Required: []string{"input"}}, {Required: []string{"wait_ms"}}}}},
			{Properties: map[string]*jsonschema.Schema{"action": {Enum: []any{"stop"}}}, Not: &jsonschema.Schema{Required: []string{"input"}}},
		}
	}
	if name == "execute_command" {
		schema.Properties["session_id"].Description = serverText("mcp.execution.session.id")
		schema.Not = &jsonschema.Schema{Required: []string{"session_id", "setup"}}
		setup := schema.Properties["setup"]
		// Resolve pointer schemas by their generated definition when necessary.
		if setup.Ref != "" {
			setup = schema.Defs[strings.TrimPrefix(setup.Ref, "#/$defs/")]
		}
		for field, property := range setup.Properties {
			key := "mcp.execution." + field
			switch field {
			case "shell":
				property.Enum = []any{terminal.ShellCMD, terminal.ShellPowerShell}
			case "session_id":
				key = "mcp.execution.setup.session.id"
				property.MinLength, property.MaxLength = new(1), new(64)
			}
			property.Description = serverText(key)
		}
	}
	addToolWithErrors(ms, toolDefinition(name, description, schema), func(ctx context.Context, _ *mcp.CallToolRequest, in In) (*mcp.CallToolResult, Out, error) {
		var zero Out
		principal := ctx.Value(mcpAuthKey{}).(mcpPrincipal)
		secret, err := controlCall[string](ctx, s.control, "target", targetRequest{Principal: principal, Token: in.targetToken()})
		if err != nil {
			return nil, zero, err
		}
		if secret == "" {
			failure := localizedError(protocol.Unauthorized, "valid.client.token.is.required")
			if name == "list_client" {
				return nil, zero, i18n.NewError("mcp.connection.wait.failed", failure)
			}
			return nil, zero, failure
		}
		return handle(ctx, secret, in)
	})
}

// An untyped nil keeps text-only results and errors free of structured output.
func addToolWithErrors[In, Out any](ms *mcp.Server, tool *mcp.Tool, handle mcp.ToolHandlerFor[In, Out]) {
	mcp.AddTool(ms, tool, func(ctx context.Context, req *mcp.CallToolRequest, in In) (*mcp.CallToolResult, any, error) {
		result, out, err := handle(ctx, req, in)
		if err == nil {
			return result, out, nil
		}
		failure := publicControlError(err)
		result = &mcp.CallToolResult{Meta: mcp.Meta{mcpErrorCodeKey: failure.Code}}
		if failure.RetryAfter > 0 {
			result.Meta["agenterm.net/retry_after_seconds"] = failure.RetryAfter
		}
		result.SetError(failure)
		return result, nil, nil
	})
}

// Older callers send null for omitted arguments. The SDK applies property
// defaults to a map, so give it an empty object instead of a typed nil map.
func normalizeMCPArguments(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, request mcp.Request) (mcp.Result, error) {
		if call, ok := request.(*mcp.CallToolRequest); method == "tools/call" && ok && call.Params != nil {
			if bytes.Equal(bytes.TrimSpace(call.Params.Arguments), []byte("null")) {
				call.Params.Arguments = json.RawMessage(`{}`)
			}
		}
		return next(ctx, method, request)
	}
}

func (s *frontend) newMCPServer(admin bool) *mcp.Server {
	ms := mcp.NewServer(&mcp.Implementation{Name: "agenterm", Version: version.Current}, &mcp.ServerOptions{Instructions: serverText("mcp.connection.context")})
	ms.AddReceivingMiddleware(observeMCP, normalizeMCPArguments)
	addTargetTool(s, ms, admin, "p2p_transfer_start", "mcp.p2p.transfer.start", func(ctx context.Context, secret string, a p2pStartArgs) (*mcp.CallToolResult, p2pStartResult, error) {
		out, err := s.p2pTransferStart(ctx, secret, a)
		if err == nil && out.Diagnostic != nil {
			data, _ := json.Marshal(out)
			return &mcp.CallToolResult{IsError: true, Meta: mcp.Meta{mcpErrorCodeKey: out.ErrorCode}, Content: []mcp.Content{&mcp.TextContent{Text: string(data)}}}, out, nil
		}
		return nil, out, err
	})
	addTargetTool(s, ms, admin, "list_client", "mcp.list.clients", func(ctx context.Context, secret string, a listClientsArgs) (*mcp.CallToolResult, map[string]any, error) {
		a.WaitMS = min(a.WaitMS, maxConnectionPollMS)
		clients, err := controlCall[[]clientInfo](ctx, s.control, "clients", toolRequest[listClientsArgs]{Secret: secret, Args: a})
		if err != nil {
			return nil, nil, i18n.NewError("mcp.connection.wait.failed", publicControlError(err))
		}
		return nil, map[string]any{"clients": clients}, nil
	})
	addTargetTool(s, ms, admin, "close_client", "mcp.close.client", func(ctx context.Context, secret string, a closeClientArgs) (*mcp.CallToolResult, closeClientResult, error) {
		out, err := controlCall[closeClientResult](ctx, s.control, "clients/close", toolRequest[closeClientArgs]{Secret: secret, Args: a})
		return nil, out, err
	})
	addTargetTool(s, ms, admin, "execute_command", "mcp.execution.workflow", func(ctx context.Context, secret string, a executeArgs) (*mcp.CallToolResult, map[string]any, error) {
		out, err := controlCall[map[string]any](ctx, s.control, "terminal/execute", toolRequest[executeArgs]{Secret: secret, Args: a})
		exitFailed := out["exit_code"] != nil && out["exit_code"] != float64(0)
		return terminalToolResult(out, exitFailed), out, err
	})
	addTargetTool(s, ms, admin, "session_read", "mcp.read.new.output.while.the.session.is.running", func(ctx context.Context, secret string, a readSessionArgs) (*mcp.CallToolResult, map[string]any, error) {
		out, err := controlCall[map[string]any](ctx, s.control, "terminal/read", toolRequest[readSessionArgs]{Secret: secret, Args: a})
		return terminalToolResult(out, false), out, err
	})
	addTargetTool(s, ms, admin, "session_list", "mcp.session.list", func(ctx context.Context, secret string, a listSessionsArgs) (*mcp.CallToolResult, sessionListResult, error) {
		out, err := controlCall[sessionListResult](ctx, s.control, "terminal/list", toolRequest[listSessionsArgs]{Secret: secret, Args: a})
		if err == nil {
			// Presentation stays in the frontend, including with a retained older
			// runtime or client. Session states still come solely from the client.
			sessions := make([]sessionInfo, 0, len(out.Sessions))
			for _, info := range out.Sessions {
				switch a.Status {
				case "", "all":
				case "live":
					if info.Status != "running" && info.Status != "idle" {
						continue
					}
				default:
					if info.Status != a.Status {
						continue
					}
				}
				info.Summarize()
				sessions = append(sessions, info)
			}
			out.Sessions = sessions
		}
		return nil, out, err
	})
	addTargetTool(s, ms, admin, "session_control", "mcp.session.control", func(ctx context.Context, secret string, a sessionActionArgs) (*mcp.CallToolResult, map[string]any, error) {
		out, err := controlCall[map[string]any](ctx, s.control, "terminal/control", toolRequest[sessionActionArgs]{Secret: secret, Args: a})
		return nil, out, err
	})
	if admin {
		input, err := jsonschema.For[createClientArgs](nil)
		if err != nil {
			panic(err)
		}
		input.Properties["multi_device"].Description = serverText("mcp.result.multi_device")
		input.Properties["multi_device"].Default = json.RawMessage("false")
		mode := input.Properties["connection_mode"]
		mode.Description = serverText("mcp.connection.mode")
		mode.Default = json.RawMessage(`""`)
		mode.Enum = []any{"", protocol.TemporaryConnectionMode}
		defaultTimeout := s.invitationTimeoutSeconds
		if defaultTimeout == 0 {
			defaultTimeout = defaultInvitationTimeoutSeconds
		}
		timeout := input.Properties["timeout_seconds"]
		timeout.Description = fmt.Sprintf(serverText("mcp.invitation.timeout.seconds"), defaultTimeout)
		timeout.Minimum = new(float64(1))
		timeout.Maximum = new(float64(maxInvitationTimeoutSeconds))
		timeout.Default, _ = json.Marshal(defaultTimeout)
		addToolWithErrors(ms, toolDefinition("create_client", "mcp.create.a.client.connection.token.and.a.one", input), func(ctx context.Context, _ *mcp.CallToolRequest, a createClientArgs) (*mcp.CallToolResult, any, error) {
			principal := ctx.Value(mcpAuthKey{}).(mcpPrincipal)
			if a.TimeoutSeconds == 0 {
				a.TimeoutSeconds = defaultTimeout
			}
			if a.ConnectionMode != "" {
				config, err := controlCall[runtimeConfig](ctx, s.control, "config", struct{}{})
				if err != nil {
					return nil, nil, err
				}
				if !config.ConnectionModePolicy {
					return nil, nil, localizedError(protocol.RuntimeIncompatible, "mcp.connection.mode.runtime.required")
				}
			}
			credentials, err := controlCall[createClientCredentials](ctx, s.control, "create", createRequest{IP: principal.IP, Args: a})
			if err != nil {
				return nil, nil, err
			}
			expires, err := time.Parse(time.RFC3339, credentials.ExpiresAt)
			if err != nil {
				return nil, nil, invalidRuntimeResponse(err)
			}
			invitation := connectionDisplayText(credentials.DeviceToken, credentials.ShortCode, a, expires)
			// Some hosts pass only the first text block to the model. Keep the
			// credential and invitation together, with a stable display boundary.
			text := serverText("mcp.private.control.token") + "\ncontrol_token: " + credentials.ControlToken +
				"\n\n--- INVITATION ---\n" + invitation
			return &mcp.CallToolResult{Content: []mcp.Content{
				&mcp.TextContent{
					Text:        text,
					Annotations: &mcp.Annotations{Audience: []mcp.Role{"assistant"}, Priority: 1},
				},
			}}, nil, nil
		})
	}
	return ms
}

func terminalToolResult(out map[string]any, exitFailed bool) *mcp.CallToolResult {
	result := &mcp.CallToolResult{IsError: exitFailed}
	message, _ := out["error"].(string)
	code, _ := out["error_code"].(string)
	if message != "" || code != "" {
		failure := terminalError(code, message)
		out["error"], out["error_code"] = failure.Message, failure.Code
		result.IsError = true
		result.Meta = mcp.Meta{mcpErrorCodeKey: failure.Code}
	}
	return result
}

func connectionDisplayText(token, code string, args createClientArgs, expires time.Time) string {
	expiry := expires.UTC().Format("2006-01-02 15:04:05")
	link := browserInvitationURL(token, code)
	commands := installCommands(token, code)
	label := "Connection token:"
	tokenAlternative := ""
	if code != "" {
		label = "Connection token / short code ( " + code + " ):"
		tokenAlternative = " or short code above"
	}
	connectionSection := label + "\n```\n" + token + "\n```\n\nBrowser invitation link:\nAgenterm invites you to a remote assistance session (open the invitation link in a computer browser): " + link
	text := fmt.Sprintf(i18n.Text("en", "connection.display.text"), commands.PowerShell, commands.CMD, commands.Shell, connectionSection, "open the browser invitation link above or run one command that matches your terminal.", tokenAlternative, args.TimeoutSeconds, expiry)
	if args.ConnectionMode == protocol.TemporaryConnectionMode {
		text += "\n\n" + i18n.Text("en", "mcp.connection.mode.temporary.notice")
	}
	if args.MultiDevice {
		text += "\n\n" + i18n.Text("en", "multi.device.display.notice")
	}
	return text
}
