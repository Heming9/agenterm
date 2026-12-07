package service

import (
	"context"
	"time"
)

func (s *runtimeState) cleanupLoop(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			s.mu.Lock()
			s.cleanupTokensLocked(now)
			s.mu.Unlock()
		}
	}
}

// The caller holds s.mu. Each sweep is linear in the retained state.
// Credentials without a lifecycle record are retained for compatibility.
func (s *runtimeState) cleanupTokensLocked(now time.Time) {
	online := make(map[string]bool)
	for _, c := range s.clients {
		online[c.secret] = true
	}
	for secret, credentials := range s.resumeCredentials {
		for _, resume := range credentials {
			if !resume.usable(now) {
				s.removeResumeCredentialLocked(secret, resume)
			}
		}
	}
	expired := make(map[string]bool)
	for secret, owner := range s.clientOwners {
		if !online[secret] && !owner.expires.IsZero() && !now.Before(owner.expires) && len(s.resumeCredentials[secret]) == 0 {
			expired[secret] = true
		}
	}
	if len(expired) > 0 {
		s.revokeTokensLocked(expired)
	}
}

// Revoke before disconnecting clients to prevent a concurrent reconnect.
func (s *runtimeState) revokeTokensLocked(secrets map[string]bool) {
	for code, entry := range s.shortCodes {
		if secrets[s.tokens[entry.token]] {
			delete(s.shortCodes, code)
		}
	}
	for token, secret := range s.tokens {
		if secrets[secret] {
			delete(s.tokens, token)
		}
	}
	for secret := range secrets {
		delete(s.clientOwners, secret)
		delete(s.multiDevice, secret)
		delete(s.resumeCredentials, secret)
		s.notifyClientWaitersLocked(secret)
	}
}
