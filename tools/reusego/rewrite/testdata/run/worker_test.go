package run

import "testing"

var looper, unlabelled, caller *Looper

// TestStartsWorkers starts the workers that TestSharesWorkers uses after this test has ended.
func TestStartsWorkers(t *testing.T) {
	looper, unlabelled, caller = StartLooper(), StartUnlabelled(), StartCaller()
	for _, l := range []*Looper{looper, unlabelled, caller} {
		if got := l.Do(); got != 7 {
			t.Fatalf("Do = %d, want 7", got)
		}
	}
	if got := Finished(); got != 7 {
		t.Fatalf("Finished = %d, want 7", got)
	}
}

func TestSharesWorkers(t *testing.T) {
	for _, l := range []*Looper{looper, unlabelled, caller} {
		if got := l.Do(); got != 7 {
			t.Fatalf("Do = %d, want 7", got)
		}
	}
}
