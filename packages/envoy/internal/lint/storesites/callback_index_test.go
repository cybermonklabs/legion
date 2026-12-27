//go:build storeaudit

package storesites

import (
	"encoding/json"
	"maps"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/siterecord"
	"github.com/sjawhar/envoy/internal/storeaudit"
	register "github.com/sjawhar/envoy/internal/storesites"
)

const (
	fixtureLibraries = "github.com/sjawhar/envoy/internal/lint/storesites/testdata/storeauditfixture/"
	streamInfoOfS    = "$JS.API.STREAM.INFO.S"
)

type fixtureOutput struct {
	Payload  string          `json:"payload"`
	Errors   []string        `json:"errors"`
	Sent     []string        `json:"sent"`
	Answered []string        `json:"answered"`
	Effects  json.RawMessage `json:"effects"`
}

type executedCase struct {
	name, function string
	args           []string
	want           [][]register.SiteKey
}

func TestSemanticIndexRequiresReachingInvocation(t *testing.T) {
	requireExecutedCases(t, loadGeneratedFixture(t, "runner"), "callbackflow", []executedCase{
		{"unused direct argument", "unused", nil, executed("callbackflow", "ignore", 0)},
		{"unused alias argument", "ignoredAlias", nil, executed("callbackflow", "ignore", 0)},
		{"invoked callback", "invoked", nil, executed("callbackflow", "invoked", 0)},
		{"each request keeps its reaching assignment", "reassigned", nil, executed("callbackflow", "reassigned", 0, 1)},
		{"copied value keeps the first binding, the original takes the second", "captured", nil, executed("callbackflow", "captured", 0, 1)},
		{"branch-local replacement", "branches", []string{"true"}, executed("callbackflow", "branches", 1)},
		{"return excludes replacement", "branches", []string{"false"}, executed("callbackflow", "branches", 0)},
		{"replaced alternative", "alternatives", []string{"true"}, executed("callbackflow", "alternatives", 1)},
		{"kept alternative", "alternatives", []string{"false"}, executed("callbackflow", "alternatives", 0)},
	})
}

func executed(library, function string, ordinals ...int) [][]register.SiteKey {
	var want [][]register.SiteKey
	for _, ordinal := range ordinals {
		want = append(want, []register.SiteKey{{Package: fixtureLibraries + library, Function: function, Call: streamInfo, Store: "S", Ordinal: ordinal}})
	}
	return want
}

func requireExecutedCases(t *testing.T, fixture *generatedFixture, library string, cases []executedCase) {
	t.Helper()
	for _, row := range cases {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			run := fixture.Run(t, library+"/"+row.function, row.args...)
			requireExecutedRequests(t, fixture, run, row.want...)
			requests := slices.Repeat([]string{streamInfoOfS}, len(row.want))
			if output := outputOf(t, run); !slices.Equal(output.Sent, requests) || !slices.Equal(output.Answered, requests) {
				t.Fatalf("the case sent %v and had %v answered, want %v", output.Sent, output.Answered, requests)
			}
		})
	}
}

func outputOf(t *testing.T, run generatedFixtureRun) fixtureOutput {
	t.Helper()
	var output fixtureOutput
	if err := json.Unmarshal(run.Output, &output); err != nil {
		t.Fatalf("decode the case's output %s: %v", run.Output, err)
	}
	return output
}

func requireExecutedRequests(t *testing.T, fixture *generatedFixture, run generatedFixtureRun, want ...[]register.SiteKey) {
	t.Helper()
	if len(run.Candidates) != len(want) || len(run.Records) != len(want) {
		t.Fatalf("the run sent %d requests and confirmed %d, want %d of each: %+v", len(run.Candidates), len(run.Records), len(want), run.Candidates)
	}
	for i, candidate := range run.Candidates {
		store := want[i][0].Store
		if candidate.Subject != "$JS.API.STREAM.INFO."+store || candidate.Store != store || candidate.Verb != register.VerbInfo || candidate.LocalAddr == "" || candidate.RemoteAddr == "" {
			t.Fatalf("request %d lacks the evidence of a STREAM.INFO request of %s on a connection: %+v", i, store, candidate)
		}
	}
	for i, record := range run.Records {
		requireKeys(t, fixture, []storeaudit.Record{record}, want[i]...)
		requireRefusal(t, fixture, withoutExecution(t, record))
	}
	requireKeys(t, fixture, run.Records, slices.Concat(want...)...)
}

func requireKeys(t *testing.T, fixture *generatedFixture, records []storeaudit.Record, want ...register.SiteKey) {
	t.Helper()
	exact := map[register.SiteKey]bool{}
	for _, key := range want {
		exact[key] = true
	}
	reached, unlisted, err := fixture.Consumer.Attribute(fixture.Root, records)
	if err != nil || len(unlisted) != 0 || !maps.Equal(reached, exact) {
		t.Fatalf("reached %v, unlisted %v, error %v; want exactly %v from %+v", reached, unlisted, err, want, records)
	}
}

func requireRefusal(t *testing.T, fixture *generatedFixture, records ...storeaudit.Record) {
	t.Helper()
	reached, unlisted, err := fixture.Consumer.Attribute(fixture.Root, records)
	if err == nil || len(reached) != 0 {
		t.Fatalf("reached %v, unlisted %v with no error; want a refusal with no keys of %+v", reached, unlisted, records)
	}
}

func withoutExecution(t *testing.T, record storeaudit.Record) storeaudit.Record {
	t.Helper()
	evidence := *record.Evidence
	innermost := evidence.Application
	if evidence.Publication != nil {
		innermost = evidence.Publication.Application
	}
	at := slices.IndexFunc(evidence.Applications, func(application siterecord.Application) bool { return application.ID == innermost })
	if at < 0 {
		t.Fatalf("request %d has no executed callable to withhold: %+v", record.ID, evidence)
	}
	callable := evidence.Applications[at]
	outer := map[uint64]uint64{}
	evidence.Applications = slices.DeleteFunc(slices.Clone(evidence.Applications), func(application siterecord.Application) bool {
		missed := application.Entry == callable.Entry && application.Origin == callable.Origin
		if missed {
			outer[application.ID] = application.Parent
		}
		return missed
	})
	enclosing := func(id uint64) uint64 {
		for {
			parent, missed := outer[id]
			if !missed {
				return id
			}
			id = parent
		}
	}
	for i := range evidence.Applications {
		evidence.Applications[i].Parent = enclosing(evidence.Applications[i].Parent)
	}
	evidence.Joins = slices.DeleteFunc(slices.Clone(evidence.Joins), func(join siterecord.AncestryJoin) bool {
		_, missed := outer[join.Application]
		return missed && join.Kind == "creation"
	})
	for i := range evidence.Joins {
		join := &evidence.Joins[i]
		join.Application, join.Ancestor = enclosing(join.Application), enclosing(join.Ancestor)
	}
	evidence.Application = enclosing(evidence.Application)
	if evidence.Publication != nil {
		publication := *evidence.Publication
		publication.Application = enclosing(publication.Application)
		evidence.Publication = &publication
	}
	record.Evidence = &evidence
	return record
}

func withoutFrames(t *testing.T, record storeaudit.Record, omit func(function string) bool) storeaudit.Record {
	t.Helper()
	held := len(record.Frames)
	record.Frames = slices.DeleteFunc(slices.Clone(record.Frames), func(frame storeaudit.Frame) bool { return omit(frame.Function) })
	if len(record.Frames) == held {
		t.Fatalf("request %d has none of the frames to withhold: %+v", record.ID, record.Frames)
	}
	evidence := *record.Evidence
	evidence.Segments = slices.Clone(evidence.Segments)
	for i := range evidence.Segments {
		frames := slices.DeleteFunc(slices.Clone(evidence.Segments[i].Frames), func(frame siterecord.LogicalFrame) bool { return omit(frame.Function) })
		for index := range frames {
			frames[index].Index = index
		}
		evidence.Segments[i].Frames = frames
	}
	record.Evidence = &evidence
	return record
}

func rebound(record storeaudit.Record, root, prelink string) storeaudit.Record {
	evidence := *record.Evidence
	evidence.Root, evidence.Prelink = root, prelink
	evidence.Applications = slices.Clone(evidence.Applications)
	for i := range evidence.Applications {
		evidence.Applications[i].Root, evidence.Applications[i].Prelink = root, prelink
	}
	record.Evidence = &evidence
	return record
}
