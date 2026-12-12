package main

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/natsversion"
)

// natsfloor answers each version with natsversion.Refusal's verdict, one line each and in the
// order given, names the floor's releases on -releases, and refuses to run on nothing. Which
// versions the floor takes is natsversion's own test (TestRefusalNamesEveryServerThatCanSkipAFilter);
// this one holds the command to answering with that rule and in the shape its callers read.
func TestNatsfloorAnswersWithNatsversionsRule(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	if code := run([]string{"2.15.1", "v2.10.22"}, &stdout, &stderr); code != 0 {
		t.Fatalf("natsfloor 2.15.1 v2.10.22 exited %d, want 0; stderr: %s", code, stderr.String())
	}
	refusal := natsversion.Refusal("v2.10.22")
	if refusal == nil {
		t.Fatal("natsversion.Refusal(v2.10.22) = nil: this test needs a version the floor refuses")
	}
	want := "taken\t2.15.1\nrefused\tv2.10.22\t" + refusal.Error() + "\n"
	if stdout.String() != want {
		t.Errorf("natsfloor 2.15.1 v2.10.22 printed %q, want %q", stdout.String(), want)
	}

	stdout.Reset()
	if code := run([]string{"-releases"}, &stdout, &stderr); code != 0 || stdout.String() != natsversion.FixedReleases+"\n" {
		t.Errorf("natsfloor -releases = %d, %q; want 0, %q", code, stdout.String(), natsversion.FixedReleases+"\n")
	}

	stdout.Reset()
	stderr.Reset()
	if code := run(nil, &stdout, &stderr); code != 2 || stdout.Len() != 0 || !strings.Contains(stderr.String(), "usage") {
		t.Errorf("natsfloor with no version = %d, stdout %q, stderr %q; want 2, nothing, a usage line", code, stdout.String(), stderr.String())
	}
}

// refusingWriter is a stdout that takes nothing, as a full disk's does.
type refusingWriter struct{ err error }

func (w refusingWriter) Write([]byte) (int, error) { return 0, w.err }

// A caller reads natsfloor's answer and not its exit, so a stdout that does not take the answer
// makes natsfloor exit 1, not 0, and name the write's error on stderr: an exit of 0 would pass the
// missing answer off as whole. The control is a run on a stdout that takes it, which exits 0
// (TestNatsfloorAnswersWithNatsversionsRule).
func TestNatsfloorExitsOneWhenStdoutDoesNotTakeTheAnswer(t *testing.T) {
	t.Parallel()
	refused := errors.New("no space left on device")
	for _, args := range [][]string{{"2.15.1"}, {"v2.10.22"}, {"-releases"}} {
		var stderr bytes.Buffer
		if code := run(args, refusingWriter{refused}, &stderr); code != 1 || !strings.Contains(stderr.String(), refused.Error()) {
			t.Errorf("natsfloor %s on a stdout that takes nothing = %d, stderr %q; want 1 and a line naming %q", strings.Join(args, " "), code, stderr.String(), refused)
		}
	}
}
