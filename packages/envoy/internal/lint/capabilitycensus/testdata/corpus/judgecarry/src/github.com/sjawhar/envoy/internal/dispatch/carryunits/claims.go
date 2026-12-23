package carryunits

// ClaimedError is a key another session claimed, which the server's error writer answers as
// ISSUE_CLAIMED.
type ClaimedError struct{ Key string }

func (e *ClaimedError) Error() string { return e.Key + " is claimed" }

// DroppedClaim refuses a claimed key; the route's handler answers its refusal, and the judge
// reaches it only through carrystore.DropClaim.
// corpus: judgecarry/imported-refusal-dropped
func DroppedClaim(key string) error {
	if key == "claimed" {
		return &ClaimedError{Key: key}
	}
	return nil
}

// TurnedClaim refuses a claimed key; the route's handler answers its refusal, and the judge
// reaches it only through carrystore.TurnClaim.
// corpus: judgecarry/imported-refusal-turned
func TurnedClaim(key string) error {
	if key == "claimed" {
		return &ClaimedError{Key: key}
	}
	return nil
}
