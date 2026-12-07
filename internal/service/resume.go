package service

import (
	"crypto/sha256"
	"time"
)

const resumeTimeout = 10 * time.Minute

// A credential belongs to a single client process. The expiry starts when its
// connection drops. All fields are guarded by runtimeState.mu.
type resumeCredential struct {
	hash       [sha256.Size]byte
	client     *client
	expires    time.Time
	connecting bool
}

func (r *resumeCredential) usable(now time.Time) bool {
	return r != nil && (r.client != nil && !r.client.closing || now.Before(r.expires))
}

func (s *runtimeState) newResumeCredentialLocked(secret, raw string) *resumeCredential {
	resume := &resumeCredential{hash: sha256.Sum256([]byte(raw))}
	if s.resumeCredentials == nil {
		s.resumeCredentials = make(map[string]map[[sha256.Size]byte]*resumeCredential)
	}
	if s.resumeCredentials[secret] == nil {
		s.resumeCredentials[secret] = make(map[[sha256.Size]byte]*resumeCredential)
	}
	s.resumeCredentials[secret][resume.hash] = resume
	return resume
}

func (s *runtimeState) removeResumeCredentialLocked(secret string, resume *resumeCredential) {
	if resume != nil {
		delete(s.resumeCredentials[secret], resume.hash)
		if len(s.resumeCredentials[secret]) == 0 {
			delete(s.resumeCredentials, secret)
		}
	}
}

// The latest deadline among this invitation's disconnected devices.
func (s *runtimeState) resumeDeadlineLocked(secret string) time.Time {
	var deadline time.Time
	for _, resume := range s.resumeCredentials[secret] {
		if resume.expires.After(deadline) {
			deadline = resume.expires
		}
	}
	return deadline
}
