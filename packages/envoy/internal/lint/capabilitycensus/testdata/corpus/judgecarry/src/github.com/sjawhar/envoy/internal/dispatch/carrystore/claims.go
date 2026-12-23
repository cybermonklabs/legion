package carrystore

import "github.com/sjawhar/envoy/internal/dispatch/carryunits"

// SettledError is a key whose claim settled, which the server's error writer answers as
// PRECONDITION_FAILED.
type SettledError struct{ Key string }

func (e *SettledError) Error() string { return e.Key + " is settled" }

// DropClaim binds the refusal of carryunits.DroppedClaim, a function of another package, to _.
// corpus+: judgecarry/imported-refusal-dropped
func DropClaim(key string) error {
	_ = carryunits.DroppedClaim(key)
	return nil
}

// TurnClaim answers the refusal of carryunits.TurnedClaim, a function of another package, as a
// SettledError, a refusal of another code, at a check Census.Translations does not name.
// corpus+: judgecarry/imported-refusal-turned
func TurnClaim(key string) error {
	if err := carryunits.TurnedClaim(key); err != nil {
		return &SettledError{Key: key}
	}
	return nil
}
