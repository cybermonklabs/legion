package nativeclient

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/listenerwire"
)

// HoldRole holds role in context contextID, as the role service granted this session's claim for
// it: claimAnswer is the granted claim's answer, which listenerwire.DecodeRoleClaimAnswer reads,
// and role the role the claim request named, since the answer names none. It refuses an answer
// that does not decode, or whose holder is not this session at its presence's client instance.
// The context then reads each role mailbox the answer's projects name that it did not hold at the
// answer's pair from its handled position, until a page brings no frame, a mailbox that a scope
// change's old context still holds once that context has handed it over, and gives up each mailbox
// the answer no longer names (RoleHeld). It returns ErrClosed once the session has closed, or
// ctx's error first.
func (s *Session) HoldRole(ctx context.Context, contextID, role string, claimAnswer []byte) error {
	claim, err := listenerwire.DecodeRoleClaimAnswer(claimAnswer)
	if err != nil {
		return fmt.Errorf("nativeclient: %w", err)
	}
	h := HeldRole{Role: role, Claim: claim}
	if err := holderIs(s.sid, s.presence.ClientInstanceID, h); err != nil {
		return err
	}
	_, err = onLoop(s, ctx, func() struct{} {
		s.step(RoleHeld{Now: s.now(), Context: contextID, Role: h})
		return struct{}{}
	})
	return err
}

// holderIs refuses held role h unless its claim's holder is session sid at client instance
// instance, "" for connections that name no process.
func holderIs(sid, instance string, h HeldRole) error {
	if got := h.Claim.Holder; got.Session != sid || got.ClientInstanceID != instance {
		return fmt.Errorf("nativeclient: role %q is held by session %q at client instance %q, not %q at %q",
			h.Role, got.Session, got.ClientInstanceID, sid, instance)
	}
	return nil
}
