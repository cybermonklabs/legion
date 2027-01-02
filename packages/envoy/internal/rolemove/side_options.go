package rolemove

import (
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/rolelease"
)

// SideOptions are what both sides need beside their connections. A side refuses options in which a field other than
// Dispatch is empty.
type SideOptions struct {
	// Group is the group of roles that moves.
	Group contracts.CutoffGroup
	// Public says whether a project is public, which decides where a sender reads its notices.
	Public rolelease.Public
	// Dispatch is the <machine id> of Dispatch's entry dispatch/<machine id>/*, and empty on a stack without Dispatch. It
	// goes into the digest of each copy, so a wrong one makes a message that is sent again a second message.
	Dispatch string
	// Now is the clock for the text of a notice.
	Now func() time.Time
}
