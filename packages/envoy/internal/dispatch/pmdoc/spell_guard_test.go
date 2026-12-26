//go:build spellguard

package pmdoc

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

// misreadingTitle is a document whose block misreads at its first reading, so that its render
// searches: the first of the crafted rows (manyCandidateTrees).
func misreadingTitle() *Node {
	doc := manyCandidateTrees()[0].tree
	EnsureBlockIDs(doc)
	return doc
}

// callFromOutsideTheTests calls f with args from reflect's own code, a caller that is neither a
// test's file nor this package's: as a server's code calls the renderer.
func callFromOutsideTheTests(f any, args ...any) {
	values := make([]reflect.Value, len(args))
	for index, arg := range args {
		values[index] = reflect.ValueOf(arg)
	}
	reflect.ValueOf(f).Call(values)
}

// The spellguard build records a search with no place started from code outside the tests, with
// its stack, and records no test's own render, no unsearched render and no spelling within a place
// that refuses nothing; it records the refusal of a place's hook.
//
//nolint:paralleltest // SearchViolations is the process's, which a test beside it could add to or read.
func TestThePathWideCheckRecordsASearchWithNoPlaceFromOutsideTheTests(t *testing.T) {
	SearchViolations()
	doc := misreadingTitle()
	if _, err := Render(doc); err != nil {
		t.Fatal(err)
	}
	if got := SearchViolations(); len(got) != 0 {
		t.Fatalf("a test's own render was recorded: %q", got)
	}
	callFromOutsideTheTests(Render, doc)
	got := SearchViolations()
	if len(got) != 1 || !strings.Contains(got[0], "with no place") || !strings.Contains(got[0], "reflect.Value.call") || !strings.Contains(got[0], "pmdoc.Render") {
		t.Fatalf("a search from outside the tests recorded %q, want one violation with its stack", got)
	}
	callFromOutsideTheTests(RenderUnsearched, doc)
	callFromOutsideTheTests(Form{}.In(&testPlace{deadline: time.Now().Add(time.Hour)}).Spell, doc)
	if got := SearchViolations(); len(got) != 0 {
		t.Fatalf("an unsearched render or a spelling within a place was recorded: %q", got)
	}
	refusing := &testPlace{deadline: time.Now().Add(time.Hour), refusal: errors.New("an owner lock is held")}
	if _, err := (Form{}).In(refusing).Spell(doc); err != nil {
		t.Fatal(err)
	}
	if got := SearchViolations(); len(got) != 1 || !strings.Contains(got[0], "an owner lock is held") {
		t.Fatalf("a search its place refused recorded %q, want its refusal", got)
	}
}

// A search a write's Spellings makes with no place in its form, started from code outside the
// tests, is recorded as Spell's is, and one within a place is not; a lookup-only view's miss makes
// none to record.
//
//nolint:paralleltest // SearchViolations is the process's.
func TestThePathWideCheckRecordsASpellingsSearchWithNoPlace(t *testing.T) {
	SearchViolations()
	doc := misreadingTitle()
	callFromOutsideTheTests((&Spellings{}).NearestLosses, Form{}, doc)
	got := SearchViolations()
	if len(got) != 1 || !strings.Contains(got[0], "with no place") || !strings.Contains(got[0], "pmdoc.(*Spellings).NearestLosses") {
		t.Fatalf("a Spellings search with no place recorded %q, want one violation with its stack", got)
	}
	callFromOutsideTheTests((&Spellings{}).NearestLosses, Form{}.In(&testPlace{deadline: time.Now().Add(time.Hour)}), doc)
	callFromOutsideTheTests((&Spellings{}).LookupOnly().NearestLosses, Form{}, doc)
	if got := SearchViolations(); len(got) != 0 {
		t.Fatalf("a Spellings search within a place or a lookup-only miss was recorded: %q", got)
	}
}

// The path-wide check exempts by name the callers that search with no place and are no server code
// (exemptCallers), a closure inside one among them, and no other caller: neither the render of a
// block docs compares, nor the census of the decisions step, whose name holds "Census".
func TestThePathWideCheckExemptsTheCallersThatAreNoServerCode(t *testing.T) {
	t.Parallel()
	for function, exempt := range map[string]bool{
		"github.com/sjawhar/envoy/internal/dispatch/docs.renderStoredFold":                        true,
		"github.com/sjawhar/envoy/internal/dispatch/docs/docstest.HistoryBelowDecodeCap.func1":    true,
		"github.com/sjawhar/envoy/internal/dispatch/docs/docstest/newerversion.StoreNewerVersion": true,
		"github.com/sjawhar/envoy/internal/dispatch/docs.renderBlock":                             false,
		"github.com/sjawhar/envoy/internal/dispatch/docs.ReadDecisionsCensus":                     false,
	} {
		if exemptCaller(function) != exempt {
			t.Errorf("exemptCaller(%q) = %v, want %v", function, !exempt, exempt)
		}
	}
}
