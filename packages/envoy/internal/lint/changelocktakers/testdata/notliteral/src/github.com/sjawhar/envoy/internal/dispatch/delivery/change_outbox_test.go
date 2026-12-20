package delivery

import "testing"

func takersOf() map[string]string {
	return map[string]string{"changes.go:queueLockChanges -> lockChangesStatement": "TestTheLockIsQueued"}
}

var changeLockGoTakers = takersOf() // want `^changelocktakers: changeLockGoTakers is no composite literal, so the rule cannot read the takers it names$`

func TestTheLockIsQueued(t *testing.T) {
	if len(changeLockGoTakers) == 0 {
		t.Fatal("no takers")
	}
}
