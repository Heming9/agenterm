package interop

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type authenticatedTransport struct{ token string }

func (a authenticatedTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+a.token)
	return http.DefaultTransport.RoundTrip(r)
}

func TestRustCLIRealServer(t *testing.T) {
	t.Run("persistent", func(t *testing.T) { testRustCLIRealServer(t, "persistent", "") })
	t.Run("temporary", func(t *testing.T) { testRustCLIRealServer(t, "temporary", "") })
	t.Run("temporary-only", func(t *testing.T) { testRustCLIRealServer(t, "temporary", "temporary") })
}

func testRustCLIRealServer(t *testing.T, mode, policy string) {
	serverPath, clientPath := os.Getenv("AGENTERM_GO_SERVER"), os.Getenv("AGENTERM_RUST_CLI")
	if serverPath == "" || clientPath == "" {
		t.Skip("set AGENTERM_GO_SERVER and AGENTERM_RUST_CLI to enable full runtime/MCP interoperability")
	}
	if runtime.GOOS == "windows" {
		t.Skip("the Go server runs on Unix")
	}
	serverPath, _ = filepath.Abs(serverPath)
	clientPath, _ = filepath.Abs(clientPath)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	listener.Close()
	instance := fmt.Sprintf("rust-prototype-%d", os.Getpid())
	home := t.TempDir()
	url := "http://" + address
	logPath := filepath.Join(home, "server.log")
	log, err := os.Create(logPath)
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	env := append(os.Environ(), "AGENTERM_SKIP_LINK_REGISTRATION=1", "HOME="+home, "TMPDIR="+home, "AGENTERM_LANG=en", "P2P_CLI_STUN=none")
	keyFile := filepath.Join(home, "management-key")
	if err := os.WriteFile(keyFile, []byte("prototype-test-password"), 0600); err != nil {
		t.Fatal(err)
	}
	server := exec.Command(serverPath, "start", "-instance", instance, "-listen", address, "-public-url", url, "-passwd-file", keyFile, "-enable-short-code")
	server.Env = env
	server.Stdout = log
	server.Stderr = log
	if err := server.Start(); err != nil {
		t.Fatal(err)
	}
	serverDone := make(chan error, 1)
	go func() { serverDone <- server.Wait() }()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		stop := exec.CommandContext(ctx, serverPath, "stop", "-instance", instance)
		stop.Env = env
		if out, err := stop.CombinedOutput(); err != nil {
			t.Errorf("stop isolated server: %v %s", err, out)
		}
		select {
		case <-serverDone:
		case <-time.After(5 * time.Second):
			server.Process.Kill()
			<-serverDone
			t.Error("server did not stop")
		}
		if t.Failed() {
			b, _ := os.ReadFile(logPath)
			if len(b) > 3000 {
				b = b[len(b)-3000:]
			}
			t.Logf("isolated server log: %s", b)
		}
	})
	deadline := time.Now().Add(15 * time.Second)
	for {
		r, err := (&http.Client{Timeout: 200 * time.Millisecond}).Get(url + "/healthz")
		if err == nil {
			r.Body.Close()
			if r.StatusCode == 200 {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("isolated server did not start")
		}
		time.Sleep(50 * time.Millisecond)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	session, err := mcp.NewClient(&mcp.Implementation{Name: "rust-prototype-test", Version: "1"}, nil).Connect(ctx, &mcp.StreamableClientTransport{Endpoint: url + "/agenterm/mcp", HTTPClient: &http.Client{Transport: authenticatedTransport{"prototype-test-password"}}, DisableStandaloneSSE: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	callTool := func(name string, args map[string]any) *mcp.CallToolResult {
		t.Helper()
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil {
			t.Fatal(err)
		}
		if result.IsError {
			t.Fatalf("%s failed: %v", name, result.Content)
		}
		return result
	}
	call := func(name string, args map[string]any) map[string]any {
		t.Helper()
		result := callTool(name, args)
		raw, err := json.Marshal(result.StructuredContent)
		if err != nil {
			t.Fatal(err)
		}
		var data map[string]any
		if err := json.Unmarshal(raw, &data); err != nil {
			t.Fatal(err)
		}
		return data
	}
	created := callTool("create_client", map[string]any{"connection_mode": policy})
	if created.StructuredContent != nil || len(created.Content) != 1 {
		t.Fatal("expected a single invitation text block")
	}
	header, display, ok := strings.Cut(created.Content[0].(*mcp.TextContent).Text, "\n\n--- INVITATION ---\n")
	if !ok {
		t.Fatal("missing invitation boundary")
	}
	_, control, ok := strings.Cut(header, "\ncontrol_token: ")
	if !ok || control == "" {
		t.Fatal("missing control credential")
	}
	_, invitation, ok := strings.Cut(display, "\n\nBrowser invitation link:\n")
	line, _, _ := strings.Cut(invitation, "\n")
	link := line[strings.LastIndexByte(line, ' ')+1:]
	if !ok || !strings.Contains(link, "/c/") {
		t.Fatal("connection instructions are missing the browser invitation link")
	}
	clientLog, err := os.Create(filepath.Join(home, "client.log"))
	if err != nil {
		t.Fatal(err)
	}
	defer clientLog.Close()
	client := exec.Command(clientPath, "-token", link, "-connection-mode", mode)
	useInstaller := policy == "temporary"
	if useInstaller {
		client = exec.Command("/bin/sh", "-c", `script=$(curl -fsSL "$1") && exec /bin/sh -c "$script"`, "agenterm-test", link+".sh")
	}
	client.Stdin = strings.NewReader("1\n")
	remoteState := filepath.Join(home, "p2p-remote")
	remoteCache := filepath.Join(home, "cache-remote")
	remoteTemp := filepath.Join(home, "remote temp")
	if err := os.Mkdir(remoteTemp, 0700); err != nil {
		t.Fatal(err)
	}
	client.Env = append(env, "SHELL=/bin/sh", "NO_COLOR=1", "P2P_CLI_STATE_DIR="+remoteState,
		"XDG_CACHE_HOME="+remoteCache, "TMPDIR="+remoteTemp)
	client.Stdout = clientLog
	client.Stderr = clientLog
	if err := client.Start(); err != nil {
		t.Fatal(err)
	}
	clientDone := make(chan error, 1)
	go func() { clientDone <- client.Wait() }()
	t.Cleanup(func() {
		client.Process.Signal(os.Interrupt)
		select {
		case err := <-clientDone:
			if err != nil {
				t.Errorf("client exit: %v", err)
			}
		case <-time.After(5 * time.Second):
			client.Process.Kill()
			<-clientDone
			t.Error("client did not stop")
		}
		if t.Failed() {
			b, _ := os.ReadFile(filepath.Join(home, "client.log"))
			t.Logf("Rust client log: %s", b)
		}
	})
	listed := call("list_client", map[string]any{"control_token": control, "wait_ms": 10000})
	clients := listed["clients"].([]any)
	if len(clients) != 1 {
		t.Fatal("Rust client did not connect to the real runtime")
	}
	device := clients[0].(map[string]any)
	if device["client_info"].(map[string]any)["p2p"] != true {
		t.Fatalf("P2P support missing in %s mode", mode)
	}
	workspaceRoot := remoteTemp
	if useInstaller {
		entries, err := os.ReadDir(remoteTemp)
		if err != nil || len(entries) != 1 || !strings.HasPrefix(entries[0].Name(), "agenterm-assistance.") {
			t.Fatalf("expected a temporary installation, got %v: %v", entries, err)
		}
		workspaceRoot = filepath.Join(remoteTemp, entries[0].Name())
	}
	id := device["client_id"]
	result := call("execute_command", map[string]any{"control_token": control, "client_id": id, "command": "export RUST_REAL_SERVER=works; printf 'rust-through-mcp\\n'", "setup": map[string]any{"session_id": "smoke"}})
	if result["status"] != "idle" || !strings.Contains(result["output"].(string), "rust-through-mcp") {
		t.Fatal(result)
	}
	result = call("execute_command", map[string]any{"control_token": control, "client_id": id, "session_id": "smoke", "command": "printf '%s' \"$RUST_REAL_SERVER\""})
	if !strings.Contains(result["output"].(string), "works") {
		t.Fatal(result)
	}
	stopped := call("session_control", map[string]any{"control_token": control, "client_id": id, "session_id": "smoke", "action": "stop"})
	if stopped["status"] != "closed" {
		t.Fatal(stopped)
	}
	agentState := filepath.Join(home, "p2p-agent")
	agentEnv := append(env, "P2P_CLI_STATE_DIR="+agentState, "XDG_CACHE_HOME="+filepath.Join(home, "cache-agent"))
	remoteCleanupPath := filepath.Join(remoteState, "daemon.json")
	var connectionID string
	testRustP2PRoundTrip(t, ctx, agentEnv, agentState, func() map[string]any {
		state := call("p2p_transfer_start", map[string]any{"control_token": control, "client_id": id})
		if next := state["connection_id"].(string); mode == "temporary" && next != connectionID {
			connectionID = next
			matches, err := filepath.Glob(filepath.Join(workspaceRoot, "agenterm-p2p-*"))
			if err != nil || len(matches) != 1 {
				t.Fatalf("expected one temporary P2P workspace, got %v: %v", matches, err)
			}
			remoteCleanupPath = matches[0]
			if _, err := os.Stat(filepath.Join(remoteCleanupPath, "state", "daemon.json")); err != nil {
				t.Fatalf("P2P state is outside its temporary workspace: %v", err)
			}
			binaries, err := filepath.Glob(filepath.Join(remoteCleanupPath, "agenterm", "p2p-cli", "*", "p2p-cli"))
			if err != nil || len(binaries) != 1 {
				t.Fatalf("expected a P2P executable inside its temporary workspace: %v, %v", binaries, err)
			}
		}
		return state
	}, func() { waitForP2PRemoval(t, remoteCleanupPath) }, func() error {
		if useInstaller {
			call("close_client", map[string]any{"control_token": control})
			return nil
		}
		return client.Process.Signal(os.Interrupt)
	})
	if useInstaller {
		waitForP2PRemoval(t, workspaceRoot)
	}
	if mode == "temporary" {
		for _, path := range []string{remoteCache, remoteState} {
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Fatalf("temporary P2P used a persistent path %s: %v", path, err)
			}
		}
	}
}
