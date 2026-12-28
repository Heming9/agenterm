package service

import (
	"agenterm/internal/components"
	"agenterm/internal/p2p"
	"agenterm/internal/protocol"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type p2pStartArgs struct {
	targetArgs
	ClientID string `json:"client_id,omitempty"`
}
type p2pStartInput struct {
	Secret   string
	ClientID string
	Manifest p2p.Manifest
}
type p2pStartData struct {
	BaseURL     string
	Session     string
	LocalID     string
	RemoteID    string
	LocalConfig json.RawMessage
	Diagnostic  *protocol.P2PDiagnostic
	Pending     bool
}
type p2pStartResult struct {
	ConnectionID   string                  `json:"connection_id,omitempty"`
	LocalClientID  string                  `json:"local_client_id,omitempty"`
	RemoteClientID string                  `json:"remote_client_id,omitempty"`
	State          string                  `json:"state"`
	ShellScript    string                  `json:"shell_script,omitempty"`
	CMDScript      string                  `json:"cmd_script,omitempty"`
	Error          string                  `json:"error,omitempty"`
	ErrorCode      string                  `json:"error_code,omitempty"`
	Diagnostic     *protocol.P2PDiagnostic `json:"diagnostic,omitempty"`
	Retryable      bool                    `json:"retryable,omitempty"`
}
type p2pRoom struct {
	id, owner, localToken, remoteToken, localID, remoteID, commandID string
	client                                                           *client
	remoteRegistered, closed, readyClosed                            bool
	error                                                            string
	created                                                          time.Time
	ready                                                            chan struct{}
	offer, answer                                                    []byte
	localCandidate, remoteCandidate                                  []byte
	diagnostic                                                       *protocol.P2PDiagnostic
}
type p2pSignalInput struct {
	Identity                       requestIdentity
	Session, Token, Action, Method string
	Body                           json.RawMessage
}
type p2pSignalResult struct {
	Status int
	Body   json.RawMessage
}

func p2pRandom(size int) string {
	data := make([]byte, size)
	if _, err := rand.Read(data); err != nil {
		panic(err)
	}
	return hex.EncodeToString(data)
}
func (room *p2pRoom) notify() {
	if !room.readyClosed {
		close(room.ready)
		room.readyClosed = true
	}
}
func (s *runtimeState) closeP2PClientLocked(c *client, reason string) {
	for _, room := range s.p2pRooms {
		if room.client == c && !room.closed {
			room.closed = true
			room.error = reason
			room.diagnostic = &protocol.P2PDiagnostic{Stage: "remote_bootstrap", Message: reason, ErrorCode: protocol.ClientDisconnected}
			room.notify()
		}
	}
}
func (s *runtimeState) p2pCommandDoneLocked(c *client, m protocol.Message) {
	for _, room := range s.p2pRooms {
		if room.client == c && room.commandID == m.ID && !room.closed {
			room.closed = true
			if !room.remoteRegistered {
				room.error = "remote p2p-cli initialization failed"
				room.diagnostic = sanitizeP2PDiagnostic(s, room, m.P2PDiagnostic)
			}
			room.notify()
		}
	}
}
func publicBase(clientURL string) string {
	base := strings.TrimSuffix(clientURL, "/client")
	base = strings.Replace(base, "wss://", "https://", 1)
	return strings.Replace(base, "ws://", "http://", 1)
}
func p2pConfig(base string, room *p2pRoom, remote bool) json.RawMessage {
	token := room.localToken
	if remote {
		token = room.remoteToken
	}
	data, _ := json.Marshal(map[string]any{"signal_url": base + "/p2p", "session": room.id, "token": token, "register": true, "timeout_seconds": 300})
	return data
}

func (s *runtimeState) startP2P(ctx context.Context, in p2pStartInput) (p2pStartData, error) {
	s.mu.Lock()
	if !s.validSecretLocked(in.Secret) {
		s.mu.Unlock()
		return p2pStartData{}, localizedError(protocol.Unauthorized, "valid.client.token.is.required")
	}
	c, err := s.targetClientLocked(in.Secret, in.ClientID)
	if err != nil {
		s.mu.Unlock()
		return p2pStartData{}, err
	}
	if !in.Manifest.Supports(c.info.Environment.Platform, c.info.Environment.Arch) {
		s.mu.Unlock()
		return p2pStartData{Diagnostic: &protocol.P2PDiagnostic{Stage: "remote_platform", Message: "p2p-cli artifact unavailable for remote platform"}}, nil
	}
	if s.p2pRooms == nil {
		s.p2pRooms = make(map[string]*p2pRoom)
	}
	var room *p2pRoom
	for id, item := range s.p2pRooms {
		// Signaling credentials expire separately. A live foreground command
		// still owns its connection and must remain reusable until it ends.
		if item.closed || (!item.remoteRegistered && time.Since(item.created) > 5*time.Minute) {
			delete(s.p2pRooms, id)
			continue
		}
		if item.client == c && item.owner == in.Secret {
			room = item
		}
	}
	var message *protocol.Message
	if room == nil {
		if len(s.p2pRooms) >= 1024 {
			s.mu.Unlock()
			return p2pStartData{}, errorWithCode(protocol.P2PRoomLimitReached, "P2P room limit reached")
		}
		var agentID string
		for encoded, secret := range s.tokens {
			if secret != in.Secret {
				continue
			}
			agentID = "agent-" + encoded[max(0, len(encoded)-6):]
			break
		}
		room = &p2pRoom{id: p2pRandom(16), owner: in.Secret, localToken: p2pRandom(32), remoteToken: p2pRandom(32), localID: agentID, remoteID: "client-" + c.info.ID, commandID: random(), client: c, created: time.Now(), ready: make(chan struct{})}
		s.p2pRooms[room.id] = room
		base := publicBase(s.clientURL)
		remoteConfig := p2pConfig(base, room, true)
		sh, cmd := p2p.Scripts(in.Manifest, base, nil, true, false)
		stopSh, stopCMD := p2p.Scripts(in.Manifest, base, remoteConfig, false, true)
		script, stopScript := sh, stopSh
		if c.info.Environment.Platform == "windows" {
			script, stopScript = cmd, stopCMD
		}
		message = &protocol.Message{Type: "p2p_start", ID: room.commandID, P2P: &protocol.P2PLaunch{Script: script, StopScript: stopScript, ConfigBase64: base64.StdEncoding.EncodeToString(p2pConfig(base, room, true))}}
	}
	s.mu.Unlock()
	if message != nil {
		if err = c.send(*message); err != nil {
			s.mu.Lock()
			room.closed = true
			room.error = "cannot start remote P2P component"
			room.diagnostic = &protocol.P2PDiagnostic{Stage: "remote_launch", Message: room.error, ErrorCode: protocol.ClientDisconnected}
			room.notify()
			s.mu.Unlock()
			return p2pStartData{Diagnostic: room.diagnostic}, nil
		}
	}
	// Wait only for registration. Waiting for ICE here would deadlock the Agent bootstrap.
	timer := time.NewTimer(25 * time.Second)
	defer timer.Stop()
	select {
	case <-room.ready:
	case <-ctx.Done():
		return p2pStartData{}, ctx.Err()
	case <-timer.C:
		s.mu.Lock()
		pending := !room.remoteRegistered && !room.closed
		s.mu.Unlock()
		if pending {
			return p2pStartData{Pending: true, Diagnostic: &protocol.P2PDiagnostic{Stage: "remote_registration", Message: "remote P2P component still initializing; retry p2p_transfer_start; the running helper has not been stopped"}}, nil
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if room.closed || room.error != "" {
		diagnostic := room.diagnostic
		if diagnostic == nil {
			reason := room.error
			if reason == "" {
				reason = "remote helper exited before it became available"
			}
			diagnostic = &protocol.P2PDiagnostic{Stage: "remote_bootstrap", Message: reason + "; client did not provide bootstrap diagnostics"}
		}
		return p2pStartData{Diagnostic: diagnostic}, nil
	}
	return p2pStartData{BaseURL: publicBase(s.clientURL), Session: room.id, LocalID: room.localID, RemoteID: room.remoteID, LocalConfig: p2pConfig(publicBase(s.clientURL), room, false)}, nil
}

// str0m emits one bare UDP srflx line with a redacted related address.
var p2pCandidate = regexp.MustCompile(`^candidate:[a-zA-Z0-9+/]{1,32} 1 udp ([1-9][0-9]{0,9}) ([0-9.]{7,15}) ([1-9][0-9]{0,4}) typ srflx raddr 0\.0\.0\.0 rport 0(?: ufrag [a-zA-Z0-9+/]{4,256})?$`)

func validP2PSDP(action, sdp string) bool {
	if action != "candidate" {
		return strings.HasPrefix(sdp, "v=0") && strings.Contains(sdp, "a=candidate:")
	}
	fields := p2pCandidate.FindStringSubmatch(sdp)
	if fields == nil {
		return false
	}
	_, priorityErr := strconv.ParseUint(fields[1], 10, 31)
	ip, err := netip.ParseAddr(fields[2])
	_, portErr := strconv.ParseUint(fields[3], 10, 16)
	return priorityErr == nil && portErr == nil && err == nil && ip.Is4() && (ip.IsGlobalUnicast() || ip.IsLoopback())
}

func (s *runtimeState) p2pSignal(_ context.Context, in p2pSignalInput) (p2pSignalResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	room := s.p2pRooms[in.Session]
	remote := false
	valid := false
	if room != nil && !room.closed && s.clients[room.client.info.ID] == room.client && time.Since(room.created) < 24*time.Hour {
		remote = subtle.ConstantTimeCompare([]byte(in.Token), []byte(room.remoteToken)) == 1
		local := subtle.ConstantTimeCompare([]byte(in.Token), []byte(room.localToken)) == 1
		valid = remote || local
		if !room.remoteRegistered && time.Since(room.created) > 5*time.Minute {
			valid = false
		}
	}
	if status, err := s.authorize(in.Identity.request(), valid); err != nil {
		return p2pSignalResult{}, authControlError(status, err)
	}
	if in.Action == "register" {
		if in.Method != http.MethodPost {
			return p2pSignalResult{}, methodNotAllowed("POST")
		}
		id := room.localID
		if remote {
			id = room.remoteID
			room.remoteRegistered = true
			room.notify()
		}
		stun := os.Getenv("P2P_CLI_STUN")
		if stun == "" {
			stun = "stun.l.google.com:19302"
		}
		body, _ := json.Marshal(map[string]any{"client_id": id, "offerer": !remote, "stun": stun})
		return p2pSignalResult{Status: 200, Body: body}, nil
	}
	var read []byte
	var write *[]byte
	switch in.Action {
	case "offer":
		read = room.offer
		if !remote {
			write = &room.offer
		}
	case "answer":
		read = room.answer
		if remote {
			write = &room.answer
		}
	case "candidate":
		read, write = room.remoteCandidate, &room.localCandidate
		if remote {
			read, write = room.localCandidate, &room.remoteCandidate
		}
	default:
		return p2pSignalResult{}, errorWithCode(protocol.NotFound, "unknown P2P signaling action")
	}
	switch in.Method {
	case http.MethodGet:
		if read == nil {
			return p2pSignalResult{Status: 204}, nil
		}
		return p2pSignalResult{Status: 200, Body: read}, nil
	case http.MethodPut:
		if write == nil {
			return p2pSignalResult{}, errorWithCode(protocol.P2PWrongRole, "wrong P2P negotiation role")
		}
		if in.Action == "candidate" && room.answer == nil {
			return p2pSignalResult{}, errorWithCode(protocol.P2PSignalConflict, "P2P answer not yet published")
		}
		var signal struct {
			Type string `json:"type"`
			SDP  string `json:"sdp"`
		}
		decoder := json.NewDecoder(bytes.NewReader(in.Body))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&signal) != nil || decoder.Decode(new(any)) != io.EOF || signal.Type != in.Action || !validP2PSDP(in.Action, signal.SDP) {
			return p2pSignalResult{}, errorWithCode(protocol.P2PInvalidSignal, "invalid P2P SDP")
		}
		encoded, _ := json.Marshal(signal)
		if *write != nil && !bytes.Equal(*write, encoded) {
			return p2pSignalResult{}, errorWithCode(protocol.P2PSignalConflict, "P2P SDP already published")
		}
		*write = encoded
		return p2pSignalResult{Status: 200}, nil
	default:
		return p2pSignalResult{}, methodNotAllowed("GET, PUT")
	}
}

func (s *frontend) p2pHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	path := strings.TrimPrefix(r.URL.Path, "/p2p/")
	if strings.HasPrefix(path, "downloads/") {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			writeControlError(w, methodNotAllowed("GET, HEAD"))
			return
		}
		manifest, err := s.p2pManifest()
		if err != nil {
			writeControlError(w, errorWithCode(protocol.P2PComponentsUnavailable, "P2P assets unavailable"))
			return
		}
		file := strings.TrimPrefix(path, "downloads/")
		for _, asset := range manifest.Artifacts {
			base := strings.TrimSuffix(asset.File, ".exe")
			requested := strings.TrimSuffix(file, ".sha256")
			compatible := base + ".tar.gz"
			if asset.Platform == "windows" {
				compatible = base + ".zip"
			}
			if requested == asset.File || requested == base+".tar.xz" || requested == compatible {
				w.Header().Del("Content-Type")
				http.ServeFileFS(w, r, s.p2pDownloads, file)
				return
			}
		}
		writeNotFound(w)
		return
	}
	parts := strings.Split(path, "/")
	if len(parts) != 3 || parts[0] != "v1" || len(parts[1]) != 32 {
		writeNotFound(w)
		return
	}
	token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	if r.Header.Get("Authorization") != "Bearer "+token {
		writeControlError(w, errorWithCode(protocol.Unauthorized, "unauthorized"))
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 128<<10))
	if err != nil {
		writeControlError(w, invalidRequestBody(err))
		return
	}
	// Invalid envelopes cannot be embedded in a JSON control request. Leave
	// them empty so the runtime still authenticates before rejecting an SDP.
	if !json.Valid(body) {
		body = nil
	}
	out, err := controlCall[p2pSignalResult](r.Context(), s.control, "p2p/signal", p2pSignalInput{Identity: requestIdentity{Header: r.Header, RemoteAddr: r.RemoteAddr}, Session: parts[1], Token: token, Action: parts[2], Method: r.Method, Body: body})
	if err != nil {
		writeControlError(w, err)
		return
	}
	w.WriteHeader(out.Status)
	if len(out.Body) > 0 {
		_, _ = w.Write(out.Body)
	}
}

func (s *frontend) p2pManifest() (p2p.Manifest, error) {
	// The frontend owns one immutable, content-addressed component directory.
	s.p2pOnce.Do(func() {
		if s.p2pAssets == "" {
			s.p2pErr = errors.New("server components have not been initialized")
			return
		}
		s.p2pVerified, s.p2pErr = p2p.Load(s.p2pAssets)
		if s.p2pErr == nil {
			s.p2pDownloads = components.Downloads(os.DirFS(s.p2pAssets), "p2p-cli")
		}
	})
	return s.p2pVerified, s.p2pErr
}

func (s *frontend) p2pTransferStart(ctx context.Context, secret string, args p2pStartArgs) (p2pStartResult, error) {
	manifest, err := s.p2pManifest()
	if err != nil {
		return p2pFailureResult(&protocol.P2PDiagnostic{Stage: "server_components", Message: "P2P assets unavailable", ErrorCode: protocol.P2PComponentsUnavailable}, false), nil
	}
	data, err := controlCall[p2pStartData](ctx, s.control, "p2p/start", p2pStartInput{Secret: secret, ClientID: args.ClientID, Manifest: manifest})
	if err != nil {
		failure := publicControlError(err)
		return p2pFailureResult(&protocol.P2PDiagnostic{Stage: "runtime_request", Message: failure.Message, ErrorCode: failure.Code}, false), nil
	}
	if data.Diagnostic != nil {
		return p2pFailureResult(data.Diagnostic, data.Pending), nil
	}
	sh, cmd := p2p.Scripts(manifest, data.BaseURL, data.LocalConfig, false, false)
	return p2pStartResult{ConnectionID: data.Session, LocalClientID: data.LocalID, RemoteClientID: data.RemoteID, State: "waiting_for_agent", ShellScript: sh, CMDScript: cmd}, nil
}

func p2pFailureResult(diagnostic *protocol.P2PDiagnostic, pending bool) p2pStartResult {
	state, prefix, code := "failed", "P2P initialization failed", diagnostic.ErrorCode
	if pending {
		state, prefix, code = "initializing", "P2P initialization pending", protocol.P2PInitializing
	} else if code == "" {
		switch diagnostic.Stage {
		case "remote_platform":
			code = protocol.CapabilityUnsupported
		default:
			code = protocol.P2PBootstrapFailed
		}
	}
	return p2pStartResult{State: state, Error: fmt.Sprintf("%s [%s]: %s", prefix, diagnostic.Stage, diagnostic.Message), ErrorCode: code, Diagnostic: diagnostic, Retryable: pending || code == protocol.P2PRoomLimitReached || code == protocol.RequestQueueFull}
}
