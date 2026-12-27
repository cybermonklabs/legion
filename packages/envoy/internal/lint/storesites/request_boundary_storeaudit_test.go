//go:build storeaudit

package storesites

import (
	"encoding/json"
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
		requireRefusal(t, fixture, withoutFrames(t, record, func(function string) bool {
			return strings.HasPrefix(strings.ReplaceAll(function, "%2e", "."), "github.com/nats-io/nats.go.") || strings.HasPrefix(function, recorderPackage)
		}))
		requireRefusal(t, fixture, rebound(record, fixture.Root, "another build"))
		for _, mutation := range []string{"withheld", "substituted", "noncontiguous"} {
			t.Run("intermediate application "+mutation, func(t *testing.T) {
				changed := objectCopy(t, record)
				at := slices.IndexFunc(changed.Evidence.Applications, func(application siterecord.Application) bool {
					return slices.ContainsFunc(fixture.Map.Entries, func(entry register.GeneratedEntry) bool {
						return entry.ID == application.Entry && entry.Source.Package == boundaryLibrary && entry.Source.Function == "forwardLookup"
					})
				})
				if at < 0 {
					t.Fatal("the complete typed forwarding request has no forwardLookup application")
				}
				application := &changed.Evidence.Applications[at]
				switch mutation {
				case "withheld":
					changed = objectWithout(changed, application.ID)
				case "substituted":
					other := slices.IndexFunc(fixture.Map.Entries, func(entry register.GeneratedEntry) bool {
						return entry.Source.Package == boundaryLibrary && entry.Source.Function == "forwardedLookup.StreamInfo"
					})
					if other < 0 {
						t.Fatal("the map has no distinct forwarding method entry")
					}
					application.Entry = fixture.Map.Entries[other].ID
				case "noncontiguous":
					segment := evidenceSegment(t, changed.Evidence, application.Segment)
					if len(segment.Frames) < 2 {
						t.Fatal("the forwarding application has no caller frame")
					}
					segment.Frames[1].Index++
				}
				requireRefusal(t, fixture, changed)
			})
		}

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
		if len(run.Records) != 1 || run.Records[0].Store != "S" || len(run.Candidates) != 2 ||
			run.Candidates[1].Store != "T" || run.Candidates[1].Terminal != "dropped" {
			t.Fatalf("the run left %+v confirmed and candidates %+v, want only the outer S attempt confirmed", run.Records, run.Candidates)
		}
		outer, inner := run.Records[0], run.Candidates[1].Record
		requirePublished(t, inner, streamInfoOfS)
		requireRefusal(t, fixture, inner)
		requireKeys(t, fixture, []storeaudit.Record{outer}, attempt("outerMismatch", "S")...)
		requireRefusal(t, fixture, withPublication(outer, nil))
	})
	t.Run("other-subject", func(t *testing.T) {
		t.Parallel()
		run := fixture.Run(t, "raw/other-subject")
		if len(run.Records) != 0 || len(run.Candidates) != 1 || run.Candidates[0].Subject != streamInfoOfS || run.Candidates[0].Terminal != "dropped" {
			t.Fatalf("the run left %+v confirmed and candidates %+v, want the S attempt dropped", run.Records, run.Candidates)
		}
		requirePublished(t, run.Candidates[0].Record, "$JS.API.STREAM.INFO.T")
		requireRefusal(t, fixture, run.Candidates[0].Record)
	})
	t.Run("nothing", func(t *testing.T) {
		t.Parallel()
		run := fixture.Run(t, "raw/nothing")
		if len(run.Records) != 0 || len(run.Candidates) != 1 || run.Candidates[0].Subject != streamInfoOfS ||
			run.Candidates[0].Terminal != "dropped" || run.Candidates[0].Evidence.Publication != nil {
			t.Fatalf("the run left %+v confirmed and candidates %+v, want the unpublished S attempt dropped", run.Records, run.Candidates)
		}
		requireRefusal(t, fixture, run.Candidates[0].Record)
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

func evidenceSegment(t *testing.T, evidence *siterecord.Evidence, id uint64) *siterecord.FrameSegment {
	t.Helper()
	at := slices.IndexFunc(evidence.Segments, func(segment siterecord.FrameSegment) bool { return segment.ID == id })
	if at < 0 {
		t.Fatalf("the request has no segment %d", id)
	}
	return &evidence.Segments[at]
}

func TestGeneratedPublicationAdapterKeepsItsExpression(t *testing.T) {
	const library = fixtureLibraries + "language"
	fixture := loadGeneratedFixture(t, "runner")
	run := fixture.Run(t, "language/dispatched-generic")
	first := register.SiteKey{Package: library, Function: "dispatchedGenericHolder", Call: "(" + library + ".publisher).PublishMsg", Store: "S"}
	second := first
	second.Ordinal = 1
	requireExecutedRequests(t, fixture, run, []register.SiteKey{first}, []register.SiteKey{second})
	for i, record := range run.Records {
		t.Run([]string{"first", "second"}[i], func(t *testing.T) {
			changed := objectCopy(t, record)
			segment := evidenceSegment(t, changed.Evidence, changed.Evidence.Publication.Segment)
			owner := slices.IndexFunc(segment.Frames, func(frame siterecord.LogicalFrame) bool {
				return frame.Function == library+".dispatchedGenericHolder"
			})
			if owner < 0 {
				t.Fatal("the publication has no original owner frame")
			}
			position := register.GeneratedPosition{File: segment.Frames[owner].File, Line: segment.Frames[owner].Line}
			own := slices.IndexFunc(fixture.Map.Applications, func(application register.GeneratedApplication) bool { return application.Position == position })
			if own < 0 {
				t.Fatal("the publication owner is not at a mapped call")
			}
			call := fixture.Map.Applications[own]
			sibling := slices.IndexFunc(fixture.Map.Applications, func(application register.GeneratedApplication) bool {
				return application.Entry == call.Entry && application.Target == call.Target && application.Kind == call.Kind &&
					application.Source.Package == call.Source.Package && application.Source.Function == call.Source.Function &&
					application.Source.Origin != call.Source.Origin
			})
			if sibling < 0 {
				t.Fatal("the publication has no distinct sibling expression")
			}
			segment.Frames[owner].Line = fixture.Map.Applications[sibling].Position.Line
			requireRefusal(t, fixture, changed)
		})
	}
}

func TestGeneratedLaunchRequiresItsOwnOriginAndAdoption(t *testing.T) {
	fixture := loadGeneratedFixture(t, "runner")
	run := fixture.Run(t, "language/evidence-launch-siblings")
	requireExecutedRequests(t, fixture, run, executed("language", "EvidenceLaunchSiblings", 0, 1)...)
	var effects []string
	if err := json.Unmarshal(outputOf(t, run).Effects, &effects); err != nil || !slices.Equal(effects, []string{streamInfoOfS, streamInfoOfS}) {
		t.Fatalf("the ordered launches had effects %q, error %v", effects, err)
	}
	originApplication := func(t *testing.T, record storeaudit.Record) *siterecord.Application {
		t.Helper()
		at := slices.IndexFunc(record.Evidence.Applications, func(application siterecord.Application) bool {
			return slices.ContainsFunc(fixture.Map.Origins, func(origin register.GeneratedOrigin) bool {
				return origin.ID == application.Origin && origin.Kind == register.ApplicationGo && origin.Source.Function == "EvidenceLaunchSiblings"
			})
		})
		if at < 0 {
			t.Fatal("the launched request has no executed go origin")
		}
		return &record.Evidence.Applications[at]
	}
	for i, record := range run.Records {
		for _, mutation := range []string{"origin substituted", "creation withheld", "adoption withheld", "adoption substituted", "adoption conflicts",
			"launch frame withheld from a readopted stack", "launch frame and origin withheld"} {
			t.Run([]string{"first/", "second/"}[i]+mutation, func(t *testing.T) {
				changed := objectCopy(t, record)
				application := originApplication(t, changed)
				switch mutation {
				case "origin substituted":
					other := originApplication(t, run.Records[1-i])
					if other.Origin == application.Origin {
						t.Fatal("the two distinct launches have one origin")
					}
					application.Origin = other.Origin
				case "creation withheld", "adoption withheld":
					kind := "creation"
					if mutation == "adoption withheld" {
						kind = "adopt"
					}
					before := len(changed.Evidence.Joins)
					changed.Evidence.Joins = slices.DeleteFunc(changed.Evidence.Joins, func(join siterecord.AncestryJoin) bool {
						return join.Kind == kind && (join.Application == application.ID || join.From == application.Segment)
					})
					if len(changed.Evidence.Joins) == before {
						t.Fatalf("the complete launch has no required %s join", kind)
					}
				case "adoption substituted":
					other := run.Records[1-i]
					otherApplication := originApplication(t, other)
					adoption := slices.IndexFunc(other.Evidence.Joins, func(join siterecord.AncestryJoin) bool {
						return join.Kind == "adopt" && join.From == otherApplication.Segment
					})
					own := slices.IndexFunc(changed.Evidence.Joins, func(join siterecord.AncestryJoin) bool {
						return join.Kind == "adopt" && join.From == application.Segment
					})
					if adoption < 0 || own < 0 {
						t.Fatal("a complete launch has no adoption to substitute")
					}
					target := other.Evidence.Joins[adoption].To
					if target == changed.Evidence.Joins[own].To {
						t.Fatal("the two launches adopted the same captured stack")
					}
					changed.Evidence.Segments = append(changed.Evidence.Segments, *evidenceSegment(t, other.Evidence, target))
					changed.Evidence.Joins[own].To = target
				case "adoption conflicts":
					at := slices.IndexFunc(changed.Evidence.Joins, func(join siterecord.AncestryJoin) bool {
						return join.Kind == "adopt" && join.From == application.Segment
					})
					if at < 0 {
						t.Fatal("the launch application has no adoption")
					}
					join := changed.Evidence.Joins[at]
					join.ID = 1 << 60
					join.To = changed.Evidence.Segment
					if join.To == join.From {
						t.Fatal("the native request reused its launch application segment")
					}
					changed.Evidence.Joins = append(changed.Evidence.Joins, join)
				case "launch frame withheld from a readopted stack", "launch frame and origin withheld":
					live := evidenceSegment(t, changed.Evidence, changed.Evidence.Segment)
					base := live.Frames[len(live.Frames)-1]
					position := register.GeneratedPosition{File: base.File, Line: base.Line}
					if !slices.ContainsFunc(fixture.Map.Applications, func(call register.GeneratedApplication) bool {
						return call.Position == position && strings.HasPrefix(call.Entry, "adapter-entry:") && call.Source.Function == "EvidenceLaunchSiblings"
					}) {
						t.Fatalf("the goroutine starts at %+v, want its generated launch", base)
					}
					launch := storeaudit.Frame{Function: base.Function, File: base.File, Line: base.Line}
					origin, enclosing := application.ID, application.Parent
					changed = objectWithoutNativeEvidence(t, changed, func(frame storeaudit.Frame) bool { return frame == launch })
					if mutation == "launch frame and origin withheld" {
						changed = objectWithout(changed, origin)
					} else {
						outer := slices.IndexFunc(changed.Evidence.Applications, func(held siterecord.Application) bool { return held.ID == enclosing })
						adoption := slices.IndexFunc(changed.Evidence.Joins, func(join siterecord.AncestryJoin) bool {
							return join.Kind == "adopt" && join.From == changed.Evidence.Segment
						})
						if outer < 0 || adoption < 0 {
							t.Fatal("the launched request has no enclosing application or adopted stack")
						}
						changed.Evidence.Joins[adoption].To = changed.Evidence.Applications[outer].Segment
					}
				}
				requireRefusal(t, fixture, changed)
			})
		}
	}
}

func TestGeneratedInterfaceRequestWithContextKeepsNativeOperands(t *testing.T) {
	const library = fixtureLibraries + "language"
	fixture := loadGeneratedFixture(t, "runner")
	run := fixture.Run(t, "language/evidence-interface-requests")
	objectSubjects(t, run.Records, streamInfoOfS, "$JS.API.STREAM.MSG.GET.S")
	if len(run.Candidates) != 2 {
		t.Fatalf("the interface calls opened %d candidates, want two", len(run.Candidates))
	}
	call := "(" + library + ".evidenceRequester).RequestWithContext"
	first := register.SiteKey{Package: library, Function: "EvidenceInterfaceRequests", Call: call, Store: "S"}
	second := first
	second.Ordinal = 1
	for i, key := range []register.SiteKey{first, second} {
		record := run.Records[i]
		requireKeys(t, fixture, []storeaudit.Record{record}, key)
		if record.Evidence.Publication == nil || !record.Evidence.Publication.Matched || record.Evidence.Publication.Method != "RequestWithContext" {
			t.Fatalf("interface request %d lacks its native publication: %+v", i, record.Evidence.Publication)
		}
		requireRefusal(t, fixture, withPublication(record, nil))
		wrong := *record.Evidence.Publication
		wrong.Subject = run.Records[1-i].Subject
		requireRefusal(t, fixture, withPublication(record, &wrong))
		wrong = *record.Evidence.Publication
		wrong.Connection++
		requireRefusal(t, fixture, withPublication(record, &wrong))
	}
	requireKeys(t, fixture, run.Records, first, second)
	var effects []string
	if err := json.Unmarshal(outputOf(t, run).Effects, &effects); err != nil ||
		!slices.Equal(effects, []string{"receiver", "context", "info:true:", "get:true:"}) {
		t.Fatalf("the interface calls had effects %q, error %v", effects, err)
	}
}

func TestGeneratedTwoLiveRawTokensReceiveNoConfirmation(t *testing.T) {
	fixture := loadGeneratedFixture(t, "runner")
	run := fixture.Run(t, "language/evidence-ambiguous-raw")
	if len(run.Records) != 0 || len(run.Candidates) != 2 || run.Candidates[0].ID == run.Candidates[1].ID {
		t.Fatalf("the two live Raw tokens left %+v confirmed and candidates %+v", run.Records, run.Candidates)
	}
	for _, candidate := range run.Candidates {
		publication := candidate.Evidence.Publication
		if candidate.Terminal != "dropped" || publication == nil || publication.Matched || publication.Refusal != "ambiguous_raw_activation" {
			t.Fatalf("candidate %d ended %q with publication %+v, want dropped with ambiguous activation", candidate.ID, candidate.Terminal, publication)
		}
		requireRefusal(t, fixture, candidate.Record)
	}
	var effects []string
	if err := json.Unmarshal(outputOf(t, run).Effects, &effects); err != nil || !slices.Equal(effects, []string{"second:true:", "first:true:"}) {
		t.Fatalf("the two live Raw attempts had effects %q, error %v", effects, err)
	}
}
