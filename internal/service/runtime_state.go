package service

import (
	"agenterm/internal/i18n"
	"agenterm/internal/logging"
	terminal "agenterm/internal/terminalapi"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"fmt"
	"log"
	"log/slog"
	"math/big"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"agenterm/internal/protocol"
	"github.com/gorilla/websocket"
)

type client struct {
	log       *slog.Logger
	info      clientInfo
	secret    string
	resume    *resumeCredential
	conn      *websocket.Conn
	write     sync.Mutex
	mu        sync.Mutex
	pending   map[string]chan protocol.Message
	closed    bool
	closing   bool // guarded by runtimeState.mu; prevents new routing during close
	done      chan struct{}
	latencyMS int64 // Latest heartbeat RTT; guarded by mu. Zero means unmeasured.
}

func (c *client) logger() *slog.Logger {
	if c.log != nil {
		return c.log
	}
	return slog.Default().With("client_id", c.info.ID)
}

func (c *client) send(m protocol.Message) error {
	c.write.Lock()
	defer c.write.Unlock()
	c.mu.Lock()
	closed := c.closed
	c.mu.Unlock()
	if closed {
		return localizedError(protocol.ClientDisconnected, "client.disconnected")
	}
	if err := c.conn.SetWriteDeadline(time.Now().Add(protocol.WriteTimeout)); err != nil {
		return err
	}
	return c.conn.WriteJSON(m)
}

type runtimeState struct {
	startupSettings *runtimeSettings
	adminKey        string
	noPassword      bool
	clientURL       string
	enableShortCode bool
	clientIPHeader  string                      // empty uses the directly connected peer IP
	tokens          map[string]string           // full token -> client credential
	clients         map[string]*client          // six-character client ID -> connection
	connecting      map[string]int              // client credential -> handshakes in progress
	stopping        bool                        // guarded by mu
	clientWaiters   map[string]*clientWaitState // client credential -> active connection waits
	multiDevice     map[string]bool             // client credential -> multi-device mode
	mu              sync.Mutex
	limiter         authLimiter
	adminLimiter    authLimiter
	shortCodes      shortCodeStore // code -> connection token and redemption count
	maxClientsPerIP int
	clientOwners    map[string]*clientOwner // client secret -> issuing IP and lifecycle
	p2pRooms        map[string]*p2pRoom

	// Device resume credentials are scoped to the invitation that issued them.
	resumeCredentials map[string]map[[sha256.Size]byte]*resumeCredential
}

func random() string {
	return randomBytes(24)
}

func randomBytes(size int) string {
	b := make([]byte, size)
	if _, err := rand.Read(b); err != nil {
		log.Fatal(err)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}
func randomManagementKey() string {
	const alphabet = "0123456789abcdefghijklmnopqrstuvwxyz"
	var key strings.Builder
	for i := 0; i < 10; i++ {
		n, err := rand.Int(rand.Reader, big.NewInt(int64(len(alphabet))))
		if err != nil {
			log.Fatal(err)
		}
		key.WriteByte(alphabet[n.Int64()])
	}
	return key.String()
}

// controlSecretLocked authenticates a scoped control credential, never a device token.
func (s *runtimeState) controlSecretLocked(value string) (string, bool) {
	token, key, ok := strings.Cut(value, ":")
	if !ok || key == "" {
		return "", false
	}
	secret, ok := s.tokens[token]
	if !ok || !s.controlTokenUsableLocked(secret) {
		return "", false
	}
	owner := s.clientOwners[secret]
	if owner == nil {
		return "", false
	}
	hash := sha256.Sum256([]byte(key))
	if subtle.ConstantTimeCompare(hash[:], owner.controlKeyHash[:]) != 1 {
		return "", false
	}
	return secret, true
}

func (s *runtimeState) tokenUnexpiredLocked(secret string) bool {
	owner := s.clientOwners[secret]
	return owner == nil || owner.expires.IsZero() || time.Now().Before(owner.expires)
}

// Control remains available for online devices and devices that can still reconnect.
func (s *runtimeState) controlTokenUsableLocked(secret string) bool {
	return s.tokenUnexpiredLocked(secret) || s.hasClientLocked(secret) || time.Now().Before(s.resumeDeadlineLocked(secret))
}

func (s *runtimeState) validSecretLocked(secret string) bool {
	return s.controlTokenUsableLocked(secret) && s.registeredSecretLocked(secret)
}

func (s *runtimeState) registeredSecretLocked(secret string) bool {
	for _, candidate := range s.tokens {
		if candidate == secret {
			return true
		}
	}
	return false
}

// validClientRoute binds the displayed public identifier to the authenticated token.
func (s *runtimeState) validClientRoute(secret, path, resume string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if resume == "" {
		if !s.tokenUnexpiredLocked(secret) {
			return false
		}
	} else if !s.resumeCredentials[secret][sha256.Sum256([]byte(resume))].usable(time.Now()) {
		return false
	}
	for encoded, candidate := range s.tokens {
		if candidate != secret {
			continue
		}
		token, err := protocol.Decode(encoded)
		if err != nil {
			continue
		}
		u, err := url.Parse(token.ConnectionURL())
		if err == nil && u.Path == path {
			return true
		}
	}
	return false
}

func (s *runtimeState) reserveConnection(secret, rawResume string) (string, *resumeCredential, *controlError) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopping {
		return "", nil, errorWithCode(protocol.RuntimeUnavailable, http.StatusText(http.StatusServiceUnavailable))
	}
	unauthorized := errorWithCode(protocol.Unauthorized, serverText("unauthorized"))
	var resume *resumeCredential
	if rawResume == "" {
		if !s.tokenUnexpiredLocked(secret) {
			return "", nil, unauthorized
		}
	} else {
		resume = s.resumeCredentials[secret][sha256.Sum256([]byte(rawResume))]
		if !resume.usable(time.Now()) || resume.connecting {
			return "", nil, unauthorized
		}
	}
	if !s.registeredSecretLocked(secret) {
		return "", nil, unauthorized
	}
	var previous *client
	if resume != nil {
		previous = resume.client
	}
	if !s.multiDevice[secret] {
		if s.connecting[secret] > 0 {
			return "", nil, unauthorized
		}
		for _, existing := range s.clients {
			if existing.secret == secret && existing != previous {
				return "", nil, unauthorized
			}
		}
	}
	if owner := s.clientOwners[secret]; previous == nil && owner != nil && s.maxClientsPerIP > 0 {
		if _, occupied := s.slotsForIP(owner.ip); occupied >= s.maxClientsPerIP {
			return "", nil, connectionLimitError()
		}
	}
	if s.connecting == nil {
		s.connecting = make(map[string]int)
	}
	s.connecting[secret]++
	if resume != nil {
		resume.connecting = true
	} else {
		rawResume = randomBytes(32)
	}
	return rawResume, resume, nil
}

func (s *runtimeState) connect(w http.ResponseWriter, r *http.Request) {
	secret := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	rawResume := r.Header.Get(protocol.ResumeCredentialHeader)
	if status, err := s.authorize(r, r.Header.Get("Authorization") == "Bearer "+secret && s.validClientRoute(secret, r.URL.Path, rawResume)); err != nil {
		writeControlError(w, authControlError(status, err))
		return
	}
	if !acceptClientVersion(w, r) {
		return
	}
	s.mu.Lock()
	owner := s.clientOwners[secret]
	temporaryOnly := owner != nil && owner.temporaryOnly
	s.mu.Unlock()
	if temporaryOnly {
		w.Header().Set(protocol.ConnectionModeHeader, protocol.TemporaryConnectionMode)
		if r.Header.Get(protocol.ConnectionModeHeader) != protocol.TemporaryConnectionMode {
			writeControlError(w, localizedError(protocol.TemporaryModeRequired, "connection.mode.temporary.required"))
			return
		}
	}
	rawResume, resume, rejection := s.reserveConnection(secret, rawResume)
	if rejection != nil {
		writeControlError(w, rejection)
		return
	}
	w.Header().Set(protocol.ResumeCredentialHeader, rawResume)
	w.Header().Set(protocol.HeartbeatHeader, "1")
	w.Header().Set(protocol.ClientAPIHeader, terminal.APIVersion)
	upgrader := websocket.Upgrader{
		HandshakeTimeout: protocol.WriteTimeout,
		Error: func(w http.ResponseWriter, _ *http.Request, status int, _ error) {
			writeStatusError(w, status, http.StatusText(status))
		},
		CheckOrigin: func(r *http.Request) bool { return r.Header.Get("Origin") == "" },
	}
	conn, err := upgrader.Upgrade(w, r, w.Header())
	s.mu.Lock()
	s.connecting[secret]--
	if s.connecting[secret] == 0 {
		delete(s.connecting, secret)
	}
	if resume != nil {
		resume.connecting = false
	}
	if err != nil {
		s.mu.Unlock()
		return
	}
	// The handshake can overlap revocation, expiry, or an explicit close of the old device.
	if s.stopping {
		s.mu.Unlock()
		_ = conn.Close()
		return
	}
	valid := s.tokenUnexpiredLocked(secret)
	if resume != nil {
		valid = s.resumeCredentials[secret][resume.hash] == resume && resume.usable(time.Now())
	}
	if !valid || !s.registeredSecretLocked(secret) {
		s.mu.Unlock()
		_ = conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.ClosePolicyViolation, "registration cancelled"), time.Now().Add(time.Second))
		_ = conn.Close()
		return
	}
	var previous *client
	if resume == nil {
		resume = s.newResumeCredentialLocked(secret, rawResume)
	} else {
		previous = resume.client
	}
	if previous != nil {
		previous.closing = true
		previous.mu.Lock()
		previous.closed = true
		previous.mu.Unlock()
		s.closeP2PClientLocked(previous, "client reconnected")
		delete(s.clients, previous.info.ID)
	}
	id := s.newClientIDLocked()
	c := &client{conn: conn, secret: secret, resume: resume, done: make(chan struct{}), pending: make(map[string]chan protocol.Message), info: clientInfo{
		ID: id, ConnectedAt: time.Now().UTC(),
		Environment: clientEnvironment{
			Hostname:        metadataHeader(r, protocol.HostnameHeader),
			Platform:        metadataHeader(r, protocol.PlatformHeader),
			Arch:            metadataHeader(r, protocol.ArchHeader),
			DefaultShell:    defaultShellHeader(r),
			SupportedShells: supportedShellsHeader(r),
			DefaultCwd:      metadataHeader(r, protocol.DefaultCwdHeader),
			ClientVersion:   clientReleaseVersion(r),
			SessionControls: capabilityHeader(r, protocol.SessionControlsHeader, "interrupt", "eof"),
			TerminalAPI:     r.Header.Get(protocol.ClientAPIHeader) == terminal.APIVersion,
			P2P:             r.Header.Get(protocol.P2PCapabilityHeader) == "1",
		},
	}}
	if s.clients == nil {
		s.clients = make(map[string]*client)
	}
	s.clients[id] = c
	resume.client = c
	resume.expires = time.Time{}
	if owner := s.clientOwners[secret]; owner != nil {
		owner.used = true
	}
	s.notifyClientWaitersLocked(secret)
	c.log = logging.FromContext(r.Context()).With("client_id", id)
	s.mu.Unlock()
	if previous != nil {
		_ = previous.conn.Close()
	}
	c.logger().Info("client connected", "platform", c.info.Environment.Platform, "client_version", c.info.Environment.ClientVersion)
	go func() {
		var disconnectErr error
		disconnectReason := "read_failed"
		stopHeartbeat := c.startHeartbeat(protocol.HeartbeatInterval, protocol.HeartbeatTimeout)
		defer func() {
			defer close(c.done)
			conn.Close()
			stopHeartbeat()
			s.mu.Lock()
			s.closeP2PClientLocked(c, "client disconnected")

			if s.clients[id] == c {
				delete(s.clients, id)
				if !c.closing {
					resume.client = nil
					resume.expires = time.Now().Add(resumeTimeout)
				}
			}
			s.mu.Unlock()
			c.mu.Lock()
			c.closed = true
			for _, ch := range c.pending {
				close(ch)
			}
			c.pending = make(map[string]chan protocol.Message)
			c.mu.Unlock()
			code := 0
			if closeErr, ok := disconnectErr.(*websocket.CloseError); ok {
				code = closeErr.Code
				if code == websocket.CloseNormalClosure || code == websocket.CloseGoingAway {
					disconnectReason = "peer_closed"
				}
			}
			level := slog.LevelWarn
			if disconnectReason == "peer_closed" {
				level = slog.LevelInfo
			}
			c.logger().Log(context.Background(), level, "client disconnected", "duration_ms", time.Since(c.info.ConnectedAt).Milliseconds(),
				"reason", disconnectReason, "close_code", code, "error_kind", logging.ErrorKind(disconnectErr))
		}()
		conn.SetReadLimit(2 << 20)
		for {
			var m protocol.Message
			if err := conn.ReadJSON(&m); err != nil {
				disconnectErr = err
				return
			}

			if m.Type == "p2p_done" {
				s.mu.Lock()
				s.p2pCommandDoneLocked(c, m)
				s.mu.Unlock()
			}
			c.mu.Lock()
			ch := c.pending[m.ID]
			if ch != nil {
				select {
				case ch <- m:
				default:
					disconnectErr = fmt.Errorf("response queue full for request %s", m.ID)
					disconnectReason = "response_queue_full"
					// A peer can choose message IDs; do not log an unvalidated value.
					c.logger().Warn("client response queue full")
					c.mu.Unlock()
					return
				}
			}
			c.mu.Unlock()
		}
	}()
}

func serverText(key string) string { return i18n.Text(i18n.Terminal(), key) }
