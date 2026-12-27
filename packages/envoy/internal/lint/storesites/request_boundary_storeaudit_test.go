//go:build storeaudit

package storesites

import (
	"slices"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/siterecord"
	"github.com/sjawhar/envoy/internal/storeaudit"
	register "github.com/sjawhar/envoy/internal/storesites"
)

const (
	boundaryLibrary = "github.com/sjawhar/envoy/internal/lint/storesites/testdata/requestboundary"
	recorderPackage = "github.com/sjawhar/envoy/internal/siterecord."
)

func boundaryKey(function, call string) register.SiteKey {
	return register.SiteKey{Package: boundaryLibrary, Function: function, Call: call, Store: "S"}
}

func streamNotFound(errs ...string) bool {
	return len(errs) > 0 && !slices.ContainsFunc(errs, func(err string) bool { return !strings.Contains(err, "stream not found") })
}

func TestRecordedRequestsKeepExecutionBoundaries(t *testing.T) {
	fixture := loadGeneratedFixture(t, "runner")
	for _, row := range []struct {
		name, function string
		args           []string
		want           []register.SiteKey
	}{
		{"named replacement", "Named", []string{"true"}, []register.SiteKey{boundaryKey("alternate", streamInfo)}},
		{"named incoming", "Named", []string{"false"}, []register.SiteKey{boundaryKey("Named", streamInfo)}},
		{"literal replacement", "Literal", []string{"true"}, []register.SiteKey{boundaryKey("chooseLiteral", streamInfo)}},
		{"literal incoming", "Literal", []string{"false"}, []register.SiteKey{boundaryKey("Literal", streamInfo)}},
		{"transparent helper levels", "Transparent", nil, []register.SiteKey{boundaryKey("Transparent", streamInfo), boundaryKey("transparentMiddle", boundaryLibrary+".transparentLeaf")}},
		{"typed interface forwarding", "Interface", nil, []register.SiteKey{boundaryKey("Interface", boundaryLibrary+".interfaceWithin")}},
		{"typed asserted interface forwarding", "Asserted", nil, []register.SiteKey{boundaryKey("Asserted", boundaryLibrary+".assertedWithin")}},
		{"typed direct native interface", "NativeInterface", nil, []register.SiteKey{boundaryKey("NativeInterface", boundaryLibrary+".nativeWithin")}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			run := fixture.Run(t, "requestboundary/"+row.function, row.args...)
			requireExecutedRequests(t, fixture, run, row.want)
			if output := outputOf(t, run); !streamNotFound(output.Errors...) {
				t.Fatalf("the request answered %v, want stream not found", output.Errors)
			}
		})
	}
	t.Run("every link of an executed path is required", func(t *testing.T) {
		t.Parallel()
		run := fixture.Run(t, "requestboundary/Interface")
		requireExecutedRequests(t, fixture, run, []register.SiteKey{boundaryKey("Interface", boundaryLibrary+".interfaceWithin")})
		record := run.Records[0]
		unforwarded := withoutFrames(t, record, func(function string) bool {
			return strings.HasSuffix(function, ".forwardLookup") || strings.HasSuffix(function, ".forwardedLookup.StreamInfo")
		})
		requireRefusal(t, fixture, unforwarded)
		requireRefusal(t, fixture, withoutFrames(t, unforwarded, func(function string) bool {
			return strings.HasPrefix(strings.ReplaceAll(function, "%2e", "."), "github.com/nats-io/nats.go.") || strings.HasPrefix(function, recorderPackage)
		}))
		requireRefusal(t, fixture, rebound(record, fixture.Root, "another build"))

		evidence := *record.Evidence
		live := slices.IndexFunc(evidence.Segments, func(segment siterecord.FrameSegment) bool { return segment.ID == evidence.Segment })
		evidence.Segments = slices.Delete(slices.Clone(evidence.Segments), live, live+1)
		unframed := record
		unframed.Evidence = &evidence
		requireRefusal(t, fixture, unframed)
		unframed.Evidence = nil
		requireRefusal(t, fixture, unframed)
	})
	t.Run("multi-operation helper keeps one public key", func(t *testing.T) {
		t.Parallel()
		run := fixture.Run(t, "requestboundary/MultiOperation")
		requireOperations(t, run, "INFO", "DELETE")
		if output := outputOf(t, run); !streamNotFound(output.Errors...) {
			t.Fatalf("the operations answered %v, want stream not found", output.Errors)
		}
		key := boundaryKey("MultiOperation", boundaryLibrary+".multiOperation")
		requireKeys(t, fixture, run.Records, key)
		for _, record := range run.Records {
			requireKeys(t, fixture, []storeaudit.Record{record}, key)
			requireRefusal(t, fixture, withoutExecution(t, record))
		}
		mismatched := run.Records[0]
		mismatched.Verb = register.VerbDelete
		requireRefusal(t, fixture, mismatched)
	})
	t.Run("same-line siblings each keep their own request", func(t *testing.T) {
		t.Parallel()
		run := fixture.Run(t, "requestboundary/SiblingOperations")
		requireOperations(t, run, "INFO", "DELETE", "INFO", "DELETE")
		first := boundaryKey("SiblingOperations", boundaryLibrary+".multiOperation")
		second := first
		second.Ordinal = 1
		for i, own := range []register.SiteKey{first, first, second, second} {
			requireKeys(t, fixture, run.Records[i:i+1], own)
			requireRefusal(t, fixture, withoutExecution(t, run.Records[i]))
			misbound := run.Records[i]
			misbound.Evidence = run.Records[(i+2)%4].Evidence
			requireRefusal(t, fixture, misbound)
		}
		requireKeys(t, fixture, run.Records[:2], first)
		requireKeys(t, fixture, run.Records[2:], second)
		requireKeys(t, fixture, run.Records, first, second)
	})
	t.Run("unhooked transport earns no credit", func(t *testing.T) {
		t.Parallel()
		run := fixture.Run(t, "requestboundary/RawUnhooked")
		if output := outputOf(t, run); !strings.Contains(output.Payload, "stream not found") {
			t.Fatalf("the unhooked request answered %+v, want stream not found", output)
		}
		if len(run.Candidates) != 0 {
			t.Fatalf("the recorder invented %+v for an unhooked request", run.Candidates)
		}
		unhooked := boundaryKey("RawUnhooked", "(*github.com/nats-io/nats.go.Conn).RequestWithContext")
		if !slices.ContainsFunc(fixture.Index.Sites, func(site register.IndexedSite) bool { return slices.Contains(site.Keys, unhooked) }) {
			t.Fatalf("the index does not list %s, so its missing credit shows nothing", unhooked)
		}
		wrong := *fixture.Index
		wrong.Sites = slices.Clone(wrong.Sites)
		native := slices.IndexFunc(wrong.Sites, func(site register.IndexedSite) bool { return slices.Contains(site.NativeCalls, streamInfo) })
		wrong.Sites[native].NativeCalls = []string{"(github.com/nats-io/nats.go.JetStreamManager).UnknownRequest"}
		if _, err := storeaudit.NewAttributor(&wrong, fixture.Map, fixture.Manifest); err == nil {
			t.Fatal("an index with an unknown native operation attributes requests")
		}
	})
	t.Run("parameterized raw publication callback", func(t *testing.T) {
		t.Parallel()
		run := fixture.Run(t, "requestboundary/RawCallback")
		if output := outputOf(t, run); !strings.Contains(output.Payload, "stream not found") {
			t.Fatalf("the raw request answered %+v, want stream not found", output)
		}
		requireExecutedRequests(t, fixture, run, []register.SiteKey{boundaryKey("RawCallback", boundaryLibrary+".rawMessage")})
		record := run.Records[0]
		requireRefusal(t, fixture, withPublication(record, nil))
		for _, link := range []string{recorderPackage + "Raw", boundaryLibrary + ".rawMessage"} {
			requireRefusal(t, fixture, withoutFrames(t, record, func(function string) bool { return function == link }))
		}
	})
	for _, outer := range []struct {
		name string
		key  register.SiteKey
	}{
		{"direct", boundaryKey("ObserverOuter", streamInfo)},
		{"helper", boundaryKey("ObserverHelperOuter", boundaryLibrary+".observerHelper")},
	} {
		inner := boundaryKey("ObserverInner", streamInfo)
		t.Run("RequestSent/"+outer.name, func(t *testing.T) {
			t.Parallel()
			run := fixture.Run(t, "requestboundary/observer-sent-"+outer.name)
			requireObserved(t, run, []string{streamInfoOfS}, nats.ErrMaxPayload.Error())
			if run.Candidates[0].Terminal != "dropped" || run.Candidates[1].Terminal != "confirmed" {
				t.Fatalf("the unsent outer request and its observer's own ended %q and %q", run.Candidates[0].Terminal, run.Candidates[1].Terminal)
			}
			requireKeys(t, fixture, run.Records, inner)
			requireRefusal(t, fixture, withoutExecution(t, run.Records[0]))
		})
		t.Run("ResponseReceived/"+outer.name, func(t *testing.T) {
			t.Parallel()
			run := fixture.Run(t, "requestboundary/observer-received-"+outer.name)
			requireObserved(t, run, []string{streamInfoOfS, streamInfoOfS}, "stream not found")
			requireExecutedRequests(t, fixture, run, []register.SiteKey{outer.key}, []register.SiteKey{inner})
		})
	}
}

func TestRawAttemptsKeepTheirOwnPublications(t *testing.T) {
	const library = fixtureLibraries + "rawpublication"
	fixture := loadGeneratedFixture(t, "runner")
	attempt := func(function, store string) []register.SiteKey {
		return []register.SiteKey{{Package: library, Function: function, Call: library + ".rawRequest", Store: store}}
	}
	for _, row := range []struct {
		name  string
		first []register.SiteKey
		then  []register.SiteKey
	}{
		{"nested-equal", attempt("outerEqual", "S"), attempt("innerEqual", "S")},
		{"nested-different", attempt("outerDifferent", "S"), attempt("innerDifferent", "T")},
		{"copied-retry", attempt("copiedRetry", "S"), attempt("copiedRetry", "S")},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			run := fixture.Run(t, "raw/"+row.name)
			requireExecutedRequests(t, fixture, run, row.first, row.then)
			for i, record := range run.Records {
				other := run.Records[1-i]
				requireRefusal(t, fixture, withPublication(record, nil))
				requireRefusal(t, fixture, withPublication(record, other.Evidence.Publication))
				requireRefusal(t, fixture, record, record)
			}
		})
	}
	t.Run("inner-mismatch", func(t *testing.T) {
		t.Parallel()
		run := fixture.Run(t, "raw/inner-mismatch")
		if len(run.Records) != 2 || run.Records[0].Store != "S" || run.Records[1].Store != "T" {
			t.Fatalf("the run confirmed %+v, want an outer attempt on S and an inner one on T", run.Records)
		}
		outer, inner := run.Records[0], run.Records[1]
		requirePublished(t, inner, streamInfoOfS)
		requireRefusal(t, fixture, inner)
		requireRefusal(t, fixture, outer, inner)
		requireKeys(t, fixture, []storeaudit.Record{outer}, attempt("outerMismatch", "S")...)
		requireRefusal(t, fixture, withPublication(outer, nil))
	})
	t.Run("other-subject", func(t *testing.T) {
		t.Parallel()
		run := fixture.Run(t, "raw/other-subject")
		if len(run.Records) != 1 || run.Records[0].Subject != streamInfoOfS {
			t.Fatalf("the run confirmed %+v, want the one attempt observed on S", run.Records)
		}
		requirePublished(t, run.Records[0], "$JS.API.STREAM.INFO.T")
		requireRefusal(t, fixture, run.Records...)
	})
	t.Run("nothing", func(t *testing.T) {
		t.Parallel()
		run := fixture.Run(t, "raw/nothing")
		if len(run.Records) != 1 || run.Records[0].Subject != streamInfoOfS || run.Records[0].Evidence.Publication != nil {
			t.Fatalf("the run confirmed %+v, want the one attempt on S with no publication", run.Records)
		}
		requireRefusal(t, fixture, run.Records...)
	})
}

func requirePublished(t *testing.T, record storeaudit.Record, subject string) {
	t.Helper()
	if published := record.Evidence.Publication; published == nil || published.Subject != subject || published.Matched {
		t.Fatalf("the attempt on %s published %+v, want an unmatched publication on %s", record.Subject, published, subject)
	}
}

func requireOperations(t *testing.T, run generatedFixtureRun, verbs ...register.Verb) {
	t.Helper()
	if len(run.Candidates) != len(verbs) || len(run.Records) != len(verbs) {
		t.Fatalf("the run sent %d requests and confirmed %d, want %d of each: %+v", len(run.Candidates), len(run.Records), len(verbs), run.Candidates)
	}
	for i, verb := range verbs {
		if record := run.Records[i]; record.Subject != "$JS.API.STREAM."+string(verb)+".S" || record.Store != "S" || record.Verb != verb {
			t.Fatalf("request %d is %s of %s on %s, want %s of S", i, record.Verb, record.Store, record.Subject, verb)
		}
	}
}

func requireObserved(t *testing.T, run generatedFixtureRun, answered []string, outerError string) {
	t.Helper()
	output := outputOf(t, run)
	if !slices.Equal(output.Sent, []string{streamInfoOfS, streamInfoOfS}) || !slices.Equal(output.Answered, answered) {
		t.Fatalf("the trace saw %v sent and %v answered, want two requests on one subject and answers %v", output.Sent, output.Answered, answered)
	}
	if len(output.Errors) != 2 || !strings.Contains(output.Errors[0], outerError) || !streamNotFound(output.Errors[1]) {
		t.Fatalf("the outer and inner requests returned %v, want %q and stream not found", output.Errors, outerError)
	}
	if len(run.Candidates) != 2 || run.Candidates[0].ID == run.Candidates[1].ID {
		t.Fatalf("the recorder holds %+v, want the outer request and the observer's own", run.Candidates)
	}
}

func withPublication(record storeaudit.Record, publication *siterecord.Publication) storeaudit.Record {
	evidence := *record.Evidence
	evidence.Publication = publication
	record.Evidence = &evidence
	return record
}
