package rolemove

import (
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/rolelease"
)

// SideOptions are what both sides need beside their connections. A side refuses options in which a field other than
// Dispatch is empty.
//
// Dispatch is the <machine id> of Dispatch's entry dispatch/<machine id>/*, and empty on a stack without Dispatch. It
// goes into the digest of each copy, so a wrong one makes a message that is sent again a second message.
type SideOptions struct {
	Group    contracts.CutoffGroup
	Public   rolelease.Public
	Dispatch string
	Now      func() time.Time
}
