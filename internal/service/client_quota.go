package service

import (
	"agenterm/internal/protocol"
	"time"
)

func connectionLimitError() *controlError {
	return errorWithCode(protocol.ConnectionLimitReached, serverText("client.ip.limit.reached"))
}

type clientOwner struct {
	temporaryOnly  bool
	ip, token      string
	controlKeyHash [32]byte
	used           bool      // a successful client connection, not merely an invitation redemption
	expires        time.Time // fixed deadline for accepting device connections
}

// The caller holds s.mu. Occupied slots include handshakes in progress.
func (s *runtimeState) slotsForIP(ip string) (online, occupied int) {
	for secret, count := range s.connecting {
		if owner := s.clientOwners[secret]; owner != nil && owner.ip == ip {
			occupied += count
		}
	}
	for _, c := range s.clients {
		if owner := s.clientOwners[c.secret]; owner == nil || owner.ip != ip {
			continue
		}
		online++
		// A single-device takeover shares the slot already counted above.
		if s.multiDevice[c.secret] || s.connecting[c.secret] == 0 {
			occupied++
		}
	}
	return online, occupied
}

// Count outstanding invitations when issuing a new token. Existing invitations
// retain their deadline even if another connection fills the available slots.
func (s *runtimeState) pendingInvitationsLocked(ip string) int {
	count := 0
	for _, owner := range s.clientOwners {
		if owner.ip == ip && !owner.used {
			count++
		}
	}
	return count
}
