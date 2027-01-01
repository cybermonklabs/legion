//go:build testhooks

package experiments_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/experimenttest"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
)

const experimentLimited = "rae@example.com"

var experimentDay = time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC)

type experimentRig struct {
	handler  http.Handler
	database *store.Store
	deps     core.Deps
	events   *telemetrytest.Store
	proxy    *experimentStoreProxy
}

// The synthetic fixture owns both membership sources. Its windows can assert
// arithmetic over a complete set, independently of the deployed Store contract.
var provedExperimentMembership = core.ExperimentMembershipCoverage{
	Memberships: time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC),
	Experiment:  time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC),
}

func newExperimentRig(t *testing.T, projects ...string) *experimentRig {
	t.Helper()
	events := telemetrytest.Start(t, telemetrytest.EnvOptions())
	events.MigrateSchema(t)
	events.GrantReaders(t)
	experimenttest.Create(t, events)
	experimenttest.CreateMergeFacts(t, events)
	experimenttest.CreateGradeFacts(t, events)
	experimenttest.Public(t, events, projects...)
	proxy := newExperimentStoreProxy(t, events.URL)
	handler, database, deps := ExperimentTestServer.Mount(t, ExperimentTestServerOptions{
		Telemetry:  telemetry.NewReader(telemetry.Config{URL: proxy.server.URL, Read: telemetrytest.DispatchReader}),
		Membership: provedExperimentMembership,
	})
	apitest.SeedLegionProjects(t, handler, projects...)
	return &experimentRig{handler: handler, database: database, deps: deps, events: events, proxy: proxy}
}

func experimentIssue(t *testing.T, handler http.Handler, project string, labels ...string) string {
	t.Helper()
	created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": project, "title": fmt.Sprintf("Experiment issue %d of %s", time.Now().UnixNano(), project),
		"labels": append([]string{}, labels...), "force": true,
	}, "alice")
	apitest.WantStatus(t, "create an issue of "+project, created, http.StatusCreated)
	return apitest.DecodeBody[struct {
		Key string `json:"key"`
	}](t, created).Key
}

var experimentMergesPublished = experimentDay.Add(22 * time.Hour)

// experimentSegment is the segment of the measure over the repository repo, of the launch
// <id>-r1 that the experiment id is bound to: its run key is not the experiment ID.
func experimentSegment(id, measure string, repositoryID uint64, repo string) experimenttest.MergeSegment {
	return experimenttest.MergeSegment{RunKey: id + "-r1", Measure: measure, RegistrationVersion: "3", RepositoryID: repositoryID, Repo: repo}
}

func experimentCovered(segment experimenttest.MergeSegment, version string) experimenttest.MergeCoverage {
	return experimenttest.MergeCoverage{
		MergeSegment: segment, Version: version, Committed: true,
		CoveredFrom: new(experimentDay.Add(-24 * time.Hour)), CoveredUntil: new(experimentDay.Add(48 * time.Hour)),
		RunAt: experimentMergesPublished, State: "complete",
	}
}

// experimentProofMerge is a merge of the segment's publication version whose one changed file holds
// one theorem with before placeholders before the merge and after after it.
func experimentProofMerge(segment experimenttest.MergeSegment, version, sha string, pr uint64, merged time.Time, before, after uint32) experimenttest.MergeRow {
	proof, theorem := "Linux/A/Proof.lean", "Linux.A.a_spec"
	return experimenttest.MergeRow{
		MergeSegment: segment, Kind: "merge", Version: version, SHA: sha, FirstParent: sha + "^", PR: new(pr),
		MergedAt: new(merged), Evidence: api.ExperimentDeclarationsCompleteForTest,
		Files: []experimenttest.MergeFile{{OldPath: proof, NewPath: proof, Status: "modified", Before: new(before), After: new(after), Complete: true,
			Declarations: []experimenttest.MergeDeclaration{
				{Side: "before", Kind: "theorem", Name: &theorem, Count: before}, {Side: "after", Kind: "theorem", Name: &theorem, Count: after},
			}}},
	}
}

func experimentTie(issue, host, session, role string) experimenttest.Tie {
	ended := experimentDay.Add(20 * time.Hour)
	return experimenttest.Tie{
		IssueKey: issue, Host: host, SessionID: session, WorkerRole: role, FoundBy: "cwd",
		StartedAt: experimentDay.Add(time.Hour), EndedAt: &ended, Version: 1,
		Periods: []experimenttest.Period{{FromMS: experimentDay.Add(time.Hour).UnixMilli(), ToMS: ended.UnixMilli()}},
	}
}

type experimentHourShape struct {
	states   []experimenttest.StateTime
	tools    []experimenttest.ToolTime
	usd      *float64
	calls    uint64
	unpriced uint64
}

func experimentHour(host, session string, hour int, shape experimentHourShape) experimenttest.Hour {
	at := experimentDay.Add(time.Duration(hour) * time.Hour)
	return experimenttest.Hour{
		Host: host, SessionID: session, HourUTC: at, OpenMS: uint64(time.Hour / time.Millisecond),
		States: shape.states, Tools: shape.tools, PricedUSD: shape.usd, ModelCalls: shape.calls, Unpriced: shape.unpriced,
		SessionBatch: 1, SetVersion: 1, ToolVersion: 1, UsageBatch: 1, PublishedAt: experimentPublished,
	}
}

var experimentPublished = experimentDay.Add(21 * time.Hour)

func experimentWindow(from, to time.Time) url.Values {
	return url.Values{"from": {from.Format(time.RFC3339Nano)}, "to": {to.Format(time.RFC3339Nano)}}
}

func experimentDayWindow() url.Values {
	return experimentWindow(experimentDay, experimentDay.Add(24*time.Hour))
}

// experimentTarget is GET /api/v2/activity of project by experiment. With a label it reads that
// experiment's one row with its numbers, and with whatever else query includes.
func experimentTarget(project, label string, query url.Values) string {
	values := url.Values{"project": {project}, "by": {"experiment"}}
	for key, held := range query {
		values[key] = slices.Clone(held)
	}
	if label != "" {
		values["label"] = []string{label}
		values["include"] = append([]string{"numbers"}, query["include"]...)
	}
	return "/api/v2/activity?" + values.Encode()
}

// experimentAnswer is the one row of a read of one label, as its numbers with its sessions beside
// them.
type experimentAnswer struct {
	api.ExperimentActivityReadForTest
	Sessions *[]api.ExperimentSessionReadForTest `json:"sessions,omitempty"`
}

type experimentRow struct {
	Numbers  json.RawMessage                 `json:"numbers"`
	Sessions json.RawMessage                 `json:"sessions"`
	Cache    *api.ExperimentCacheReadForTest `json:"cache"`
}

func experimentOneRow(t *testing.T, response *httptest.ResponseRecorder) experimentRow {
	t.Helper()
	var list struct {
		Items []experimentRow `json:"items"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &list); err != nil {
		t.Fatalf("decode the rows: %v: %s", err, response.Body.String())
	}
	if len(list.Items) != 1 || list.Items[0].Numbers == nil {
		t.Fatalf("got %d rows in %s, want one row with its numbers", len(list.Items), response.Body.String())
	}
	return list.Items[0]
}

// experimentItemBody is the numbers of the one row, with its sessions as a member when it has them.
func experimentItemBody(t *testing.T, response *httptest.ResponseRecorder) []byte {
	t.Helper()
	row := experimentOneRow(t, response)
	body := bytes.TrimSpace(row.Numbers)
	if row.Sessions == nil {
		return body
	}
	body = append(bytes.Clone(bytes.TrimSuffix(body, []byte("}"))), `,"sessions":`...)
	return append(append(body, row.Sessions...), '}')
}

func experimentItemAs[T any](t *testing.T, response *httptest.ResponseRecorder) T {
	t.Helper()
	var item T
	if err := json.Unmarshal(experimentItemBody(t, response), &item); err != nil {
		t.Fatalf("decode the row's numbers: %v", err)
	}
	return item
}

type experimentCacheMarker struct{ state, generation, cutoff string }

// cacheMarkerOf is how the one row's primary session window was read, each member as text and ""
// where it is null.
func cacheMarkerOf(t *testing.T, response *httptest.ResponseRecorder) experimentCacheMarker {
	t.Helper()
	cache := experimentOneRow(t, response).Cache
	if cache == nil {
		t.Fatalf("the row has no cache member: %s", response.Body.String())
	}
	marker := experimentCacheMarker{state: cache.State}
	if cache.Generation != nil {
		marker.generation = strconv.FormatUint(*cache.Generation, 10)
	}
	if cache.Cutoff != nil {
		marker.cutoff = cache.Cutoff.Format(time.RFC3339Nano)
	}
	return marker
}

func experimentRead(t *testing.T, handler http.Handler, login, project, label string, query url.Values) (experimentAnswer, []byte) {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, experimentTarget(project, label, query), nil, login)
	apitest.WantStatus(t, login+"'s read of "+project+"'s "+label, response, http.StatusOK)
	return experimentItemAs[experimentAnswer](t, response), experimentItemBody(t, response)
}

func experimentList(t *testing.T, handler http.Handler, login, project string, query url.Values) api.ExperimentLabelsReadForTest {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, experimentTarget(project, "", query), nil, login)
	apitest.WantStatus(t, login+"'s list of "+project+"'s experiments", response, http.StatusOK)
	return apitest.DecodeBody[api.ExperimentLabelsReadForTest](t, response)
}

// experimentN is the number value points at, or -1 when value is null, so a null never reads as 0.
func experimentN[T int | uint64 | api.ExperimentDurationForTest](value *T) int64 {
	if value == nil {
		return -1
	}
	switch number := any(*value).(type) {
	case int:
		return int64(number)
	case uint64:
		return int64(number)
	case api.ExperimentDurationForTest:
		ms, err := strconv.ParseInt(string(number), 10, 64)
		if err != nil {
			panic("expected an integral duration: " + string(number))
		}
		return ms
	default:
		panic("unsupported experiment number")
	}
}

func requireConfigured(t *testing.T, what string, status core.TelemetryStatus) {
	t.Helper()
	if status.State != core.TelemetryConfigured {
		t.Fatalf("%s: telemetry %s, want configured", what, experimentJSON(t, status))
	}
}

type experimentWire map[string]json.RawMessage

func experimentWireAs[T any](t *testing.T, raw []byte) T {
	t.Helper()
	var value T
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
	return value
}

func requireExperimentFields(t *testing.T, what string, got experimentWire, want map[string]string) {
	t.Helper()
	for _, name := range slices.Sorted(maps.Keys(want)) {
		if value := string(got[name]); value != want[name] {
			t.Errorf("%s.%s = %q, want JSON %s", what, name, value, want[name])
		}
	}
}

//nolint:paralleltest // This test resets the telemetry fixture.
func TestExperimentReadsWithholdTotalsUntilMembershipIsProved(t *testing.T) {
	const project, label = "SBX", "experiment:membership"
	const mixedProject, emptyProject = "MIX", "EMPTY"
	rig := newExperimentRig(t, project, mixedProject, emptyProject)
	issue := experimentIssue(t, rig.handler, project, label)
	experimenttest.WriteTies(t, rig.events,
		experimentTie(issue, "box-1", "observed", "implementer"),
		experimentTie(issue, "box-1", "ahead", "implementer"))
	other := experimentIssue(t, rig.handler, project, "experiment:tail")
	experimenttest.WriteTies(t, rig.events,
		experimentTie(other, "box-2", "second", "worker"),
		experimentTie(other, "box-2", "third", "worker"),
		experimentTie(other, "box-2", "fourth", "worker"))
	const unresolved = "experiment:no-published-tie"
	experimentIssue(t, rig.handler, mixedProject, unresolved)
	missingHost := experimentIssue(t, rig.handler, mixedProject, "experiment:confirmed")
	experimenttest.WriteTies(t, rig.events, experimentTie(missingHost, "", "missing-host", "worker"))
	experimentIssue(t, rig.handler, emptyProject, "area")
	experimenttest.WriteHours(t, rig.events,
		experimentHour("box-1", "observed", 1, experimentHourShape{
			states: []experimenttest.StateTime{{State: "model", MS: 300}},
			tools:  []experimenttest.ToolTime{{Class: "shell", MS: 20, Starts: 1}}, usd: new(0.75), calls: 2,
		}),
		experimentHour("box-1", "ahead", 1, experimentHourShape{
			states: []experimenttest.StateTime{{State: "model", MS: 100}}, usd: new(0.0),
		}))
	segment := experimentSegment("membership", "c-throughput", 5012, "example/membership")
	experimenttest.WriteLaunch(t, rig.events, project, "membership", segment.RunKey)
	experimenttest.WriteMergeCoverage(t, rig.events, experimentCovered(segment, "v-membership"))
	experimenttest.WriteMergeRows(t, rig.events, experimentProofMerge(
		segment, "v-membership", "proof", 41, experimentDay.Add(time.Hour), 1, 0))
	experimenttest.WriteGradeCoverage(t, rig.events,
		experimentStoredListing(segment.RunKey, "c-throughput", experimentDay, experimentDay.Add(24*time.Hour)))
	grade := experimentGradeStored(segment.RunKey, "c-throughput", "grade", "main", experimentDay.Add(time.Hour), 12, 6)
	grade.Evidence = map[string]string{"build": "ok", "collector": "ok"}
	experimenttest.WriteGradeRows(t, rig.events, grade)

	// A mounted and readable Store can serve sessions before it proves their membership complete.
	handler, _, _ := ExperimentTestServer.Mount(t, ExperimentTestServerOptions{Store: rig.database, Telemetry: rig.deps.Telemetry})
	const reason = "the store does not yet show whether its records of which sessions belong to the experiment are complete, so a sum over its sessions could leave some out"
	quotedReason := strconv.Quote(reason)
	t.Run("item", func(t *testing.T) {
		query := experimentDayWindow()
		query.Set("include", "sessions")
		_, raw := experimentRead(t, handler, "alice", project, label, query)
		wire := experimentWireAs[experimentWire](t, raw)
		total := experimentWireAs[experimentWire](t, wire["total"])
		requireExperimentFields(t, "total", total, map[string]string{
			"sessions": "null", "sessions_unknown": quotedReason, "hours": "null",
			"hours_unknown": quotedReason, "open_ms": "null", "open_ms_unknown": quotedReason,
			"unmeasured": "null", "tools": "[]", "tools_unknown": quotedReason,
		})
		requireExperimentFields(t, "total.parts", experimentWireAs[experimentWire](t, total["parts"]), map[string]string{"work": "null"})
		requireExperimentFields(t, "cost", experimentWireAs[experimentWire](t, wire["cost"]), map[string]string{
			"usd": "null", "usd_unknown": quotedReason, "model_calls": "null", "calls_unknown": quotedReason,
			"unpriced": "null", "uncosted": "null",
		})
		roles := experimentWireAs[[]experimentWire](t, wire["roles"])
		role := experimentWireRow(t, roles, "role", "implementer")
		requireExperimentFields(t, "role", role, map[string]string{
			"sessions": "null", "hours": "null", "usd": "null", "model_calls": "null", "unpriced": "null",
			"unmeasured": "null", "states": "{}", "tools": "[]", "top": "[]", "top_unknown": quotedReason,
		})
		requireExperimentFields(t, "role.sessions_unknown", experimentWireAs[experimentWire](t, role["sessions_unknown"]),
			map[string]string{"reason": `"membership_not_proved"`, "detail": quotedReason})
		requireExperimentFields(t, "others", experimentWireAs[experimentWire](t, wire["others"]), map[string]string{
			"hosts": `["box-1"]`, "sessions": "null", "sessions_unknown": quotedReason,
			"usd": "null", "usd_unknown": quotedReason, "tools": "[]", "tools_unknown": quotedReason,
		})
		requireExperimentFields(t, "per_proof", experimentWireAs[experimentWire](t, wire["per_proof"]), map[string]string{
			"proofs": "1", "work_ms": "null", "work_ms_reason": quotedReason, "usd": "null", "usd_reason": quotedReason,
		})
		sessions := experimentWireAs[[]experimentWire](t, wire["sessions"])
		requireExperimentFields(t, "observed session", experimentWireRow(t, sessions, "session_id", "observed"),
			map[string]string{"hours": "1", "usd": "0.75", "model_calls": "2", "issue_key": strconv.Quote(issue), "role": `"implementer"`})
		requireExperimentFields(t, "delivered", experimentWireAs[experimentWire](t, wire["delivered"]),
			map[string]string{"proofs": "1", "unknown": "0", "reason": "null"})
		grades := experimentWireAs[experimentWire](t, wire["grades"])
		measure := experimentWireRow(t, experimentWireAs[[]experimentWire](t, grades["measures"]), "measure", "c-throughput")
		run := experimentWireRow(t, experimentWireAs[[]experimentWire](t, measure["runs"]), "run_id", "grade")
		requireExperimentFields(t, "independent grade", run, map[string]string{"build_functions": "12", "points": "6"})
	})
	t.Run("others reasons", func(t *testing.T) {
		for _, tc := range []struct {
			name, label, reason string
			proved              bool
		}{
			{"no published tie", unresolved, reason, false},
			{"proved no tie", unresolved, "the experiment has no tied session in the window, so it has no known host", true},
			{"a tied session with no host", "experiment:confirmed", "a tied session of the experiment has no host", false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				query := experimentDayWindow()
				query.Set("include", "sessions")
				itemHandler := handler
				if tc.proved {
					itemHandler = rig.handler
				}
				_, raw := experimentRead(t, itemHandler, "alice", mixedProject, tc.label, query)
				wire := experimentWireAs[experimentWire](t, raw)
				if tc.label == unresolved {
					requireExperimentFields(t, "item", wire, map[string]string{"sessions": "[]"})
					requireExperimentFields(t, "pages", experimentWireAs[experimentWire](t, wire["pages"]), map[string]string{"read": "1"})
					if !tc.proved {
						requireExperimentFields(t, "total", experimentWireAs[experimentWire](t, wire["total"]), map[string]string{
							"sessions": "null", "sessions_unknown": quotedReason, "unmeasured": "null",
							"hours": "null", "hours_unknown": quotedReason,
						})
					}
				} else {
					sessions := experimentWireAs[[]experimentWire](t, wire["sessions"])
					requireExperimentFields(t, "tied session", experimentWireRow(t, sessions, "session_id", "missing-host"),
						map[string]string{"host": `""`})
				}
				unknown := strconv.Quote(tc.reason)
				requireExperimentFields(t, "others", experimentWireAs[experimentWire](t, wire["others"]), map[string]string{
					"hosts": "[]", "sessions": "null", "sessions_unknown": unknown,
					"usd": "null", "usd_unknown": unknown, "tools": "[]", "tools_unknown": unknown,
				})
			})
		}
	})
	t.Run("collection", func(t *testing.T) {
		read := func(t *testing.T, project string) experimentWire {
			t.Helper()
			response := apitest.DispatchRequest(t, handler, http.MethodGet, experimentTarget(project, "", experimentDayWindow()), nil, "alice")
			apitest.WantStatus(t, "list experiments", response, http.StatusOK)
			wire := apitest.DecodeBody[experimentWire](t, response)
			if _, found := wire["delivered"]; found {
				t.Errorf("collection includes delivered: %s", wire["delivered"])
			}
			return wire
		}
		t.Run("all labels confirmed", func(t *testing.T) {
			wire := read(t, project)
			rows := experimentWireAs[[]experimentWire](t, wire["items"])
			if len(rows) != 2 || string(rows[0]["label"]) != `"experiment:membership"` || string(rows[1]["label"]) != `"experiment:tail"` {
				t.Fatalf("collection items = %s, want just the two observed labels in label order", wire["items"])
			}
			for _, row := range rows {
				requireExperimentFields(t, "collection row", row, map[string]string{"session_count": "null", "session_count_unknown": quotedReason})
			}
			requireExperimentFields(t, "collection", wire, map[string]string{"total": "null"})
			requireExperimentFields(t, "collection.total_unknown", experimentWireAs[experimentWire](t, wire["total_unknown"]),
				map[string]string{"reason": `"membership_not_proved"`, "detail": quotedReason})
		})
		t.Run("one unverified candidate", func(t *testing.T) {
			wire := read(t, mixedProject)
			rows := experimentWireAs[[]experimentWire](t, wire["items"])
			if len(rows) != 1 {
				t.Fatalf("collection items = %s, want just the confirmed label", wire["items"])
			}
			requireExperimentFields(t, "collection row", rows[0], map[string]string{
				"label": `"experiment:confirmed"`, "session_count": "null", "session_count_unknown": quotedReason,
			})
			requireExperimentFields(t, "collection", wire, map[string]string{"total": "null"})
			requireExperimentFields(t, "collection.total_unknown", experimentWireAs[experimentWire](t, wire["total_unknown"]),
				map[string]string{"reason": `"unverified_candidate"`, "detail": `"1 linked experiment candidate has no confirmed session in this window"`})
			requireExperimentFields(t, "pages", experimentWireAs[experimentWire](t, wire["pages"]), map[string]string{"read": "1"})
		})
		t.Run("no readable label", func(t *testing.T) {
			wire := read(t, emptyProject)
			requireExperimentFields(t, "collection", wire, map[string]string{"items": "[]", "total": "0", "total_unknown": "null"})
			requireExperimentFields(t, "pages", experimentWireAs[experimentWire](t, wire["pages"]), map[string]string{"read": "0"})
		})
		t.Run("membership refusal wins over unverified candidate", func(t *testing.T) {
			rig.proxy.refuseWhere(func(_ string, params url.Values) bool { return params.Has("param_rank") })
			t.Cleanup(func() { rig.proxy.refuseWhere(nil) })
			wire := read(t, mixedProject)
			const refusal = `"telemetry read failed: could not read the session page bounds: clickhouse answered 500 (exception 307)"`
			requireExperimentFields(t, "collection", wire, map[string]string{"items": "[]", "total": "null"})
			requireExperimentFields(t, "collection.total_unknown", experimentWireAs[experimentWire](t, wire["total_unknown"]),
				map[string]string{"reason": `"membership_refused"`, "detail": refusal})
			requireExperimentFields(t, "pages", experimentWireAs[experimentWire](t, wire["pages"]), map[string]string{"read": "0"})
			_, raw := experimentRead(t, handler, "alice", mixedProject, unresolved, experimentDayWindow())
			item := experimentWireAs[experimentWire](t, raw)
			requireExperimentFields(t, "total", experimentWireAs[experimentWire](t, item["total"]), map[string]string{
				"sessions": "null", "sessions_unknown": refusal, "unmeasured": "null",
			})
			requireExperimentFields(t, "others", experimentWireAs[experimentWire](t, item["others"]), map[string]string{
				"sessions": "null", "sessions_unknown": refusal, "usd_unknown": refusal, "tools_unknown": refusal,
			})
		})
	})
	t.Run("proved window", func(t *testing.T) {
		end := experimentDay.Add(24 * time.Hour)
		proved, _, _ := ExperimentTestServer.Mount(t, ExperimentTestServerOptions{
			Store: rig.database, Telemetry: rig.deps.Telemetry,
			Membership: core.ExperimentMembershipCoverage{Memberships: end, Experiment: end},
		})
		_, raw := experimentRead(t, proved, "alice", project, label, experimentDayWindow())
		wire := experimentWireAs[experimentWire](t, raw)
		requireExperimentFields(t, "total", experimentWireAs[experimentWire](t, wire["total"]),
			map[string]string{"sessions": "2", "sessions_unknown": "null", "hours": "2", "hours_unknown": "null"})
		requireExperimentFields(t, "cost", experimentWireAs[experimentWire](t, wire["cost"]),
			map[string]string{"usd": "0.75", "model_calls": "2"})
		role := experimentWireRow(t, experimentWireAs[[]experimentWire](t, wire["roles"]), "role", "implementer")
		requireExperimentFields(t, "proved role", role, map[string]string{"top_unknown": "null"})
		top := experimentWireAs[[]experimentWire](t, role["top"])
		if len(top) != 2 {
			t.Fatalf("proved top = %s, want two ranked sessions", role["top"])
		}
		for i, want := range []struct{ id, work string }{{`"observed"`, "300"}, {`"ahead"`, "100"}} {
			requireExperimentFields(t, "ranked session", top[i], map[string]string{"session_id": want.id})
			requireExperimentFields(t, "ranked parts", experimentWireAs[experimentWire](t, top[i]["parts"]), map[string]string{"work": want.work})
		}
	})
}

func TestExperimentMembershipRequiresBothWatermarksThroughTheWindowEnd(t *testing.T) {
	t.Parallel()
	end := experimentDay.Add(time.Hour)
	early := end.Add(-time.Nanosecond)
	for _, tc := range []struct {
		name     string
		coverage core.ExperimentMembershipCoverage
		unknown  bool
	}{
		{"neither watermark", core.ExperimentMembershipCoverage{}, true},
		{"missing membership watermark", core.ExperimentMembershipCoverage{Experiment: end}, true},
		{"missing experiment watermark", core.ExperimentMembershipCoverage{Memberships: end}, true},
		{"membership stops before the end", core.ExperimentMembershipCoverage{Memberships: early, Experiment: end}, true},
		{"experiment stops before the end", core.ExperimentMembershipCoverage{Memberships: end, Experiment: early}, true},
		{"both cover the end", core.ExperimentMembershipCoverage{Memberships: end, Experiment: end}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if reason := api.ExperimentMembershipReasonForTest(tc.coverage, end); (reason != nil) != tc.unknown {
				t.Errorf("membership unavailable = %v, want %t", reason != nil, tc.unknown)
			}
		})
	}
}

//nolint:paralleltest // This test replaces the tie view in its telemetry fixture.
func TestExperimentOverlapKeepsTheSessionAndMarksKnownOpenTime(t *testing.T) {
	const project, label = "SBX", "experiment:overlap"
	const reason = `"time also tied to an issue not proved to be in the project is left out"`
	rig := newExperimentRig(t, project)
	key := experimentIssue(t, rig.handler, project, label)
	experimenttest.WriteTies(t, rig.events,
		experimentTie(key, "box-1", "mixed", "worker"),
		experimentTie(key, "box-1", "single", "worker"),
		experimentTie(key, "box-1", "fully-unattributed", "worker"))
	experimenttest.UseUnattributedOverlap(t, rig.events, "mixed", "fully-unattributed")
	mixed := experimentHour("box-1", "mixed", 1, experimentHourShape{
		states: []experimenttest.StateTime{{State: "model", MS: 1200}},
		usd:    new(0.25), calls: 1,
	})
	mixed.OpenMS = 1500
	single := experimentHour("box-1", "single", 1, experimentHourShape{
		states: []experimenttest.StateTime{{State: "model", MS: 3000}},
		usd:    new(0.75), calls: 2,
	})
	single.OpenMS = 4000
	experimenttest.WriteHours(t, rig.events, mixed, single)

	query := experimentDayWindow()
	query.Set("include", "sessions")
	_, raw := experimentRead(t, rig.handler, "alice", project, label, query)
	wire := experimentWireAs[experimentWire](t, raw)
	total := experimentWireAs[experimentWire](t, wire["total"])
	requireExperimentFields(t, "total", total, map[string]string{
		"sessions": "3", "hours": "2", "open_ms": "5500", "open_ms_unknown": reason,
	})
	requireExperimentFields(t, "cost", experimentWireAs[experimentWire](t, wire["cost"]),
		map[string]string{"model_calls": "3", "usd": "1"})
	sessions := experimentWireAs[[]experimentWire](t, wire["sessions"])
	role := experimentWireRow(t, experimentWireAs[[]experimentWire](t, wire["roles"]), "role", "worker")
	top := experimentWireAs[[]experimentWire](t, role["top"])
	for _, rows := range [][]experimentWire{sessions, top} {
		requireExperimentFields(t, "mixed row", experimentWireRow(t, rows, "session_id", "mixed"), map[string]string{
			"issue_key": strconv.Quote(key), "hours": "1", "open_ms": "1500", "open_ms_unknown": reason,
			"model_calls": "1", "usd": "0.25",
		})
		requireExperimentFields(t, "single row", experimentWireRow(t, rows, "session_id", "single"), map[string]string{
			"open_ms": "4000", "open_ms_unknown": "null",
		})
		requireExperimentFields(t, "fully unattributed row",
			experimentWireRow(t, rows, "session_id", "fully-unattributed"), map[string]string{
				"hours": "0", "hours_unknown": "null", "open_ms": "0", "open_ms_unknown": reason,
				"model_calls": "0", "usd": "0", "tools": "[]",
			})
	}

	unproved, _, _ := ExperimentTestServer.Mount(t, ExperimentTestServerOptions{Store: rig.database, Telemetry: rig.deps.Telemetry})
	_, held := experimentRead(t, unproved, "alice", project, label, query)
	heldWire := experimentWireAs[experimentWire](t, held)
	heldTotal := experimentWireAs[experimentWire](t, heldWire["total"])
	requireExperimentFields(t, "unproved total", heldTotal, map[string]string{"open_ms": "null"})
	requireExperimentReason(t, "unproved total", heldTotal, "open_ms_unknown", "a sum over its sessions could leave some out")
	heldRows := experimentWireAs[[]experimentWire](t, heldWire["sessions"])
	requireExperimentFields(t, "unproved mixed row", experimentWireRow(t, heldRows, "session_id", "mixed"),
		map[string]string{"open_ms": "1500", "open_ms_unknown": reason})
}

func TestExperimentCreditedMeasuresRequireTheSameHourBindings(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change func(*api.ExperimentReadingForTest)
	}{
		{"same credited hour", nil},
		{"different measured values", func(read *api.ExperimentReadingForTest) {
			(*api.ExperimentReadingSumsForTest(read))[0].MeasurementBindings = []string{"different-hour-binding"}
		}},
		{"duplicate raw hour", func(read *api.ExperimentReadingForTest) {
			(*api.ExperimentReadingSumsForTest(read))[0].MeasurementBindings = []string{"hour-binding", "hour-binding"}
		}},
		{"stale tie version", func(read *api.ExperimentReadingForTest) { (*api.ExperimentReadingSumsForTest(read))[0].TieVersion-- }},
		{"missing measured row", func(read *api.ExperimentReadingForTest) { (*api.ExperimentReadingSumsForTest(read)) = nil }},
		{"measurement of a fully unattributed tie", func(read *api.ExperimentReadingForTest) {
			(*api.ExperimentReadingTiesForTest(read))[0].FullyUnattributed = new(uint8(1))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			read := *api.NewExperimentReadingForTest(api.ExperimentReadingFieldsForTest{
				Exact: true, Credited: true,
				Ties: []telemetry.ExperimentSessionTie{{
					IssueKey: "SBX-1", Host: "box-1", SessionID: "session", Version: 2, ScopeBinding: "tie-binding",
					UnattributedOverlap: new(uint8(1)), FullyUnattributed: new(uint8(0)),
				}},
				ExactHours: []telemetry.ExperimentPublishedHours{{
					IssueKey: "SBX-1", Host: "box-1", SessionID: "session", ScopeBinding: "tie-binding",
					Hours: 1, MeasurementBindings: []string{"hour-binding"},
				}},
				Sums: []telemetry.ExperimentSessionSum{{
					IssueKey: "SBX-1", Host: "box-1", SessionID: "session", TieVersion: 2, ScopeBinding: "tie-binding",
					Hours: 1, MeasurementBindings: []string{"hour-binding"}, DurationPrecise: 1,
				}},
			})
			if tc.change != nil {
				tc.change(&read)
			}
			if api.ExperimentReadingMatchesCreditedMeasurementsForTest(&read) != (tc.change == nil) {
				t.Errorf("credited measurements acceptance does not match %s", tc.name)
			}
		})
	}
}

func TestExperimentCreditedZeroSurvivesAHeldMeasurementRefusal(t *testing.T) {
	t.Parallel()
	const host = "box-1"
	const refusal = "could not read the session hours: clickhouse answered 403 (exception 497)"
	read := *api.NewExperimentReadingForTest(api.ExperimentReadingFieldsForTest{
		Exact: true, Credited: true,
		Ties: []telemetry.ExperimentSessionTie{
			{Host: host, IssueKey: "SBX-1", SessionID: "zero", ScopeBinding: "zero-scope", WorkerRole: "worker", UnattributedOverlap: new(uint8(1)), FullyUnattributed: new(uint8(1))},
			{Host: host, IssueKey: "SBX-1", SessionID: "measured", ScopeBinding: "measured-scope", WorkerRole: "worker", UnattributedOverlap: new(uint8(1)), FullyUnattributed: new(uint8(0))},
		},
		ExactHours: []telemetry.ExperimentPublishedHours{
			{Host: host, IssueKey: "SBX-1", SessionID: "measured", ScopeBinding: "measured-scope", Hours: 1, MeasurementBindings: []string{"measured-hour"}},
		},
	})
	api.ExperimentReadingFailMeasurementsForTest(&read, errors.New(refusal), false)
	sums := api.ExperimentSumsOfForTest(read)
	total, _, _ := api.ExperimentTotalsOfForTest(api.ExperimentSumsTotalForTest(sums), nil)
	requireExperimentFields(t, "exact total", experimentWireAs[experimentWire](t, []byte(experimentJSON(t, total))),
		map[string]string{"hours": "1", "hours_unknown": "null", "open_ms": "null", "open_ms_unknown": strconv.Quote(refusal)})
	rows := api.ExperimentSumsSessionReadsForTest(sums, api.ExperimentSumsOrderForTest(sums))
	zero := experimentWireRow(t, experimentWireAs[[]experimentWire](t, []byte(experimentJSON(t, rows))), "session_id", "zero")
	requireExperimentFields(t, "exact zero", zero,
		map[string]string{"hours": "0", "hours_unknown": "null", "open_ms": "0",
			"open_ms_unknown": `"time also tied to an issue not proved to be in the project is left out"`, "model_calls": "0", "usd": "0"})
	api.ExperimentReadingDiscardMeasurementsForTest(&read, errors.New("the exact session hour and tie bindings changed during the read"))
	sums = api.ExperimentSumsOfForTest(read)
	invalidated := experimentWireAs[[]experimentWire](t, []byte(experimentJSON(t, api.ExperimentSumsSessionReadsForTest(sums, api.ExperimentSumsOrderForTest(sums)))))
	requireExperimentFields(t, "zero after changed binding", experimentWireRow(t, invalidated, "session_id", "zero"),
		map[string]string{"open_ms": "null", "open_ms_unknown": strconv.Quote(refusal), "model_calls": "null", "usd": "null"})
}

func TestExperimentExactRecheckKeepsTheFirstMeasurementReason(t *testing.T) {
	t.Parallel()
	const project, label = "SBX", "experiment:recheck"
	const (
		heldRefusal  = "could not read the session hours: clickhouse answered 403 (exception 497)"
		heldLimit    = "could not read the session hours: clickhouse answered 500 (exception 307)"
		priorRefusal = "could not read the session hours before the window: clickhouse answered 403 (exception 497)"
		priorLimit   = "could not read the session hours before the window: clickhouse answered 500 (exception 307)"
		recheckError = "could not recheck the exact session ties: clickhouse answered 500 (exception 241)"
		bindingError = "the exact session hour and tie bindings changed during the read"
		overlap      = "time also tied to an issue not proved to be in the project is left out"
		published    = `"2026-12-26T02:00:00Z"`
	)
	from := experimentDay.Add(time.Hour)
	to := from.Add(time.Hour)
	query := experimentWindow(from, to)
	query.Set("include", "sessions")
	seed, database, _ := ExperimentTestServer.Mount(t, ExperimentTestServerOptions{})
	apitest.SeedLegionProjects(t, seed, project)
	issue := experimentIssue(t, seed, project, label)
	ties := fmt.Sprintf(`{"issue_key":%q,"host":"fixture","session_id":"measured","worker_role":"worker","found_by":"cwd","version":2,"scope_binding":"measured-scope","unattributed_overlap":0,"fully_unattributed":0,"started_at":"2026-12-26 00:00:00","ended_at":"2026-12-26 02:00:00","periods":[]}
{"issue_key":%q,"host":"fixture","session_id":"zero","worker_role":"worker","found_by":"cwd","version":2,"scope_binding":"zero-scope","unattributed_overlap":1,"fully_unattributed":1,"started_at":"2026-12-26 00:00:00","ended_at":"2026-12-26 02:00:00","periods":[]}`, issue, issue)
	bindings := fmt.Sprintf(`{"issue_key":%q,"host":"fixture","session_id":"measured","version":2,"scope_binding":"measured-scope","unattributed_overlap":0,"fully_unattributed":0}
{"issue_key":%q,"host":"fixture","session_id":"zero","version":2,"scope_binding":"zero-scope","unattributed_overlap":1,"fully_unattributed":1}`, issue, issue)
	hours := fmt.Sprintf(`{"issue_key":%q,"host":"fixture","session_id":"measured","scope_binding":"measured-scope","hours":1,"observed_hours":1,"published_at":"2026-12-26 02:00:00","measurement_bindings":["hour-scope"]}`, issue)
	sum := func(at, binding string, calls int, tools string) string {
		return fmt.Sprintf(`{"issue_key":%q,"host":"fixture","session_id":"measured","tie_version":2,"scope_binding":"measured-scope","hours":1,"edge_hours":0,"first_hour":%q,"last_hour":%q,"open_ms":20,"state_names":["tool_work"],"state_ms":[20],"model_calls":%d,"unpriced":0,"priced_pusd":0,"pusd_overflow":0,"nonfinite_hours":0,"null_pusd_hours":0,"published_at":"2026-12-26 02:00:00","measured_published_at":"2026-12-26 02:00:00","measurement_bindings":[%q],"duration_precise":1,%s}`,
			issue, at, at, calls, binding, tools)
	}
	const currentHour, priorHour = "2026-12-26 01:00:00", "2026-12-26 00:00:00"
	const withTool = `"tool_names":["shell"],"tool_ms":[20],"tool_starts":[1]`
	const withoutTool = `"tool_names":[],"tool_ms":[],"tool_starts":[]`
	type storeStep struct {
		read string
		code int
		body string
	}
	start := []storeStep{{read: "rank"}, {read: "ties", body: ties}, {read: "published hours", body: hours}}
	held := storeStep{read: "held measurements", body: sum(currentHour, "hour-scope", 0, withTool)}
	priorStart := []storeStep{held, {read: "prior ties", body: ties}, {read: "prior published hours", body: hours}}
	priorHeld := storeStep{read: "prior held measurements", body: sum(priorHour, "hour-scope", 1, withoutTool)}
	priorRefused := storeStep{read: "prior held measurements", code: 497}
	priorRecheck := storeStep{read: "prior recheck", body: bindings}
	priorRecheckFailed := storeStep{read: "prior recheck", code: 241}
	recheck := storeStep{read: "recheck", body: bindings}
	failedRecheck := storeStep{read: "recheck", code: 241}
	midpoint := storeStep{read: "midpoint", code: 241}
	for _, tc := range []struct {
		name        string
		reads       []storeStep
		reason      string
		wantOpen    string
		wantZero    string
		wantCallPub string
	}{
		{"stable", slices.Concat(priorStart, []storeStep{priorHeld, priorRecheck, recheck}), "", "20", "0", published},
		{"only the held read refuses", []storeStep{{read: "held measurements", code: 497}, recheck}, heldRefusal, "null", "0", "null"},
		{"held refusal then recheck refusal", []storeStep{{read: "held measurements", code: 497}, failedRecheck}, heldRefusal, "null", "null", "null"},
		{"terminal held read limit then recheck refusal", []storeStep{{read: "held measurements", code: 307}, midpoint, failedRecheck}, heldLimit, "null", "null", "null"},
		{"held refusal then terminal recheck limit", []storeStep{{read: "held measurements", code: 497}, {read: "recheck", code: 307}, midpoint}, heldRefusal, "null", "null", "null"},
		{"binding change then recheck refusal", []storeStep{
			{read: "held measurements", body: sum(currentHour, "changed-hour-binding", 0, withTool)}, failedRecheck,
		}, bindingError, "null", "null", "null"},
		{"only the final recheck refuses", slices.Concat(priorStart, []storeStep{priorHeld, priorRecheck, failedRecheck}), recheckError, "null", "null", "null"},
		{"prior held refusal then prior recheck refusal", slices.Concat(priorStart, []storeStep{priorRefused, priorRecheckFailed, recheck}), priorRefusal, "20", "0", published},
		{"prior held refusal then both rechecks refuse", slices.Concat(priorStart, []storeStep{priorRefused, priorRecheckFailed, failedRecheck}), priorRefusal, "null", "null", "null"},
		{"prior held refusal then prior recheck limit", slices.Concat(priorStart, []storeStep{priorRefused, {read: "prior recheck", code: 307}, recheck}), priorRefusal, "20", "0", published},
		{"terminal prior read limit then current recheck refusal", slices.Concat(priorStart, []storeStep{
			{read: "prior held measurements", code: 307}, midpoint, failedRecheck,
		}), priorLimit, "null", "null", "null"},
		{"prior binding change then both rechecks refuse", slices.Concat(priorStart, []storeStep{
			{read: "prior held measurements", body: sum(priorHour, "changed-hour-binding", 1, withoutTool)}, priorRecheckFailed, failedRecheck,
		}), bindingError, "null", "null", "null"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			steps := slices.Concat(start, tc.reads)
			var served atomic.Int64
			reader := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				params := r.URL.Query()
				if params.Has("param_experiment_id") {
					return
				}
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
					http.Error(w, "read request", http.StatusBadRequest)
					return
				}
				statement := string(body)
				var read string
				switch {
				case params.Has("param_rank"):
					read = "rank"
				case experimentMidpointStatement(statement):
					read = "midpoint"
				case strings.HasPrefix(statement, "SELECT session_id, host,"):
					read = "ties"
				case strings.Contains(statement, " AS observed_hours"):
					read = "published hours"
				case strings.HasPrefix(statement, "SELECT host, session_id,"):
					read = "held measurements"
				case strings.HasPrefix(statement, "SELECT issue_key, host, session_id,"):
					read = "recheck"
				}
				if params.Get("param_until") == currentHour+".000000000" {
					read = "prior " + read
				}
				index := int(served.Add(1)) - 1
				if index >= len(steps) || read != steps[index].read {
					t.Errorf("unexpected Store read %q at step %d", read, index+1)
					http.Error(w, "unexpected read", http.StatusBadRequest)
					return
				}
				step := steps[index]
				if step.code != 0 {
					w.Header().Set("X-ClickHouse-Exception-Code", strconv.Itoa(step.code))
					status := http.StatusInternalServerError
					if step.code == 497 {
						status = http.StatusForbidden
					}
					http.Error(w, "synthetic Store refusal", status)
					return
				}
				_, _ = io.WriteString(w, step.body)
			}))
			t.Cleanup(reader.Close)
			handler, _, _ := ExperimentTestServer.Mount(t, ExperimentTestServerOptions{
				Store: database, Membership: provedExperimentMembership,
				Telemetry: telemetry.NewReader(telemetry.Config{URL: reader.URL, Read: telemetry.Login{User: "fixture"}, ExactExperimentHours: true}),
			})
			_, raw := experimentRead(t, handler, "alice", project, label, query)
			if count := int(served.Load()); count != len(steps) {
				t.Fatalf("Store read %d steps, want all %d", count, len(steps))
			}
			wire := experimentWireAs[experimentWire](t, raw)
			requireExperimentFields(t, "pages", experimentWireAs[experimentWire](t, wire["pages"]), map[string]string{"read": "1"})
			reason, note, usd := "null", "null", "0"
			if tc.reason != "" {
				reason, note, usd = strconv.Quote(tc.reason), strconv.Quote("telemetry read failed: "+tc.reason), "null"
			}
			openReason := strconv.Quote(overlap)
			if tc.wantOpen == "null" {
				openReason = reason
			}
			requireExperimentFields(t, "telemetry", experimentWireAs[experimentWire](t, wire["telemetry"]), map[string]string{"note": note})
			requireExperimentFields(t, "total", experimentWireAs[experimentWire](t, wire["total"]), map[string]string{
				"sessions": "2", "hours": "1", "hours_unknown": "null", "open_ms": tc.wantOpen, "open_ms_unknown": openReason,
			})
			requireExperimentFields(t, "cost", experimentWireAs[experimentWire](t, wire["cost"]), map[string]string{"usd": usd, "usd_unknown": reason})
			zeroReason := strconv.Quote(overlap)
			if tc.wantZero == "null" {
				zeroReason = reason
			}
			zero := experimentWireRow(t, experimentWireAs[[]experimentWire](t, wire["sessions"]), "session_id", "zero")
			requireExperimentFields(t, "zero session", zero, map[string]string{
				"hours": "0", "hours_unknown": "null", "open_ms": tc.wantZero, "open_ms_unknown": zeroReason,
				"usd": tc.wantZero, "model_calls": tc.wantZero,
			})
			sources := experimentWireAs[experimentWire](t, wire["sources"])
			requireExperimentFields(t, "sources.sessions", experimentWireAs[experimentWire](t, sources["sessions"]),
				map[string]string{"published_at": published, "reason": "null"})
			requireExperimentFields(t, "sources.calls", experimentWireAs[experimentWire](t, sources["calls"]),
				map[string]string{"published_at": tc.wantCallPub, "reason": reason})
		})
	}
}

func TestExperimentReadFailureKeepsTheTypedStoreError(t *testing.T) {
	t.Parallel()
	refusal := &telemetry.Error{Status: http.StatusForbidden, Code: 497, Detail: "synthetic private detail"}
	err := api.ExperimentReadFailureForTest("could not read the fixture", refusal)
	var cause *telemetry.Error
	if !errors.As(err, &cause) || cause != refusal || !telemetry.IsCode(err, 497) {
		t.Fatalf("error %v did not retain the Store refusal", err)
	}
	if want := "could not read the fixture: clickhouse answered 403 (exception 497)"; err.Error() != want {
		t.Errorf("reason = %q, want %q", err.Error(), want)
	}
}

func TestExperimentRanksKnownZeroWorkAboveUnknownWork(t *testing.T) {
	t.Parallel()
	const host = "box-1"
	read := *api.NewExperimentReadingForTest(api.ExperimentReadingFieldsForTest{
		Ties: []telemetry.ExperimentSessionTie{
			{Host: host, SessionID: "a-unknown", WorkerRole: "worker"},
			{Host: host, SessionID: "z-zero", WorkerRole: "worker", UnattributedOverlap: new(uint8(1)), FullyUnattributed: new(uint8(1))},
		},
	})
	for index := range 7 {
		id := fmt.Sprintf("measured-%d", index)
		(*api.ExperimentReadingTiesForTest(&read)) = append(*api.ExperimentReadingTiesForTest(&read), telemetry.ExperimentSessionTie{Host: host, SessionID: id, WorkerRole: "worker"})
		(*api.ExperimentReadingSumsForTest(&read)) = append(*api.ExperimentReadingSumsForTest(&read), telemetry.ExperimentSessionSum{Host: host, SessionID: id, Hours: 1,
			States: []telemetry.ExperimentStateTime{{State: "model", MS: 100}}})
	}
	sums := api.ExperimentSumsOfForTest(read)
	roles := api.ExperimentSumsRoleReadsForTest(sums, nil, nil)
	if len(roles) != 1 || len(roles[0].Top) != 8 || roles[0].Top[7].SessionID != "z-zero" {
		t.Fatalf("ranked sessions = %s, want the seven measured sessions and the proved zero", experimentJSON(t, roles))
	}
}

func TestExperimentOtherSessionsKeepTheirUnattributedTie(t *testing.T) {
	t.Parallel()
	const host = "box-1"
	const notice = "time the other sessions share with an issue that is not proved to be in this project is unattributed and not counted"
	measured := telemetry.ExperimentSessionTie{Host: host, SessionID: "measured", IssueKey: "SBX-1"}
	shared := telemetry.ExperimentSessionTie{Host: host, SessionID: "shared", IssueKey: "SBX-2",
		UnattributedOverlap: new(uint8(1)), FullyUnattributed: new(uint8(1))}
	read := *api.NewExperimentReadingForTest(api.ExperimentReadingFieldsForTest{
		Ties: []telemetry.ExperimentSessionTie{measured, shared},
		Sums: []telemetry.ExperimentSessionSum{{Host: host, SessionID: measured.SessionID, IssueKey: measured.IssueKey,
			Hours: 1, PricedPUSD: big.NewInt(750_000_000_000), ModelCalls: 1}},
	})
	reply, _ := api.ExperimentOthersOfForTest([]string{host}, read, nil)
	requireExperimentFields(t, "other sessions with an unattributed tie", experimentWireAs[experimentWire](t, []byte(experimentJSON(t, reply))),
		map[string]string{"sessions": "2", "usd": "0.75", "sessions_unknown": strconv.Quote(notice), "usd_unknown": strconv.Quote(notice)})

	(*api.ExperimentReadingTiesForTest(&read)) = (*api.ExperimentReadingTiesForTest(&read))[:1]
	reply, _ = api.ExperimentOthersOfForTest([]string{host}, read, nil)
	requireExperimentFields(t, "other sessions with a measured tie", experimentWireAs[experimentWire](t, []byte(experimentJSON(t, reply))),
		map[string]string{"sessions": "1", "usd": "0.75", "sessions_unknown": "null", "usd_unknown": "null"})
}

func requireExperimentReason(t *testing.T, what string, got experimentWire, field, mention string) {
	t.Helper()
	var reason string
	if err := json.Unmarshal(got[field], &reason); err != nil || strings.TrimSpace(reason) == "" || !strings.Contains(reason, mention) {
		t.Errorf("%s.%s = %s, want a reason mentioning %q", what, field, got[field], mention)
	}
}

func experimentWireRow(t *testing.T, rows []experimentWire, field, value string) experimentWire {
	t.Helper()
	var found experimentWire
	for _, row := range rows {
		if string(row[field]) != strconv.Quote(value) {
			continue
		}
		if found != nil {
			t.Fatalf("duplicate row for %s %q", field, value)
		}
		found = row
	}
	if found == nil {
		t.Fatalf("missing row for %s %q in %v", field, value, rows)
	}
	return found
}

const experimentWaitCausesUnproved = "the store does not yet show whether its records of asks to people and of lost time are complete, and a missing record would move time from one wait cause to another"

var experimentUnavailablePartReasons = map[string]string{
	"model_work":              "session hours give no model time net of failed requests",
	"failed_request_in_model": "session hours give no model time net of failed requests",
	"build_wait":              experimentWaitCausesUnproved,
	"ci_wait":                 experimentWaitCausesUnproved,
	"merge_queue_wait":        experimentWaitCausesUnproved,
	"person_wait":             experimentWaitCausesUnproved,
	"refused_model_call":      experimentWaitCausesUnproved,
	"failed_model_request":    experimentWaitCausesUnproved,
	"agent_wait":              experimentWaitCausesUnproved,
	"command_wait":            experimentWaitCausesUnproved,
	"idle":                    experimentWaitCausesUnproved,
	"interrupted_other":       experimentWaitCausesUnproved,
	"cause_unknown":           experimentWaitCausesUnproved,
}

func requireExperimentParts(t *testing.T, what string, row experimentWire, measured map[string]uint64, splitReason string) {
	t.Helper()
	decoder := json.NewDecoder(strings.NewReader(string(row["parts"])))
	if open, err := decoder.Token(); err != nil || open != json.Delim('{') {
		t.Fatalf("%s.parts = %s, want a JSON object", what, row["parts"])
	}
	parts := experimentWire{}
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			t.Fatalf("%s.parts: read member: %v", what, err)
		}
		name := token.(string)
		if _, exists := parts[name]; exists {
			t.Errorf("%s.parts repeats %q", what, name)
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			t.Fatalf("%s.parts.%s: %v", what, name, err)
		}
		parts[name] = value
	}
	if len(parts) != len(experimentPartPaths) {
		t.Errorf("%s.parts has %d members, want %d", what, len(parts), len(experimentPartPaths))
	}
	wantValues := make(map[string]string, len(experimentPartPaths))
	wantReasons := maps.Clone(experimentUnavailablePartReasons)
	for _, part := range experimentPartPaths {
		if wantReasons[part] == "" && splitReason != "" {
			wantReasons[part] = splitReason
		}
		wantValues[part] = "null"
		if wantReasons[part] == "" {
			wantValues[part] = strconv.FormatUint(measured[part], 10)
		}
	}
	requireExperimentFields(t, what+".parts", parts, wantValues)

	type unavailablePart struct {
		Part   string `json:"part"`
		Reason string `json:"reason"`
	}
	seen := map[string]bool{}
	for _, entry := range experimentWireAs[[]unavailablePart](t, row["parts_unknown"]) {
		if seen[entry.Part] {
			t.Errorf("%s.parts_unknown repeats %q", what, entry.Part)
		}
		seen[entry.Part] = true
		want, expected := wantReasons[entry.Part]
		if !expected {
			t.Errorf("%s.parts_unknown unexpectedly names %q with reason %q", what, entry.Part, entry.Reason)
		} else if entry.Reason != want {
			t.Errorf("%s.parts_unknown[%s] = %q, want %q", what, entry.Part, entry.Reason, want)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(wantReasons)) {
		if !seen[name] {
			t.Errorf("%s.parts_unknown is missing %q", what, name)
		}
	}
}

func requireUnknownParts(t *testing.T, what string, got api.ExperimentPartsReadForTest) {
	t.Helper()
	parts := experimentWireAs[experimentWire](t, []byte(experimentJSON(t, got)))
	want := make(map[string]string, len(experimentPartPaths))
	for _, part := range experimentPartPaths {
		want[part] = "null"
	}
	requireExperimentFields(t, what+".parts", parts, want)
}

func experimentRoleOf(t *testing.T, answer experimentAnswer, role string) api.ExperimentRoleReadForTest {
	t.Helper()
	for _, read := range answer.Roles {
		if read.Role == role {
			return read
		}
	}
	t.Fatalf("the answer names no role %s: %+v", role, answer.Roles)
	return api.ExperimentRoleReadForTest{}
}

func usdText(usd *float64) string {
	if usd == nil {
		return "null"
	}
	return fmt.Sprint(*usd)
}

func storeSplitFixture(t *testing.T, rig *experimentRig) (label string, keys []string) {
	t.Helper()
	label = "experiment:exp-xb"
	keys = []string{
		experimentIssue(t, rig.handler, "SBX", label),
		experimentIssue(t, rig.handler, "SBX", label),
		experimentIssue(t, rig.handler, "SBX", label),
	}
	other := experimentIssue(t, rig.handler, "SBX", "area")
	experimenttest.WriteTies(t, rig.events,
		experimentTie(keys[0], "h1", "a1", "architect"),
		experimentTie(keys[1], "h1", "i1", "implementer"),
		experimentTie(keys[2], "h2", "i2", "implementer"),
		experimentTie(other, "h1", "o1", "implementer"),
		experimentTie(other, "h3", "o2", "implementer"),
	)
	architect := experimentHourShape{
		states: []experimenttest.StateTime{{State: "model", MS: 1000}, {State: "tool_work", MS: 500}, {State: "message_wait", MS: 300}},
		tools:  []experimenttest.ToolTime{{Class: "bash", MS: 400, Starts: 2}}, usd: new(0.5), calls: 3,
	}
	experimenttest.WriteHours(t, rig.events,
		experimentHour("h1", "a1", 1, architect),
		experimentHour("h1", "a1", 2, architect),
		experimentHour("h1", "i1", 3, experimentHourShape{
			states: []experimenttest.StateTime{{State: "model", MS: 2000}, {State: "stalled", MS: 100}, {State: "residual_gap", MS: 50}},
			tools:  []experimenttest.ToolTime{{Class: "edit", MS: 700, Starts: 3}}, usd: new(1.25), calls: 5,
		}),
		experimentHour("h2", "i2", 4, experimentHourShape{
			states: []experimenttest.StateTime{{State: "interrupted", MS: 40}, {State: "outside_classifier", MS: 60},
				{State: "parked", MS: 10}, {State: "poll_loop", MS: 20}},
			tools: []experimenttest.ToolTime{{Class: "bash", MS: 100, Starts: 1}}, usd: new(0.25), calls: 1,
		}),
		experimentHour("h1", "o1", 5, experimentHourShape{
			states: []experimenttest.StateTime{{State: "model", MS: 70}},
			tools:  []experimenttest.ToolTime{{Class: "bash", MS: 50, Starts: 1}}, usd: new(0.1), calls: 1,
		}),
		experimentHour("h3", "o2", 5, experimentHourShape{
			tools: []experimenttest.ToolTime{{Class: "bash", MS: 999, Starts: 9}}, usd: new(9.0), calls: 9,
		}),
	)
	repo := "example/exp-xb"
	segment := experimentSegment("exp-xb", "c-throughput", 4001, repo)
	experimenttest.WriteLaunch(t, rig.events, "SBX", "exp-xb", segment.RunKey)
	experimenttest.WriteMergeCoverage(t, rig.events, experimentCovered(segment, "v-merges-1"))
	direct := experimentProofMerge(segment, "v-merges-1", "d1", 0, experimentDay, 1, 1)
	direct.Kind, direct.PR, direct.MergedAt, direct.PRState = "commit", nil, nil, "direct"
	direct.CommittedAt = new(experimentDay.Add(15 * time.Hour))
	experimenttest.WriteMergeRows(t, rig.events,
		experimentProofMerge(segment, "v-merges-1", "m901", 901, experimentDay.Add(10*time.Hour), 1, 0),
		experimentProofMerge(segment, "v-merges-1", "m900", 900, experimentDay.Add(-14*time.Hour), 1, 0),
		experimentProofMerge(segment, "v-merges-1", "m902", 902, experimentDay.Add(12*time.Hour), 1, 1),
		direct,
	)
	return label, keys
}

// The item route answers the window's work, tool time and model cost of an experiment's three
// sessions from the hours the store gives, by role and in total, and the roles add up to the total.
// Every expected number is written out by hand from the fixture, so a grouping that moves a state
// to another part, a sum that drops an hour, or a role that loses a session each fails a line here;
// the others line holds the same hosts' work on the project's fourth issue and leaves out the host
// the experiment never used. The merges are those the store's scoped merge facts give for the
// experiment's repository in the window, each of its kind by the proof rule, and the per-proof
// figures divide the total's work and cost by the one merge that adds a proof.
//
//nolint:paralleltest // it starts the event store (telemetrytest.Start), which on the servers the environment names drops the store another test of them holds, and otherwise starts a ClickHouse.
func TestTheExperimentRouteSplitsTheWindowByRoleAndInTotal(t *testing.T) {
	rig := newExperimentRig(t, "SBX")
	label, keys := storeSplitFixture(t, rig)
	answer, body := experimentRead(t, rig.handler, "alice", "SBX", label, experimentDayWindow())
	requireConfigured(t, "the experiment's read", answer.Telemetry)
	if experimentN(answer.Total.Sessions) == 0 || len(answer.Roles) == 0 {
		t.Fatalf("UNKNOWN: the read answered %d sessions and %d roles, so it enumerated nothing to check", experimentN(answer.Total.Sessions), len(answer.Roles))
	}
	if !slices.Equal(answer.Issues.Keys, keys) || answer.Issues.Count != 3 {
		t.Errorf("issues = %+v, want the three labelled keys %v", answer.Issues, keys)
	}
	if experimentN(answer.Total.Sessions) != 3 || experimentN(answer.Total.Hours) != 4 || experimentN(answer.Total.OpenMS) != 14_400_000 {
		t.Errorf("total = %d sessions, %d hours, open_ms %v; want 3, 4 and 14400000", experimentN(answer.Total.Sessions), experimentN(answer.Total.Hours), answer.Total.OpenMS)
	}
	wire := experimentWireAs[experimentWire](t, body)
	total := experimentWireAs[experimentWire](t, wire["total"])
	roles := experimentWireAs[[]experimentWire](t, wire["roles"])
	architectWire := experimentWireRow(t, roles, "role", "architect")
	implementerWire := experimentWireRow(t, roles, "role", "implementer")
	requireExperimentParts(t, "the total", total, map[string]uint64{
		"work": 5000, "waiting": 630, "stalled": 100, "interrupted": 40, "outside_classifier": 60, "residual_gap": 50,
	}, "")
	architect, implementer := experimentRoleOf(t, answer, "architect"), experimentRoleOf(t, answer, "implementer")
	requireExperimentParts(t, "the architect", architectWire, map[string]uint64{"work": 3000, "waiting": 600}, "")
	requireExperimentParts(t, "the implementers", implementerWire, map[string]uint64{
		"work": 2000, "waiting": 30, "stalled": 100, "interrupted": 40, "outside_classifier": 60, "residual_gap": 50,
	}, "")
	if want := []api.ExperimentToolReadForTest{{Class: "bash", MS: "900", Starts: 5}, {Class: "edit", MS: "700", Starts: 3}}; !slices.Equal(answer.Total.Tools, want) ||
		answer.Total.ToolsUnknown != nil {
		t.Errorf("the total's tools = %+v (%v), want %+v and no reason", answer.Total.Tools, answer.Total.ToolsUnknown, want)
	}
	if top := experimentTopIDs(architect.Top); !slices.Equal(top, []string{"a1"}) {
		t.Errorf("the architect's top = %v, want [a1]", top)
	}
	if top := experimentTopIDs(implementer.Top); !slices.Equal(top, []string{"i1", "i2"}) {
		t.Errorf("the implementers' top = %v, want [i1 i2]: i1's 2000 ms of work before i2's none", top)
	}
	if answer.Experiment == nil || *answer.Experiment != "exp-xb" {
		t.Errorf("experiment = %v, want exp-xb", answer.Experiment)
	}
	if experimentN(architect.Sessions) != 1 || experimentN(implementer.Sessions) != 2 ||
		architect.SessionsUnknown != nil || implementer.SessionsUnknown != nil {
		t.Errorf("roles = %s, want known session counts 1 for architect and 2 for implementer", experimentJSON(t, answer.Roles))
	}
	if want := []api.ExperimentToolReadForTest{{Class: "bash", MS: "800", Starts: 4}}; !slices.Equal(architect.Tools, want) {
		t.Errorf("the architect's tools = %+v, want %+v", architect.Tools, want)
	}
	if want := []api.ExperimentToolReadForTest{{Class: "bash", MS: "100", Starts: 1}, {Class: "edit", MS: "700", Starts: 3}}; !slices.Equal(implementer.Tools, want) {
		t.Errorf("the implementers' tools = %+v, want %+v", implementer.Tools, want)
	}
	requireExperimentFields(t, "architect", architectWire, map[string]string{"usd": "1", "model_calls": "6"})
	requireExperimentFields(t, "implementer", implementerWire, map[string]string{"usd": "1.5", "model_calls": "6"})
	if usdText(answer.Cost.USD) != "2.5" || experimentN(answer.Cost.ModelCalls) != 12 || experimentN(answer.Cost.Uncosted) != 0 || answer.Cost.USDUnknown != nil {
		t.Errorf("cost = %s (%v) over %d calls, %d uncosted; want 2.5 over 12, none uncosted", usdText(answer.Cost.USD), answer.Cost.USDUnknown,
			experimentN(answer.Cost.ModelCalls), experimentN(answer.Cost.Uncosted))
	}

	sessions, usd, calls := 0, 0.0, uint64(0)
	sums := map[string]uint64{}
	for _, role := range roles {
		sessions += experimentWireAs[int](t, role["sessions"])
		usd += experimentWireAs[float64](t, role["usd"])
		if count := experimentWireAs[*uint64](t, role["model_calls"]); count != nil {
			calls += *count
		} else {
			t.Errorf("role %s has null model_calls, want a known contribution to the total", role["role"])
		}
		for name, value := range experimentWireAs[map[string]*uint64](t, role["parts"]) {
			if value != nil {
				sums[name] += *value
			}
		}
	}
	if int64(sessions) != experimentN(answer.Total.Sessions) || usd != *answer.Cost.USD || int64(calls) != experimentN(answer.Cost.ModelCalls) {
		t.Errorf("the roles add up to %d sessions, %v USD and %d calls; the total is %d, %v and %d",
			sessions, usd, calls, experimentN(answer.Total.Sessions), *answer.Cost.USD, experimentN(answer.Cost.ModelCalls))
	}
	for part, value := range experimentWireAs[map[string]*uint64](t, total["parts"]) {
		if value != nil && sums[part] != *value {
			t.Errorf("the roles' %s adds up to %d, the total's is %d", part, sums[part], *value)
		}
	}

	if want := []string{"h1", "h2"}; !slices.Equal(answer.Others.Hosts, want) || experimentN(answer.Others.Sessions) != 1 || usdText(answer.Others.USD) != "0.1" {
		t.Errorf("others = %+v (usd %s), want hosts %v with one session at 0.1", answer.Others, usdText(answer.Others.USD), want)
	}
	delivered := answer.Delivered
	if want := `{"repositories":["example/exp-xb"],"merges":2,"proofs":1,"proof_changes":1,"unknown":0,"reason":null,` +
		`"days":[{"day":"2026-12-26T00:00:00Z","merges":2,"proofs":1,"proof_changes":1}],` +
		`"pulls":[{"repo":"example/exp-xb","number":901,"sha":"m901","merged_at":"2026-12-26T10:00:00Z","kind":"proof",` +
		`"changed_paths":[{"path":"Linux/A/Proof.lean","reason":null}]},{"repo":"example/exp-xb","number":902,"sha":"m902",` +
		`"merged_at":"2026-12-26T12:00:00Z","kind":"proof_change","changed_paths":[{"path":"Linux/A/Proof.lean","reason":null}]}],` +
		`"commits":[{"repo":"example/exp-xb","sha":"d1","committed_at":"2026-12-26T15:00:00Z","kind":"proof_change",` +
		`"changed_paths":[{"path":"Linux/A/Proof.lean","reason":null}]}]}`; experimentJSON(t, delivered) != want {
		t.Errorf("delivered = %s,\nwant %s: the merge facts' two merges of the window, one adding a proof and one changing one, "+
			"and the direct push listed beside them and counted nowhere", experimentJSON(t, delivered), want)
	}
	if want := `{"work_ms":5000,"work_ms_reason":null,"usd":2.5,"usd_reason":null,"proofs":1}`; experimentJSON(t, answer.PerProof) != want {
		t.Errorf("per proof = %s, want %s: the total's work and cost over the window's one delivered proof",
			experimentJSON(t, answer.PerProof), want)
	}
	if merges := answer.Sources.Merges; merges.ObservedAt == nil || core.Deref(merges.Version) != "v-merges-1" || merges.Reason != nil ||
		merges.PublishedAt == nil || !merges.PublishedAt.Equal(experimentMergesPublished) {
		t.Errorf("the merges' source = %s, want a read time, the version v-merges-1, published at its run_at %s, and no reason",
			experimentJSON(t, merges), experimentMergesPublished.Format(time.RFC3339))
	}
	if answer.Total.Unmeasured == nil || *answer.Total.Unmeasured != 0 {
		t.Errorf("total.unmeasured = %v, want 0: every session of the fixture has measured hours", answer.Total.Unmeasured)
	}
	if grades := experimentJSON(t, answer.Grades); grades != `{"measures":[],"reason":"the scoped grade read lists no measure of the experiment in the window: the experiment's saved attempt, its registration, its attribution or its listing is missing, so its grades are unknown, not none"}` {
		t.Errorf("grades = %s, want no measure beside the reason that the grade read lists none", grades)
	}
	if answer.Record != nil {
		t.Errorf("record = %s, want null while Dispatch's MLflow access is not configured", experimentJSON(t, answer.Record))
	}
	requireSources(t, answer, experimentPublished, false)
	tools := experimentWireAs[[]experimentWire](t, total["tools"])
	if len(tools) == 0 {
		t.Error("total.tools = [], want the fixture's bash and edit rows")
	}
	requireExperimentFields(t, "total", total, map[string]string{
		"tools_work_unknown": `"session hours give no tool work by class"`, "parts_may_include": "[]",
	})
	for index, tool := range tools {
		requireExperimentFields(t, fmt.Sprintf("total.tools[%d]", index), tool, map[string]string{"work_ms": "null"})
	}
}

func requireUnknownMerges(t *testing.T, what string, answer experimentAnswer, repositories []string, reason string) {
	t.Helper()
	delivered, perProof := answer.Delivered, answer.PerProof
	if !slices.Equal(delivered.Repositories, repositories) || delivered.Merges != nil || delivered.Proofs != nil ||
		delivered.ProofChanges != nil || delivered.Unknown != nil || len(delivered.Days)+len(delivered.Pulls)+len(delivered.Commits) != 0 ||
		delivered.Reason == nil || !strings.Contains(*delivered.Reason, reason) {
		t.Errorf("%s: delivered = %s, want repositories %v with every count null and no merge beside a reason holding %q",
			what, experimentJSON(t, delivered), repositories, reason)
		return
	}
	if perProof.Proofs != nil || perProof.WorkMS != nil || perProof.USD != nil || core.Deref(perProof.WorkMSReason) != *delivered.Reason ||
		core.Deref(perProof.USDReason) != *delivered.Reason || core.Deref(answer.Sources.Merges.Reason) != *delivered.Reason {
		t.Errorf("%s: per proof %s and the merges' source %s, want every number null beside the merges' reason",
			what, experimentJSON(t, perProof), experimentJSON(t, answer.Sources.Merges))
	}
}

// TestAnExperimentsMergesAreUnknownUntilTheMergeFactsCoverTheWindow holds the item route to read an
// experiment's merges from the store's scoped merge facts alone, by the project and the label's
// experiment ID unchanged, and to count them only when every segment the read answers is covered.
// An ID bound to a launch of another project only, and one whose segment has no committed
// publication, each answer no row, which reads unknown with no repository, never 0; a segment that
// is not complete gives its own reason beside its version; a complete segment whose coverage starts
// after the window's start, and one whose coverage ends before the window's end, each read unknown
// beside their version; one of two segments not complete leaves the merges unknown beside their
// publication's version; an ID bound to two launches, and two segments of one launch read from two
// publications, each answer rows that do not agree with each other, which add no merge, no
// repository and no publication. Every launch's run key differs from its experiment ID. Three
// covered segments of one launch and publication, two of them over one repository and linking one
// pull request, count that pull request once beside the third segment's merge, name both
// repositories, and give the publication's version. A covered window with no merge is 0, with
// both per-proof figures null beside the reason that no proof was delivered. A read the store
// refuses Dispatch (code 497), and a read it does not hold (code 46, since the read is called with
// its parameters), each leave the merges unknown beside that reason while the rest is served.
//
//nolint:paralleltest // it starts the event store (telemetrytest.Start), which on the servers the environment names drops the store another test of them holds, and otherwise starts a ClickHouse.
func TestAnExperimentsMergesAreUnknownUntilTheMergeFactsCoverTheWindow(t *testing.T) {
	rig := newExperimentRig(t, "SBX")
	repo := func(name string) string { return "example/" + name }
	ids := []string{"exp-hidden", "exp-draft", "exp-walking", "exp-late", "exp-early", "exp-gap", "exp-twice", "exp-mixed", "exp-three", "exp-empty"}
	for _, id := range ids {
		key := experimentIssue(t, rig.handler, "SBX", "experiment:"+id)
		if id == "exp-empty" {
			experimenttest.WriteTies(t, rig.events, experimentTie(key, "h1", "published-session", "implementer"))
			experimenttest.WriteHours(t, rig.events, experimentHour("h1", "published-session", 1, experimentHourShape{
				states: []experimenttest.StateTime{{State: "model", MS: 100}}, usd: new(0.125), calls: 1,
			}))
		}
		project := "SBX"
		if id == "exp-hidden" {
			project = "OTHER"
		}
		experimenttest.WriteLaunch(t, rig.events, project, id, id+"-r1")
	}
	experimenttest.WriteLaunch(t, rig.events, "SBX", "exp-twice", "exp-twice-r2")
	hidden := experimentSegment("exp-hidden", "c-throughput", 4002, repo("hidden"))
	draft := experimentSegment("exp-draft", "c-throughput", 4003, repo("draft"))
	walking := experimentSegment("exp-walking", "c-throughput", 4004, repo("walking"))
	gapDone := experimentSegment("exp-gap", "c-throughput", 4005, repo("gap-a"))
	gapWalking := experimentSegment("exp-gap", "c-time", 4006, repo("gap-b"))
	twice := experimentSegment("exp-twice", "c-throughput", 4007, repo("twice"))
	twiceOther := experimentSegment("exp-twice", "c-time", 4008, repo("twice-b"))
	twiceOther.RunKey = "exp-twice-r2"
	mixedA := experimentSegment("exp-mixed", "c-throughput", 4014, repo("mixed-a"))
	mixedB := experimentSegment("exp-mixed", "c-time", 4015, repo("mixed-b"))
	threeA := experimentSegment("exp-three", "c-throughput", 4009, repo("three-a"))
	threeShared := experimentSegment("exp-three", "c-time", 4009, repo("three-a"))
	threeB := experimentSegment("exp-three", "c-compare", 4010, repo("three-b"))
	empty := experimentSegment("exp-empty", "c-throughput", 4011, repo("empty"))
	late := experimentSegment("exp-late", "c-throughput", 4012, repo("late"))
	early := experimentSegment("exp-early", "c-throughput", 4013, repo("early"))
	lateCoverage := experimentCovered(late, "v-l")
	lateCoverage.CoveredFrom = new(experimentDay.Add(6 * time.Hour))
	earlyCoverage := experimentCovered(early, "v-y")
	earlyCoverage.CoveredUntil = new(experimentDay.Add(12 * time.Hour))
	draftCoverage := experimentCovered(draft, "v-d")
	draftCoverage.Committed = false
	extending := func(segment experimenttest.MergeSegment, version string) experimenttest.MergeCoverage {
		coverage := experimentCovered(segment, version)
		coverage.State, coverage.Reason = "extending", "the walk has reached 26 Dec, 12:00 UTC"
		coverage.CoveredUntil = new(experimentDay.Add(12 * time.Hour))
		return coverage
	}
	experimenttest.WriteMergeCoverage(t, rig.events, experimentCovered(hidden, "v-h"), draftCoverage, extending(walking, "v-w"),
		experimentCovered(gapDone, "v-g"), extending(gapWalking, "v-g"), experimentCovered(twice, "v-t"),
		experimentCovered(twiceOther, "v-t"), experimentCovered(mixedA, "v-m1"), experimentCovered(mixedB, "v-m2"),
		experimentCovered(threeA, "v-a"), experimentCovered(threeShared, "v-a"),
		experimentCovered(threeB, "v-a"), experimentCovered(empty, "v-e"), lateCoverage, earlyCoverage)
	at := experimentDay.Add(time.Hour)
	experimenttest.WriteMergeRows(t, rig.events,
		experimentProofMerge(hidden, "v-h", "h1", 1, at, 1, 0),
		experimentProofMerge(draft, "v-d", "r1", 1, at, 1, 0),
		experimentProofMerge(walking, "v-w", "w1", 1, at, 1, 0),
		experimentProofMerge(gapDone, "v-g", "g1", 1, at, 1, 0),
		experimentProofMerge(twice, "v-t", "t1", 1, at, 1, 0),
		experimentProofMerge(mixedA, "v-m1", "x1", 1, at, 1, 0),
		experimentProofMerge(threeA, "v-a", "s1", 21, at, 1, 0),
		experimentProofMerge(threeShared, "v-a", "s1", 21, at, 1, 0),
		experimentProofMerge(threeB, "v-a", "s2", 22, at.Add(time.Hour), 1, 1),
		experimentProofMerge(late, "v-l", "l1", 1, experimentDay.Add(7*time.Hour), 1, 0),
		experimentProofMerge(early, "v-y", "y1", 1, at, 1, 0),
	)
	walkingReason := "the walk has reached 26 Dec, 12:00 UTC"
	unverified := "Merge coverage for this repository and period is not verified."
	for _, tc := range []struct {
		id, reason, version string
		repositories        []string
	}{
		{"exp-hidden", unverified, "", []string{}},
		{"exp-draft", unverified, "", []string{}},
		{"exp-walking", walkingReason, "v-w", []string{repo("walking")}},
		{"exp-late", unverified, "v-l", []string{repo("late")}},
		{"exp-early", unverified, "v-y", []string{repo("early")}},
		{"exp-gap", walkingReason, "v-g", []string{repo("gap-a"), repo("gap-b")}},
		{"exp-twice", "does not agree with itself, so it adds no merge and no coverage: its rows name more than one run key", "", []string{}},
		{"exp-mixed", "does not agree with itself, so it adds no merge and no coverage: its rows name more than one publication or publication time",
			"", []string{}},
	} {
		label := "experiment:" + tc.id
		answer, _ := experimentRead(t, rig.handler, "alice", "SBX", label, experimentDayWindow())
		requireConfigured(t, label, answer.Telemetry)
		requireUnknownMerges(t, label, answer, tc.repositories, tc.reason)
		published := answer.Sources.Merges.PublishedAt
		if core.Deref(answer.Sources.Merges.Version) != tc.version || (tc.version == "") != (published == nil) ||
			(published != nil && !published.Equal(experimentMergesPublished)) {
			t.Errorf("%s: the merges' source = %s, want version %q, published at %v when there is a version",
				label, experimentJSON(t, answer.Sources.Merges), tc.version, experimentMergesPublished)
		}
	}

	three, _ := experimentRead(t, rig.handler, "alice", "SBX", "experiment:exp-three", experimentDayWindow())
	delivered := three.Delivered
	if delivered.Merges == nil || *delivered.Merges != 2 || delivered.Proofs == nil || *delivered.Proofs != 1 ||
		delivered.ProofChanges == nil || *delivered.ProofChanges != 1 || delivered.Reason != nil ||
		!slices.Equal(delivered.Repositories, []string{repo("three-a"), repo("three-b")}) ||
		core.Deref(three.Sources.Merges.Version) != "v-a" {
		t.Errorf("three covered segments: delivered = %s, source %s; want #21 once and #22, both repositories and version v-a",
			experimentJSON(t, delivered), experimentJSON(t, three.Sources.Merges))
	}

	answer, _ := experimentRead(t, rig.handler, "alice", "SBX", "experiment:exp-empty", experimentDayWindow())
	if want := `{"repositories":["` + repo("empty") + `"],"merges":0,"proofs":0,"proof_changes":0,"unknown":0,"reason":null,` +
		`"days":[],"pulls":[],"commits":[]}`; experimentJSON(t, answer.Delivered) != want {
		t.Errorf("a covered window with no merge: delivered = %s, want %s", experimentJSON(t, answer.Delivered), want)
	}
	if want := `{"work_ms":null,"work_ms_reason":"no delivered proof in the window","usd":null,` +
		`"usd_reason":"no delivered proof in the window","proofs":0}`; experimentJSON(t, answer.PerProof) != want {
		t.Errorf("a covered window with no merge: per proof = %s, want %s", experimentJSON(t, answer.PerProof), want)
	}
	if core.Deref(answer.Sources.Merges.Version) != "v-e" || answer.Sources.Merges.Reason != nil || answer.Sources.Merges.ObservedAt == nil {
		t.Errorf("a covered window with no merge: the merges' source = %s, want a read time, version v-e and no reason",
			experimentJSON(t, answer.Sources.Merges))
	}
	checkActivity := func(t *testing.T, what string, answer experimentAnswer) {
		t.Helper()
		if answer.Issues.Count != 1 || experimentN(answer.Total.Sessions) != 1 ||
			experimentN(answer.Total.Hours) != 1 || experimentN(answer.Cost.ModelCalls) != 1 || answer.Cost.CallsUnknown != nil {
			t.Errorf("%s: issues %d, sessions %d, hours %d and calls %d with reason %q, want one of each with no call reason",
				what, answer.Issues.Count, experimentN(answer.Total.Sessions), experimentN(answer.Total.Hours),
				experimentN(answer.Cost.ModelCalls), core.Deref(answer.Cost.CallsUnknown))
		}
	}
	checkActivity(t, "before removing merge access", answer)

	admin := rig.events.Client(telemetrytest.Schema)
	for _, refusal := range []struct {
		statement, code string
	}{
		{"REVOKE ON CLUSTER events SELECT ON " + experimenttest.MergeFactsView + " FROM " + telemetry.RoleDispatchReader, "code 497"},
		{"DROP VIEW " + experimenttest.MergeFactsView + " SYNC", "code 46"},
	} {
		if err := admin.Exec(t.Context(), refusal.statement); err != nil {
			t.Fatalf("%s: %v", refusal.statement, err)
		}
		refused, _ := experimentRead(t, rig.handler, "alice", "SBX", "experiment:exp-empty", experimentDayWindow())
		requireConfigured(t, "after "+refusal.statement, refused.Telemetry)
		requireUnknownMerges(t, "after "+refusal.statement, refused, []string{}, refusal.code)
		checkActivity(t, "after "+refusal.statement, refused)
		if refused.Sources.Merges.Version != nil {
			t.Errorf("after %s: the merges' version is %q, want null", refusal.statement, core.Deref(refused.Sources.Merges.Version))
		}
	}
}

// TestTwoExperimentsOverOneRepositoryEachReadTheirOwnWork holds the item route to read each
// experiment by its ID alone where the launches of two experiments share one repository, as the
// attempts of a study over one manual repository do: the merge facts and the grades hold both
// launches' rows over the same repository and repository ID, and each label's answer gives only its own
// launch's merges, its own launch's grades and the sessions of its own issues.
//
//nolint:paralleltest // it starts the event store (telemetrytest.Start), which on the servers the environment names drops the store another test of them holds, and otherwise starts a ClickHouse.
func TestTwoExperimentsOverOneRepositoryEachReadTheirOwnWork(t *testing.T) {
	rig := newExperimentRig(t, "SBX")
	repo := "example/manual"
	first := experimentIssue(t, rig.handler, "SBX", "experiment:lm-first")
	second := experimentIssue(t, rig.handler, "SBX", "experiment:lm-second")
	experimenttest.WriteTies(t, rig.events, experimentTie(first, "h1", "f1", "implementer"),
		experimentTie(second, "h1", "s1", "implementer"), experimentTie(second, "h2", "s2", "implementer"))
	hour := experimentHourShape{states: []experimenttest.StateTime{{State: "model", MS: 1000}}, usd: new(0.5), calls: 1}
	experimenttest.WriteHours(t, rig.events, experimentHour("h1", "f1", 1, hour), experimentHour("h1", "s1", 2, hour),
		experimentHour("h2", "s2", 3, hour))
	segments := map[string]experimenttest.MergeSegment{}
	for _, id := range []string{"lm-first", "lm-second"} {
		segments[id] = experimentSegment(id, "c-throughput", 5001, repo)
		experimenttest.WriteLaunch(t, rig.events, "SBX", id, segments[id].RunKey)
	}
	experimenttest.WriteMergeCoverage(t, rig.events, experimentCovered(segments["lm-first"], "v-f"),
		experimentCovered(segments["lm-second"], "v-s"))
	for _, id := range []string{"lm-first", "lm-second"} {
		experimenttest.WriteGradeCoverage(t, rig.events, experimentStoredListing(id+"-r1", "c-throughput", experimentDay, experimentDay.Add(24*time.Hour)))
		experimenttest.WriteGradeRows(t, rig.events, experimentGradeStored(id+"-r1", "c-throughput", "g-"+id, "main", experimentDay.Add(6*time.Hour), 12, 6))
	}
	experimenttest.WriteMergeRows(t, rig.events,
		experimentProofMerge(segments["lm-first"], "v-f", "mf1", 31, experimentDay.Add(2*time.Hour), 1, 0),
		experimentProofMerge(segments["lm-second"], "v-s", "ms1", 32, experimentDay.Add(3*time.Hour), 1, 0),
		experimentProofMerge(segments["lm-second"], "v-s", "ms2", 33, experimentDay.Add(4*time.Hour), 1, 1),
	)
	for _, tc := range []struct {
		id, version      string
		pulls            []int
		proofs, sessions int
	}{
		{"lm-first", "v-f", []int{31}, 1, 1},
		{"lm-second", "v-s", []int{32, 33}, 1, 2},
	} {
		answer, _ := experimentRead(t, rig.handler, "alice", "SBX", "experiment:"+tc.id, experimentDayWindow())
		requireConfigured(t, tc.id, answer.Telemetry)
		pulls := []int{}
		for _, pull := range answer.Delivered.Pulls {
			if pull.Number != nil {
				pulls = append(pulls, *pull.Number)
			}
		}
		delivered := answer.Delivered
		if !slices.Equal(pulls, tc.pulls) || delivered.Merges == nil || *delivered.Merges != len(tc.pulls) ||
			delivered.Proofs == nil || *delivered.Proofs != tc.proofs || delivered.Reason != nil ||
			!slices.Equal(delivered.Repositories, []string{repo}) || core.Deref(answer.Sources.Merges.Version) != tc.version {
			t.Errorf("%s: delivered = %s, source %s; want only its own pull requests %v, %d proof, %s and version %s",
				tc.id, experimentJSON(t, delivered), experimentJSON(t, answer.Sources.Merges), tc.pulls, tc.proofs, repo, tc.version)
		}
		if grades := answer.Grades; len(grades.Measures) != 1 || len(grades.Measures[0].Runs) != 1 ||
			core.Deref(grades.Measures[0].Runs[0].RunID) != "g-"+tc.id || grades.Measures[0].Runs[0].RepositoryID == nil ||
			*grades.Measures[0].Runs[0].RepositoryID != 5001 {
			t.Errorf("%s: grades = %s; want only its own run g-%s, of the shared repository", tc.id, experimentJSON(t, grades), tc.id)
		}
		if answer.Issues.Count != 1 || experimentN(answer.Total.Sessions) != int64(tc.sessions) {
			t.Errorf("%s: issues %d and sessions %d, want its own issue and its %d sessions",
				tc.id, answer.Issues.Count, experimentN(answer.Total.Sessions), tc.sessions)
		}
	}
}

func experimentStoredListing(runKey, measure string, from, until time.Time) experimenttest.GradeCoverage {
	return experimenttest.GradeCoverage{
		RunKey: runKey, Measure: measure, CoveredFrom: from, CoveredUntil: until, ListedAt: until.Add(time.Hour),
		State: api.ExperimentListingCompleteForTest,
	}
}

func experimentGradeStored(runKey, measure, runID, branch string, pushed time.Time, functions, points float64) experimenttest.GradeRow {
	return experimenttest.GradeRow{
		RunKey: runKey, Measure: measure, State: api.ExperimentGradedForTest, RepositoryID: 5001, Repo: "example/manual",
		Branch: branch, Commit: "c-" + runID, RunID: runID, RunAttempt: 1, PushedAt: pushed, GradeFailed: new(false),
		Checked:  map[string]float64{"built.functions": functions, "built.proofs": functions - 1, "built.links": 3, "points": points},
		Totals:   map[string]float64{"points": 100, "functions": 200, "proofs": 190, "links": 50},
		Evidence: map[string]string{"build": api.ExperimentGradeEvidenceOKForTest, "collector": api.ExperimentGradeEvidenceOKForTest},
	}
}

// TestAnExperimentsGradesComeFromTheScopedGradeRead holds the item route to read an experiment's
// grades from the store's scoped grade read alone, by the project and the label's experiment ID
// unchanged, once for the window and once for the seven days before it: each measure is its own
// item; a run pushed after the window is not read; a run off main is kept; and the added change
// runs from the newest graded run before the window to the window's newest. When the store
// reports ambiguous saved output for the current attempt, the next answer drops that grade's
// counts and its part in the change. The other measure's grade remains visible. Store refusals
// and missing views leave grades unknown beside the reason.
//
//nolint:paralleltest // it starts the event store (telemetrytest.Start), which on the servers the environment names drops the store another test of them holds, and otherwise starts a ClickHouse.
func TestAnExperimentsGradesComeFromTheScopedGradeRead(t *testing.T) {
	rig := newExperimentRig(t, "SBX")
	label := "experiment:exp-xb"
	experimentIssue(t, rig.handler, "SBX", label)
	runKey := "exp-xb-r1"
	experimenttest.WriteLaunch(t, rig.events, "SBX", "exp-xb", runKey)
	from, to := experimentDay, experimentDay.Add(24*time.Hour)
	week := from.Add(-7 * 24 * time.Hour)
	experimenttest.WriteGradeCoverage(t, rig.events,
		experimentStoredListing(runKey, "c-throughput", week, from), experimentStoredListing(runKey, "c-throughput", from, to),
		experimentStoredListing(runKey, "c-time", week, from), experimentStoredListing(runKey, "c-time", from, to))
	experimenttest.WriteGradeRows(t, rig.events,
		experimentGradeStored(runKey, "c-throughput", "b1", "main", from.Add(-2*time.Hour), 10, 5),
		experimentGradeStored(runKey, "c-throughput", "w1", "main", from.Add(time.Hour), 12, 6),
		experimentGradeStored(runKey, "c-throughput", "w2", runKey+"/attempt-2", from.Add(5*time.Hour), 15, 8),
		experimentGradeStored(runKey, "c-time", "t1", "main", from.Add(2*time.Hour), 20, 4),
		experimentGradeStored(runKey, "c-time", "t2", "main", to.Add(time.Hour), 25, 5),
	)
	answer, _ := experimentRead(t, rig.handler, "alice", "SBX", label, experimentDayWindow())
	grades := answer.Grades
	runIDs := func(measure api.ExperimentGradeMeasureReadForTest) []string {
		ids := []string{}
		for _, run := range measure.Runs {
			ids = append(ids, core.Deref(run.RunID))
		}
		return ids
	}
	if len(grades.Measures) != 2 || grades.Reason != nil || grades.Measures[0].Measure != "c-throughput" ||
		!slices.Equal(runIDs(grades.Measures[0]), []string{"w1", "w2"}) || !slices.Equal(runIDs(grades.Measures[1]), []string{"t1"}) ||
		grades.Measures[0].Before == nil || core.Deref(grades.Measures[0].Before.RunID) != "b1" ||
		core.Deref(grades.Measures[0].Runs[1].Branch) != runKey+"/attempt-2" {
		t.Fatalf("grades = %s; want c-throughput with b1 before and w1, w2 (off main) in the window, and c-time with t1 alone",
			experimentJSON(t, grades))
	}
	if want := `{"build_functions":5,"points":3,"from":"2026-12-25T22:00:00Z","through":"2026-12-26T05:00:00Z","covers_window":true}`; experimentJSON(t, grades.Measures[0].Added) != want {
		t.Errorf("c-throughput's added = %s, want %s", experimentJSON(t, grades.Measures[0].Added), want)
	}
	listed := time.Date(2026, 12, 27, 1, 0, 0, 0, time.UTC)
	if source := answer.Sources.Grades; source.ObservedAt == nil || source.Reason != nil || core.Deref(source.Version) != "2026-12-27T01:00:00Z" ||
		source.PublishedAt == nil || !source.PublishedAt.Equal(listed) {
		t.Errorf("the grades' source = %s, want a read time, no reason, and the newest listing time as its version and its published_at",
			experimentJSON(t, source))
	}
	untouched := experimentJSON(t, grades.Measures[1])

	const ambiguousAttempt = "the current grading attempt has ambiguous saved output"
	experimenttest.MarkGradeState(t, rig.events, "w2", "conflicted", ambiguousAttempt)
	conflicted, _ := experimentRead(t, rig.handler, "alice", "SBX", label, experimentDayWindow())
	if measure := conflicted.Grades.Measures[0]; core.Deref(measure.Runs[1].State) != "conflicted" || measure.Runs[1].BuildFunctions != nil ||
		!strings.Contains(core.Deref(measure.Runs[1].Reason), ambiguousAttempt) ||
		!strings.Contains(core.Deref(measure.Runs[1].Reason), `a run in the state "conflicted" supplies no counts`) ||
		measure.Added == nil || measure.Added.BuildFunctions == nil || *measure.Added.BuildFunctions != 2 {
		t.Errorf("with ambiguous output for w2's current attempt, c-throughput = %s; want w2 with no count and the change from b1 to w1, 2 build functions",
			experimentJSON(t, measure))
	}
	if again := experimentJSON(t, conflicted.Grades.Measures[1]); again != untouched {
		t.Errorf("with ambiguous output for w2's current attempt, c-time = %s, want it as it was: %s", again, untouched)
	}

	admin := rig.events.Client(telemetrytest.Schema)
	for _, refusal := range []struct {
		statement, code string
	}{
		{"REVOKE ON CLUSTER events SELECT ON " + experimenttest.GradeFactsView + " FROM " + telemetry.RoleDispatchReader, "code 497"},
		{"DROP VIEW " + experimenttest.GradeFactsView + " SYNC", "code 46"},
	} {
		if err := admin.Exec(t.Context(), refusal.statement); err != nil {
			t.Fatalf("%s: %v", refusal.statement, err)
		}
		refused, _ := experimentRead(t, rig.handler, "alice", "SBX", label, experimentDayWindow())
		requireConfigured(t, "after "+refusal.statement, refused.Telemetry)
		if refused.Grades.Measures == nil || len(refused.Grades.Measures) != 0 || !strings.Contains(core.Deref(refused.Grades.Reason), refusal.code) ||
			core.Deref(refused.Sources.Grades.Reason) != core.Deref(refused.Grades.Reason) || refused.Issues.Count != 1 {
			t.Errorf("after %s: grades %s, source %s; want no measure beside a reason holding %s, the same on the source, and the issue served",
				refusal.statement, experimentJSON(t, refused.Grades), experimentJSON(t, refused.Sources.Grades), refusal.code)
		}
	}
}

// experimentPieces names each whole-hour store read of a statement holding view among sent, as
// "since until" in RFC 3339 from its Unix-millisecond parameters, in the order they were sent.
func experimentPieces(t *testing.T, sent []experimentSent, view string) []string {
	t.Helper()
	var pieces []string
	for _, one := range sent {
		if !strings.Contains(one.statement, view+"(") {
			continue
		}
		var bounds []string
		for _, name := range []string{"param_since", "param_until"} {
			ms, err := strconv.ParseInt(one.params.Get(name), 10, 64)
			if err != nil {
				t.Fatalf("a read of %s binds %s = %q, want Unix milliseconds: %v", view, name, one.params.Get(name), err)
			}
			bounds = append(bounds, time.UnixMilli(ms).UTC().Format(time.RFC3339Nano))
		}
		pieces = append(pieces, strings.Join(bounds, " "))
	}
	return pieces
}

// TestAnOffHourWeekReadsTheCoveringHoursInPiecesAndKeepsRowsByTheirTimes holds the item route to a
// window of seven days that starts at 19:09Z. The session views get the window's exact bounds,
// so the answer counts the priced calls inside the window and clips overlapping tool calls.
// The merge facts and each of the two grade reads (the window, and the seven days before it) are asked
// for the whole hours that cover their interval, in two adjacent pieces of 168 hours and 1 hour,
// as the store's reads take at most 168 whole hours. A merge, and a run, 1 ms before the window's
// start or at its end are inside those hours but outside the window, so they are left out; at the
// start and 1 ms before the end they are kept. The run 1 ms before the start is inside the seven
// days before the window, so it is the measure's run before. Reads shifted toward either side
// keep the seeded calls and merge that the exact window excludes on that side.
// A refusal of one piece leaves that read unknown: the merge facts' second piece, the window's second grade piece,
// or the second piece of the seven days before, which leaves the measure's run before unknown.
//
//nolint:paralleltest // it starts the event store (telemetrytest.Start), which on the servers the environment names drops the store another test of them holds, and otherwise starts a ClickHouse.
func TestAnOffHourWeekReadsTheCoveringHoursInPiecesAndKeepsRowsByTheirTimes(t *testing.T) {
	rig := newExperimentRig(t, "SBX")
	label := "experiment:exp-wk"
	issue := experimentIssue(t, rig.handler, "SBX", label)
	runKey := "exp-wk-r1"
	experimenttest.WriteLaunch(t, rig.events, "SBX", "exp-wk", runKey)
	from := experimentDay.Add(19*time.Hour + 9*time.Minute)
	to := from.Add(7 * 24 * time.Hour)
	storeOffHourCalls(t, rig, issue, from, to)
	segment := experimentSegment("exp-wk", "c-throughput", 4021, "example/wk")
	coverage := experimentCovered(segment, "v-wk")
	coverage.CoveredFrom, coverage.CoveredUntil = new(from.Add(-8*24*time.Hour)), new(to.Add(24*time.Hour))
	experimenttest.WriteMergeCoverage(t, rig.events, coverage)
	experimenttest.WriteMergeRows(t, rig.events,
		experimentProofMerge(segment, "v-wk", "early", 31, from.Add(-time.Millisecond), 1, 0),
		experimentProofMerge(segment, "v-wk", "start", 32, from, 1, 0),
		experimentProofMerge(segment, "v-wk", "last", 33, to.Add(-time.Millisecond), 1, 0),
		experimentProofMerge(segment, "v-wk", "end", 34, to, 1, 0))
	experimenttest.WriteGradeCoverage(t, rig.events,
		experimentStoredListing(runKey, "c-throughput", from.Add(-8*24*time.Hour), to.Add(24*time.Hour)))
	experimenttest.WriteGradeRows(t, rig.events,
		experimentGradeStored(runKey, "c-throughput", "b1", "main", from.Add(-time.Millisecond), 10, 5),
		experimentGradeStored(runKey, "c-throughput", "w1", "main", from, 12, 6),
		experimentGradeStored(runKey, "c-throughput", "w2", "main", to.Add(-time.Millisecond), 15, 8),
		experimentGradeStored(runKey, "c-throughput", "w3", "main", to, 20, 9))

	sentBefore := len(rig.proxy.statements())
	answer, _ := experimentRead(t, rig.handler, "alice", "SBX", label, experimentWindow(from, to))
	sent := rig.proxy.statements()[sentBefore:]
	requireConfigured(t, label, answer.Telemetry)
	requireOffHourCalls(t, "exact week", answer, 0.375, 2, 12, 1)
	if want := `{"from":"2026-12-26T19:09:00Z","to":"2027-01-02T19:09:00Z"}`; experimentJSON(t, answer.Window) != want {
		t.Errorf("the window = %s, want %s", experimentJSON(t, answer.Window), want)
	}
	sessionReads := map[string]int{}
	for _, one := range sent {
		kind := experimentStatementKind(one)
		var wantStart, wantEnd string
		switch kind {
		case "rank", "ties":
			wantStart, wantEnd = "2026-12-26 19:09:00.000000000", "2027-01-02 19:09:00.000000000"
		case "hours":
			wantStart, wantEnd = "2026-12-26 19:09:00.000", "2027-01-02 19:09:00.000"
		default:
			continue
		}
		sessionReads[kind]++
		if since, until := one.params.Get("param_since"), one.params.Get("param_until"); since != wantStart || until != wantEnd {
			t.Errorf("%s read binds %q and %q, want %q and %q", kind, since, until, wantStart, wantEnd)
		}
	}
	for _, kind := range []string{"rank", "ties", "hours"} {
		if sessionReads[kind] == 0 {
			t.Errorf("UNKNOWN: no %s read was sent, so its bounds went unchecked", kind)
		}
	}
	windowPieces := []string{"2026-12-26T19:00:00Z 2027-01-02T19:00:00Z", "2027-01-02T19:00:00Z 2027-01-02T20:00:00Z"}
	if got := experimentPieces(t, sent, experimenttest.MergeFactsView); !slices.Equal(got, windowPieces) {
		t.Errorf("the merge facts were read over %q, want the window's covering hours in pieces of at most 168 hours: %q", got, windowPieces)
	}
	gradePieces := append([]string{"2026-12-19T19:00:00Z 2026-12-26T19:00:00Z", "2026-12-26T19:00:00Z 2026-12-26T20:00:00Z"}, windowPieces...)
	if got := experimentPieces(t, sent, experimenttest.GradeFactsView); !slices.Equal(slices.Sorted(slices.Values(got)), gradePieces) {
		t.Errorf("the grades were read over %q, want the covering hours of the seven days before and of the window, each in pieces "+
			"of at most 168 hours: %q", got, gradePieces)
	}
	shas := func(delivered api.ExperimentDeliveredReadForTest) []string {
		kept := []string{}
		for _, pull := range delivered.Pulls {
			kept = append(kept, pull.SHA)
		}
		return kept
	}
	if delivered := answer.Delivered; delivered.Merges == nil || *delivered.Merges != 2 || delivered.Proofs == nil || *delivered.Proofs != 2 ||
		delivered.Reason != nil || !slices.Equal(shas(delivered), []string{"start", "last"}) || core.Deref(answer.Sources.Merges.Version) != "v-wk" {
		t.Errorf("delivered = %s, source %s; want the merges at the start and 1 ms before the end alone, both proofs, and version v-wk",
			experimentJSON(t, delivered), experimentJSON(t, answer.Sources.Merges))
	}
	var runIDs []string
	var before string
	if len(answer.Grades.Measures) == 1 {
		measure := answer.Grades.Measures[0]
		for _, run := range measure.Runs {
			runIDs = append(runIDs, core.Deref(run.RunID))
		}
		if measure.Before != nil {
			before = core.Deref(measure.Before.RunID)
		}
	}
	if answer.Grades.Reason != nil || !slices.Equal(runIDs, []string{"w1", "w2"}) || before != "b1" {
		t.Errorf("grades = %s; want c-throughput's runs w1 and w2 in the window, and b1, pushed 1 ms before it, as its run before",
			experimentJSON(t, answer.Grades))
	}

	control, _ := experimentRead(t, rig.handler, "alice", "SBX", label, experimentWindow(experimentDay.Add(19*time.Hour), experimentDay.Add(19*time.Hour+7*24*time.Hour)))
	if !slices.Equal(shas(control.Delivered), []string{"early", "start"}) {
		t.Errorf("control: the window from 19:00Z delivers %s, want the merges at 19:08:59.999 and 19:09", experimentJSON(t, control.Delivered))
	}
	requireOffHourCalls(t, "week shifted earlier", control, 1.125, 2, 10, 2)

	control, _ = experimentRead(t, rig.handler, "alice", "SBX", label, experimentWindow(from.Add(time.Minute), to.Add(time.Minute)))
	if !slices.Equal(shas(control.Delivered), []string{"last", "end"}) {
		t.Errorf("control: the week shifted later delivers %s, want the merges 1 ms before and at the original end", experimentJSON(t, control.Delivered))
	}
	requireOffHourCalls(t, "week shifted later", control, 2.25, 2, 22, 2)

	millis := func(at time.Time) string { return strconv.FormatInt(at.UnixMilli(), 10) }
	for _, tc := range []struct {
		what, view, since, until string
		unknown                  func(experimentAnswer) bool
	}{
		{"the merge facts' second piece", experimenttest.MergeFactsView, millis(to.Truncate(time.Hour)), "",
			func(refused experimentAnswer) bool {
				return refused.Delivered.Merges == nil && strings.Contains(core.Deref(refused.Delivered.Reason), "307")
			}},
		{"the window's second grade piece", experimenttest.GradeFactsView, millis(to.Truncate(time.Hour)), "",
			func(refused experimentAnswer) bool {
				return len(refused.Grades.Measures) == 0 && strings.Contains(core.Deref(refused.Grades.Reason), "307")
			}},
		{"the second grade piece of the seven days before", experimenttest.GradeFactsView, millis(from.Truncate(time.Hour)),
			millis(from.Truncate(time.Hour).Add(time.Hour)), func(refused experimentAnswer) bool {
				measures := refused.Grades.Measures
				return len(measures) == 1 && measures[0].Before == nil && len(measures[0].Runs) == 2 &&
					strings.Contains(core.Deref(measures[0].Reason), "before is unknown") && strings.Contains(core.Deref(measures[0].Reason), "307")
			}},
	} {
		rig.proxy.refuseWhere(func(statement string, params url.Values) bool {
			return strings.Contains(statement, tc.view+"(") && params.Get("param_since") == tc.since &&
				(tc.until == "" || params.Get("param_until") == tc.until)
		})
		refused, _ := experimentRead(t, rig.handler, "alice", "SBX", label, experimentWindow(from, to))
		if !tc.unknown(refused) || refused.Issues.Count != 1 {
			t.Errorf("with %s refused: delivered %s, grades %s; want that read unknown beside the refusal (code 307) and the rest served",
				tc.what, experimentJSON(t, refused.Delivered), experimentJSON(t, refused.Grades))
		}
	}
	rig.proxy.refuseWhere(nil)
	t.Run("published_hours_at_nanosecond_bounds", func(t *testing.T) {
		checkExperimentNanosecondHours(t, rig)
	})
}

func checkExperimentNanosecondHours(t *testing.T, rig *experimentRig) {
	t.Helper()
	const label, rankLabel = "experiment:hour-boundary", "experiment:hour-boundary-rank"
	issue := experimentIssue(t, rig.handler, "SBX", label, rankLabel)
	edgeIssue := experimentIssue(t, rig.handler, "SBX", rankLabel)
	other := experimentIssue(t, rig.handler, "SBX", "area")
	hour := experimentDay.Add(20 * time.Hour)
	at := func(key, host, id string, end time.Time) experimenttest.Tie {
		tie := experimentTie(key, host, id, "worker")
		tie.EndedAt = &end
		tie.Periods[0].ToMS = end.UnixMilli()
		return tie
	}
	const host = "h-nanosecond"
	experimenttest.WriteTies(t, rig.events,
		at(issue, host, "b-measured", hour.Add(time.Hour)),
		at(other, host, "other", hour.Add(time.Hour)),
		at(other, "h-off-host", "other", hour.Add(time.Hour)),
	)
	row := func(host, id string, h int, open uint64, cost float64, call time.Time) experimenttest.Hour {
		row := experimentHour(host, id, h, experimentHourShape{states: []experimenttest.StateTime{{State: "model", MS: open}}})
		row.OpenMS = open
		row.ModelFacts = []experimenttest.ModelCall{{At: call, USD: cost}}
		return row
	}
	early := hour.Add(-time.Millisecond)
	before := row(host, "b-measured", 19, 23, 2, early)
	before.ToolFacts = []experimenttest.ToolCall{{Class: "shell", From: early, To: hour}}
	after := row(host, "b-measured", 20, 37, 0.25, hour)
	after.ToolFacts = []experimenttest.ToolCall{{Class: "shell", From: hour, To: hour.Add(4 * time.Millisecond)}}
	after.ModelFacts = append(after.ModelFacts, experimenttest.ModelCall{At: hour.Add(30 * time.Minute), USD: 8})
	experimenttest.WriteHours(t, rig.events, before, after,
		row(host, "other", 19, 11, 4, early),
		row(host, "other", 20, 13, 0.5, hour),
		row("h-off-host", "other", 20, 80, 64, hour),
	)
	read := func(t *testing.T, label string, from, to time.Time) (experimentAnswer, experimentWire) {
		t.Helper()
		q := experimentWindow(from, to)
		q.Set("include", "sessions")
		answer, body := experimentRead(t, rig.handler, "alice", "SBX", label, q)
		requireConfigured(t, label, answer.Telemetry)
		return answer, experimentWireAs[experimentWire](t, body)
	}
	for _, tc := range []struct {
		name, from, to, hours, open, work, usd, calls string
	}{
		{"across", "2026-12-26T19:59:59.999999999Z", "2026-12-26T20:30:00Z", "2", "null", "null", "0.25", "1"},
		{"before", "2026-12-26T19:59:59.999999999Z", "2026-12-26T20:00:00Z", "1", "null", "null", "null", "null"},
		{"after", "2026-12-26T20:00:00Z", "2026-12-26T20:00:00.000000001Z", "1", "null", "null", "0.25", "1"},
		{"off_hour", "2026-12-26T19:09:00Z", "2026-12-26T20:30:00Z", "2", "60", "60", "2.25", "2"},
		{"same_first_hour", "2026-12-26T19:59:59.998000001Z", "2026-12-26T20:00:00Z", "1", "null", "null", "2", "1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			from, err := time.Parse(time.RFC3339Nano, tc.from)
			if err != nil {
				t.Fatal(err)
			}
			to, err := time.Parse(time.RFC3339Nano, tc.to)
			if err != nil {
				t.Fatal(err)
			}
			answer, wire := read(t, label, from, to)
			total := experimentWireAs[experimentWire](t, wire["total"])
			requireExperimentFields(t, "window", experimentWireAs[experimentWire](t, wire["window"]),
				map[string]string{"from": strconv.Quote(tc.from), "to": strconv.Quote(tc.to)})
			requireExperimentFields(t, "total", total,
				map[string]string{"sessions": "1", "hours": tc.hours, "hours_unknown": "null", "open_ms": tc.open})
			requireExperimentFields(t, "work", experimentWireAs[experimentWire](t, total["parts"]),
				map[string]string{"work": tc.work})
			requireExperimentFields(t, "cost", experimentWireAs[experimentWire](t, wire["cost"]),
				map[string]string{"usd": tc.usd, "model_calls": tc.calls})
			role := experimentRoleOf(t, answer, "worker")
			if experimentN(role.Sessions) != 1 || role.SessionsUnknown != nil || role.Hours == nil || len(role.Top) != 1 || role.Top[0].SessionID != "b-measured" {
				t.Fatalf("role = %s, want one tied session b-measured with a known hour count", experimentJSON(t, role))
			}
			sessions := experimentWireAs[[]experimentWire](t, wire["sessions"])
			if len(sessions) != 1 {
				t.Fatalf("sessions = %s, want only b-measured", wire["sessions"])
			}
			wantSession := map[string]string{
				"session_id": `"b-measured"`, "hours": tc.hours, "hours_unknown": "null", "open_ms": tc.open,
				"usd": tc.usd, "model_calls": tc.calls,
			}
			requireExperimentFields(t, "session", sessions[0], wantSession)
			roleWire := experimentWireAs[[]experimentWire](t, wire["roles"])[0]
			requireExperimentFields(t, "role", roleWire, map[string]string{"hours": tc.hours, "hours_unknown": "null"})
			requireExperimentFields(t, "top", experimentWireAs[[]experimentWire](t, roleWire["top"])[0], wantSession)
			if tc.name == "across" {
				requireExperimentFields(t, "fractional duration", total, map[string]string{
					"open_ms_unknown": `"source_precision"`, "tools": "[]", "tools_unknown": `"source_precision"`,
				})
				others := experimentWireAs[experimentWire](t, wire["others"])
				requireExperimentFields(t, "same-host other issue", others,
					map[string]string{"hosts": `["h-nanosecond"]`, "sessions": "1", "usd": "0.5"})
			}
		})
	}
	experimenttest.WriteTies(t, rig.events,
		at(edgeIssue, host, "a-edge", hour),
		at(edgeIssue, host, "ended-before-from", early),
		at(edgeIssue, host, "z-measured-zero", hour.Add(time.Hour)),
	)
	experimenttest.WriteHours(t, rig.events,
		row(host, "a-edge", 19, 70, 16, early),
		row(host, "ended-before-from", 19, 90, 32, early),
		experimentHour(host, "z-measured-zero", 20, experimentHourShape{
			states: []experimenttest.StateTime{{State: "parked", MS: 3}},
		}),
	)
	_, ranked := read(t, rankLabel, hour.Add(-time.Nanosecond), hour.Add(30*time.Minute))
	role := experimentWireAs[[]experimentWire](t, ranked["roles"])[0]
	requireExperimentFields(t, "mixed role", role, map[string]string{
		"hours": "4", "hours_unknown": "null", "usd": "null", "model_calls": "null",
	})
	top := experimentWireAs[[]experimentWire](t, role["top"])
	if len(top) != 3 {
		t.Fatalf("ranked sessions = %s, want two measured sessions and the edge-only session", role["top"])
	}
	requireExperimentFields(t, "first ranked session", top[0], map[string]string{"session_id": `"a-edge"`, "hours": "1", "open_ms": "null"})
	requireExperimentFields(t, "second ranked session", top[1], map[string]string{"session_id": `"b-measured"`, "hours": "2", "open_ms": "null"})
	requireExperimentFields(t, "unknown measured work", experimentWireAs[experimentWire](t, top[1]["parts"]), map[string]string{"work": "null"})
	requireExperimentFields(t, "last ranked session", top[2], map[string]string{
		"session_id": `"z-measured-zero"`, "hours": "1", "open_ms": "null",
	})

	t.Run("split_preserves_the_exact_bounds", func(t *testing.T) {
		rig.proxy.refuseWhere(func(statement string, params url.Values) bool {
			return experimentHoursStatement(statement) && experimentNamesKey(params, issue) &&
				params.Get("param_first_id") == "" && params.Get("param_end_id") == ""
		})
		defer rig.proxy.refuseWhere(nil)
		before := len(rig.proxy.statements())
		split, wire := read(t, rankLabel, hour.Add(-time.Nanosecond), hour.Add(30*time.Minute))
		checkExperimentPageIDs(t, split.Pages, []string{"", "b-measured"})
		if got := string(wire["roles"]); got != string(ranked["roles"]) {
			t.Errorf("split roles = %s, want the same three authorized sessions and 4 hours as the unsplit read", got)
		}
		counts := map[string]int{}
		for _, read := range rig.proxy.statements()[before:] {
			kind := experimentStatementKind(read)
			if kind == "" || !experimentNamesKey(read.params, issue) {
				continue
			}
			counts[kind]++
			if !experimentNamesKey(read.params, edgeIssue) || experimentNamesKey(read.params, other) ||
				read.params.Get("param_host_filter") != "" {
				t.Errorf("%s bound the wrong authorized keys, host or end: %v", kind, read.params)
			}
			if kind == "hours" {
				if read.params.Get("param_edge_since") != "2026-12-26 19:59:59.999" || read.params.Get("param_since") != "2026-12-26 20:00:00.000" ||
					read.params.Get("param_until") != "2026-12-26 20:30:00.000" {
					t.Errorf("hours did not bind the covering and metric bounds: %v", read.params)
				}
			} else if read.params.Get("param_since") != "2026-12-26 19:59:59.999999999" ||
				read.params.Get("param_until") != "2026-12-26 20:30:00.000000000" || read.params.Has("param_exact_since") {
				t.Errorf("%s did not bind exact tie bounds: %v", kind, read.params)
			}
			if kind == "midpoint" {
				var midpoint struct {
					IDs       uint64 `json:"ids"`
					SessionID string `json:"session_id"`
				}
				if err := json.Unmarshal([]byte(read.detail), &midpoint); err != nil || midpoint.IDs != 3 || midpoint.SessionID != "b-measured" {
					t.Errorf("midpoint = %s (%v), want three authorized sessions with b-measured at the midpoint", read.detail, err)
				}
			}
		}
		for kind, want := range map[string]int{"rank": 1, "ties": 3, "hours": 3, "midpoint": 1} {
			if counts[kind] != want {
				t.Errorf("%s statements = %d, want %d", kind, counts[kind], want)
			}
		}
	})
}

func storeOffHourCalls(t *testing.T, rig *experimentRig, issue string, from, to time.Time) {
	t.Helper()
	experimenttest.UseTimedCalls(t, rig.events)
	tie := experimentTie(issue, "h1", "week", "worker")
	tie.StartedAt, tie.EndedAt = from.Add(-time.Minute), new(to.Add(time.Minute))
	tie.Periods = []experimenttest.Period{{FromMS: tie.StartedAt.UnixMilli(), ToMS: tie.EndedAt.UnixMilli()}}
	experimenttest.WriteTies(t, rig.events, tie)
	experimenttest.WriteHours(t, rig.events,
		experimenttest.Hour{
			Host: tie.Host, SessionID: tie.SessionID, HourUTC: from.Truncate(time.Hour), PublishedAt: *tie.EndedAt,
			ModelFacts: []experimenttest.ModelCall{{At: from.Add(-time.Millisecond), USD: 1}, {At: from, USD: 0.125}},
			ToolFacts: []experimenttest.ToolCall{
				{Class: "shell", From: from.Add(-4 * time.Millisecond), To: from.Add(-time.Millisecond)},
				{Class: "shell", From: from.Add(-2 * time.Millisecond), To: from.Add(5 * time.Millisecond)},
			},
		},
		experimenttest.Hour{
			Host: tie.Host, SessionID: tie.SessionID, HourUTC: to.Truncate(time.Hour), PublishedAt: *tie.EndedAt,
			ModelFacts: []experimenttest.ModelCall{{At: to.Add(-time.Millisecond), USD: 0.25}, {At: to, USD: 2}},
			ToolFacts: []experimenttest.ToolCall{
				{Class: "shell", From: to.Add(-7 * time.Millisecond), To: to.Add(4 * time.Millisecond)},
				{Class: "shell", From: to, To: to.Add(11 * time.Millisecond)},
			},
		},
	)
}

func requireOffHourCalls(t *testing.T, what string, answer experimentAnswer, usd float64, calls int64, toolMS, starts uint64) {
	t.Helper()
	if answer.Cost.USD == nil || *answer.Cost.USD != usd || answer.Cost.USDUnknown != nil || experimentN(answer.Cost.ModelCalls) != calls {
		t.Errorf("%s cost and model calls = %s, want $%g for %d calls", what, experimentJSON(t, answer.Cost), usd, calls)
	}
	want := []api.ExperimentToolReadForTest{{Class: "shell", MS: api.ExperimentDurationForTest(strconv.FormatUint(toolMS, 10)), Starts: starts}}
	if answer.Total.ToolsUnknown != nil || !slices.Equal(answer.Total.Tools, want) {
		t.Errorf("%s tools = %s, want %s with known duration and starts", what, experimentJSON(t, answer.Total.Tools), experimentJSON(t, want))
	}
}

func experimentTopIDs(top []api.ExperimentSessionReadForTest) []string {
	ids := make([]string, 0, len(top))
	for _, session := range top {
		ids = append(ids, session.SessionID)
	}
	return ids
}

func TestSessionAndCallSourcesExplainTheSamePublicationGaps(t *testing.T) {
	t.Parallel()
	to := experimentDay.Add(24 * time.Hour)
	observed, now := to.Add(time.Minute), to.Add(2*time.Minute)
	fresh := telemetry.ExperimentSessionSum{Host: "h1", SessionID: "fresh", IssueKey: "SBX-1", Hours: 1, PublishedAt: to}
	lagging := telemetry.ExperimentSessionSum{Host: "h1", SessionID: "lagging", IssueKey: "SBX-1", Hours: 1, PublishedAt: to.Add(-time.Hour)}
	alsoLagging := telemetry.ExperimentSessionSum{Host: "h1", SessionID: "also-lagging", IssueKey: "SBX-1", Hours: 1, PublishedAt: to.Add(-2 * time.Hour)}
	for _, tc := range []struct {
		name       string
		ids        []string
		hours      []telemetry.ExperimentSessionSum
		published  time.Time
		unread     bool
		reasonBits []string
		roleHours  string
		roleReason string
	}{
		{name: "missing hours", ids: []string{"missing"}, reasonBits: []string{"1 of 1 sessions have no hour"},
			roleHours: "null", roleReason: `"1 of 1 sessions have no hour row in the window, which is unknown and not idle time"`},
		{name: "missing and lagging hours beside a newer publication", ids: []string{"missing", "fresh", "lagging", "also-lagging"},
			hours: []telemetry.ExperimentSessionSum{fresh, lagging, alsoLagging}, published: to,
			reasonBits: []string{"1 of 4 sessions have no hour", "2 of 4 sessions were last published before"},
			roleHours:  "null", roleReason: `"1 of 4 sessions have no hour row in the window, which is unknown and not idle time"`},
		{name: "empty read", reasonBits: []string{"no tied session", "publication"}},
		{name: "no read", unread: true, reasonBits: []string{"no session hours were read"}},
		{name: "current hours", ids: []string{"fresh"}, hours: []telemetry.ExperimentSessionSum{fresh}, published: to,
			roleHours: "1", roleReason: "null"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			read := *api.NewExperimentReadingForTest(api.ExperimentReadingFieldsForTest{Sums: tc.hours})
			var wantObserved *time.Time
			if !tc.unread {
				(*api.ExperimentReadingPagesReadForTest(&read)) = 1
				(*api.ExperimentReadingHeldHoursAtForTest(&read)) = observed
				wantObserved = &observed
			}
			for _, id := range tc.ids {
				(*api.ExperimentReadingTiesForTest(&read)) = append(*api.ExperimentReadingTiesForTest(&read), telemetry.ExperimentSessionTie{
					Host: "h1", SessionID: id, IssueKey: "SBX-1", WorkerRole: "researcher", StartedAt: experimentDay, EndedAt: &to,
				})
			}
			sums := api.ExperimentSumsOfForTest(read)
			got := api.ExperimentSourceReadsForTest(core.TelemetryStatus{State: core.TelemetryConfigured}, read, sums,
				api.ExperimentSourceReadForTest{}, api.ExperimentSourceReadForTest{}, api.ExperimentSourceReadForTest{}, to, now)
			for _, item := range []struct {
				name   string
				source api.ExperimentSourceReadForTest
			}{{"sessions", got.Sessions}, {"calls", got.Calls}} {
				source := item.source
				wrongObservation := (source.ObservedAt == nil) != (wantObserved == nil) ||
					(source.ObservedAt != nil && wantObserved != nil && !source.ObservedAt.Equal(*wantObserved))
				if wrongObservation || !experimentSourceHasPublication(source, tc.published) {
					t.Errorf("%s = %s, want observation %v and publication %v", item.name, experimentJSON(t, source), wantObserved, tc.published)
				}
				if len(tc.reasonBits) == 0 && source.Reason != nil {
					t.Errorf("%s = %s, want no reason for current hours", item.name, experimentJSON(t, source))
				}
				for _, bit := range tc.reasonBits {
					if !strings.Contains(core.Deref(source.Reason), bit) {
						t.Errorf("%s = %s, want its reason to name %q", item.name, experimentJSON(t, source), bit)
					}
				}
			}
			if tc.roleHours != "" {
				sessions := api.ExperimentSumsSessionReadsForTest(sums, api.ExperimentSumsOrderForTest(sums))
				role := experimentWireAs[experimentWire](t, []byte(experimentJSON(t, api.ExperimentSumsRoleReadsForTest(sums, nil, nil)[0])))
				requireExperimentFields(t, "role", role, map[string]string{"hours": tc.roleHours, "hours_unknown": tc.roleReason})
				for _, rows := range [][]experimentWire{
					experimentWireAs[[]experimentWire](t, []byte(experimentJSON(t, sessions))),
					experimentWireAs[[]experimentWire](t, role["top"]),
				} {
					for _, id := range tc.ids {
						session := experimentWireRow(t, rows, "session_id", id)
						want := map[string]string{"hours": "1", "hours_unknown": "null"}
						if id == "missing" {
							want = map[string]string{"hours": "null",
								"hours_unknown": `"1 of 1 sessions have no hour row in the window, which is unknown and not idle time"`}
						}
						requireExperimentFields(t, id, session, want)
					}
				}
			}
		})
	}
}

func TestUnmeasuredClassificationHasItsSourceReason(t *testing.T) {
	t.Parallel()
	hour := experimentDay
	publication := hour.Add(time.Hour)
	const edgeReason = "1 of 2 sessions have published hours but no row in the millisecond measurement window"
	const laggingReason = "1 of 2 sessions were last published before the end of their work in the window, so their later work is in none of these numbers"
	for _, tc := range []struct {
		name       string
		fraction   time.Duration
		lagging    bool
		wantCount  string
		wantReason string
	}{
		{"fractional", time.Nanosecond, false, "null", "source_precision"},
		{"fractional_with_lagging_publication", time.Nanosecond, true, "null", laggingReason + "; source_precision"},
		{"aligned", 0, false, "1", edgeReason},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			from := hour.Add(time.Millisecond + tc.fraction)
			to := hour.Add(2*time.Millisecond + tc.fraction)
			read := *api.NewExperimentReadingForTest(api.ExperimentReadingFieldsForTest{From: from, To: to, PagesRead: 1, HeldHoursAt: publication.Add(time.Minute)})
			for _, id := range []string{"edge", "measured"} {
				(*api.ExperimentReadingTiesForTest(&read)) = append(*api.ExperimentReadingTiesForTest(&read), telemetry.ExperimentSessionTie{
					Host: "fixture-host", SessionID: id, IssueKey: "SBX-1", WorkerRole: "worker",
					FoundBy: "title", Version: 1, StartedAt: hour, EndedAt: &to,
				})
				row := telemetry.ExperimentSessionSum{
					Host: "fixture-host", SessionID: id, IssueKey: "SBX-1", TieVersion: 1,
					Hours: 1, FirstHour: hour, LastHour: hour, PublishedAt: publication,
				}
				if id == "edge" {
					row.EdgeHours = 1
				} else {
					row.OpenMS, row.ModelCalls, row.PricedPUSD = 1, 1, big.NewInt(2_000_000_000_000)
					if tc.lagging {
						row.PublishedAt = from.Add(time.Nanosecond)
					}
				}
				(*api.ExperimentReadingSumsForTest(&read)) = append(*api.ExperimentReadingSumsForTest(&read), row)
			}
			sums := api.ExperimentSumsOfForTest(read)
			total, _, _ := api.ExperimentTotalsOfForTest(api.ExperimentSumsTotalForTest(sums), nil)
			if total.Sessions == nil || *total.Sessions != 2 || total.Hours == nil || *total.Hours != 2 || total.HoursUnknown != nil {
				t.Fatalf("known coverage = %s, want two tied sessions and two hours", experimentJSON(t, total))
			}
			if got := experimentJSON(t, total.Unmeasured); got != tc.wantCount {
				t.Errorf("unmeasured = %s, want %s", got, tc.wantCount)
			}
			status := core.TelemetryStatus{State: core.TelemetryConfigured}
			sources := api.ExperimentSourceReadsForTest(status, read, sums,
				api.ExperimentSourceReadForTest{}, api.ExperimentSourceReadForTest{}, api.ExperimentSourceReadForTest{}, to, *api.ExperimentReadingHeldHoursAtForTest(&read))
			if core.Deref(sources.Sessions.Reason) != tc.wantReason || !experimentSourceHasPublication(sources.Sessions, publication) {
				t.Errorf("sessions source = %s, want the known publication and %q", experimentJSON(t, sources.Sessions), tc.wantReason)
			}
			if !strings.Contains(core.Deref(sources.Calls.Reason), edgeReason) || !experimentSourceHasPublication(sources.Calls, publication) {
				t.Errorf("calls source = %s, want the known publication and edge warning", experimentJSON(t, sources.Calls))
			}
			if !slices.Contains(api.ExperimentNotesForTest(status, sums, nil, nil), edgeReason) {
				t.Error("the item notes omitted the edge-only session explanation")
			}
		})
	}
}

func TestExperimentExactCallSourceUsesOnlyMeasuredPublication(t *testing.T) {
	t.Parallel()
	from, to := experimentDay.Add(time.Nanosecond), experimentDay.Add(2*time.Hour)
	measuredAt, publishedAt := to.Add(time.Second), to.Add(2*time.Second)
	read := *api.NewExperimentReadingForTest(api.ExperimentReadingFieldsForTest{
		From: from, To: to, Exact: true, PagesRead: 1,
		ExactHoursAt: publishedAt.Add(time.Second), HeldHoursAt: publishedAt.Add(time.Second),
		Ties: []telemetry.ExperimentSessionTie{{
			Host: "h1", SessionID: "one", IssueKey: "SBX-1", WorkerRole: "worker", StartedAt: experimentDay, EndedAt: &to,
		}},
		ExactHours: []telemetry.ExperimentPublishedHours{{
			Host: "h1", SessionID: "one", IssueKey: "SBX-1", Hours: 2, ObservedHours: 1, PublishedAt: publishedAt,
		}},
		Sums: []telemetry.ExperimentSessionSum{{
			Host: "h1", SessionID: "one", IssueKey: "SBX-1", Hours: 2, EdgeHours: 1, ModelCalls: 1,
			PublishedAt: publishedAt, MeasuredPublishedAt: measuredAt,
		}},
	})
	sources := api.ExperimentSourceReadsForTest(core.TelemetryStatus{State: core.TelemetryConfigured}, read, api.ExperimentSumsOfForTest(read),
		api.ExperimentSourceReadForTest{}, api.ExperimentSourceReadForTest{}, api.ExperimentSourceReadForTest{}, to, *api.ExperimentReadingHeldHoursAtForTest(&read))
	if !experimentSourceHasPublication(sources.Sessions, publishedAt) || !experimentSourceHasPublication(sources.Calls, measuredAt) {
		t.Errorf("sources = %s, want session publication %s and call publication %s", experimentJSON(t, sources), publishedAt, measuredAt)
	}
}

func TestExperimentSourceObservationUsesTheEarliestReadOfEachSource(t *testing.T) {
	t.Parallel()
	to := experimentDay.Add(time.Hour)
	sessionAt, callAt := to.Add(-2*time.Second), to.Add(time.Second)
	read := *api.NewExperimentReadingForTest(api.ExperimentReadingFieldsForTest{From: experimentDay, To: to})
	api.ExperimentReadingAppendPagesForTest(&read, *api.NewExperimentReadingForTest(api.ExperimentReadingFieldsForTest{Exact: true, PagesRead: 1, ExactHoursAt: sessionAt, HeldHoursAt: to.Add(3 * time.Second)}))
	api.ExperimentReadingAppendPagesForTest(&read, *api.NewExperimentReadingForTest(api.ExperimentReadingFieldsForTest{Exact: true, PagesRead: 1, ExactHoursAt: to.Add(-time.Second), HeldHoursAt: callAt}))
	api.ExperimentReadingAppendPagesForTest(&read, *api.NewExperimentReadingForTest(api.ExperimentReadingFieldsForTest{Exact: true, WithheldPages: 1}))
	status := core.TelemetryStatus{State: core.TelemetryConfigured}
	sourcesOf := func(read api.ExperimentReadingForTest) api.ExperimentSourcesReadForTest {
		return api.ExperimentSourceReadsForTest(status, read, api.ExperimentSumsOfForTest(read),
			api.ExperimentSourceReadForTest{}, api.ExperimentSourceReadForTest{}, api.ExperimentSourceReadForTest{}, to, to.Add(time.Minute))
	}
	sources := sourcesOf(read)
	if sources.Sessions.ObservedAt == nil || !sources.Sessions.ObservedAt.Equal(sessionAt) ||
		sources.Calls.ObservedAt == nil || !sources.Calls.ObservedAt.Equal(callAt) {
		t.Errorf("sources = %s, want session observation %s and calls observation %s",
			experimentJSON(t, sources), sessionAt, callAt)
	}
	exactOnly := *api.NewExperimentReadingForTest(api.ExperimentReadingFieldsForTest{Exact: true, PagesRead: 1, ExactHoursAt: sessionAt})
	sources = sourcesOf(exactOnly)
	if sources.Sessions.ObservedAt == nil || !sources.Sessions.ObservedAt.Equal(sessionAt) || sources.Calls.ObservedAt != nil {
		t.Errorf("sources = %s, want session observation %s and a null observation for calls", experimentJSON(t, sources), sessionAt)
	}
	noHours := *api.NewExperimentReadingForTest(api.ExperimentReadingFieldsForTest{PagesRead: 1})
	sources = sourcesOf(noHours)
	if sources.Sessions.ObservedAt != nil || sources.Calls.ObservedAt != nil {
		t.Errorf("sources = %s, want null observations for both sources", experimentJSON(t, sources))
	}
}

func TestExperimentSourcesRetainErrorsFromPagesWithoutTies(t *testing.T) {
	t.Parallel()
	from, to := experimentDay, experimentDay.Add(time.Hour)
	publication := to.Add(time.Second)
	const bindingChanged = "the exact session hour and tie bindings changed during the read"
	const heldRefusal = "could not read the session hours: clickhouse answered 403 (exception 497)"
	healthy := *api.NewExperimentReadingForTest(api.ExperimentReadingFieldsForTest{
		From: from, To: to, Exact: true, PagesRead: 1,
		Ties: []telemetry.ExperimentSessionTie{{
			Host: "h1", SessionID: "upper", IssueKey: "SBX-1", StartedAt: from, EndedAt: &to,
		}},
		ExactHours: []telemetry.ExperimentPublishedHours{{
			Host: "h1", SessionID: "upper", IssueKey: "SBX-1", Hours: 1, PublishedAt: publication,
		}},
		Sums: []telemetry.ExperimentSessionSum{{
			Host: "h1", SessionID: "upper", IssueKey: "SBX-1", Hours: 1, ModelCalls: 1,
			PublishedAt: publication, MeasuredPublishedAt: publication,
		}},
	})
	for _, tc := range []struct {
		name                        string
		exact, exactFailed, withTie bool
		sessionsReason, callsReason string
	}{
		{name: "healthy empty page", exact: true},
		{name: "exact binding changed", exact: true, exactFailed: true, sessionsReason: bindingChanged, callsReason: bindingChanged},
		{name: "held refusal in exact mode", exact: true, callsReason: heldRefusal},
		{name: "held refusal with flag off", sessionsReason: heldRefusal, callsReason: heldRefusal},
		{name: "held refusal after admitting a tie", withTie: true, sessionsReason: heldRefusal, callsReason: heldRefusal},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			page := *api.NewExperimentReadingForTest(api.ExperimentReadingFieldsForTest{Exact: tc.exact, PagesRead: 1})
			wantSessions := 1
			if tc.withTie {
				(*api.ExperimentReadingTiesForTest(&page)) = []telemetry.ExperimentSessionTie{{
					Host: "h1", SessionID: "lower", IssueKey: "SBX-1", StartedAt: from, EndedAt: &to,
				}}
				wantSessions = 2
			}
			switch {
			case tc.exactFailed:
				api.ExperimentReadingFailExactHoursForTest(&page, fmt.Errorf("the exact session hour and tie bindings changed during the read"))
			case tc.callsReason != "":
				api.ExperimentReadingFailMeasurementsForTest(&page, fmt.Errorf("could not read the session hours: clickhouse answered 403 (exception 497)"), false)
			}
			healthy := healthy
			(*api.ExperimentReadingExactForTest(&healthy)) = tc.exact
			if !tc.exact {
				(*api.ExperimentReadingExactHoursForTest(&healthy)) = nil
			}
			read := *api.NewExperimentReadingForTest(api.ExperimentReadingFieldsForTest{From: from, To: to})
			api.ExperimentReadingAppendPagesForTest(&read, page)
			api.ExperimentReadingAppendPagesForTest(&read, healthy)
			sums := api.ExperimentSumsOfForTest(read)
			if *api.ExperimentGroupSessionsForTest(api.ExperimentSumsTotalForTest(sums)) != wantSessions {
				t.Fatalf("admitted sessions = %d, want %d", *api.ExperimentGroupSessionsForTest(api.ExperimentSumsTotalForTest(sums)), wantSessions)
			}
			if tc.withTie {
				_, cost, _ := api.ExperimentTotalsOfForTest(api.ExperimentSumsTotalForTest(sums), nil)
				if cost.USD != nil || core.Deref(cost.USDUnknown) != heldRefusal {
					t.Errorf("cost = %s, want null USD with the failed page's reason", experimentJSON(t, cost))
				}
			}
			sources := api.ExperimentSourceReadsForTest(core.TelemetryStatus{State: core.TelemetryConfigured}, read, sums,
				api.ExperimentSourceReadForTest{}, api.ExperimentSourceReadForTest{}, api.ExperimentSourceReadForTest{}, to, publication)
			if !experimentSourceHasPublication(sources.Sessions, publication) || core.Deref(sources.Sessions.Reason) != tc.sessionsReason ||
				!experimentSourceHasPublication(sources.Calls, publication) || core.Deref(sources.Calls.Reason) != tc.callsReason {
				t.Errorf("sources = %s, want both healthy publications with session reason %q and call reason %q",
					experimentJSON(t, sources), tc.sessionsReason, tc.callsReason)
			}
		})
	}
}

func TestExperimentExactMissingPublicationDoesNotUseALaterMeasurement(t *testing.T) {
	t.Parallel()
	from, to := experimentDay, experimentDay.Add(time.Hour)
	published := to.Add(time.Second)
	read := *api.NewExperimentReadingForTest(api.ExperimentReadingFieldsForTest{
		From: from, To: to, Exact: true, PagesRead: 1, ExactHoursAt: to.Add(-time.Second), HeldHoursAt: published,
		Ties: []telemetry.ExperimentSessionTie{{
			Host: "h1", SessionID: "one", IssueKey: "SBX-1", StartedAt: from, EndedAt: &to,
		}},
		Sums: []telemetry.ExperimentSessionSum{{
			Host: "h1", SessionID: "one", IssueKey: "SBX-1", Hours: 1, ModelCalls: 1,
			PublishedAt: published, MeasuredPublishedAt: published,
		}},
	})
	sources := api.ExperimentSourceReadsForTest(core.TelemetryStatus{State: core.TelemetryConfigured}, read, api.ExperimentSumsOfForTest(read),
		api.ExperimentSourceReadForTest{}, api.ExperimentSourceReadForTest{}, api.ExperimentSourceReadForTest{}, to, published)
	const missing = "1 of 1 sessions have no hour the store has published in the window"
	if !experimentSourceHasPublication(sources.Sessions, time.Time{}) || core.Deref(sources.Sessions.Reason) != missing ||
		!experimentSourceHasPublication(sources.Calls, published) || sources.Calls.Reason != nil {
		t.Errorf("sources = %s, want missing exact session publication and the held call publication", experimentJSON(t, sources))
	}
}

func TestExperimentExactSourceLagUsesItsOwnPublication(t *testing.T) {
	t.Parallel()
	from, to := experimentDay.Add(6*time.Minute), experimentDay.Add(7*time.Minute)
	partial := from.Add(30 * time.Second)
	const lag = "1 of 1 sessions were last published before the end of their work in the window, so their later work is in none of these numbers"
	const edgeOnly = "1 of 1 sessions have published hours but no row in the millisecond measurement window"
	const refused = "could not read the session hours: clickhouse answered 403 (exception 497)"
	for _, test := range []struct {
		name                      string
		exactAt, measuredAt       time.Time
		measurementError          *string
		sessionReason, callReason string
	}{
		{"held publication advances", partial, to, nil, lag, ""},
		{"held measurements lag", to, partial, nil, "", lag},
		{"published without measurements", partial, time.Time{}, nil, lag + "; source_precision", lag + "; " + edgeOnly},
		{"held read refused", partial, time.Time{}, new(refused), lag, refused},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			read := *api.NewExperimentReadingForTest(api.ExperimentReadingFieldsForTest{
				From: from, To: to, Exact: true, PagesRead: 1, ExactHoursAt: to.Add(time.Second), HeldHoursAt: to.Add(time.Second),
				Ties: []telemetry.ExperimentSessionTie{{
					Host: "h1", SessionID: "one", IssueKey: "SBX-1", StartedAt: from, EndedAt: &to,
				}},
				ExactHours: []telemetry.ExperimentPublishedHours{{
					Host: "h1", SessionID: "one", IssueKey: "SBX-1", Hours: 1, PublishedAt: test.exactAt,
				}},
				MeasurementErrors: map[api.ExperimentSessionKeyForTest]api.ExperimentMeasurementErrorForTest{
					*api.NewExperimentSessionKeyForTest(api.ExperimentSessionKeyFieldsForTest{Host: "h1", ID: "one"}): *api.NewExperimentMeasurementErrorForTest(api.ExperimentMeasurementErrorFieldsForTest{Hours: test.measurementError}),
				},
			})
			if !test.measuredAt.IsZero() {
				(*api.ExperimentReadingSumsForTest(&read)) = []telemetry.ExperimentSessionSum{{
					Host: "h1", SessionID: "one", IssueKey: "SBX-1", Hours: 1, FirstHour: experimentDay, ModelCalls: 1,
					PublishedAt: test.measuredAt, MeasuredPublishedAt: test.measuredAt,
				}}
			}
			sources := api.ExperimentSourceReadsForTest(core.TelemetryStatus{State: core.TelemetryConfigured}, read, api.ExperimentSumsOfForTest(read),
				api.ExperimentSourceReadForTest{}, api.ExperimentSourceReadForTest{}, api.ExperimentSourceReadForTest{}, to, *api.ExperimentReadingHeldHoursAtForTest(&read))
			if !experimentSourceHasPublication(sources.Sessions, test.exactAt) || core.Deref(sources.Sessions.Reason) != test.sessionReason ||
				!experimentSourceHasPublication(sources.Calls, test.measuredAt) || core.Deref(sources.Calls.Reason) != test.callReason {
				t.Errorf("sources = %s, want session publication %v with %q and call publication %v with %q",
					experimentJSON(t, sources), test.exactAt, test.sessionReason, test.measuredAt, test.callReason)
			}
		})
	}
}

func TestExperimentExactPriceExplainsMissingMeasurements(t *testing.T) {
	t.Parallel()
	from, to := experimentDay.Add(6*time.Minute+time.Nanosecond), experimentDay.Add(7*time.Minute)
	const edgeOnly = "1 of 1 sessions have no known cost (1 with published hours but no row in the millisecond measurement window), so the cost is unknown, not lower"
	const missing = "1 of 1 sessions have no known cost (1 with no hour in the window), so the cost is unknown, not lower"
	const edgeCalls = "1 of 1 sessions have published hours but no row in the millisecond measurement window"
	const missingCalls = "1 of 1 sessions have no hour row in the window, so their call counts are unknown"
	for _, test := range []struct {
		name         string
		hours        []telemetry.ExperimentPublishedHours
		sums         []telemetry.ExperimentSessionSum
		price, calls string
	}{
		{"identity only", []telemetry.ExperimentPublishedHours{{
			Host: "h1", SessionID: "one", IssueKey: "SBX-1", Hours: 1, PublishedAt: experimentDay.Add(5 * time.Minute),
		}}, nil, edgeOnly, edgeCalls},
		{"no identity", nil, nil, missing, missingCalls},
		{"rounded held edge outside exact scope", nil, []telemetry.ExperimentSessionSum{{
			Host: "h1", SessionID: "one", IssueKey: "SBX-1", Hours: 1, EdgeHours: 1, PublishedAt: experimentDay.Add(5 * time.Minute),
		}}, missing, missingCalls},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			read := *api.NewExperimentReadingForTest(api.ExperimentReadingFieldsForTest{
				From: from, To: to, Exact: true, PagesRead: 1, ExactHours: test.hours, Sums: test.sums,
				Ties: []telemetry.ExperimentSessionTie{{
					Host: "h1", SessionID: "one", IssueKey: "SBX-1", StartedAt: experimentDay, EndedAt: &to,
				}},
			})
			_, cost, _ := api.ExperimentTotalsOfForTest(api.ExperimentSumsTotalForTest(api.ExperimentSumsOfForTest(read)), nil)
			if cost.USD != nil || core.Deref(cost.USDUnknown) != test.price ||
				cost.ModelCalls != nil || cost.Unpriced != nil || core.Deref(cost.CallsUnknown) != test.calls {
				t.Errorf("cost = %s, want null USD with %q and null call counts with %q", experimentJSON(t, cost), test.price, test.calls)
			}
		})
	}
}

func experimentSourceHasPublication(source api.ExperimentSourceReadForTest, published time.Time) bool {
	if published.IsZero() {
		return source.Version == nil && source.PublishedAt == nil
	}
	at, err := time.Parse(time.RFC3339Nano, core.Deref(source.Version))
	return err == nil && at.Equal(published) && source.PublishedAt != nil && source.PublishedAt.Equal(published)
}

func requireSources(t *testing.T, answer experimentAnswer, published time.Time, behind bool) {
	t.Helper()
	sources := answer.Sources
	for _, source := range []api.ExperimentSourceReadForTest{sources.Sessions, sources.Calls} {
		if !experimentSourceHasPublication(source, published) || source.ObservedAt == nil || (source.Reason != nil) != behind {
			t.Errorf("session-hour source = %s, want a read time, publication %v and a reason present %t",
				experimentJSON(t, source), published, behind)
		}
	}
	if grades := sources.Grades; grades.ObservedAt == nil || grades.Version != nil || grades.PublishedAt != nil ||
		core.Deref(grades.Reason) != "the scoped grade read lists no measure of the experiment in the window: the experiment's saved attempt, its registration, its attribution or its listing is missing, so its grades are unknown, not none" {
		t.Errorf("the grades' source = %s, want a read time and no version or published_at beside the reason that the grade read lists no measure",
			experimentJSON(t, grades))
	}
	if record := sources.Record; record.ObservedAt != nil || record.Version != nil || record.PublishedAt != nil ||
		core.Deref(record.Reason) != api.ExperimentRecordNotConfiguredForTest {
		t.Errorf("the record's source = %s, want no read time beside the reason that Dispatch's MLflow access is not configured", experimentJSON(t, record))
	}
}

func storeUnknownsFixture(t *testing.T, rig *experimentRig) {
	t.Helper()
	priced := experimentIssue(t, rig.handler, "SBX", "experiment:unknowns", "experiment:priced")
	toolsOnly := experimentIssue(t, rig.handler, "SBX", "experiment:unknowns")
	reviewed := experimentIssue(t, rig.handler, "SBX", "experiment:unknowns")
	unbuilt := experimentIssue(t, rig.handler, "SBX", "experiment:unbuilt")
	before := experimentIssue(t, rig.handler, "SBX", "experiment:before")
	unpriced := experimentIssue(t, rig.handler, "SBX", "experiment:unpriced")
	early := experimentTie(before, "h4", "b1", "tester")
	early.StartedAt = experimentDay.Add(-time.Hour)
	early.Periods = []experimenttest.Period{{FromMS: early.StartedAt.UnixMilli(), ToMS: early.EndedAt.UnixMilli()}}
	experimenttest.WriteTies(t, rig.events,
		experimentTie(priced, "h1", "p1", "implementer"),
		experimentTie(toolsOnly, "h1", "t1", "tester"),
		experimentTie(reviewed, "h2", "e1", "reviewer"),
		experimentTie(reviewed, "h2", "u1", "architect"),
		experimentTie(unbuilt, "h3", "n1", "architect"),
		early,
		experimentTie(unpriced, "h5", "q1", "implementer"),
		experimentTie(unpriced, "h5", "q2", "implementer"),
	)
	experimenttest.WriteHours(t, rig.events,
		experimentHour("h1", "p1", 1, experimentHourShape{
			states: []experimenttest.StateTime{{State: "model", MS: 1000}},
			tools:  []experimenttest.ToolTime{{Class: "bash", MS: 100, Starts: 1}}, usd: new(0.4), calls: 2,
		}),
		experimentHour("h1", "t1", 2, experimentHourShape{
			states: []experimenttest.StateTime{{State: "tool_work", MS: 300}},
			tools:  []experimenttest.ToolTime{{Class: "bash", MS: 300, Starts: 2}},
		}),
		experimentHour("h2", "e1", 3, experimentHourShape{usd: new(0.2), calls: 1}),
		experimentHour("h2", "u1", 4, experimentHourShape{
			states: []experimenttest.StateTime{{State: "model", MS: 500}, {State: "teleporting", MS: 250}}, usd: new(0.3), calls: 2,
		}),
		experimentHour("h4", "b1", -1, experimentHourShape{
			states: []experimenttest.StateTime{{State: "model", MS: 900}}, usd: new(0.5), calls: 1,
		}),
		experimentHour("h4", "b1", 0, experimentHourShape{
			states: []experimenttest.StateTime{{State: "tool_work", MS: 600}},
			tools:  []experimenttest.ToolTime{{Class: "bash", MS: 600, Starts: 3}},
		}),
		experimentHour("h5", "q1", 5, experimentHourShape{
			states: []experimenttest.StateTime{{State: "model", MS: 800}}, usd: new(0.4), calls: 2,
		}),
		experimentHour("h5", "q2", 6, experimentHourShape{
			states: []experimenttest.StateTime{{State: "model", MS: 700}}, calls: 3, unpriced: 3,
		}),
	)
}

// An unknown is null beside a reason and never zero. The control is the label whose one session
// is priced and measured: its cost and its split are numbers, so the nulls of the next read are
// the other sessions' doing. A session with tool calls and no model call makes the experiment's
// cost and its role's cost unknown, not lower, while one whose model call came in the hour before
// the window keeps its cost known. A role whose hours carry no state list reads every part of its
// split null, and so does the total it is part of, for an hour with an empty state list is no
// measured split. A state name the grouping does not know lands in unknown and in no other part, so
// the architect's work is its 500 ms of model time and not 750. A session with a tie and no hour
// reads its open time, its split and its cost unknown, with a note. An hour whose every model call
// is unpriced, with priced_pusd null, makes its session's cost and every total over it unknown, never
// a known 0 and never the priced sessions' cost alone. The parts no fact of the store measures are
// named, never numbered.
//
//nolint:paralleltest // it starts the event store (telemetrytest.Start), which on the servers the environment names drops the store another test of them holds, and otherwise starts a ClickHouse.
func TestAnExperimentNumberTheStoreCannotGiveIsNullAndNeverZero(t *testing.T) {
	rig := newExperimentRig(t, "SBX", "HOST", "BIND")
	storeUnknownsFixture(t, rig)

	control, controlRaw := experimentRead(t, rig.handler, "alice", "SBX", "experiment:priced", experimentDayWindow())
	requireConfigured(t, "the priced label's read", control.Telemetry)
	if experimentN(control.Total.Sessions) != 1 || usdText(control.Cost.USD) != "0.4" || control.Cost.USDUnknown != nil || experimentN(control.Cost.Uncosted) != 0 {
		t.Fatalf("control: the priced label's cost = %s (%v), %d sessions, %d uncosted; want 0.4 of one priced session",
			usdText(control.Cost.USD), control.Cost.USDUnknown, experimentN(control.Total.Sessions), experimentN(control.Cost.Uncosted))
	}
	controlWire := experimentWireAs[experimentWire](t, controlRaw)
	requireExperimentParts(t, "control: the priced label's total", experimentWireAs[experimentWire](t, controlWire["total"]),
		map[string]uint64{"work": 1000}, "")

	answer, raw := experimentRead(t, rig.handler, "alice", "SBX", "experiment:unknowns", experimentDayWindow())
	requireConfigured(t, "the experiment's read", answer.Telemetry)
	if experimentN(answer.Total.Sessions) != 4 {
		t.Fatalf("UNKNOWN: the read answered %d sessions, want the fixture's 4: it cannot say what is unknown", experimentN(answer.Total.Sessions))
	}
	if answer.Cost.USD != nil || answer.Cost.USDUnknown == nil || experimentN(answer.Cost.Uncosted) != 1 || experimentN(answer.Cost.ModelCalls) != 5 {
		t.Errorf("cost = %s (%v), %d uncosted, %d calls; want null beside its reason, one uncosted, 5 calls",
			usdText(answer.Cost.USD), answer.Cost.USDUnknown, experimentN(answer.Cost.Uncosted), experimentN(answer.Cost.ModelCalls))
	}
	if tester := experimentRoleOf(t, answer, "tester"); tester.USD != nil || tester.USDUnknown == nil {
		t.Errorf("the tester's cost = %s (%v), want null beside its reason", usdText(tester.USD), tester.USDUnknown)
	}
	wire := experimentWireAs[experimentWire](t, raw)
	roles := experimentWireAs[[]experimentWire](t, wire["roles"])
	requireExperimentParts(t, "reviewer", experimentWireRow(t, roles, "role", "reviewer"), nil,
		"1 of 1 hours carry an empty state list, which is no measured split, so the time split is unknown, not lower")
	requireExperimentFields(t, "reviewer", experimentWireRow(t, roles, "role", "reviewer"), map[string]string{
		"model_calls": "1", "unpriced": "0", "calls_unknown": "null",
	})
	if reviewer := experimentRoleOf(t, answer, "reviewer"); usdText(reviewer.USD) != "0.2" {
		t.Errorf("the reviewer's cost = %s, want 0.2: an hour with no state list still has its priced calls", usdText(reviewer.USD))
	}
	requireExperimentParts(t, "architect", experimentWireRow(t, roles, "role", "architect"), map[string]uint64{"work": 500, "unknown": 250}, "")
	if architect := experimentRoleOf(t, answer, "architect"); !maps.Equal(architect.States, map[string]api.ExperimentDurationForTest{"model": "500", "teleporting": "250"}) {
		t.Errorf("the architect's states = %v, want model=500 and teleporting=250", architect.States)
	}
	requireExperimentParts(t, "total", experimentWireAs[experimentWire](t, wire["total"]), nil,
		"1 of 4 hours carry an empty state list, which is no measured split, so the time split is unknown, not lower")

	unbuilt, unbuiltRaw := experimentRead(t, rig.handler, "alice", "SBX", "experiment:unbuilt", experimentDayWindow())
	unbuiltWire := experimentWireAs[experimentWire](t, unbuiltRaw)
	unbuiltTotal := experimentWireAs[experimentWire](t, unbuiltWire["total"])
	requireExperimentFields(t, "unbuilt.total", unbuiltTotal, map[string]string{"sessions": "1", "hours": "null", "open_ms": "null"})
	requireExperimentReason(t, "unbuilt.total", unbuiltTotal, "open_ms_unknown", "no hour row")
	unbuiltCost := experimentWireAs[experimentWire](t, unbuiltWire["cost"])
	requireExperimentFields(t, "unbuilt.cost", unbuiltCost, map[string]string{"usd": "null", "model_calls": "null", "unpriced": "null", "uncosted": "null"})
	requireExperimentReason(t, "unbuilt.cost", unbuiltCost, "calls_unknown", "hour")
	requireExperimentParts(t, "unbuilt.total", unbuiltTotal, nil,
		"1 of 1 sessions have no hour row in the window, so the time split is unknown, not lower")
	requireConfigured(t, "the unbuilt label's read", unbuilt.Telemetry)
	if !slices.ContainsFunc(unbuilt.Notes, func(note string) bool { return strings.Contains(note, "no hour in the window") }) {
		t.Errorf("notes = %q, want one naming the session with no hour", unbuilt.Notes)
	}
	requireSources(t, unbuilt, time.Time{}, true)

	early, _ := experimentRead(t, rig.handler, "alice", "SBX", "experiment:before", experimentDayWindow())
	requireConfigured(t, "the label of the session called before the window", early.Telemetry)
	if experimentN(early.Total.Sessions) != 1 || early.Cost.USD == nil || early.Cost.USDUnknown != nil || experimentN(early.Cost.Uncosted) != 0 || experimentN(early.Cost.ModelCalls) != 0 {
		t.Errorf("a session with tool calls in the window and its model call in the hour before reads cost %s (%v), %d uncosted, %d calls; "+
			"want a known cost of the window's no calls", usdText(early.Cost.USD), early.Cost.USDUnknown, experimentN(early.Cost.Uncosted), experimentN(early.Cost.ModelCalls))
	}
	if answer.Cost.USDUnknown == nil || !strings.Contains(*answer.Cost.USDUnknown, "the hour before") {
		t.Errorf("control: the tool-only session's reason %v names no hour before the window, so the known cost above may not be its doing", answer.Cost.USDUnknown)
	}

	partly, _ := experimentRead(t, rig.handler, "alice", "SBX", "experiment:unpriced", experimentDayWindow())
	requireConfigured(t, "the label with an hour whose every call is unpriced", partly.Telemetry)
	if experimentN(partly.Total.Sessions) != 2 || experimentN(partly.Cost.ModelCalls) != 5 || experimentN(partly.Cost.Unpriced) != 3 {
		t.Fatalf("UNKNOWN: the unpriced label reads %d sessions, %d calls and %d unpriced, want the fixture's 2, 5 and 3", experimentN(partly.Total.Sessions),
			experimentN(partly.Cost.ModelCalls), experimentN(partly.Cost.Unpriced))
	}
	if partly.Cost.USD != nil || experimentN(partly.Cost.Uncosted) != 1 || partly.Cost.USDUnknown == nil || !strings.Contains(*partly.Cost.USDUnknown, "no price") {
		t.Errorf("a priced session beside one whose hour has every call unpriced (priced_pusd null) reads cost %s (%v), %d uncosted; "+
			"want null beside a reason naming the unpriced call, one uncosted, and never the priced session's 0.4 or a known 0",
			usdText(partly.Cost.USD), partly.Cost.USDUnknown, experimentN(partly.Cost.Uncosted))
	}
	if implementer := experimentRoleOf(t, partly, "implementer"); implementer.USD != nil || implementer.USDUnknown == nil {
		t.Errorf("the implementers' cost = %s (%v), want null beside its reason", usdText(implementer.USD), implementer.USDUnknown)
	}

	t.Run("publication and hosts", func(t *testing.T) {
		checkMountedExperimentPublication(t, rig)
	})
	t.Run("other issue binding warning", func(t *testing.T) {
		checkExperimentOtherIssueBindingFailure(t, rig)
	})
}

func checkMountedExperimentPublication(t *testing.T, rig *experimentRig) {
	t.Helper()
	const project = "HOST"
	empty := experimentIssue(t, rig.handler, project, "experiment:empty-hours")
	unbuilt := experimentIssue(t, rig.handler, project, "experiment:unbuilt")
	mixed := experimentIssue(t, rig.handler, project, "experiment:mixed-hours")
	zero := experimentIssue(t, rig.handler, project, "experiment:fresh-zero")
	missingHost := experimentIssue(t, rig.handler, project, "experiment:missing-host")
	other := experimentIssue(t, rig.handler, project, "area")
	keys := []string{empty, unbuilt, mixed, zero, missingHost, other}
	early := experimentTie(other, "h-selected", "other-early", "tester")
	early.StartedAt = experimentDay.Add(-time.Hour)
	early.Periods = []experimenttest.Period{{FromMS: early.StartedAt.UnixMilli(), ToMS: early.EndedAt.UnixMilli()}}
	experimenttest.WriteTies(t, rig.events,
		experimentTie(unbuilt, "h-selected", "awaiting-hour", "architect"),
		experimentTie(mixed, "h-mixed", "mixed-built", "implementer"),
		experimentTie(mixed, "h-mixed", "mixed-unbuilt", "implementer"),
		experimentTie(mixed, "h-mixed", "mixed-independent", "reviewer"),
		experimentTie(zero, "h-zero", "fresh-zero", "tester"),
		experimentTie(missingHost, "", "absent-host", "architect"),
		experimentTie(missingHost, "h-present", "present-host", "architect"),
		experimentTie(other, "h-selected", "other-built", "reviewer"),
		early,
	)
	experimenttest.WriteHours(t, rig.events,
		experimentHour("h-mixed", "mixed-built", 2, experimentHourShape{
			states: []experimenttest.StateTime{{State: "model", MS: 400}}, usd: new(0.375), calls: 7, unpriced: 2,
		}),
		experimentHour("h-mixed", "mixed-independent", 3, experimentHourShape{
			states: []experimenttest.StateTime{{State: "model", MS: 600}}, usd: new(0.25), calls: 3,
		}),
		experimentHour("h-zero", "fresh-zero", 4, experimentHourShape{
			states: []experimenttest.StateTime{{State: "parked", MS: 250}}, usd: new(0.0), calls: 0,
		}),
		experimentHour("", "absent-host", 4, experimentHourShape{usd: new(0.125), calls: 1}),
		experimentHour("h-present", "present-host", 4, experimentHourShape{usd: new(0.25), calls: 2}),
		experimentHour("h-selected", "other-built", 4, experimentHourShape{
			states: []experimenttest.StateTime{{State: "model", MS: 100}},
			tools:  []experimenttest.ToolTime{{Class: "bash", MS: 41, Starts: 1}}, usd: new(0.125), calls: 1,
		}),
		experimentHour("h-selected", "other-early", -1, experimentHourShape{usd: new(0.75), calls: 1}),
		experimentHour("h-selected", "other-early", 0, experimentHourShape{
			states: []experimenttest.StateTime{{State: "tool_work", MS: 32}},
			tools:  []experimenttest.ToolTime{{Class: "bash", MS: 32, Starts: 1}},
		}),
	)
	segment := experimentSegment("empty-hours", "c-throughput", 4010, "example/empty-hours")
	experimenttest.WriteLaunch(t, rig.events, project, "empty-hours", segment.RunKey)
	experimenttest.WriteMergeCoverage(t, rig.events, experimentCovered(segment, "v-empty-hours"))
	experimenttest.WriteMergeRows(t, rig.events,
		experimentProofMerge(segment, "v-empty-hours", "coverage-proof", 742, experimentDay.Add(10*time.Hour), 1, 0))
	experimenttest.WriteGradeCoverage(t, rig.events,
		experimentStoredListing(segment.RunKey, "c-throughput", experimentDay.Add(-7*24*time.Hour), experimentDay),
		experimentStoredListing(segment.RunKey, "c-throughput", experimentDay, experimentDay.Add(24*time.Hour)))
	grade := experimentGradeStored(segment.RunKey, "c-throughput", "available-grade", "main", experimentDay.Add(time.Hour), 12, 6)
	grade.Evidence = map[string]string{"build": "ok", "collector": "ok"}
	experimenttest.WriteGradeRows(t, rig.events, grade)

	read := func(t *testing.T, label string) (experimentWire, []experimentSent) {
		t.Helper()
		query := experimentDayWindow()
		if label != "" {
			query.Set("include", "sessions")
		}
		before := len(rig.proxy.statements())
		response := apitest.DispatchRequest(t, rig.handler, http.MethodGet, experimentTarget(project, label, query), nil, "alice")
		apitest.WantStatus(t, "read "+label, response, http.StatusOK)
		if label == "" {
			return apitest.DecodeBody[experimentWire](t, response), rig.proxy.statements()[before:]
		}
		return experimentItemAs[experimentWire](t, response), rig.proxy.statements()[before:]
	}
	unknownCalls := map[string]string{"model_calls": "null", "unpriced": "null"}
	unknownCost := map[string]string{"model_calls": "null", "unpriced": "null", "uncosted": "null", "usd": "null"}

	t.Run("no ties", func(t *testing.T) {
		wire, sent := read(t, "experiment:empty-hours")
		total := experimentWireAs[experimentWire](t, wire["total"])
		cost := experimentWireAs[experimentWire](t, wire["cost"])
		others := experimentWireAs[experimentWire](t, wire["others"])
		requireExperimentFields(t, "item", wire, map[string]string{"roles": "[]", "sessions": "[]", "record": "null"})
		requireExperimentFields(t, "issues", experimentWireAs[experimentWire](t, wire["issues"]), map[string]string{"count": "1"})
		requireExperimentFields(t, "pages", experimentWireAs[experimentWire](t, wire["pages"]), map[string]string{
			"read": "1", "session_ids": `[""]`,
		})
		requireExperimentFields(t, "total", total, map[string]string{
			"sessions": "0", "sessions_unknown": "null", "hours": "0", "hours_unknown": "null", "open_ms": "null", "unmeasured": "0",
		})
		requireExperimentFields(t, "cost", cost, unknownCost)
		requireExperimentFields(t, "others", others, map[string]string{"hosts": "[]", "sessions": "null", "usd": "null", "tools": "[]"})
		requireExperimentReason(t, "cost", cost, "calls_unknown", "session")
		requireExperimentReason(t, "cost", cost, "usd_unknown", "session")
		requireExperimentReason(t, "others", others, "sessions_unknown", "host")
		requireExperimentReason(t, "others", others, "usd_unknown", "host")
		requireExperimentReason(t, "others", others, "tools_unknown", "host")

		sources := experimentWireAs[experimentWire](t, wire["sources"])
		for _, name := range []string{"sessions", "calls"} {
			source := experimentWireAs[experimentWire](t, sources[name])
			requireExperimentFields(t, "sources."+name, source, map[string]string{
				"version": "null", "published_at": "null",
				"reason": `"no tied sessions were read, so there is no session-hour publication for the window"`,
			})
		}
		requireExperimentReason(t, "sources.record", experimentWireAs[experimentWire](t, sources["record"]), "reason", "MLflow access is not configured")
		requireExperimentFields(t, "delivered", experimentWireAs[experimentWire](t, wire["delivered"]), map[string]string{
			"merges": "1", "proofs": "1", "unknown": "0", "reason": "null",
		})
		requireExperimentFields(t, "per_proof", experimentWireAs[experimentWire](t, wire["per_proof"]), map[string]string{
			"proofs": "1", "work_ms": "null", "usd": "null",
		})
		grades := experimentWireAs[experimentWire](t, wire["grades"])
		measures := experimentWireAs[[]experimentWire](t, grades["measures"])
		measure := experimentWireRow(t, measures, "measure", "c-throughput")
		runs := experimentWireAs[[]experimentWire](t, measure["runs"])
		requireExperimentFields(t, "grade", experimentWireRow(t, runs, "run_id", "available-grade"),
			map[string]string{"state": `"graded"`, "build_functions": "12", "points": "6"})
		requireExperimentFields(t, "telemetry", experimentWireAs[experimentWire](t, wire["telemetry"]), map[string]string{"state": `"configured"`})
		checkExperimentHostScope(t, sent, []string{empty}, nil, "", false)
	})

	t.Run("no ties with unproved membership", func(t *testing.T) {
		end := experimentDay.Add(24 * time.Hour)
		missing := []struct {
			name     string
			coverage core.ExperimentMembershipCoverage
		}{
			{"membership", core.ExperimentMembershipCoverage{Experiment: end}},
			{"experiment", core.ExperimentMembershipCoverage{Memberships: end}},
		}
		const reason = `"the store does not yet show whether its records of which sessions belong to the experiment are complete, so a sum over its sessions could leave some out"`
		for _, fixture := range missing {
			t.Run(fixture.name, func(t *testing.T) {
				handler, _, _ := ExperimentTestServer.Mount(t, ExperimentTestServerOptions{
					Store: rig.database, Telemetry: rig.deps.Telemetry, Membership: fixture.coverage,
				})
				query := experimentDayWindow()
				query.Set("include", "sessions")
				_, raw := experimentRead(t, handler, "alice", project, "experiment:empty-hours", query)
				wire := experimentWireAs[experimentWire](t, raw)
				requireExperimentFields(t, "total", experimentWireAs[experimentWire](t, wire["total"]), map[string]string{
					"sessions": "null", "sessions_unknown": reason, "hours": "null", "hours_unknown": reason, "unmeasured": "null",
				})
				requireExperimentFields(t, "pages", experimentWireAs[experimentWire](t, wire["pages"]), map[string]string{
					"read": "1", "session_ids": `[""]`,
				})
				requireExperimentFields(t, "delivered", experimentWireAs[experimentWire](t, wire["delivered"]), map[string]string{
					"merges": "1", "proofs": "1", "unknown": "0", "reason": "null",
				})
			})
		}
	})

	t.Run("no ties with refused hours", func(t *testing.T) {
		grant := rig.events.Client(telemetrytest.Schema)
		if err := grant.Exec(t.Context(), "REVOKE ON CLUSTER events SELECT ON "+experimenttest.HoursView+" FROM "+telemetry.RoleDispatchReader); err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := grant.Exec(t.Context(), "GRANT ON CLUSTER events SELECT ON "+experimenttest.HoursView+" TO "+telemetry.RoleDispatchReader); err != nil {
				t.Errorf("restore the hours view grant: %v", err)
			}
		}()
		unproved, _, _ := ExperimentTestServer.Mount(t, ExperimentTestServerOptions{
			Store: rig.database, Telemetry: rig.deps.Telemetry,
			Membership: core.ExperimentMembershipCoverage{Experiment: experimentDay.Add(24 * time.Hour)},
		})
		for _, fixture := range []struct {
			name    string
			handler http.Handler
		}{
			{"proved", rig.handler},
			{"unproved", unproved},
		} {
			t.Run(fixture.name, func(t *testing.T) {
				before := len(rig.proxy.statements())
				query := experimentDayWindow()
				query.Set("include", "sessions")
				_, raw := experimentRead(t, fixture.handler, "alice", project, "experiment:empty-hours", query)
				var tiesRead, hoursRefused bool
				for _, sent := range rig.proxy.statements()[before:] {
					switch experimentStatementKind(sent) {
					case "ties":
						tiesRead = tiesRead || sent.status == http.StatusOK && experimentNamesKey(sent.params, empty)
					case "hours":
						hoursRefused = hoursRefused || tiesRead && sent.status == http.StatusForbidden &&
							sent.exception == "497" && experimentNamesKey(sent.params, empty)
					}
				}
				if !hoursRefused {
					t.Fatal("the Store did not refuse the hours read after admitting the empty ties page")
				}
				wire := experimentWireAs[experimentWire](t, raw)
				requireExperimentFields(t, "total", experimentWireAs[experimentWire](t, wire["total"]), map[string]string{
					"sessions": "null", "hours": "null", "unmeasured": "null",
					"hours_unknown": `"could not read the session hours: clickhouse answered 403 (exception 497)"`,
				})
				requireExperimentFields(t, "pages", experimentWireAs[experimentWire](t, wire["pages"]), map[string]string{
					"read": "1", "session_ids": `[""]`,
				})
				requireExperimentFields(t, "delivered", experimentWireAs[experimentWire](t, wire["delivered"]), map[string]string{
					"merges": "1", "proofs": "1", "unknown": "0", "reason": "null",
				})
			})
		}
	})

	t.Run("unbuilt tie and other issues", func(t *testing.T) {
		wantOthers := map[string]string{
			"hosts": `["h-selected"]`, "sessions": "2", "sessions_unknown": "null",
			"usd": "0.125", "usd_unknown": "null", "tools_unknown": "null",
			"tools": `[{"class":"bash","ms":73,"work_ms":null,"starts":2}]`,
		}
		for _, withDistractor := range []bool{false, true} {
			if withDistractor {
				experimenttest.WriteTies(t, rig.events, experimentTie(other, "h-distractor", "other-distractor", "reviewer"))
				experimenttest.WriteHours(t, rig.events, experimentHour("h-distractor", "other-distractor", 4, experimentHourShape{
					tools: []experimenttest.ToolTime{{Class: "edit", MS: 900, Starts: 9}}, usd: new(9.0), calls: 9,
				}))
			}
			wire, sent := read(t, "experiment:unbuilt")
			total := experimentWireAs[experimentWire](t, wire["total"])
			cost := experimentWireAs[experimentWire](t, wire["cost"])
			requireExperimentFields(t, "total", total, map[string]string{"sessions": "1", "sessions_unknown": "null", "hours": "null", "open_ms": "null"})
			requireExperimentReason(t, "total", total, "hours_unknown", "hour")
			requireExperimentFields(t, "cost", cost, unknownCost)
			requireExperimentReason(t, "cost", cost, "calls_unknown", "hour")
			roles := experimentWireAs[[]experimentWire](t, wire["roles"])
			role := experimentWireRow(t, roles, "role", "architect")
			requireExperimentFields(t, "role", role, map[string]string{"sessions": "1"})
			for _, check := range []struct {
				where string
				row   experimentWire
			}{
				{"role", role},
				{"session", experimentWireRow(t, experimentWireAs[[]experimentWire](t, wire["sessions"]), "session_id", "awaiting-hour")},
				{"top", experimentWireRow(t, experimentWireAs[[]experimentWire](t, role["top"]), "session_id", "awaiting-hour")},
			} {
				requireExperimentFields(t, check.where, check.row, map[string]string{
					"hours": "null", "hours_unknown": `"1 of 1 sessions have no hour row in the window, which is unknown and not idle time"`,
				})
				requireExperimentFields(t, check.where, check.row, unknownCalls)
				requireExperimentReason(t, check.where, check.row, "calls_unknown", "hour")
			}

			others := experimentWireAs[experimentWire](t, wire["others"])
			requireExperimentFields(t, fmt.Sprintf("others with distractor=%t", withDistractor), others, wantOthers)
			excluded := slices.DeleteFunc(slices.Clone(keys), func(key string) bool { return key == unbuilt })
			checkExperimentHostScope(t, sent, []string{unbuilt}, excluded, "h-selected", true)
		}
		t.Run("legacy views ignore host_filter", func(t *testing.T) {
			experimenttest.UseLegacyViews(t, rig.events)
			defer experimenttest.Create(t, rig.events)
			wire, sent := read(t, "experiment:unbuilt")
			others := experimentWireAs[experimentWire](t, wire["others"])
			requireExperimentFields(t, "others with legacy views and a distractor", others, wantOthers)
			excluded := slices.DeleteFunc(slices.Clone(keys), func(key string) bool { return key == unbuilt })
			checkExperimentHostScope(t, sent, []string{unbuilt}, excluded, "h-selected", true)
		})
	})

	t.Run("mixed publication", func(t *testing.T) {
		wire, _ := read(t, "experiment:mixed-hours")
		total := experimentWireAs[experimentWire](t, wire["total"])
		cost := experimentWireAs[experimentWire](t, wire["cost"])
		requireExperimentFields(t, "total", total, map[string]string{"sessions": "3", "sessions_unknown": "null", "open_ms": "null"})
		requireExperimentFields(t, "cost", cost, unknownCost)
		requireExperimentReason(t, "cost", cost, "calls_unknown", "hour")
		roles := experimentWireAs[[]experimentWire](t, wire["roles"])
		implementer := experimentWireRow(t, roles, "role", "implementer")
		reviewer := experimentWireRow(t, roles, "role", "reviewer")
		requireExperimentFields(t, "implementer", implementer, map[string]string{
			"sessions": "2", "model_calls": "null", "unpriced": "null", "hours": "null",
			"hours_unknown": `"1 of 2 sessions have no hour row in the window, which is unknown and not idle time"`,
		})
		requireExperimentReason(t, "implementer", implementer, "calls_unknown", "hour")
		requireExperimentFields(t, "reviewer", reviewer, map[string]string{
			"sessions": "1", "model_calls": "3", "unpriced": "0", "calls_unknown": "null", "usd": "0.25", "hours": "1", "hours_unknown": "null",
		})
		sessions := experimentWireAs[[]experimentWire](t, wire["sessions"])
		for _, check := range []struct {
			where string
			rows  []experimentWire
		}{
			{"sessions", sessions},
			{"implementer.top", experimentWireAs[[]experimentWire](t, implementer["top"])},
		} {
			built := experimentWireRow(t, check.rows, "session_id", "mixed-built")
			unbuilt := experimentWireRow(t, check.rows, "session_id", "mixed-unbuilt")
			requireExperimentFields(t, check.where+".mixed-built", built, map[string]string{
				"hours": "1", "hours_unknown": "null", "model_calls": "7", "unpriced": "2", "calls_unknown": "null",
			})
			requireExperimentFields(t, check.where+".mixed-unbuilt", unbuilt, map[string]string{
				"hours": "null", "hours_unknown": `"1 of 1 sessions have no hour row in the window, which is unknown and not idle time"`,
			})
			requireExperimentFields(t, check.where+".mixed-unbuilt", unbuilt, unknownCalls)
			requireExperimentReason(t, check.where+".mixed-unbuilt", unbuilt, "calls_unknown", "hour")
		}
		for _, row := range []experimentWire{
			experimentWireRow(t, sessions, "session_id", "mixed-independent"),
			experimentWireRow(t, experimentWireAs[[]experimentWire](t, reviewer["top"]), "session_id", "mixed-independent"),
		} {
			requireExperimentFields(t, "mixed-independent", row, map[string]string{
				"hours": "1", "hours_unknown": "null", "model_calls": "3", "unpriced": "0", "calls_unknown": "null",
			})
		}
	})

	t.Run("current published zero and an empty other-issue read", func(t *testing.T) {
		wire, sent := read(t, "experiment:fresh-zero")
		requireExperimentFields(t, "total", experimentWireAs[experimentWire](t, wire["total"]), map[string]string{
			"sessions": "1", "sessions_unknown": "null", "hours": "1", "hours_unknown": "null", "open_ms": "3600000",
		})
		requireExperimentFields(t, "cost", experimentWireAs[experimentWire](t, wire["cost"]), map[string]string{
			"model_calls": "0", "unpriced": "0", "uncosted": "0", "calls_unknown": "null", "usd": "0", "usd_unknown": "null",
		})
		role := experimentWireRow(t, experimentWireAs[[]experimentWire](t, wire["roles"]), "role", "tester")
		requireExperimentFields(t, "tester", role, map[string]string{
			"sessions": "1", "hours": "1", "hours_unknown": "null", "model_calls": "0", "unpriced": "0", "calls_unknown": "null",
		})
		for _, row := range []experimentWire{
			experimentWireRow(t, experimentWireAs[[]experimentWire](t, wire["sessions"]), "session_id", "fresh-zero"),
			experimentWireRow(t, experimentWireAs[[]experimentWire](t, role["top"]), "session_id", "fresh-zero"),
		} {
			requireExperimentFields(t, "fresh-zero", row, map[string]string{
				"hours": "1", "hours_unknown": "null", "model_calls": "0", "unpriced": "0", "calls_unknown": "null",
			})
		}
		sources := experimentWireAs[experimentWire](t, wire["sources"])
		for _, name := range []string{"sessions", "calls"} {
			requireExperimentFields(t, "sources."+name, experimentWireAs[experimentWire](t, sources[name]), map[string]string{
				"version": `"2026-12-26T21:00:00Z"`, "published_at": `"2026-12-26T21:00:00Z"`, "reason": "null",
			})
		}
		requireExperimentFields(t, "others", experimentWireAs[experimentWire](t, wire["others"]), map[string]string{
			"hosts": `["h-zero"]`, "sessions": "0", "sessions_unknown": "null", "tools": "[]", "tools_unknown": "null",
		})
		excluded := slices.DeleteFunc(slices.Clone(keys), func(key string) bool { return key == zero })
		checkExperimentHostScope(t, sent, []string{zero}, excluded, "h-zero", false)
	})

	t.Run("other issue hours refused after empty ties", func(t *testing.T) {
		const label, host = "experiment:fresh-zero", "h-zero"
		const exactTiesView = "events.experiment_session_ties_exact_public"
		const exactHoursView = "events.experiment_session_hours_exact_public"
		experimenttest.UseExactViews(t, rig.events, "", "", nil)
		handler, _, _ := ExperimentTestServer.Mount(t, ExperimentTestServerOptions{
			Store: rig.database, Membership: provedExperimentMembership,
			Telemetry: telemetry.NewReader(telemetry.Config{
				URL: rig.proxy.server.URL, Read: telemetrytest.DispatchReader, ExactExperimentHours: true,
			}),
		})
		query := experimentDayWindow()
		query.Set("include", "sessions")
		otherKeys := slices.DeleteFunc(slices.Clone(keys), func(key string) bool { return key == zero })
		otherIssues := "['" + strings.Join(slices.Sorted(slices.Values(otherKeys)), "','") + "']"
		for _, tc := range []struct {
			name, view, reason string
			reads              []string
		}{
			{"exact", exactHoursView, "could not read the exact session hours: clickhouse answered 403 (exception 497)",
				[]string{"rank", "ties", "exact refused"}},
			{"held", experimenttest.HoursView, "could not read the session hours: clickhouse answered 403 (exception 497)",
				[]string{"rank", "ties", "exact", "held refused", "ties"}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				schema := rig.events.Client(telemetrytest.Schema)
				rig.proxy.afterSuccessfulHours(func(ctx context.Context, params url.Values) error {
					if params.Get("param_host_filter") != "" || !experimentNamesKey(params, zero) {
						return nil
					}
					return schema.Exec(ctx, "REVOKE ON CLUSTER events SELECT ON "+tc.view+" FROM "+telemetry.RoleDispatchReader)
				})
				defer func() {
					rig.proxy.afterSuccessfulHours(nil)
					if err := schema.Exec(t.Context(), "GRANT ON CLUSTER events SELECT ON "+tc.view+" TO "+telemetry.RoleDispatchReader); err != nil {
						t.Errorf("restore the %s grant: %v", tc.view, err)
					}
				}()
				start := len(rig.proxy.statements())
				_, body := experimentRead(t, handler, "alice", project, label, query)
				var reads []string
				for _, sent := range rig.proxy.statements()[start:] {
					if sent.params.Get("param_host_filter") != host {
						continue
					}
					if sent.params.Get("param_issues") != otherIssues {
						t.Fatalf("other-issue read has scope %s, want %s", sent.params.Get("param_issues"), otherIssues)
					}
					var kind string
					switch {
					case strings.Contains(sent.statement, exactTiesView+"("):
						kind = "ties"
						if sent.params.Has("param_rank") {
							kind = "rank"
						}
					case strings.Contains(sent.statement, exactHoursView+"("):
						kind = "exact"
					case experimentHoursStatement(sent.statement):
						kind = "held"
					default:
						t.Fatalf("unexpected same-host Store statement: %s", sent.statement)
					}
					switch {
					case sent.status == http.StatusForbidden && sent.exception == "497":
						kind += " refused"
					case sent.status != http.StatusOK:
						t.Fatalf("same-host %s read returned HTTP %d with exception %q", kind, sent.status, sent.exception)
					}
					reads = append(reads, kind)
				}
				if !slices.Equal(reads, tc.reads) {
					t.Fatalf("same-host Store reads = %v, want %v", reads, tc.reads)
				}
				wire := experimentWireAs[experimentWire](t, body)
				requireExperimentFields(t, "total", experimentWireAs[experimentWire](t, wire["total"]), map[string]string{
					"sessions": "1", "sessions_unknown": "null", "hours": "1", "hours_unknown": "null",
				})
				requireExperimentFields(t, "cost", experimentWireAs[experimentWire](t, wire["cost"]), map[string]string{
					"usd": "0", "usd_unknown": "null",
				})
				requireExperimentFields(t, "telemetry", experimentWireAs[experimentWire](t, wire["telemetry"]), map[string]string{
					"state": `"failed"`, "note": strconv.Quote("telemetry read failed: " + tc.reason),
				})
				requireExperimentFields(t, "others", experimentWireAs[experimentWire](t, wire["others"]), map[string]string{
					"hosts": `["h-zero"]`, "sessions": "0", "sessions_unknown": "null",
					"usd": "null", "usd_unknown": strconv.Quote(tc.reason),
					"tools": "[]", "tools_unknown": strconv.Quote(tc.reason),
				})
			})
		}
	})

	t.Run("an open session with no covering build", func(t *testing.T) {
		const label, session = "experiment:fresh-zero", "fresh-zero"
		const reason = `"the session was open before the window started and the store has no published build that covers the window's start, so its hours in the window are unknown"`
		handler, _, _ := ExperimentTestServer.Mount(t, ExperimentTestServerOptions{
			Store: rig.database, Membership: provedExperimentMembership,
			Telemetry: telemetry.NewReader(telemetry.Config{
				URL: rig.proxy.server.URL, Read: telemetrytest.DispatchReader, ExactExperimentHours: true,
			}),
		})
		query := experimentDayWindow()
		query.Set("include", "sessions")
		read := func(t *testing.T) (experimentWire, experimentWire) {
			t.Helper()
			_, body := experimentRead(t, handler, "alice", project, label, query)
			wire := experimentWireAs[experimentWire](t, body)
			return experimentWireAs[experimentWire](t, wire["total"]),
				experimentWireRow(t, experimentWireAs[[]experimentWire](t, wire["sessions"]), "session_id", session)
		}
		total, row := read(t)
		requireExperimentFields(t, "total with no periods_unknown", total, map[string]string{"sessions": "1", "hours": "1", "hours_unknown": "null"})
		requireExperimentFields(t, "session with no periods_unknown", row, map[string]string{"hours": "1", "hours_unknown": "null"})
		experimenttest.UseExactPeriodsUnknown(t, rig.events, session)
		defer experimenttest.UseExactViews(t, rig.events, "", "", nil)
		total, row = read(t)
		requireExperimentFields(t, "total", total, map[string]string{
			"sessions": "1", "sessions_unknown": "null", "hours": "null", "hours_unknown": reason,
		})
		requireExperimentFields(t, "session", row, map[string]string{"hours": "null", "hours_unknown": reason})
	})

	t.Run("one of two ties has no host", func(t *testing.T) {
		wire, sent := read(t, "experiment:missing-host")
		requireExperimentFields(t, "total", experimentWireAs[experimentWire](t, wire["total"]), map[string]string{"sessions": "2", "hours": "2"})
		sessions := experimentWireAs[[]experimentWire](t, wire["sessions"])
		requireExperimentFields(t, "absent-host", experimentWireRow(t, sessions, "session_id", "absent-host"), map[string]string{"host": `""`})
		requireExperimentFields(t, "present-host", experimentWireRow(t, sessions, "session_id", "present-host"), map[string]string{"host": `"h-present"`})
		others := experimentWireAs[experimentWire](t, wire["others"])
		requireExperimentFields(t, "others", others, map[string]string{"sessions": "null", "usd": "null", "tools": "[]"})
		requireExperimentReason(t, "others", others, "sessions_unknown", "host")
		requireExperimentReason(t, "others", others, "usd_unknown", "host")
		requireExperimentReason(t, "others", others, "tools_unknown", "host")
		checkExperimentHostScope(t, sent, []string{missingHost}, nil, "", false)
	})

	t.Run("collection", func(t *testing.T) {
		wire, sent := read(t, "")
		requireExperimentFields(t, "collection", wire, map[string]string{"total": "null"})
		requireExperimentFields(t, "collection.total_unknown", experimentWireAs[experimentWire](t, wire["total_unknown"]), map[string]string{
			"reason": `"unverified_candidate"`,
			"detail": `"1 linked experiment candidate has no confirmed session in this window"`,
		})
		rows := experimentWireAs[[]experimentWire](t, wire["items"])
		if len(rows) != 4 {
			t.Errorf("collection has %d rows, want exactly 4 confirmed labels", len(rows))
		}
		for _, check := range []struct{ id, sessions string }{
			{"unbuilt", "1"}, {"mixed-hours", "3"}, {"fresh-zero", "1"}, {"missing-host", "2"},
		} {
			requireExperimentFields(t, check.id, experimentWireRow(t, rows, "label", "experiment:"+check.id),
				map[string]string{"experiment": strconv.Quote(check.id), "issues": "1", "session_count": check.sessions, "session_count_unknown": "null"})
		}
		requireExperimentFields(t, "telemetry", experimentWireAs[experimentWire](t, wire["telemetry"]), map[string]string{"state": `"configured"`})
		checkExperimentHostScope(t, sent, []string{empty, unbuilt, mixed, zero, missingHost}, nil, "", false)
	})
}

func checkExperimentOtherIssueBindingFailure(t *testing.T, rig *experimentRig) {
	t.Helper()
	const project, label = "BIND", "experiment:other-binding"
	main := experimentIssue(t, rig.handler, project, label)
	other := experimentIssue(t, rig.handler, project)
	const host = "h-binding"
	otherTie := experimentTie(other, host, "outside", "tester")
	experimenttest.WriteTies(t, rig.events, experimentTie(main, host, "inside", "tester"), otherTie)
	experimenttest.WriteHours(t, rig.events,
		experimentHour(host, "inside", 4, experimentHourShape{usd: new(1.0), calls: 1}),
		experimentHour(host, "outside", 4, experimentHourShape{usd: new(2.0), calls: 1}),
	)
	for _, changed := range []bool{false, true} {
		name := "steady"
		if changed {
			name = "other tie replaced before hours"
		}
		t.Run(name, func(t *testing.T) {
			var replaced atomic.Bool
			var mutationErr error
			if changed {
				rig.proxy.refuseWhere(func(statement string, params url.Values) bool {
					if params.Get("param_host_filter") == host &&
						strings.Contains(statement, "events.experiment_session_hours_public(") &&
						replaced.CompareAndSwap(false, true) {
						mutationErr = rig.events.Client(telemetrytest.Admin).Exec(t.Context(),
							"ALTER TABLE "+experimenttest.TiesTable+" UPDATE version = 2 WHERE session_id = 'outside' SETTINGS mutations_sync = 1")
					}
					return false
				})
				t.Cleanup(func() { rig.proxy.refuseWhere(nil) })
			}
			before := len(rig.proxy.statements())
			answer, _ := experimentRead(t, rig.handler, "alice", project, label, experimentDayWindow())
			checkExperimentHostScope(t, rig.proxy.statements()[before:], []string{main}, []string{other}, host, false)
			if mutationErr != nil {
				t.Fatalf("change the one other-issue tie: %v", mutationErr)
			}
			if replaced.Load() != changed {
				t.Fatal("the other-issue tie replacement did not run as selected")
			}
			if experimentN(answer.Others.Sessions) != 1 || answer.Others.SessionsUnknown != nil ||
				answer.Cost.USD == nil || *answer.Cost.USD != 1 {
				t.Errorf("others = %s, main cost = %s, want one known other session and the main label's $1",
					experimentJSON(t, answer.Others), experimentJSON(t, answer.Cost))
			}
			var wantReason string
			if changed {
				wantReason = "the session hour and tie bindings changed during the read"
				if answer.Others.USD != nil || core.Deref(answer.Others.USDUnknown) != wantReason ||
					core.Deref(answer.Others.ToolsUnknown) != wantReason {
					t.Errorf("others = %s, want withheld USD and tools with the binding reason", experimentJSON(t, answer.Others))
				}
			} else if answer.Others.USD == nil || *answer.Others.USD != 2 || answer.Others.USDUnknown != nil {
				t.Errorf("others = %s, want the steady $2", experimentJSON(t, answer.Others))
			}
			for _, source := range []api.ExperimentSourceReadForTest{answer.Sources.Sessions, answer.Sources.Calls} {
				if !experimentSourceHasPublication(source, experimentPublished) || core.Deref(source.Reason) != wantReason {
					t.Errorf("source = %s, want the main publication at %s with reason %q",
						experimentJSON(t, source), experimentPublished, wantReason)
				}
			}
		})
	}
}

func checkExperimentHostScope(t *testing.T, sent []experimentSent, experimentKeys, otherKeys []string, host string, wantPrior bool) {
	t.Helper()
	encodeKeys := func(keys []string) string {
		return "['" + strings.Join(slices.Sorted(slices.Values(keys)), "','") + "']"
	}
	experimentIssues := encodeKeys(experimentKeys)
	otherIssues := encodeKeys(otherKeys)
	var experimentTies, otherRanks, otherTies, otherHours, priorHours int
	for _, read := range sent {
		isTies := strings.Contains(read.statement, "events.experiment_session_ties_public(")
		isHours := strings.Contains(read.statement, "events.experiment_session_hours_public(")
		if !isTies && !isHours {
			continue
		}
		filter := read.params["param_host_filter"]
		issues := read.params.Get("param_issues")
		usesHost := strings.Contains(read.statement, "{host_filter:String}")
		isRank := strings.Contains(read.statement, "WHERE rank > 1")
		if issues == experimentIssues {
			if isTies && !isRank {
				experimentTies++
			}
			if !slices.Equal(filter, []string{""}) || !usesHost {
				t.Errorf("experiment read for %s binds host %q, want an explicit empty host filter used by the view", issues, filter)
			}
			continue
		}
		if host == "" {
			t.Errorf("unexpected other-issue read for %s with host %q", issues, filter)
			continue
		}
		if issues != otherIssues || !slices.Equal(filter, []string{host}) || !usesHost {
			t.Errorf("other-issue read for %s with host %q, want exact issues %s and view bound to %q", issues, filter, otherIssues, host)
		}
		switch {
		case isHours && read.params.Get("param_until") == "2026-12-26 00:00:00.000":
			priorHours++
		case isHours:
			otherHours++
		case isRank:
			otherRanks++
		default:
			otherTies++
		}
	}
	if experimentTies == 0 {
		t.Error("no experiment tie read reached the store, so the host check has no positive control")
	}
	if host != "" && (otherRanks != 1 || otherTies != 1 || (wantPrior && (otherHours != 1 || priorHours != 1)) || (!wantPrior && priorHours != 0)) {
		t.Errorf("other-issue reads on %s: %d rank, %d ties, %d hours, %d prior hours, want rank and ties once and prior-hours activity %t",
			host, otherRanks, otherTies, otherHours, priorHours, wantPrior)
	}
}

// include=sessions adds one row per tied session, each with its own split and cost, and its
// absence leaves the member out of the answer altogether: the control is the same read without it.
//
//nolint:paralleltest // it starts the event store (telemetrytest.Start), which on the servers the environment names drops the store another test of them holds, and otherwise starts a ClickHouse.
func TestIncludeSessionsAddsTheExperimentsSessions(t *testing.T) {
	rig := newExperimentRig(t, "SBX")
	storeUnknownsFixture(t, rig)
	sessions := api.ExperimentMemberForTest(experimentAnswer{}, "Sessions")
	_, plain := experimentRead(t, rig.handler, "alice", "SBX", "experiment:unknowns", experimentDayWindow())
	var members map[string]json.RawMessage
	if err := json.Unmarshal(plain, &members); err != nil {
		t.Fatal(err)
	}
	if _, carried := members[sessions]; carried {
		t.Errorf("the read without include carries %s: %s", sessions, members[sessions])
	}
	query := experimentDayWindow()
	query.Set("include", api.ExperimentIncludeSessionsForTest)
	answer, _ := experimentRead(t, rig.handler, "alice", "SBX", "experiment:unknowns", query)
	if answer.Sessions == nil {
		t.Fatalf("the read with include=%s carries no %s", api.ExperimentIncludeSessionsForTest, sessions)
	}
	ids := map[string]api.ExperimentSessionReadForTest{}
	for _, session := range *answer.Sessions {
		ids[session.SessionID] = session
	}
	if got := slices.Sorted(maps.Keys(ids)); !slices.Equal(got, []string{"e1", "p1", "t1", "u1"}) {
		t.Fatalf("sessions = %v, want the four tied sessions", got)
	}
	if p1 := ids["p1"]; p1.Role != "implementer" || p1.Host != "h1" || usdText(p1.USD) != "0.4" ||
		experimentN(p1.Hours) != 1 || p1.HoursUnknown != nil ||
		experimentN(p1.Parts.Work) != 1000 {
		t.Errorf("p1 = %s, want the implementer's one priced hour of 1000 ms work", experimentJSON(t, p1))
	}
	if t1 := ids["t1"]; t1.USD != nil || t1.USDUnknown == nil || len(t1.Tools) != 1 || t1.Tools[0] != (api.ExperimentToolReadForTest{Class: "bash", MS: "300", Starts: 2}) {
		t.Errorf("t1 = %s, want its bash calls and its cost null beside the reason", experimentJSON(t, t1))
	}
	requireUnknownParts(t, "e1", ids["e1"].Parts)
}

// The collection lists experiment labels confirmed by session ties, with the caller's readable
// issue counts. Its total counts the confirmed labels before pagination.
//
//nolint:paralleltest // it starts the event store (telemetrytest.Start), which on the servers the environment names drops the store another test of them holds, and otherwise starts a ClickHouse.
func TestTheExperimentsCollectionListsTheProjectsLabels(t *testing.T) {
	rig := newExperimentRig(t, "SBX")
	one := experimentIssue(t, rig.handler, "SBX", "experiment:a")
	two := experimentIssue(t, rig.handler, "SBX", "experiment:a", "area")
	three := experimentIssue(t, rig.handler, "SBX", "experiment:b")
	other := experimentIssue(t, rig.handler, "SBX", "area")
	experimenttest.WriteTies(t, rig.events,
		experimentTie(one, "h1", "s1", "architect"),
		experimentTie(one, "h1", "s2", "implementer"),
		experimentTie(two, "h1", "s3", "implementer"),
		experimentTie(three, "h2", "s4", "implementer"),
		experimentTie(other, "h2", "s5", "implementer"),
	)
	listed := experimentList(t, rig.handler, "alice", "SBX", experimentDayWindow())
	requireConfigured(t, "the list", listed.Telemetry)
	if len(listed.Items) == 0 {
		t.Fatal("UNKNOWN: the list holds no label, so it enumerated nothing")
	}
	want := []api.ExperimentLabelReadForTest{{Label: "experiment:a", Issues: 2, SessionCount: new(3)}, {Label: "experiment:b", Issues: 1, SessionCount: new(1)}}
	same := func(left, right api.ExperimentLabelReadForTest) bool {
		return left.Label == right.Label && left.Issues == right.Issues && left.SessionCount != nil && right.SessionCount != nil &&
			*left.SessionCount == *right.SessionCount && left.SessionCountUnknown == nil
	}
	if !slices.EqualFunc(listed.Items, want, same) || experimentN(listed.Total) != 2 || listed.TotalUnknown != nil || listed.Limit != 50 || listed.Offset != 0 {
		t.Errorf("list = %s, want items %+v, total 2, limit 50, offset 0", experimentJSON(t, listed), want)
	}
	query := experimentDayWindow()
	query.Set("limit", "1")
	query.Set("offset", "1")
	paged := experimentList(t, rig.handler, "alice", "SBX", query)
	if !slices.EqualFunc(paged.Items, want[1:], same) || experimentN(paged.Total) != 2 || paged.TotalUnknown != nil || paged.Limit != 1 || paged.Offset != 1 {
		t.Errorf("second page = %s, want items %+v, total 2, limit 1, offset 1", experimentJSON(t, paged), want[1:])
	}
}

func experimentJSON(t *testing.T, value any) string {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

// A limited member reads no issue and no session of an issue they may not read. Dispatch's access
// is project-level, so that issue is one of a project they do not see: experimentLimited is named
// on SBX alone, and PRIV is private. The store would answer PRIV's sessions, since its snapshot
// marks both projects public, so the protection is Dispatch's own. The member's read of SBX names
// SBX's issue alone and reads only its session, and the member is refused PRIV's experiment and
// PRIV's list as a project that does not exist. The control is alice, who sees PRIV and reads its
// session under the same label.
//
//nolint:paralleltest // it starts the event store (telemetrytest.Start), which on the servers the environment names drops the store another test of them holds, and otherwise starts a ClickHouse.
func TestALimitedMemberReadsNoExperimentSessionOfAProjectTheyDoNotSee(t *testing.T) {
	rig := newExperimentRig(t, "SBX", "PRIV")
	by := model.Actor{Kind: "user", ID: "alice"}
	apitest.AccessWrite(t, rig.database, "make PRIV private", func(tx pgx.Tx) error {
		if _, _, err := access.SetOwner(t.Context(), tx, rig.deps.Events, "PRIV", by.ID, by); err != nil {
			return err
		}
		_, _, err := access.SetVisibility(t.Context(), tx, rig.deps.Events, "PRIV", model.ProjectPrivate, by)
		return err
	})
	ExperimentTestServer.SeedMember(t, rig.database, rig.deps, experimentLimited, "restricted", "SBX")
	label := "experiment:exp-xg"
	seen := experimentIssue(t, rig.handler, "SBX", label)
	hidden := experimentIssue(t, rig.handler, "PRIV", label)
	experimenttest.WriteTies(t, rig.events, experimentTie(seen, "h1", "v1", "implementer"), experimentTie(hidden, "h1", "p1", "implementer"))
	sessionsOf := func(answer experimentAnswer) []string {
		var ids []string
		for _, session := range *answer.Sessions {
			ids = append(ids, session.IssueKey+"/"+session.SessionID)
		}
		return ids
	}
	query := experimentDayWindow()
	query.Set("include", "sessions")

	answer, _ := experimentRead(t, rig.handler, experimentLimited, "SBX", label, query)
	if !slices.Equal(answer.Issues.Keys, []string{seen}) {
		t.Errorf("the member's read of SBX names the issues %v, want %s alone", answer.Issues.Keys, seen)
	}
	control, _ := experimentRead(t, rig.handler, "alice", "PRIV", label, query)
	requireConfigured(t, "alice's read of PRIV", control.Telemetry)
	if got := sessionsOf(control); !slices.Equal(got, []string{hidden + "/p1"}) {
		t.Fatalf("control: alice reads PRIV's sessions %v, want %s/p1: the store must hold a session to hide", got, hidden)
	}
	requireConfigured(t, "the member's read of SBX", answer.Telemetry)
	if got := sessionsOf(answer); !slices.Equal(got, []string{seen + "/v1"}) {
		t.Errorf("the member reads SBX's sessions %v, want %s/v1 alone", got, seen)
	}
	for _, target := range []string{experimentTarget("PRIV", label, query), experimentTarget("PRIV", "", experimentDayWindow())} {
		response := apitest.DispatchRequest(t, rig.handler, http.MethodGet, target, nil, experimentLimited)
		if code, _ := ExperimentTestServer.RefusalOf(t, response); response.Code != http.StatusNotFound || code != "PROJECT_NOT_FOUND" {
			t.Errorf("the member's GET %s answered %d %s, want 404 PROJECT_NOT_FOUND", target, response.Code, response.Body.String())
		}
	}
}

// The refusals of both routes, each beside the request that the same route accepts: a key that is
// no project key, a project that does not exist, a window that is reversed, missing a bound or
// longer than seven days (a window of exactly seven days is served). An unknown query key is named
// beside the exact declared keys of each route. The item refuses limit and include=other. A label
// that breaks the ID rule ^[a-z][a-z0-9-]{1,29}$ or has no experiment: prefix returns 400
// INVALID_QUERY naming the rule, even where an issue carries the label. A label on no issue the
// caller may read in the project returns 404, including a label carried by another project's issue.
// The collection refuses a limit out of its range with 400 INVALID_LIMIT and an offset below 0 or
// no integer with 400 INVALID_OFFSET. The bounds are exact: a bound at half past an hour, a second
// or a millisecond past it, inside a millisecond, or on a zone's hour that is no UTC hour is
// served, and the answer's window is the two bounds as sent, in UTC.
func TestTheExperimentRoutesRefuse(t *testing.T) {
	t.Parallel()
	handler, _, _ := ExperimentTestServer.Mount(t, ExperimentTestServerOptions{})
	apitest.SeedLegionProjects(t, handler, "SBX", "OTHER")
	experimentIssue(t, handler, "SBX", "experiment:vx")
	experimentIssue(t, handler, "OTHER", "experiment:vy")
	for _, label := range []string{"experiment:9lives", "experiment:exp_x", "experiment:a", "exp-xb"} {
		experimentIssue(t, handler, "SBX", label)
	}
	week := experimentWindow(experimentDay, experimentDay.Add(7*24*time.Hour))
	longer := experimentWindow(experimentDay, experimentDay.Add(7*24*time.Hour+time.Hour))
	reversed := experimentWindow(experimentDay.Add(time.Hour), experimentDay)
	onlyFrom := url.Values{"from": {experimentDay.Format(time.RFC3339)}}
	onlyTo := url.Values{"to": {experimentDay.Format(time.RFC3339)}}
	offset := url.Values{"from": {"2026-12-26T05:00:00+05:00"}, "to": {"2026-12-27T05:00:00+05:00"}}
	halfFrom := experimentWindow(experimentDay.Add(30*time.Minute), experimentDay.Add(24*time.Hour))
	halfTo := experimentWindow(experimentDay, experimentDay.Add(24*time.Hour+30*time.Minute))
	secondFrom := experimentWindow(experimentDay.Add(time.Second), experimentDay.Add(24*time.Hour))
	milliTo := url.Values{"from": {experimentDay.Format(time.RFC3339)}, "to": {"2026-12-27T00:00:00.001Z"}}
	insideMilli := url.Values{"from": {"2026-12-26T19:09:00.0005Z"}, "to": {"2027-01-02T19:09:00.0005Z"}}
	halfOffset := url.Values{"from": {"2026-12-26T05:00:00+05:30"}, "to": {"2026-12-27T00:00:00Z"}}
	activityDeclared := []string{"by", "from", "include", "label", "limit", "offset", "project", "session", "to"}
	for _, route := range []struct {
		name, label string
		declared    []string
		unknownKeys []string
	}{
		{"a read of one label", "experiment:vx", activityDeclared, []string{"zz_undeclared"}},
		{"the list", "", activityDeclared, []string{"zz_undeclared"}},
	} {
		for _, key := range route.unknownKeys {
			query := experimentDayWindow()
			query.Set(key, "1")
			response := apitest.DispatchRequest(t, handler, http.MethodGet, experimentTarget("SBX", route.label, query), nil, "alice")
			refusal := apitest.DecodeBody[struct {
				Code     string   `json:"code"`
				Key      string   `json:"key"`
				Declared []string `json:"declared"`
			}](t, response)
			if response.Code != http.StatusBadRequest || refusal.Code != "QUERY_KEY_UNKNOWN" ||
				refusal.Key != key || !slices.Equal(refusal.Declared, route.declared) {
				t.Errorf("%s with %s=1 answered %d %q with key %q and declared %v, want 400 QUERY_KEY_UNKNOWN with key %q and declared %v",
					route.name, key, response.Code, refusal.Code, refusal.Key, refusal.Declared, key, route.declared)
			}
		}
		for _, served := range []url.Values{experimentDayWindow(), week, offset, halfFrom, halfTo, secondFrom, milliTo, insideMilli, halfOffset} {
			response := apitest.DispatchRequest(t, handler, http.MethodGet, experimentTarget("SBX", route.label, served), nil, "alice")
			if response.Code != http.StatusOK {
				t.Errorf("%s over %v answered %d %s, want 200: the bounds are exact", route.name, served, response.Code, response.Body.String())
				continue
			}
			var answer struct {
				Window api.ExperimentWindowReadForTest `json:"window"`
			}
			if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
				t.Fatalf("%s over %v: decode %s: %v", route.name, served, response.Body.String(), err)
			}
			from, fromErr := time.Parse(time.RFC3339Nano, served.Get("from"))
			to, toErr := time.Parse(time.RFC3339Nano, served.Get("to"))
			if fromErr != nil || toErr != nil {
				t.Fatalf("the test's window %v does not parse: %v, %v", served, fromErr, toErr)
			}
			want := `{"from":"` + from.UTC().Format(time.RFC3339Nano) + `","to":"` + to.UTC().Format(time.RFC3339Nano) + `"}`
			if got := experimentJSON(t, answer.Window); got != want {
				t.Errorf("%s over %v answers the window %s, want the bounds as sent, in UTC: %s", route.name, served, got, want)
			}
		}
		for _, refused := range []struct {
			what    string
			project string
			query   url.Values
			status  int
			code    string
		}{
			{"a key that is no project key", "sbx", experimentDayWindow(), http.StatusBadRequest, "INVALID_INPUT"},
			{"a project that does not exist", "NOPE", experimentDayWindow(), http.StatusNotFound, "PROJECT_NOT_FOUND"},
			{"no project", "", experimentDayWindow(), http.StatusBadRequest, "INVALID_INPUT"},
			{"a reversed window", "SBX", reversed, http.StatusBadRequest, "INVALID_INPUT"},
			{"a window with no to", "SBX", onlyFrom, http.StatusBadRequest, "INVALID_INPUT"},
			{"a window with no from", "SBX", onlyTo, http.StatusBadRequest, "INVALID_INPUT"},
			{"a window past seven days", "SBX", longer, http.StatusBadRequest, "INVALID_INPUT"},
		} {
			response := apitest.DispatchRequest(t, handler, http.MethodGet, experimentTarget(refused.project, route.label, refused.query), nil, "alice")
			if code, _ := ExperimentTestServer.RefusalOf(t, response); response.Code != refused.status || code != refused.code {
				t.Errorf("%s, %s: answered %d %s, want %d %s", route.name, refused.what, response.Code, response.Body.String(), refused.status, refused.code)
			}
		}
	}
	included := experimentDayWindow()
	included.Set("include", "other")
	response := apitest.DispatchRequest(t, handler, http.MethodGet, experimentTarget("SBX", "experiment:vx", included), nil, "alice")
	if code, _ := ExperimentTestServer.RefusalOf(t, response); response.Code != http.StatusBadRequest || code != "INVALID_QUERY" {
		t.Errorf("a read with include=other answered %d %s, want 400 INVALID_QUERY", response.Code, response.Body.String())
	}
	for _, refused := range []struct {
		what, target, code, names string
	}{
		{"no by", strings.Replace(experimentTarget("SBX", "", experimentDayWindow()), "by=experiment&", "", 1), "INVALID_INPUT", "by"},
		{"by=issue", strings.Replace(experimentTarget("SBX", "", experimentDayWindow()), "by=experiment", "by=issue", 1), "INVALID_QUERY", "by"},
		{"include without label", experimentTarget("SBX", "", url.Values{"from": included["from"], "to": included["to"], "include": {"sessions"}}),
			"INVALID_INPUT", "include"},
		{"one label twice", experimentTarget("SBX", "", url.Values{"from": included["from"], "to": included["to"],
			"label": {"experiment:vx", "experiment:vx"}}), "INVALID_INPUT", "label"},
		{"three labels", experimentTarget("SBX", "", url.Values{"from": included["from"], "to": included["to"],
			"label": {"experiment:vx", "experiment:vy", "experiment:vz"}}), "CAP_EXCEEDED", "label"},
	} {
		if !strings.Contains(refused.target, "/api/v2/activity?") {
			t.Fatalf("%s: the target %s is not of the activity route", refused.what, refused.target)
		}
		response := apitest.DispatchRequest(t, handler, http.MethodGet, refused.target, nil, "alice")
		if code, text := ExperimentTestServer.RefusalOf(t, response); response.Code != http.StatusBadRequest || code != refused.code ||
			!strings.Contains(text, refused.names) {
			t.Errorf("%s answered %d %s, want 400 %s naming %s", refused.what, response.Code, response.Body.String(), refused.code, refused.names)
		}
	}
	for _, refused := range []struct {
		key, value, code string
	}{
		{"limit", "0", "INVALID_LIMIT"}, {"limit", "x", "INVALID_LIMIT"}, {"limit", "1000000", "INVALID_LIMIT"},
		{"offset", "-1", "INVALID_OFFSET"}, {"offset", "x", "INVALID_OFFSET"},
	} {
		paged := experimentDayWindow()
		paged.Set(refused.key, refused.value)
		response := apitest.DispatchRequest(t, handler, http.MethodGet, experimentTarget("SBX", "", paged), nil, "alice")
		if code, _ := ExperimentTestServer.RefusalOf(t, response); response.Code != http.StatusBadRequest || code != refused.code {
			t.Errorf("the collection with %s=%s answered %d %s, want 400 %s", refused.key, refused.value, response.Code,
				response.Body.String(), refused.code)
		}
	}
	for _, label := range []string{"experiment:9lives", "experiment:exp_x", "experiment:a", "exp-xb", "experiment:EXP-xb"} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, experimentTarget("SBX", label, experimentDayWindow()), nil, "alice")
		if code, text := ExperimentTestServer.RefusalOf(t, response); response.Code != http.StatusBadRequest || code != "INVALID_INPUT" ||
			!strings.Contains(text, "^[a-z][a-z0-9-]{1,29}$") || !strings.Contains(text, "label") {
			t.Errorf("the label %s, whose ID breaks the rule, answered %d %s, want 400 INVALID_INPUT naming label and the rule",
				label, response.Code, response.Body.String())
		}
	}
	for _, label := range []string{"experiment:none", "experiment:vy", "experiment:vx"} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, experimentTarget("SBX", label, experimentDayWindow()), nil, "alice")
		apitest.WantStatus(t, "a read of "+label, response, http.StatusOK)
		listed := apitest.DecodeBody[api.ExperimentLabelsReadForTest](t, response)
		want := 0
		if label == "experiment:vx" {
			want = 1
		}
		if len(listed.Items) != want || experimentN(listed.Total) != int64(want) {
			t.Errorf("a read of %s, which %d issue of SBX carries, answered %s, want %d rows", label, want, response.Body.String(), want)
		}
	}

	t.Run("loss of timestamp precision", func(t *testing.T) {
		failing := newFailingEventStore(t)
		handler, _, _ := ExperimentTestServer.Mount(t, ExperimentTestServerOptions{
			Telemetry: telemetry.NewReader(telemetry.Config{URL: failing.server.URL, Read: telemetrytest.DispatchReader}),
		})
		apitest.SeedLegionProjects(t, handler, "SBX")
		experimentIssue(t, handler, "SBX", "experiment:vx")
		for _, route := range []struct{ name, label string }{
			{"item", "experiment:vx"}, {"collection", ""},
		} {
			t.Run(route.name, func(t *testing.T) {
				good := url.Values{
					"from": {"2026-12-26T05:00:00.000000001+05:00"},
					"to":   {"2026-12-27T00:00:00.0000000010Z"},
				}
				before := failing.reads.Load()
				control := apitest.DispatchRequest(t, handler, http.MethodGet, experimentTarget("SBX", route.label, good), nil, "alice")
				apitest.WantStatus(t, route.name+" exact nanosecond window", control, http.StatusOK)
				decoded := apitest.DecodeBody[experimentWire](t, control)
				requireExperimentFields(t, "window", experimentWireAs[experimentWire](t, decoded["window"]), map[string]string{
					"from": `"2026-12-26T00:00:00.000000001Z"`, "to": `"2026-12-27T00:00:00.000000001Z"`,
				})
				if failing.reads.Load() <= before {
					t.Fatal("the accepted window sent no event-store request to the receipt server")
				}
				for _, bound := range []struct{ field, value string }{
					{"from", "2026-12-26T00:00:00.0000000001Z"}, {"to", "2026-12-27T00:00:00.0000000001Z"},
				} {
					t.Run(bound.field, func(t *testing.T) {
						query := experimentDayWindow()
						query.Set(bound.field, bound.value)
						before := failing.reads.Load()
						response := apitest.DispatchRequest(t, handler, http.MethodGet, experimentTarget("SBX", route.label, query), nil, "alice")
						if code, _ := ExperimentTestServer.RefusalOf(t, response); response.Code != http.StatusBadRequest || code != "INVALID_QUERY" {
							t.Errorf("%s=%s answered %d with code %q, want 400 INVALID_QUERY", bound.field, bound.value, response.Code, code)
						}
						if reads := failing.reads.Load() - before; reads != 0 {
							t.Errorf("%s=%s sent %d event-store requests, want zero", bound.field, bound.value, reads)
						}
					})
				}
			})
		}
	})
}

// TestTheHoursThatCoverAWindowComeInPiecesOfAtMost168Hours holds the pieces a whole-hour store read
// is asked for: the whole hours from the start of the hour that holds from to the first whole hour
// at or after to, in adjacent pieces of at most 168 hours. A whole-hour day is one piece of its own
// hours; 19:09Z to 01:09Z is 19:00Z to 02:00Z; a whole-hour week is one piece of 168 hours; a week
// that starts at 19:09Z is covered by a piece of 168 hours and one of 1 hour, and so is the week
// before it, the grades' read before the window; and a bound inside a millisecond covers its hour.
func TestTheHoursThatCoverAWindowComeInPiecesOfAtMost168Hours(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		what, from, to string
		want           []string
	}{
		{"a whole-hour day", "2026-12-26T00:00:00Z", "2026-12-27T00:00:00Z", []string{"2026-12-26T00:00:00Z 2026-12-27T00:00:00Z"}},
		{"19:09Z to 01:09Z", "2026-12-26T19:09:00Z", "2026-12-27T01:09:00Z", []string{"2026-12-26T19:00:00Z 2026-12-27T02:00:00Z"}},
		{"a whole-hour week", "2026-12-26T19:00:00Z", "2027-01-02T19:00:00Z", []string{"2026-12-26T19:00:00Z 2027-01-02T19:00:00Z"}},
		{"a week from 19:09Z", "2026-12-26T19:09:00Z", "2027-01-02T19:09:00Z",
			[]string{"2026-12-26T19:00:00Z 2027-01-02T19:00:00Z", "2027-01-02T19:00:00Z 2027-01-02T20:00:00Z"}},
		{"the seven days before a week from 19:09Z", "2026-12-19T19:09:00Z", "2026-12-26T19:09:00Z",
			[]string{"2026-12-19T19:00:00Z 2026-12-26T19:00:00Z", "2026-12-26T19:00:00Z 2026-12-26T20:00:00Z"}},
		{"bounds inside a millisecond", "2026-12-26T18:59:59.9995Z", "2026-12-26T19:00:00.0000005Z",
			[]string{"2026-12-26T18:00:00Z 2026-12-26T20:00:00Z"}},
	} {
		from, fromErr := time.Parse(time.RFC3339Nano, tc.from)
		to, toErr := time.Parse(time.RFC3339Nano, tc.to)
		if fromErr != nil || toErr != nil {
			t.Fatalf("%s: the bounds do not parse: %v, %v", tc.what, fromErr, toErr)
		}
		var got []string
		for _, piece := range api.ExperimentCoveringPiecesForTest(from, to) {
			if span := api.ExperimentPieceUntilForTest(&piece).Sub(api.ExperimentPieceSinceForTest(&piece)); span > api.ExperimentPieceMaxForTest || span <= 0 || span != span.Truncate(time.Hour) {
				t.Errorf("%s: a piece of %s, want whole hours, at most %s", tc.what, span, api.ExperimentPieceMaxForTest)
			}
			got = append(got, api.ExperimentPieceSinceForTest(&piece).Format(time.RFC3339Nano)+" "+api.ExperimentPieceUntilForTest(&piece).Format(time.RFC3339Nano))
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: the covering pieces = %q, want %q", tc.what, got, tc.want)
		}
	}
}

// TestASessionViewIsReadFromTheFirstMillisecondInTheWindow checks the ceiling used for millisecond
// point facts: a point at millisecond t belongs when ceil(from) <= t < ceil(to).
func TestASessionViewIsReadFromTheFirstMillisecondInTheWindow(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ at, want string }{
		{"2026-12-26T19:09:00Z", "2026-12-26T19:09:00Z"},
		{"2026-12-26T19:09:00.001Z", "2026-12-26T19:09:00.001Z"},
		{"2026-12-26T19:09:00.0005Z", "2026-12-26T19:09:00.001Z"},
		{"2026-12-26T19:09:00.000000001Z", "2026-12-26T19:09:00.001Z"},
		{"2026-12-26T19:09:00.999999999Z", "2026-12-26T19:09:01Z"},
	} {
		at, err := time.Parse(time.RFC3339Nano, tc.at)
		if err != nil {
			t.Fatal(err)
		}
		if got := api.ExperimentMilliBoundForTest(at).Format(time.RFC3339Nano); got != tc.want {
			t.Errorf("millisecond point bound for %s = %s, want %s", tc.at, got, tc.want)
		}
	}
}

// A missing or failing store leaves telemetry-backed figures unknown beside their reason.
// The item still reports its issues and experiment. The collection withholds unconfirmed
// labels and its total. The failing store counts the reads it receives and returns a
// ClickHouse refusal.
func TestAnExperimentReadServesTheRestWhenTheStoreIsMissingOrFails(t *testing.T) {
	t.Parallel()
	failing := newFailingEventStore(t)
	for _, store := range []struct {
		name             string
		reader           *telemetry.Reader
		state            string
		collectionReason string
		collectionDetail string
	}{
		{"not configured", nil, core.TelemetryNotConfigured, "unverified_candidate", "telemetry not configured"},
		{"failing", telemetry.NewReader(telemetry.Config{URL: failing.server.URL, Read: telemetrytest.DispatchReader}), core.TelemetryFailed,
			"membership_refused", "telemetry read failed: could not read the session page bounds: clickhouse answered 500 (exception 241)"},
	} {
		t.Run(store.name, func(t *testing.T) {
			t.Parallel()
			handler, _, _ := ExperimentTestServer.Mount(t, ExperimentTestServerOptions{Telemetry: store.reader, Membership: provedExperimentMembership})
			apitest.SeedLegionProjects(t, handler, "SBX")
			key := experimentIssue(t, handler, "SBX", "experiment:exp-xi")
			answer, raw := experimentRead(t, handler, "alice", "SBX", "experiment:exp-xi", experimentDayWindow())
			if answer.Telemetry.State != store.state || answer.Telemetry.Note == nil {
				t.Fatalf("telemetry = %+v, want %s beside a note", answer.Telemetry, store.state)
			}
			wire := experimentWireAs[experimentWire](t, raw)
			requireExperimentFields(t, "total", experimentWireAs[experimentWire](t, wire["total"]), map[string]string{
				"sessions": "null", "sessions_unknown": strconv.Quote(store.collectionDetail), "unmeasured": "null",
			})
			delivered := answer.Delivered
			if !slices.Equal(answer.Issues.Keys, []string{key}) || core.Deref(answer.Experiment) != "exp-xi" ||
				delivered.Repositories == nil || len(delivered.Repositories) != 0 || delivered.Merges != nil ||
				delivered.Proofs != nil || delivered.Unknown != nil || delivered.Reason == nil ||
				core.Deref(answer.Sources.Merges.Reason) != *delivered.Reason || answer.Sources.Merges.Version != nil {
				t.Errorf("issues %v, experiment %v, delivered %s and the merges' source %s; want %s, exp-xi, no repository, "+
					"every count null beside a reason, and the same reason on the source with no version", answer.Issues.Keys,
					answer.Experiment, experimentJSON(t, delivered), experimentJSON(t, answer.Sources.Merges), key)
			}
			requireUnknownParts(t, "the total", answer.Total.Parts)
			if answer.Total.OpenMS != nil || answer.Cost.USD != nil || answer.Cost.USDUnknown == nil || *answer.Cost.USDUnknown != *answer.Telemetry.Note {
				t.Errorf("open_ms %v, cost %s (%v); want null beside the note %q", answer.Total.OpenMS, usdText(answer.Cost.USD),
					answer.Cost.USDUnknown, *answer.Telemetry.Note)
			}
			if !slices.Contains(answer.Notes, *answer.Telemetry.Note) {
				t.Errorf("notes %q do not carry the store's note", answer.Notes)
			}
			listed := experimentList(t, handler, "alice", "SBX", experimentDayWindow())
			if listed.Telemetry.State != store.state || len(listed.Items) != 0 || listed.Total != nil ||
				listed.TotalUnknown == nil || listed.TotalUnknown.Reason != store.collectionReason ||
				listed.TotalUnknown.Detail != store.collectionDetail || core.Deref(listed.Telemetry.Note) != store.collectionDetail {
				t.Errorf("list = %s, want no confirmed experiments and null total with %s: %q",
					experimentJSON(t, listed), store.collectionReason, store.collectionDetail)
			}
		})
	}
	t.Cleanup(func() {
		if failing.reads.Load() == 0 {
			t.Error("UNKNOWN: no read reached the failing store, so its case proves nothing")
		}
	})
}

type failingEventStore struct {
	server *httptest.Server
	reads  atomic.Int64
}

func newFailingEventStore(t *testing.T) *failingEventStore {
	t.Helper()
	failing := &failingEventStore{}
	failing.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		failing.reads.Add(1)
		w.Header().Set("X-ClickHouse-Exception-Code", "241")
		http.Error(w, "Code: 241. DB::Exception: Memory limit (for query) exceeded. (MEMORY_LIMIT_EXCEEDED)", http.StatusInternalServerError)
	}))
	t.Cleanup(failing.server.Close)
	return failing
}

func TestExperimentPointEvidenceAndIncompleteHours(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC)
	end := start.Add(24 * time.Hour)
	stamp := end.Add(time.Minute)
	claimStart, claimEnd := start.Add(10*time.Hour), start.Add(12*time.Hour)
	tie := telemetry.ExperimentSessionTie{
		Host: "reader-host", SessionID: "claimed", IssueKey: "SBX-1", WorkerRole: "worker",
		StartedAt: claimStart, EndedAt: &claimEnd, FoundBy: "claim", Version: 1,
	}
	hour := telemetry.ExperimentSessionSum{
		Host: tie.Host, SessionID: tie.SessionID, IssueKey: tie.IssueKey, TieVersion: 1,
		Hours: 2, OpenMS: 7200000, FirstHour: claimStart, LastHour: claimEnd.Add(-time.Hour),
		ModelCalls: 1, PricedPUSD: big.NewInt(2_000_000_000_000), PublishedAt: stamp,
	}
	reading := *api.NewExperimentReadingForTest(api.ExperimentReadingFieldsForTest{From: start, To: end, Ties: []telemetry.ExperimentSessionTie{tie},
		Sums: []telemetry.ExperimentSessionSum{hour}, PagesRead: 1, HeldHoursAt: stamp.Add(time.Second)})
	sums := api.ExperimentSumsOfForTest(reading)
	total, points, _ := api.ExperimentTotalsOfForTest(api.ExperimentSumsTotalForTest(sums), nil)
	if total.Hours != nil || core.Deref(total.HoursUnknown) != "source_precision" {
		t.Errorf("total hours = %s, want unknown hour count at source precision", experimentJSON(t, total))
	}
	if points.ModelCalls == nil || *points.ModelCalls != 1 || points.Unpriced == nil || *points.Unpriced != 0 ||
		points.USD == nil || *points.USD != 2 || points.USDUnknown != nil || points.CallsUnknown != nil {
		t.Errorf("points = %s, want one priced call for $2", experimentJSON(t, points))
	}
	sources := api.ExperimentSourceReadsForTest(core.TelemetryStatus{State: core.TelemetryConfigured}, reading, sums,
		api.ExperimentSourceReadForTest{}, api.ExperimentSourceReadForTest{}, api.ExperimentSourceReadForTest{}, end, stamp.Add(time.Second))
	if sources.Sessions.PublishedAt != nil || core.Deref(sources.Sessions.Reason) != "source_precision" ||
		!experimentSourceHasPublication(sources.Calls, stamp) || sources.Calls.Reason != nil {
		t.Errorf("sources = %s, want known call publication and unknown hour publication", experimentJSON(t, sources))
	}
	(*api.ExperimentReadingTiesForTest(&reading))[0].FoundBy = "title"
	complete := api.ExperimentSumsOfForTest(reading)
	roles := api.ExperimentSumsRoleReadsForTest(complete, nil, nil)
	if len(roles) != 1 || roles[0].Unmeasured == nil || *roles[0].Unmeasured != 0 {
		t.Fatalf("roles = %s, want one measurable role with known zero unmeasured", experimentJSON(t, roles))
	}
	const refused = "could not read the session ties: clickhouse answered 403 (exception 497)"
	incomplete := api.ExperimentSumsRoleReadsForTest(complete, new(refused), nil)
	if len(incomplete) != 1 || incomplete[0].Sessions != nil || incomplete[0].Unmeasured != nil ||
		incomplete[0].SessionsUnknown == nil || incomplete[0].SessionsUnknown.Reason != "membership_refused" ||
		incomplete[0].SessionsUnknown.Detail != refused || incomplete[0].ModelCalls == nil || *incomplete[0].ModelCalls != 1 {
		t.Errorf("roles of a refused tie read = %s, want unknown sessions and unmeasured with one known call", experimentJSON(t, incomplete))
	}
}

func TestExperimentOlderPublicationDoesNotInventATrailingHour(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC)
	end := start.Add(90 * time.Minute)
	split := *api.NewExperimentSplitForTest(api.ExperimentSplitFieldsForTest{Hours: 1, FirstHour: start, Published: start.Add(50 * time.Minute)})
	api.ExperimentSplitCheckPrecisionForTest(&split, start, end, "title")
	if api.ExperimentSplitHoursIncompleteForTest(&split) || api.ExperimentSplitDurationsImpreciseForTest(&split) {
		t.Errorf("an older writer stamp cannot publish a row in the final partial hour: %+v", split)
	}
	split = api.ExperimentSplitForTest{}
	api.ExperimentSplitCheckPrecisionForTest(&split, start.Add(6*time.Minute), start.Add(7*time.Minute), "title")
	if !api.ExperimentSplitHoursIncompleteForTest(&split) || !api.ExperimentSplitDurationsImpreciseForTest(&split) {
		t.Errorf("no publication reaches the reader for a wholly unobserved partial first hour: %+v", split)
	}
}

func TestAnExperimentCostKeepsTheKnownPointsWithAFractionalUpperBound(t *testing.T) {
	t.Parallel()
	hour := time.Date(2026, 12, 24, 8, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name           string
		from, to       time.Time
		wantKnownPrice bool
	}{
		{name: "only upper bound is fractional", from: hour.Add(-time.Millisecond), to: hour.Add(-time.Nanosecond), wantKnownPrice: true},
		{name: "lower bound can hide a positive tool interval", from: hour.Add(time.Nanosecond), to: hour.Add(2 * time.Millisecond)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			first := tc.from.Truncate(time.Hour)
			end := tc.to.Add(time.Millisecond)
			stamp := end.Add(time.Minute)
			ties := []telemetry.ExperimentSessionTie{
				{Host: "h", SessionID: "priced", IssueKey: "SBX-1", WorkerRole: "worker", FoundBy: "title", StartedAt: first, EndedAt: &end, Version: 1},
				{Host: "h", SessionID: "idle", IssueKey: "SBX-1", WorkerRole: "worker", FoundBy: "title", StartedAt: first, EndedAt: &end, Version: 1},
			}
			sums := []telemetry.ExperimentSessionSum{
				{Host: "h", SessionID: "priced", IssueKey: "SBX-1", TieVersion: 1, Hours: 1, FirstHour: first,
					OpenMS: 1, States: []telemetry.ExperimentStateTime{{State: "model", MS: 1}}, ModelCalls: 1, PricedPUSD: big.NewInt(2_000_000_000_000), PublishedAt: stamp},
				{Host: "h", SessionID: "idle", IssueKey: "SBX-1", TieVersion: 1, Hours: 1, FirstHour: first,
					OpenMS: 1, States: []telemetry.ExperimentStateTime{{State: "parked", MS: 1}}, PublishedAt: stamp},
			}
			result := api.ExperimentSumsOfForTest(*api.NewExperimentReadingForTest(api.ExperimentReadingFieldsForTest{From: tc.from, To: tc.to, Ties: ties, Sums: sums}))
			total, cost, _ := api.ExperimentTotalsOfForTest(api.ExperimentSumsTotalForTest(result), nil)
			if cost.ModelCalls == nil || *cost.ModelCalls != 1 || cost.CallsUnknown != nil ||
				total.OpenMS != nil || core.Deref(total.OpenMSUnknown) != "source_precision" {
				t.Errorf("total = %s and cost = %s, want 1 call and unknown exact open time", experimentJSON(t, total), experimentJSON(t, cost))
			}
			if tc.wantKnownPrice {
				if cost.USD == nil || *cost.USD != 2 || cost.USDUnknown != nil {
					t.Errorf("cost = %s, want $2 with its priced call and the idle peer", experimentJSON(t, cost))
				}
			} else if cost.USD != nil || core.Deref(cost.USDUnknown) != "source_precision" {
				t.Errorf("cost = %s, want unknown USD when the rounded lower bound can hide tool activity", experimentJSON(t, cost))
			}
		})
	}
}
