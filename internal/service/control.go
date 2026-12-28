package service

import (
	"agenterm/internal/logging"
	"agenterm/internal/protocol"
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"time"
)

// Version the private API independently of release versions. Additive changes
// remain compatible; incompatible changes require a new API version.
// Version 17 pairs the CMD bootstrap with a Windows CLI that can execute it.
// The runtime constructs the remote P2P script, independently of the frontend.
const controlVersion = "17"
const controlVersionHeader = "X-Agenterm-Control-Version"

type control interface {
	call(context.Context, string, any, any) error
}

type runtimeClient struct {
	http *http.Client
}

func unixTransport(socket string) *http.Transport {
	return &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "unix", socket)
		},
		MaxIdleConnsPerHost: 16,
		IdleConnTimeout:     30 * time.Second,
	}
}

func newRuntimeClient(socket string) *runtimeClient {
	return &runtimeClient{http: &http.Client{Transport: unixTransport(socket)}}
}

// A distinct scoped prefix keeps token failures outside the admin limiter.
func looksLikeScopedCredential(token, adminKey string) bool {
	return strings.HasPrefix(token, "Agenterm_") && !strings.HasPrefix(adminKey, "Agenterm_")
}

func (c *runtimeClient) call(ctx context.Context, method string, in, out any) error {
	body, err := json.Marshal(in)
	if err != nil {
		return err
	}
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://runtime/v1/"+method, bytes.NewReader(body))
	if err != nil {
		return err
	}
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set(controlVersionHeader, controlVersion)
	if id := logging.RequestID(ctx); id != "" {
		r.Header.Set(logging.RequestIDHeader, id)
	}
	response, err := c.http.Do(r)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return failBecause(protocol.RuntimeUnavailable, "Agenterm runtime unavailable", err)
	}
	defer response.Body.Close()
	identity := identityFromHeaders(response.Header)
	if response.StatusCode == http.StatusUpgradeRequired ||
		(identity.APIVersion != "" && identity.APIVersion != controlVersion) ||
		(response.StatusCode == http.StatusOK && identity.APIVersion != controlVersion) {
		_ = response.Body.Close()
		return c.incompatibleRuntime(ctx, identity)
	}
	if response.StatusCode != http.StatusOK {
		var ce controlError
		if err := json.NewDecoder(io.LimitReader(response.Body, 8192)).Decode(&ce); err != nil {
			if response.StatusCode == http.StatusNotFound || response.StatusCode == http.StatusMethodNotAllowed {
				return invalidRuntimeResponse(err)
			}
			return &controlError{Status: response.StatusCode, Code: protocol.ErrorForStatus(response.StatusCode), Message: http.StatusText(response.StatusCode)}
		}
		ce.Status = response.StatusCode
		if protocol.StatusForError(ce.Code) == 0 {
			legacyControlError(method, &ce)
		}
		return &ce
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, 16<<20)).Decode(out); err != nil {
		return invalidRuntimeResponse(err)
	}
	return nil
}

func controlCall[T any](ctx context.Context, c control, method string, in any) (T, error) {
	var out T
	err := c.call(ctx, method, in, &out)
	return out, err
}

type requestIdentity struct {
	Header     http.Header
	RemoteAddr string
}

func (i requestIdentity) request() *http.Request {
	return &http.Request{Header: i.Header, RemoteAddr: i.RemoteAddr}
}

type runtimeConfig struct {
	ConnectionModePolicy bool
	ClientURL            string
	PID                  int
	ShortCodeEnabled     *bool
}

type targetRequest struct {
	Principal mcpPrincipal
	Token     string
}

type toolRequest[T any] struct {
	Secret string
	Args   T
}

type createRequest struct {
	IP   string
	Args createClientArgs
}

// The frontend reads these fields from the versioned runtime response.
type createClientCredentials struct {
	DeviceToken  string `json:"client_token"`
	ControlToken string `json:"control_token"`
	ExpiresAt    string `json:"expires_at"`
	ShortCode    string `json:"short_code"`
}

type invitationRequest struct {
	Identity requestIdentity
	Secret   string
	Consume  bool
}

type installerInvitation struct {
	Token          string
	DeviceToken    bool
	TokenExpiresAt string
	TokenState     string
}

func registerControl[I, O any](mux *http.ServeMux, method string, f func(context.Context, I) (O, error)) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		setRuntimeIdentityHeaders(w.Header())
		fail := func(failure *controlError) {
			w.Header().Set(protocol.ErrorCodeHeader, failure.Code)
			w.WriteHeader(failure.Status)
			_ = json.NewEncoder(w).Encode(failure)
		}
		if r.Header.Get(controlVersionHeader) != controlVersion {
			fail(errorWithCode(protocol.RuntimeIncompatible, "incompatible runtime API version"))
			return
		}
		var in I
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2<<20))
		if err := decoder.Decode(&in); err != nil {
			fail(invalidRequestBody(err))
			return
		}
		out, err := f(r.Context(), in)
		if err != nil {
			fail(publicControlError(err))
			return
		}
		_ = json.NewEncoder(w).Encode(out)
	})
	mux.Handle("POST /v1/"+method, observeHTTP(handler, true, func(*http.Request) string { return "/v1/" + method }))
}

// Only the runtime constructs this handler. It is reachable exclusively over a
// private, owner-only Unix socket; principals from server are trusted local RPC.
func (s *runtimeState) controlHandler(shutdown ...context.CancelFunc) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+runtimeInfoPath, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(currentRuntimeIdentity())
	})
	registerControl(mux, "config", func(context.Context, struct{}) (runtimeConfig, error) {
		return runtimeConfig{ClientURL: s.clientURL, PID: os.Getpid(), ShortCodeEnabled: &s.enableShortCode, ConnectionModePolicy: true}, nil
	})
	registerControl(mux, "runtime/check", s.checkRuntimeSettings)
	registerControl(mux, "runtime/shutdown", func(context.Context, struct{}) (bool, error) {
		if len(shutdown) == 0 {
			return false, errorWithCode(protocol.RuntimeUnavailable, "runtime shutdown is unavailable")
		}
		shutdown[0]()
		return true, nil
	})
	registerControl(mux, "authenticate", func(_ context.Context, identity requestIdentity) (mcpPrincipal, error) {
		r := identity.request()
		header := r.Header.Get("Authorization")
		token := strings.TrimPrefix(header, "Bearer ")
		s.mu.Lock()
		secret, ok := s.controlSecretLocked(token)
		s.mu.Unlock()
		admin := (s.noPassword && header == "") || (s.adminKey != "" && header == "Bearer "+token && subtle.ConstantTimeCompare([]byte(token), []byte(s.adminKey)) == 1)
		scoped := header == "Bearer "+token && ok
		authenticate := s.authorizeAdmin
		if !admin && (scoped || looksLikeScopedCredential(token, s.adminKey)) {
			authenticate = s.authorize
		}
		if status, err := authenticate(r, admin || scoped); err != nil {
			return mcpPrincipal{}, authControlError(status, err)
		}
		ip, _ := s.requestIP(r)
		return mcpPrincipal{Admin: admin, Secret: secret, IP: ip}, nil
	})
	registerControl(mux, "target", func(_ context.Context, in targetRequest) (string, error) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if in.Principal.Admin {
			secret, ok := s.controlSecretLocked(in.Token)
			if ok {
				return secret, nil
			}
			return "", nil
		}
		if s.validSecretLocked(in.Principal.Secret) {
			return in.Principal.Secret, nil
		}
		return "", nil
	})
	registerControl(mux, "create", func(_ context.Context, in createRequest) (map[string]any, error) {
		return s.createClientMode(in.IP, in.Args)
	})
	registerControl(mux, "clients", func(ctx context.Context, in toolRequest[listClientsArgs]) ([]clientInfo, error) {
		return s.waitForClients(ctx, in.Secret, time.Duration(in.Args.WaitMS)*time.Millisecond)
	})
	registerControl(mux, "clients/close", func(ctx context.Context, in toolRequest[closeClientArgs]) (closeClientResult, error) {
		return s.closeClients(ctx, in.Secret, in.Args.ClientIDs)
	})
	registerControl(mux, "p2p/start", s.startP2P)
	registerControl(mux, "p2p/signal", s.p2pSignal)
	registerControl(mux, "terminal/execute", s.executeCommand)
	registerControl(mux, "terminal/read", s.readSession)
	registerControl(mux, "terminal/list", s.listSessions)
	registerControl(mux, "terminal/control", s.controlSession)
	registerControl(mux, "invitation", func(_ context.Context, in invitationRequest) (installerInvitation, error) {
		secret := in.Secret
		shortCode := len(secret) == shortCodeLength
		if shortCode && !s.enableShortCode {
			return installerInvitation{}, errorWithCode(protocol.NotFound, http.StatusText(http.StatusNotFound))
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		var entry installerInvitation
		var exists bool
		if shortCode {
			entry.Token, exists = s.shortCodes.lookup(secret)
			if exists {
				candidate, ok := s.tokens[entry.Token]
				exists = ok && !s.multiDevice[candidate] && s.tokenUnexpiredLocked(candidate)
			}
		} else {
			for token, candidate := range s.tokens {
				if candidate == secret && s.tokenUnexpiredLocked(candidate) {
					entry = installerInvitation{Token: token, DeviceToken: true}
					exists = true
					break
				}
			}
		}
		var status int
		var err error
		if shortCode {
			status, err = s.authorizeShortCode(in.Identity.request(), exists, in.Consume)
		} else {
			status, err = s.authorize(in.Identity.request(), exists)
		}
		if err != nil {
			if status == http.StatusUnauthorized {
				return installerInvitation{}, localizedError(protocol.InvalidInvitation, "invitation.invalid.expired.or.already.used")
			}
			return installerInvitation{}, authControlError(status, err)
		}
		// An online single-device credential cannot be used to start another
		// client or disclose its token. Keep it for reconnect after disconnect.
		candidate := s.tokens[entry.Token]
		owner := s.clientOwners[candidate]
		online := s.hasClientLocked(candidate)
		if !s.multiDevice[candidate] && (s.connecting[candidate] > 0 || online) {
			return installerInvitation{}, localizedError(protocol.InvalidInvitation, "invitation.invalid.expired.or.already.used")
		}
		if !in.Consume && owner != nil {
			if !owner.expires.IsZero() {
				entry.TokenExpiresAt = owner.expires.UTC().Format(time.RFC3339)
			}
			entry.TokenState = "initial"
			if owner.used && !online {
				entry.TokenState = "offline"
			}
		}
		if in.Consume && shortCode {
			key := secret
			if _, ok := s.shortCodes[key]; !ok {
				key = strings.ToLower(key)
			}
			code := s.shortCodes[key]
			code.redemptions++
			if code.redemptions >= maxShortCodeRedemptions {
				delete(s.shortCodes, key)
			} else {
				s.shortCodes[key] = code
			}
		}
		return entry, nil
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		setRuntimeIdentityHeaders(w.Header())
		mux.ServeHTTP(w, r)
	})
}
