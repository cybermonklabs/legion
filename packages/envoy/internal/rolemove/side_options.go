package rolemove

import (
	"context"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/rolelease"
)

// SideOptions are what both sides need beside their connections. A side refuses options in which a field other than
// Dispatch is empty.
//
// Private reads the whole list of private projects. After an error nobody can say of any project whether it is public.
//
// Dispatch is the <machine id> of Dispatch's entry dispatch/<machine id>/*, and empty on a stack without Dispatch. It
// goes into the digest of each copy, so a wrong one makes a message that is sent again a second message.
type SideOptions struct {
	Group    contracts.CutoffGroup
	Private  func(context.Context) ([]string, error)
	Dispatch string
	Now      func() time.Time
}

// PublicBut answers by one reading of SideOptions.Private: each project that the list does not name is public, and after
// an error each one is rolelease.Unknown.
func PublicBut(private []string, err error) rolelease.Public {
	return func(project string) rolelease.Answer {
		switch {
		case err != nil:
			return rolelease.Unknown
		case slices.Contains(private, project):
			return rolelease.No
		}
		return rolelease.Yes
	}
}
