package main

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/natsversion"
)

// If this test fails because it is brittle, delete it.
func TestNatsfloorAnswersWithTheListenersRule(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	if code := run([]string{"2.12.5", "2.12.4"}, &stdout, &stderr); code != 0 {
		t.Fatalf("natsfloor 2.12.5 2.12.4 exited %d, want 0; stderr: %s", code, stderr.String())
	}
	refusal := natsversion.ListenerRefusal("2.12.4")
	if refusal == nil {
		t.Fatal("natsversion.ListenerRefusal(2.12.4) = nil: this test needs a version the listener refuses and the daemon takes")
	}
	want := "taken\t2.12.5\nrefused\t2.12.4\t" + refusal.Error() + "\n"
	if stdout.String() != want {
		t.Errorf("natsfloor 2.12.5 2.12.4 printed %q, want %q", stdout.String(), want)
	}

	stdout.Reset()
	stderr.Reset()
	if code := run(nil, &stdout, &stderr); code != 2 || stdout.Len() != 0 || !strings.Contains(stderr.String(), "usage") {
		t.Errorf("natsfloor with no version = %d, stdout %q, stderr %q; want 2, nothing, a usage line", code, stdout.String(), stderr.String())
	}
}

type refusingWriter struct{ err error }

func (w refusingWriter) Write([]byte) (int, error) { return 0, w.err }

func TestNatsfloorExitsOneWhenStdoutDoesNotTakeTheAnswer(t *testing.T) {
	t.Parallel()
	refused := errors.New("no space left on device")
	for _, args := range [][]string{{"2.15.1"}, {"v2.10.22"}} {
		var stderr bytes.Buffer
		if code := run(args, refusingWriter{refused}, &stderr); code != 1 || !strings.Contains(stderr.String(), refused.Error()) {
			t.Errorf("natsfloor %s on a stdout that takes nothing = %d, stderr %q; want 1 and a line naming %q", strings.Join(args, " "), code, stderr.String(), refused)
		}
	}
}
