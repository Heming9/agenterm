package service

import (
	"agenterm/internal/protocol"
	"encoding/base64"
	"regexp"
	"strings"
	"unicode/utf8"
)

const p2pOutputLimit = 8 << 10

var p2pCredentialPatterns = []*regexp.Regexp{
	regexp.MustCompile(`Agenterm_[A-Za-z0-9_:-]+`),
	regexp.MustCompile(`(?i)Bearer\s+[^\s"']+`),
	regexp.MustCompile(`(?i)("(?:token|control_token|config_base64)"\s*:\s*")[^"]*(")`),
}

func sanitizeP2PDiagnostic(s *runtimeState, room *p2pRoom, input *protocol.P2PDiagnostic) *protocol.P2PDiagnostic {
	if input == nil {
		return nil
	}
	secrets := []string{room.localToken, room.remoteToken, room.owner}
	for token, owner := range s.tokens {
		if owner == room.owner {
			secrets = append(secrets, token)
		}
	}
	for _, remote := range []bool{false, true} {
		config := p2pConfig(publicBase(s.clientURL), room, remote)
		secrets = append(secrets, base64.StdEncoding.EncodeToString(config))
	}
	redact := func(text string) string {
		for _, secret := range secrets {
			if secret != "" {
				text = strings.ReplaceAll(text, secret, "[redacted]")
			}
		}
		text = p2pCredentialPatterns[0].ReplaceAllString(text, "[redacted]")
		text = p2pCredentialPatterns[1].ReplaceAllString(text, "Bearer [redacted]")
		return p2pCredentialPatterns[2].ReplaceAllString(text, "${1}[redacted]${2}")
	}
	diagnostic := *input
	switch diagnostic.Stage {
	case "prepare_workspace", "detect_platform", "prepare_cache", "download", "verify_archive", "extract", "verify_binary", "remote_launch", "remote_registration":
	default:
		diagnostic.Stage = "remote_bootstrap"
	}
	switch diagnostic.ErrorCode {
	case protocol.Unauthorized, protocol.AuthRateLimited, protocol.RateLimited, protocol.InvalidRequest,
		protocol.RequestTimeout, protocol.InvalidResponse, protocol.P2PInvalidSignal,
		protocol.P2PWrongRole, protocol.P2PSignalConflict, protocol.RuntimeUnavailable, protocol.RuntimeIncompatible,
		protocol.ServiceUnavailable, protocol.NetworkError, protocol.TLSHandshakeFailed, protocol.P2POperationFailed,
		protocol.RequestCanceled, protocol.ClientDisconnected, protocol.Forbidden, protocol.NotFound,
		protocol.PayloadTooLarge, protocol.InternalError, protocol.RequestQueueFull, protocol.CapabilityUnsupported,
		protocol.P2PBootstrapFailed:
	default:
		diagnostic.ErrorCode = ""
	}
	diagnostic.Message = redact(diagnostic.Message)
	if len(diagnostic.Message) > 1024 {
		diagnostic.Message = string([]rune(diagnostic.Message)[:min(256, utf8.RuneCountInString(diagnostic.Message))])
	}
	diagnostic.OutputTail = redact(diagnostic.OutputTail)
	if len(diagnostic.OutputTail) > p2pOutputLimit {
		tail := diagnostic.OutputTail[len(diagnostic.OutputTail)-p2pOutputLimit:]
		for len(tail) > 0 && !utf8.RuneStart(tail[0]) {
			tail = tail[1:]
		}
		diagnostic.OutputTail = tail
		diagnostic.OutputTruncated = true
	}
	return &diagnostic
}
