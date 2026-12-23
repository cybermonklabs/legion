package modelreplay

import (
	"errors"
	"fmt"
	"reflect"
	"testing"
)

type recordingTB struct {
	testing.TB
	message string
}

type replayFatal struct{}

func (*recordingTB) Helper() {}
func (t *recordingTB) Fatalf(format string, args ...any) {
	t.message = fmt.Sprintf(format, args...)
	panic(replayFatal{})
}

func TestReplayStopsAtFirstDifference(t *testing.T) {
	t.Parallel()
	trace, err := readTraceFile("testdata/trace.itf.json")
	if err != nil {
		t.Fatal(err)
	}
	fake := &recordingTB{}
	var seen []int
	func() {
		defer func() {
			if result := recover(); result != (replayFatal{}) {
				t.Fatalf("Replay did not stop with Fatalf: %v", result)
			}
		}()
		Replay(fake, trace, func(state State) error {
			seen = append(seen, state.Index)
			if state.Index == 0 {
				return nil
			}
			return errors.New("different holders")
		})
	}()
	if !reflect.DeepEqual(seen, []int{0, 1}) {
		t.Fatalf("visited states %v, want [0 1]", seen)
	}
	if want := "state 1 (acquire): different holders"; fake.message != want {
		t.Fatalf("Fatalf reported %q, want %q", fake.message, want)
	}
}
