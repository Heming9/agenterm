package service

import (
	"agenterm/internal/protocol"
	terminal "agenterm/internal/terminalapi"
	"agenterm/internal/version"
	"net/http"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestSingleDeviceResumeTakeover(t *testing.T) {
	h := newMultiHarness(t, 1)
	issued := h.call(t, "admin-test", "create_client", map[string]any{}, false).(map[string]any)
	token := deviceTokenFromControl(issued["control_token"].(string))
	decoded, err := protocol.Decode(token)
	if err != nil {
		t.Fatal(err)
	}
	first, response, err := dialWithResume(decoded, "")
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	resume := response.Header.Get(protocol.ResumeCredentialHeader)
	if len(resume) < 32 {
		t.Fatal("missing resume credential")
	}
	for _, key := range []string{"", "wrong"} {
		assertResumeRejected(t, decoded, key)
	}
	second, response, err := dialWithResume(decoded, resume)
	if err != nil {
		t.Fatalf("resume rejected: %v", err)
	}
	defer second.Close()
	if response.Header.Get(protocol.ResumeCredentialHeader) != resume {
		t.Fatal("resume credential changed during takeover")
	}
	first.SetReadDeadline(time.Now().Add(time.Second))
	if _, _, err := first.ReadMessage(); err == nil {
		t.Fatal("old connection remained open")
	}
	dropDevice(t, second, connectedDevice(t, h.s, decoded.Secret))
	third, response, err := dialWithResume(decoded, "")
	if err != nil {
		t.Fatalf("new device rejected after disconnect: %v", err)
	}
	defer third.Close()
	if response.Header.Get(protocol.ResumeCredentialHeader) == resume {
		t.Fatal("new device reused prior resume credential")
	}
	assertResumeRejected(t, decoded, resume)
}

func dialWithResume(token protocol.Token, resume string) (*websocket.Conn, *http.Response, error) {
	headers := http.Header{"Authorization": {"Bearer " + token.Secret}, version.Header: {version.Protocol}, protocol.ClientAPIHeader: {terminal.APIVersion}}
	if resume != "" {
		headers.Set(protocol.ResumeCredentialHeader, resume)
	}
	return websocket.DefaultDialer.Dial(token.ConnectionURL(), headers)
}

func connectedDevice(t *testing.T, s *runtimeState, secret string) *client {
	t.Helper()
	devices, err := s.waitForClients(t.Context(), secret, time.Second)
	if err != nil || len(devices) != 1 {
		t.Fatalf("expected one online device: %v, %v", devices, err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.clients[devices[0].ID]
}

func dropDevice(t *testing.T, conn *websocket.Conn, c *client) {
	t.Helper()
	conn.Close()
	select {
	case <-c.done:
	case <-time.After(time.Second):
		t.Fatal("server did not observe disconnect")
	}
}

func assertResumeRejected(t *testing.T, token protocol.Token, resume string) {
	t.Helper()
	conn, response, err := dialWithResume(token, resume)
	if conn != nil {
		conn.Close()
	}
	if response != nil {
		defer response.Body.Close()
	}
	if err == nil || response == nil || response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected unauthorized: %v, %v", response, err)
	}
}

func TestOfflineResumeWindowAfterInvitationExpiry(t *testing.T) {
	for _, multi := range []bool{false, true} {
		name := "single-device"
		if multi {
			name = "multi-device"
		}
		t.Run(name, func(t *testing.T) {
			h := newMultiHarness(t, 1)
			encoded := h.create(t, multi)
			token, _ := protocol.Decode(encoded)
			first, response, err := dialWithResume(token, "")
			if err != nil {
				t.Fatal(err)
			}
			defer first.Close()
			resume := response.Header.Get(protocol.ResumeCredentialHeader)
			original := connectedDevice(t, h.s, token.Secret)
			started := time.Now()
			h.s.mu.Lock()
			h.s.clientOwners[token.Secret].expires = started.Add(-time.Hour)
			h.s.mu.Unlock()
			dropDevice(t, first, original)

			h.s.mu.Lock()
			deadline := original.resume.expires
			h.s.cleanupTokensLocked(time.Now())
			h.s.mu.Unlock()
			if deadline.Before(started.Add(10*time.Minute)) || deadline.After(time.Now().Add(10*time.Minute)) {
				t.Fatalf("expected a 10-minute window from disconnect, got %v", deadline.Sub(started))
			}
			h.call(t, encoded, "list_client", map[string]any{"wait_ms": 1}, false)
			assertResumeRejected(t, token, "")
			assertResumeRejected(t, token, "invalid-resume")
			reconnected, _, err := dialWithResume(token, resume)
			if err != nil {
				t.Fatal(err)
			}
			defer reconnected.Close()
			current := connectedDevice(t, h.s, token.Secret)
			if current == original {
				t.Fatal("device did not reconnect")
			}
			dropDevice(t, reconnected, current)
			h.s.mu.Lock()
			current.resume.expires = time.Now().Add(-time.Second)
			h.s.mu.Unlock()
			assertResumeRejected(t, token, resume)
		})
	}
}

func TestControllerRevokesOfflineResume(t *testing.T) {
	h := newMultiHarness(t, 1)
	encoded := h.create(t, false)
	token, _ := protocol.Decode(encoded)
	conn, response, err := dialWithResume(token, "")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	device := connectedDevice(t, h.s, token.Secret)
	dropDevice(t, conn, device)
	h.s.mu.Lock()
	h.s.clientOwners[token.Secret].expires = time.Now().Add(-time.Second)
	h.s.mu.Unlock()
	h.call(t, encoded, "close_client", map[string]any{}, false)
	assertResumeRejected(t, token, response.Header.Get(protocol.ResumeCredentialHeader))
}

func TestMultiDeviceClosePreservesOtherResume(t *testing.T) {
	h := newMultiHarness(t, 2)
	encoded := h.create(t, true)
	token, _ := protocol.Decode(encoded)
	first, response, err := dialWithResume(token, "")
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	device := connectedDevice(t, h.s, token.Secret)
	_, otherID := h.connect(t, encoded, "other device")
	h.s.mu.Lock()
	h.s.clientOwners[token.Secret].expires = time.Now().Add(-time.Second)
	h.s.mu.Unlock()
	dropDevice(t, first, device)
	h.call(t, encoded, "close_client", map[string]any{"client_ids": []string{otherID}}, false)
	reconnected, _, err := dialWithResume(token, response.Header.Get(protocol.ResumeCredentialHeader))
	if err != nil {
		t.Fatal(err)
	}
	defer reconnected.Close()
	connectedDevice(t, h.s, token.Secret)
}

func TestExpiredResumeDoesNotExpireInvitation(t *testing.T) {
	h := newMultiHarness(t, 1)
	token, _ := protocol.Decode(h.create(t, false))
	first, response, err := dialWithResume(token, "")
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	device := connectedDevice(t, h.s, token.Secret)
	dropDevice(t, first, device)
	h.s.mu.Lock()
	device.resume.expires = time.Now().Add(-time.Second)
	h.s.mu.Unlock()
	assertResumeRejected(t, token, response.Header.Get(protocol.ResumeCredentialHeader))
	fresh, _, err := dialWithResume(token, "")
	if err != nil {
		t.Fatalf("still-valid invitation rejected: %v", err)
	}
	defer fresh.Close()
	connectedDevice(t, h.s, token.Secret)
}
