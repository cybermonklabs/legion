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
// answer's pair from its handled position to its tail, a mailbox that a scope
// change's old context still holds once that context has handed it over, and gives up each mailbox
// the answer no longer names (RoleHeld). A hold the context would never read is refused, and what
// the session holds stays as it was: with ErrContextLeaving when a scope change stops the context,
// whose role mailboxes the new context takes once the host holds the role there; with ErrEnding
// once the session's end began; with the service's refusal of the context's registration; and with
// an error for a context the session does not hold or a role that is no subject token. It returns
// ErrClosed once the session has closed, or ctx's error first.
func (s *Session) HoldRole(ctx context.Context, contextID, role string, claimAnswer []byte) error {
	claim, err := listenerwire.DecodeRoleClaimAnswer(claimAnswer)
	if err != nil {
		return fmt.Errorf("nativeclient: %w", err)
	}
	h := HeldRole{Role: role, Claim: claim}
	if err := holderIs(s.sid, s.presence.ClientInstanceID, h); err != nil {
		return err
	}
	refused, err := onLoop(s, ctx, func() error {
		_, refused := s.m.holdOf(contextID, h)
		s.step(RoleHeld{Now: s.now(), Context: contextID, Role: h})
		return refused
	})
	if err != nil {
		return err
	}
	return refused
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
