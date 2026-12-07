package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"agenterm/internal/protocol"
)

func TestUnusedTokenCleanupWithAndWithoutQuota(t *testing.T) {
	for _, quota := range []int{0, 2} {
		s := &runtimeState{enableShortCode: true, clientURL: "wss://example.com/agenterm/client", maxClientsPerIP: quota}
		issued, err := s.createClient("192.0.2.1")
		if err != nil {
			t.Fatal(err)
		}
		token := issued["client_token"].(string)
		decoded, _ := protocol.Decode(token)
		s.cleanupTokensLocked(s.clientOwners[decoded.Secret].expires)
		if len(s.tokens)+len(s.clientOwners)+len(s.multiDevice)+len(s.shortCodes) != 0 {
			t.Fatalf("quota=%d: expired token or associated state retained", quota)
		}
	}
}

func TestTokenKeepsOriginalDeadlineAcrossReconnect(t *testing.T) {
	h := newMultiHarness(t, 0)
	issued := h.call(t, "admin-test", "create_client", map[string]any{
		"timeout_seconds": 86400,
	}, false).(map[string]any)
	token := deviceTokenFromControl(issued["control_token"].(string))
	decoded, _ := protocol.Decode(token)
	h.s.mu.Lock()
	deadline := h.s.clientOwners[decoded.Secret].expires
	h.s.mu.Unlock()

	first, id := h.connect(t, token, "first")
	h.s.mu.Lock()
	disconnected := h.s.clients[id].done
	h.s.mu.Unlock()
	first.Close()
	select {
	case <-disconnected:
	case <-time.After(2 * time.Second):
		t.Fatal("client did not disconnect")
	}

	h.s.mu.Lock()
	// Simulate periodic cleanup well past the old offline timeout.
	h.s.cleanupTokensLocked(time.Now().Add(time.Hour))
	owner := h.s.clientOwners[decoded.Secret]
	h.s.mu.Unlock()
	if owner == nil || !owner.expires.Equal(deadline) {
		t.Fatal("disconnect changed the invitation deadline")
	}

	h.connect(t, token, "reconnected")
	h.s.mu.Lock()
	defer h.s.mu.Unlock()
	if got := h.s.clientOwners[decoded.Secret].expires; !got.Equal(deadline) {
		t.Fatalf("reconnect changed deadline from %v to %v", deadline, got)
	}
}

func TestTokenCleanupRunsWithoutNewRequests(t *testing.T) {
	s := &runtimeState{enableShortCode: true, clientURL: "wss://example.com/agenterm/client"}
	issued, err := s.createClient("")
	if err != nil {
		t.Fatal(err)
	}
	decoded, _ := protocol.Decode(issued["client_token"].(string))
	s.clientOwners[decoded.Secret].expires = time.Now().Add(-time.Second)
	// The single startup credential remains reusable for console invitations.
	s.tokens["startup"] = "startup-secret"
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.cleanupLoop(ctx, time.Millisecond)
	}()
	defer func() { cancel(); <-done }()
	deadline := time.Now().Add(2 * time.Second)
	for {
		s.mu.Lock()
		_, expiredRetained := s.tokens[issued["client_token"].(string)]
		clean := !expiredRetained && len(s.tokens) == 1 && s.tokens["startup"] == "startup-secret" &&
			len(s.clientOwners)+len(s.shortCodes)+len(s.multiDevice) == 0
		s.mu.Unlock()
		if clean {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("periodic cleanup did not reclaim expired state")
		}
		time.Sleep(time.Millisecond)
	}
}

func TestOfflineExpiryRejectedBeforeCleanup(t *testing.T) {
	h := newMultiHarness(t, 0)
	token := h.create(t, false)
	decoded, err := protocol.Decode(token)
	if err != nil {
		t.Fatal(err)
	}
	ws, _ := h.connect(t, token, "expiry")
	ws.Close()
	deadline := time.Now().Add(2 * time.Second)
	for {
		h.s.mu.Lock()
		owner := h.s.clientOwners[decoded.Secret]
		offline := !h.s.hasClientLocked(decoded.Secret)
		if offline {
			owner.expires = time.Now().Add(-time.Second)
		}
		h.s.mu.Unlock()
		if offline {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("client did not disconnect")
		}
		time.Sleep(time.Millisecond)
	}
	conn, response, err := h.dial(token, "expired-before-cleanup")
	if err == nil {
		conn.Close()
		t.Fatal("expired token was accepted before cleanup")
	}
	if response == nil || response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected unauthorized, got %v, %v", response, err)
	}
	response.Body.Close()
}

func TestExpiredTokenPreservesOnlineControl(t *testing.T) {
	h := newMultiHarness(t, 0)
	token := h.create(t, true)
	decoded, _ := protocol.Decode(token)
	conn, id := h.connect(t, token, "online before expiry")
	go serveTestDevice(conn, "online", nil, nil)

	h.s.mu.Lock()
	disconnected := h.s.clients[id].done
	expires := time.Now().Add(-time.Second)
	h.s.clientOwners[decoded.Secret].expires = expires
	h.s.cleanupTokensLocked(expires)
	h.s.mu.Unlock()

	additional, response, err := h.dial(token, "new after expiry")
	if additional != nil {
		additional.Close()
	}
	if err == nil || response == nil || response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected new connection to be rejected: response=%v err=%v", response, err)
	}
	response.Body.Close()
	invitation := httptest.NewRecorder()
	h.s.installWrapper(installerTestTag).ServeHTTP(invitation, httptest.NewRequest(http.MethodGet, "/c/"+decoded.Secret, nil))
	if invitation.Code != http.StatusUnauthorized {
		t.Fatalf("expired invitation is still available: %d", invitation.Code)
	}
	list := h.call(t, token, "list_client", map[string]any{}, false).(map[string]any)["clients"].([]any)
	if len(list) != 1 || list[0].(map[string]any)["client_id"] != id {
		t.Fatalf("expected original device to stay online: %v", list)
	}
	result := h.call(t, token, "execute_command", map[string]any{"client_id": id, "command": "check"}, false).(map[string]any)
	if !strings.HasPrefix(result["output"].(string), "online:check") {
		t.Fatalf("unexpected command result: %v", result)
	}

	conn.Close()
	select {
	case <-disconnected:
	case <-time.After(2 * time.Second):
		t.Fatal("client did not disconnect")
	}
	h.s.mu.Lock()
	defer h.s.mu.Unlock()
	now := time.Now()
	h.s.cleanupTokensLocked(now)
	if h.s.tokens[token] == "" {
		t.Fatal("cleanup removed an invitation with an active reconnect window")
	}
	h.s.cleanupTokensLocked(now.Add(10 * time.Minute))
	if h.s.tokens[token] != "" || len(h.s.resumeCredentials[decoded.Secret]) != 0 {
		t.Fatal("cleanup retained the invitation or credentials past the reconnect window")
	}
}
