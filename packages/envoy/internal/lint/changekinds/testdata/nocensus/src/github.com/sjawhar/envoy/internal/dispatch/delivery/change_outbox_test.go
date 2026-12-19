package delivery

import "testing"

func TestAKind(t *testing.T) {
	if ChangeKindRun == "" {
		t.Fatal("no kind")
	}
}
