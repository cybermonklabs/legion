package mentions

import (
	"errors"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mdengine"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// Mentions and HeadRefs answer the engine's error where the engine reads no syntax tree of the
// text, rather than marking no candidate as code or cutting through a link.
func TestMentionsAndHeadRefsAnswerTheEngineError(t *testing.T) {
	// Not parallel: text.UseEngineForTest changes the engine every reader of the process reads by.
	want := mdengine.ErrClosed
	engine, err := mdengine.New(mdengine.Config{})
	if err != nil {
		want = err
	} else {
		engine.Close()
		t.Cleanup(text.UseEngineForTest(engine))
	}
	resolver := mapResolver{issues: map[string]bool{"CORE-1": true}}
	if _, err := Mentions("`CORE-1` and dispatch://CORE-2", text.Origins{}, resolver); !errors.Is(err, want) {
		t.Errorf("Mentions() error = %v, want %v", err, want)
	}
	long := "[see the address](dispatch://CORE-1) " + strings.Repeat("word ", 100)
	if _, err := HeadRefs(long, 20, "…", text.Origins{}); !errors.Is(err, want) {
		t.Errorf("HeadRefs() error = %v, want %v", err, want)
	}
}
