package envoy

import (
	"fmt"
	"strings"
	"unicode"

	"github.com/sjawhar/envoy/listenerwire"
)

func checkLiveMove(registration listenerwire.LiveMoveRegistration, sessionID string) error {
	if registration.SessionID == sessionID && registration.RegistrationPrincipal != "" {
		return nil
	}
	return fmt.Errorf("%w: invalid live move registration", ErrUnavailable)
}

func checkStoppedMoveOwner(owner listenerwire.StoppedMoveOwner, sessionID string) error {
	if owner.SessionID != sessionID || (owner.NonPerson && owner.Unsupported) ||
		(owner.Person != "") == (owner.NonPerson || owner.Unsupported) {
		return fmt.Errorf("%w: ambiguous stopped move owner", ErrUnavailable)
	}
	return nil
}

func checkStoppedMove(registration listenerwire.StoppedMoveRegistration, sessionID string) error {
	if registration.SessionID != sessionID || strings.IndexFunc(registration.KeyThumbprint, unicode.IsSpace) >= 0 {
		return fmt.Errorf("%w: invalid stopped move registration", ErrUnavailable)
	}
	return nil
}
