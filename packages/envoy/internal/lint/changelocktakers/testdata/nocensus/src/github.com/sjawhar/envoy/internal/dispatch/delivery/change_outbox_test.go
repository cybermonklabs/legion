package delivery

import "testing"

func TestTheLockIsQueued(t *testing.T) {
	if len(ChangeLogKey(nil)) != 1 {
		t.Fatal("no lock")
	}
}
