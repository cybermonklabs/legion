package bep_test

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/sjawhar/legion/tools/bazelci/bep"
)

type prefixReadError struct{ err error }

func (r prefixReadError) Read([]byte) (int, error) { return 0, r.err }

func TestReadPrefixKeepsValidEventsOnFailure(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(filepath.Join(shapeDir("failure"), "bep.json"))
	if err != nil {
		t.Fatal(err)
	}
	whole, err := bep.Read(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	lines := bytes.Split(data, []byte("\n"))
	end := whole.TestResults[0].Event + 1
	valid := append(bytes.Join(lines[:end], []byte("\n")), '\n')
	want, err := bep.Read(bytes.NewReader(valid))
	if err != nil {
		t.Fatal(err)
	}
	readErr := errors.New("synthetic interrupted read")
	for _, tc := range []struct {
		name   string
		suffix []byte
		err    error
	}{
		// This is a cut of the captured next event, not a fictitious cut/bep.json fixture.
		{name: "truncated captured suffix", suffix: lines[end][:len(lines[end])/2]},
		{name: "invalid suffix before later valid events", suffix: append([]byte("not JSON\n"), data...)},
		{name: "synthetic missing event id", suffix: []byte("{}\n" + string(data))},
		{name: "synthetic null event", suffix: []byte("null\n" + string(data))},
		// Synthetic semantic errors exercise event-level validation, including its lastMessage flag.
		{name: "invalid event is atomic", suffix: []byte(`{"id":{"buildMetrics":{}},"lastMessage":true,"buildMetrics":{"timingMetrics":{"actionsExecutionStartInMs":"-1"}}}`)},
		{name: "duplicate result before later summary", suffix: append(append([]byte{}, lines[end-1]...), append([]byte("\n"), lines[end]...)...)},
		{name: "reader interruption", err: readErr},
		{name: "reader interruption after complete unterminated event", suffix: lines[end], err: readErr},
		{name: "reader interruption after malformed unterminated event", suffix: lines[end][:len(lines[end])/2], err: readErr},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			reader := func() io.Reader {
				r := io.MultiReader(bytes.NewReader(valid), bytes.NewReader(tc.suffix))
				if tc.err != nil {
					return io.MultiReader(r, prefixReadError{tc.err})
				}
				return r
			}
			got, err := bep.ReadPrefix(reader())
			if err == nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("ReadPrefix = %+v, %v; want the validated %d-event failure prefix and an error", got, err, want.Events)
			}
			if tc.err != nil && !errors.Is(err, tc.err) {
				t.Fatalf("read error = %v, want %v", err, tc.err)
			}
			if strict, err := bep.Read(reader()); strict != nil || err == nil {
				t.Fatalf("strict Read returned usable stream %+v, error %v", strict, err)
			}
			if tc.err == nil {
				path := filepath.Join(t.TempDir(), "bep.json")
				if err := os.WriteFile(path, append(append([]byte{}, valid...), tc.suffix...), 0o600); err != nil {
					t.Fatal(err)
				}
				if strict, err := bep.ReadFile(path); strict != nil || err == nil {
					t.Fatalf("strict ReadFile returned usable stream %+v, error %v", strict, err)
				}
			}
		})
	}
	t.Run("complete final object without newline", func(t *testing.T) {
		t.Parallel()
		got, err := bep.ReadPrefix(bytes.NewReader(bytes.TrimSuffix(data, []byte("\n"))))
		if err != nil || !reflect.DeepEqual(got, whole) {
			t.Fatalf("complete final object = %+v, %v; want the whole stream", got, err)
		}
	})
}
