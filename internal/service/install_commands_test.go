package service

import (
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"agenterm/internal/protocol"
)

func TestInstallCommandsFollowPublicURLProtocol(t *testing.T) {
	for _, tls := range []bool{false, true} {
		name := "http"
		if tls {
			name = "https"
		}
		t.Run(name, func(t *testing.T) {
			server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("printf agenterm-command-ok")) }))
			if tls {
				server.StartTLS()
			} else {
				server.Start()
			}
			defer server.Close()
			token, err := protocol.Encode(protocol.Token{URL: "ws" + strings.TrimPrefix(server.URL, "http") + "/client", Secret: randomBytes(protocol.TokenSecretSize)})
			if err != nil {
				t.Fatal(err)
			}
			commands := installCommands(token, "")
			for _, cmd := range []string{commands.Shell, commands.CMD} {
				if strings.Contains(cmd, "https://") != tls || strings.Contains(cmd, "http://") {
					t.Fatalf("wrong protocol in command: %q", cmd)
				}
			}
			if !strings.HasPrefix(commands.PowerShell, "irm "+server.URL+"/c/") || !strings.HasSuffix(commands.PowerShell, ".ps1|iex") {
				t.Fatalf("wrong PowerShell URL: %q", commands.PowerShell)
			}
			cmd := exec.Command("sh", "-c", commands.Shell)
			cmd.Env = append(os.Environ(), "NO_PROXY=127.0.0.1,localhost", "no_proxy=127.0.0.1,localhost")
			if tls {
				cert := server.TLS.Certificates[0].Certificate[0]
				file := filepath.Join(t.TempDir(), "server.pem")
				if err := os.WriteFile(file, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert}), 0600); err != nil {
					t.Fatal(err)
				}
				cmd.Env = append(cmd.Env, "SSL_CERT_FILE="+file)
			}
			out, err := cmd.CombinedOutput()
			if err != nil || !strings.Contains(string(out), "agenterm-command-ok") {
				t.Fatalf("command failed: %v %s", err, out)
			}
		})
	}
}

func TestInstallWrapperWindowsLauncher(t *testing.T) {
	for _, tc := range []struct{ url, base string }{
		{"wss://[2001:db8::1]:7776/a-b_~.x/client", "https://[2001:db8::1]:7776/a-b_~.x"},
		{"ws://[::1]:7776/client", "[::1]:7776"},
		{"wss://example.com/tools/remote/client", "https://example.com/tools/remote"},
	} {
		token, err := protocol.Encode(protocol.Token{URL: tc.url, Secret: randomBytes(protocol.TokenSecretSize)})
		if err != nil {
			t.Fatal(err)
		}
		commands := installCommands(token, "abc123")
		if commands.CMD != "curl -qfgsS "+tc.base+"/c/abc123.win|cmd /d /q" {
			t.Fatalf("unexpected CMD command: %q", commands.CMD)
		}
		line := strings.TrimSuffix(cmdBootstrap(browserInvitationURL(token, "abc123")), "\r\n")
		wantURL := strings.Replace(tc.url, "/client", "/c/abc123.ps1", 1)
		wantURL = "http" + strings.TrimPrefix(wantURL, "ws")
		if strings.Contains(wantURL, "[") {
			wantURL = "'" + wantURL + "'"
		}
		if commands.PowerShell != "irm "+wantURL+"|iex" {
			t.Fatalf("unexpected PowerShell launcher: %q", commands.PowerShell)
		}
		if !strings.Contains(line, `--url "`+tc.base+`/c/abc123.cmd"`) || !strings.Contains(line, `md "%~i" && (`) ||
			!strings.Contains(line, `-o "%~i\run.cmd" && "%~i\run.cmd" <CON & rd /s /q "%~i"`) ||
			strings.ContainsAny(line, "\r\n|") || strings.Contains(line, token) {
			t.Fatalf("unsafe or incomplete Windows launcher: %q", line)
		}
	}
}
