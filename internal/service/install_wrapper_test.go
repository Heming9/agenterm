package service

import (
	"agenterm/internal/protocol"
	"agenterm/internal/version"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestInstallWrapperLifecycle(t *testing.T) {
	testInstallWrapperLifecycle(t, false)
}

func testInstallWrapperLifecycle(t *testing.T, multi bool) {
	s := &runtimeState{enableShortCode: true}
	mux := http.NewServeMux()
	mux.Handle("/c/", s.installWrapper("v1.2.3"))
	ts := httptest.NewServer(mux)
	defer ts.Close()
	s.clientURL = "ws" + strings.TrimPrefix(ts.URL, "http") + protocol.ClientPath
	issued, err := s.createClientMode("", createClientArgs{TimeoutSeconds: defaultInvitationTimeoutSeconds, MultiDevice: multi})
	if err != nil {
		t.Fatal(err)
	}
	device, err := protocol.Decode(issued["client_token"].(string))
	if err != nil {
		t.Fatal(err)
	}
	paths := []string{"/c/" + device.Secret + ".sh", "/c/" + device.Secret + ".cmd", "/c/" + device.Secret + ".ps1"}
	for _, scriptPath := range paths {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodGet, scriptPath, nil)
		r.Host = "untrusted.example"
		s.installWrapper("v1.2.3").ServeHTTP(w, r)
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), issued["client_token"].(string)) || !strings.Contains(w.Body.String(), ts.URL+"/agenterm/downloads/v1.2.3") || strings.Contains(w.Body.String(), "untrusted.example") {
			t.Fatalf("invalid token wrapper %s: %d", scriptPath, w.Code)
		}
		if w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Content-Type") != "text/plain; charset=utf-8" {
			t.Fatalf("headers: %v", w.Header())
		}
	}

}

func TestInstallWrapperRejectsInvalidRequests(t *testing.T) {
	s := &runtimeState{enableShortCode: true, clientURL: "wss://example.com/agenterm/client"}
	issued, _ := s.createClient("")
	path := "/c/" + issued["short_code"].(string)
	for _, tc := range []struct {
		method, tag, path string
		status            int
	}{
		{"GET", "v1.2.3", path, 200},
		{"GET", "v1.2.3", path + ".cmd", 200},
		{"GET", "v1.2.3", path + ".win", 200},
		{"POST", "v1.2.3", path + ".win", 404},
		{"GET", "v1.2.3", path + ".ps1", 200},
		{"POST", "v1.2.3", path + ".ps1", 404},
		{"GET", "v1.2.3", path + ".bat", 404},
		{"POST", "v1.2.3", path + ".cmd", 404},
		{"GET", "v1.2.3", path + ".sh", 200},
		{"POST", "v1.2.3", path + ".sh", 404},
		{"GET", "v1.2.3", "/c/AAAAAAAAAAAAAA", 401},
		{"GET", "v1.2.3", "/c/unknown", 404},
		{"GET", "v1.2.3", path + "/install.sh", 404},
		{"PUT", "v1.2.3", path, 405},
		{"GET", "", path, 404},
	} {
		w := httptest.NewRecorder()
		s.installWrapper(tc.tag).ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, nil))
		if w.Code != tc.status {
			t.Fatalf("%s %s: got %d want %d", tc.method, tc.path, w.Code, tc.status)
		}
	}
}

func TestInstallWrapperLimitsShortCodeGuesses(t *testing.T) {
	s := &runtimeState{enableShortCode: true, clientURL: "wss://example.com/agenterm/client"}
	issued, err := s.createClient("")
	if err != nil {
		t.Fatal(err)
	}
	unknown := "AAAAAA"
	if unknown == issued["short_code"].(string) {
		unknown = "BBBBBB"
	}
	for i := 0; i <= failureLimit; i++ {
		w := httptest.NewRecorder()
		s.installWrapper("v1.2.3").ServeHTTP(w, httptest.NewRequest("GET", "/c/"+unknown, nil))
		want := http.StatusUnauthorized
		if i == failureLimit {
			want = http.StatusTooManyRequests
		}
		if w.Code != want {
			t.Fatalf("guess %d: got %d want %d", i+1, w.Code, want)
		}
	}
	w := httptest.NewRecorder()
	s.installWrapper("v1.2.3").ServeHTTP(w, httptest.NewRequest("GET", "/c/"+issued["short_code"].(string), nil))
	if w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") != "2" {
		t.Fatalf("blocked source fetched a valid code: %d %v", w.Code, w.Header())
	}
}

func TestShortLinkAfterRuntimeRestart(t *testing.T) {
	original := &runtimeState{enableShortCode: true, clientURL: "wss://example.com/agenterm/client"}
	issued, err := original.createClient("")
	if err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{"", ".sh", ".cmd", ".ps1", ".win"} {
		fresh := &runtimeState{enableShortCode: true, clientURL: original.clientURL}
		w := httptest.NewRecorder()
		fresh.installWrapper("v1.2.3").ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/c/"+issued["short_code"].(string)+suffix, nil))
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("%s status %d", suffix, w.Code)
		}
	}
}

func TestInstallerUsesTokenSecretIndependentlyOfShortCode(t *testing.T) {
	s := &runtimeState{enableShortCode: true, clientURL: "wss://example.com/agenterm/client"}
	issued, err := s.createClient("")
	if err != nil {
		t.Fatal(err)
	}
	token := issued["client_token"].(string)
	decoded, err := protocol.Decode(token)
	if err != nil {
		t.Fatal(err)
	}
	code := issued["short_code"].(string)
	lookup := httptest.NewRequest(http.MethodPost, "/c/"+code, nil)
	lookup.Header.Set(version.Header, version.Protocol)
	response := httptest.NewRecorder()
	s.installWrapper("v1.2.3").ServeHTTP(response, lookup)
	if response.Code != http.StatusOK {
		t.Fatalf("short-code lookup: %d", response.Code)
	}
	for _, suffix := range []string{".sh", ".cmd", ".ps1"} {
		for i := 0; i < 2; i++ {
			w := httptest.NewRecorder()
			s.installWrapper("v1.2.3").ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/c/"+decoded.Secret+suffix, nil))
			if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), token) || strings.Contains(w.Body.String(), issued["control_token"].(string)) {
				t.Fatalf("token installer %s: %d", suffix, w.Code)
			}
		}
	}
	s.mu.Lock()
	s.revokeTokensLocked(map[string]bool{decoded.Secret: true})
	s.mu.Unlock()
	w := httptest.NewRecorder()
	s.installWrapper("v1.2.3").ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/c/"+decoded.Secret, nil))
	if strings.Contains(w.Body.String(), token) {
		t.Fatal("revoked token returned by installer")
	}
}

func TestCMDInvitationBootstrap(t *testing.T) {
	s := &runtimeState{enableShortCode: true, clientURL: "wss://example.com/staging/client"}
	issued, err := s.createClientMode("", createClientArgs{TimeoutSeconds: 300, ConnectionMode: "temporary"})
	if err != nil {
		t.Fatal(err)
	}
	code := issued["short_code"].(string)
	h := s.installWrapper("v1.2.3")
	for _, method := range []string{http.MethodHead, http.MethodGet} {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(method, "/c/"+code+".win", nil)
		r.Host = "untrusted.example"
		h.ServeHTTP(w, r)
		if w.Code != 200 || w.Header().Get("Content-Type") != "text/plain; charset=utf-8" ||
			w.Header().Get("Cache-Control") != "no-store" || w.Header().Get(protocol.ConnectionModeHeader) != "temporary" {
			t.Fatalf("invalid bootstrap response: %d %v", w.Code, w.Header())
		}
		want := ""
		if method == http.MethodGet {
			want = cmdBootstrap("https://example.com/staging/c/" + code)
		}
		if w.Body.String() != want {
			t.Fatal("bootstrap must preserve the alias and use only the configured server URL")
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.shortCodes[code].redemptions != 0 {
		t.Fatal("fetching the launcher consumed the invitation")
	}
}
