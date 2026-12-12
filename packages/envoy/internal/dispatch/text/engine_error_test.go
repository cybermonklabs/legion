package text

import (
	"errors"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mdengine"
)

// useFailingEngine makes every syntax read of this test answer an engine error, until the test
// ends, and answers that error: a closed engine's ErrClosed in a cgo build, and in a build without
// cgo the ErrUnavailable every engine answers there.
func useFailingEngine(t *testing.T) error {
	t.Helper()
	engine, err := mdengine.New(mdengine.Config{})
	if err != nil {
		return err
	}
	engine.Close()
	t.Cleanup(UseEngineForTest(engine))
	return mdengine.ErrClosed
}

// Every reader of a body's Markdown grammar here answers the engine's error, where the engine reads
// no syntax tree of the body, rather than reading the body as if it held no code and no link.
func TestAnEngineErrorReachesEveryReaderOfABodysSyntax(t *testing.T) {
	// Not parallel: UseEngineForTest changes the engine every reader of the process reads by.
	want := useFailingEngine(t)
	body := "See `dispatch://CORE-1` and [w](dispatch://CORE-2)x."
	if _, err := ReadSyntax(body); !errors.Is(err, want) {
		t.Errorf("ReadSyntax() error = %v, want %v", err, want)
	}
	if _, err := CodeRanges(body); !errors.Is(err, want) {
		t.Errorf("CodeRanges() error = %v, want %v", err, want)
	}
	if _, err := ExtractAt(body, Origins{}); !errors.Is(err, want) {
		t.Errorf("ExtractAt() error = %v, want %v", err, want)
	}
	if _, err := Extract(body, Origins{}); !errors.Is(err, want) {
		t.Errorf("Extract() error = %v, want %v", err, want)
	}
	if _, err := ReadDocument(body); !errors.Is(err, want) {
		t.Errorf("ReadDocument() error = %v, want %v", err, want)
	}
	// A body that writes no reference is not parsed, so it reads as it did.
	if located, err := ExtractAt("no reference here", Origins{}); err != nil || len(located) != 0 {
		t.Errorf("ExtractAt() of a body with no reference = %#v, %v; want none and no error", located, err)
	}
}
