package storeaudit_test

import (
	"archive/zip"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	audit "github.com/sjawhar/envoy/internal/storeaudit"
	"github.com/sjawhar/envoy/internal/storesites"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testnats/processhub"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

const relayLineAsWritten = `{"time":"2026-12-24T09:19:24.402874029Z","level":"WARN","msg":"listener could not resolve a CI copy reference; the consumer will retry it","machine_id":"gke","instance":"audit-host-1","ts":"2026-12-24T09:19:24.402865377Z","session_id":"storeaudit-ci-follower","subject":"notifications.github.storeaudit.audit.ci.workflow_job.completed","stream_seq":2,"error":"ENVOY_CI_COPIES is missing, and ENVOY_STREAMS_OPERATOR_MADE=1 makes no store: the topology Job makes it from its table, and a change to the Job's pod template runs the Job again (nats: stream not found)"}`

const (
	listenerCapLine = `{"time":"2026-12-25T11:16:24.815558897Z","level":"WARN","msg":"ENVOY_PERIOD_CAP is set, a test setting that no deployment sets: each periodic loop that can send a JetStream request, each retry of that work and the relay's redelivery of a CI copy reference it cannot resolve runs at most this long apart","machine_id":"gke","instance":"audit-host-1","cap":"3s"}`
	dispatchCapLine = `time=2026-12-25T11:16:36.267Z level=WARN msg="dispatch: DISPATCH_PERIOD_CAP is set, a test setting that no deployment sets: each periodic loop that can send a NATS JetStream request and each retry of the outbox and the delivery relay runs at most this long apart" cap=3s`
)

// TestTheAuditRequiresObservedRequestsAndCompleteRuns holds the audit's judgments to their inputs,
// without a hub: a server-observed request needs a confirmed record of its own connection and
// subject, and its failure names the record files' candidates of both; a trace line the rig cannot
// read or tie to a connection fails, and one it reads keeps the time its member traced it; a
// serving start that exits before the target stops it fails, and so does an untagged start that
// does not serve on a hub that holds every store its process needs at its start, and a first-hub run
// that never requests a store it needs or, in the storeaudit pass, reaches no open site of one; a
// line a start writes once the rig signalled it to stop names no store, and only a line that says a
// store is missing names it as missing; each start on a hub that lacks a store names it and runs on
// for the hold, and the report counts the lines that name it while the start serves; a missing-store
// hold needs two persisted retries, or two redeliveries of the relay's, after the naming line, each
// relay read at the time its member traced it; a kick waits until every candidate has ended and
// fails naming one that never does, and each connection it drops needs a reconnect line of its own
// name; a control needs a create or update a listed site of its process sends, in each source its
// grant can show one in; the first hub's Apply is held to each key of a configuration as the server
// answers it; a readiness read that waits for its answer delays no read after it; a driven session's
// consumer is no bind of the process; an event that only probes a store is driven where the run's
// settings reach the probe; and the stored reports of two builds are compared on their
// bound identities, complete runs, hub constraints, timing, phase evidence and least windows the
// register requires of each run, whatever both reports claim, and whole sets of requests, never
// repetition counts. One row starts a nats-server of its own, for the lines a real server writes.
func TestTheAuditRequiresObservedRequestsAndCompleteRuns(t *testing.T) {
	t.Run("production Bazel prerequisites", productionAttributionRequiresBazelPrerequisites)
	if os.Getenv("ENVOY_TEST_INDEX_ROUTE_CHILD") != "" {
		return
	}
	t.Run("bound stored reports", boundStoredReports)
	t.Run("observation waits for delayed event completion", func(t *testing.T) {
		pending := &recreation{done: make(chan struct{}), steps: "watch restored"}
		drove := driven{events: []string{"ci-verification-read: 404"}, recreating: pending}
		entered := make(chan struct{})
		completed := make(chan time.Time, 1)
		go func() {
			close(entered)
			completed <- drove.complete(t)
		}()
		testwait.Receive(t, "entry to event completion", entered)
		select {
		case at := <-completed:
			close(pending.done)
			t.Fatalf("event barrier completed at %s while CI-state recreation was still pending", at)
		case <-time.After(50 * time.Millisecond):
		}
		released := time.Now()
		close(pending.done)
		at := testwait.Receive(t, "the barrier after CI-state recreation", completed)
		if at.Before(released) || !slices.Equal(drove.events, []string{"ci-verification-read: 404", "ci-state-recreated: watch restored"}) {
			t.Fatalf("completed at %s before release %s, or lost driven events: %q", at, released, drove.events)
		}
		if at := (&driven{}).complete(t); !at.IsZero() {
			t.Fatalf("a start with no driven event reports an event barrier at %s", at)
		}
	})
	t.Run("recorder evidence sequence", recorderSequenceKeepsLastEvidence)
	t.Run("confirmed exact socket requests", func(t *testing.T) {
		candidate := siteRecord{ID: 1, Event: "candidate", Package: "github.com/nats-io/nats.go", Type: "JetStream", Method: "Subscribe", Subject: "$JS.API.STREAM.NAMES", Verb: "NAMES", LocalAddr: "127.0.0.1:40001", RemoteAddr: "127.0.0.1:4222"}
		observed := streamObservation{member: "n1", client: "127.0.0.1:40001", subject: "$JS.API.STREAM.NAMES", source: "n1:100"}
		confirmed := siteRecord{ID: 1, Event: "confirmed", LocalAddr: candidate.LocalAddr, RemoteAddr: candidate.RemoteAddr}
		second := candidate
		second.ID = 2
		secondConfirmed := confirmed
		secondConfirmed.ID = 2
		for _, row := range []struct {
			name         string
			events       []siteRecord
			observed     []streamObservation
			wantProblems int
		}{
			{"unhooked NAMES beside a bound durable", nil, []streamObservation{observed}, 1},
			{"sent candidate without completion", []siteRecord{candidate}, []streamObservation{observed}, 1},
			{"dropped candidate", []siteRecord{candidate, {ID: 1, Event: "dropped"}}, []streamObservation{observed}, 1},
			{"confirmed request", []siteRecord{candidate, confirmed}, []streamObservation{observed}, 0},
			{"confirmed request absent from server observations", []siteRecord{candidate, confirmed}, nil, 1},
			{"two confirmed requests absent from server observations", []siteRecord{candidate, confirmed, second, secondConfirmed}, nil, 2},
			{"surplus confirmation beside a real same-socket request", []siteRecord{candidate, confirmed, second, secondConfirmed}, []streamObservation{observed}, 1},
			{"surplus confirmation first beside a real same-socket request", []siteRecord{second, secondConfirmed, candidate, confirmed}, []streamObservation{observed}, 1},
			{"duplicate observation cannot cover a surplus confirmation", []siteRecord{candidate, confirmed, second, secondConfirmed}, []streamObservation{observed, observed}, 2},
			{"two real requests need two candidates", []siteRecord{candidate, confirmed}, []streamObservation{observed, {member: "n1", client: observed.client, subject: observed.subject, source: "n1:200"}}, 1},
			{"another socket cannot substitute", []siteRecord{candidate, confirmed}, []streamObservation{{member: "n1", client: "127.0.0.1:40002", subject: observed.subject, source: "n1:100"}}, 2},
			{"another member cannot substitute", []siteRecord{candidate, confirmed}, []streamObservation{{member: "n2", client: observed.client, subject: observed.subject, source: "n2:100"}}, 2},
			{"another exact subject cannot substitute", []siteRecord{candidate, confirmed}, []streamObservation{{member: "n1", client: observed.client, subject: "$JS.API.STREAM.INFO.KV_envoy_sessions", source: "n1:100"}}, 2},
			{"duplicate candidate id invalidates credit", []siteRecord{candidate, candidate, confirmed}, []streamObservation{observed}, 2},
			{"duplicate confirmation invalidates credit", []siteRecord{candidate, confirmed, confirmed}, []streamObservation{observed}, 2},
			{"duplicate observation fails without spending twice", []siteRecord{candidate, confirmed}, []streamObservation{observed, observed}, 1},
			{"unknown stream observation fails", nil, []streamObservation{{member: "n1", client: observed.client, subject: "$JS.API.STREAM.SNAPSHOT.KV_envoy_sessions", source: "n1:100"}}, 1},
		} {
			t.Run(row.name, func(t *testing.T) {
				records, problems := resolveRecords(row.events)
				problems = append(problems, unrecorded(row.observed, records, [][]siteRecord{row.events}, map[string]string{"4222": "n1", "4223": "n2"})...)
				if len(problems) != row.wantProblems {
					t.Fatalf("problems = %v, want %d", problems, row.wantProblems)
				}
			})
		}
		t.Run("repeated confirmed requests stay repeated", func(t *testing.T) {
			second := candidate
			second.ID = 2
			records, problems := resolveRecords([]siteRecord{candidate, confirmed, second, secondConfirmed})
			other := observed
			other.source = "n1:200"
			problems = append(problems, unrecorded([]streamObservation{observed, other}, records, nil, map[string]string{"4222": "n1"})...)
			if len(problems) != 0 {
				t.Fatal(problems)
			}
		})
		t.Run("an unanswered request names its record file's candidates", func(t *testing.T) {
			held := candidate
			held.Gated, held.TimeUnixNano = true, time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC).UnixNano()
			problems := unrecorded([]streamObservation{observed}, nil, [][]siteRecord{{held, {ID: 1, Event: "dropped"}}}, map[string]string{"4222": "n1"})
			const want = "start 1 candidate 1 opened at 2026-12-24T09:00:00Z, gated true: dropped"
			if len(problems) != 1 || !strings.HasSuffix(problems[0], want) {
				t.Fatalf("problems = %v, want one ending %q", problems, want)
			}
		})
		t.Run("confirmation preserves causal frames", func(t *testing.T) {
			var event siteRecord
			if err := json.Unmarshal([]byte(`{"id":9,"event":"candidate","subject":"$JS.API.STREAM.INFO.S","store":"S","frames":[{"function":"caller","file":"caller.go","line":7}]}`), &event); err != nil {
				t.Fatal(err)
			}
			records, problems := resolveRecords([]siteRecord{event, {ID: 9, Event: "confirmed"}})
			if len(problems) != 0 || len(records) != 1 || len(records[0].Frames) != 1 || records[0].Frames[0].Function != "caller" {
				t.Fatalf("records = %+v, problems = %v", records, problems)
			}
		})
		t.Run("enqueue after reconnect uses terminal socket endpoints", func(t *testing.T) {
			opened := candidate
			opened.LocalAddr, opened.RemoteAddr = "127.0.0.1:39999", "127.0.0.1:4223"
			records, problems := resolveRecords([]siteRecord{opened, confirmed})
			problems = append(problems, unrecorded([]streamObservation{observed}, records, nil, map[string]string{"4222": "n1", "4223": "n2"})...)
			if len(problems) != 0 {
				t.Fatalf("the receipt socket did not replace the opening socket: %v", problems)
			}
		})
	})
	t.Run("client ingress trace", func(t *testing.T) {
		for _, row := range []struct {
			name, line, subject string
			want                bool
			bad                 bool
			at                  string
		}{
			{"PUB", `[1] 2026/12/23 01:00:00.000001 [TRC] 127.0.0.1:40001 - cid:9 - "v:go:dispatch" - "RUN01/dispatch/machine" - <<- [PUB $JS.API.STREAM.NAMES _INBOX.x 2]`, "$JS.API.STREAM.NAMES", true, false, "2026/12/23 01:00:00.000001"},
			{"HPUB IPv6", `[1] 2026/12/23 01:00:02.500000 [TRC] [::1]:40001 - cid:9 - <<- [HPUB $JS.API.STREAM.INFO.S _INBOX.x 12 14]`, "$JS.API.STREAM.INFO.S", true, false, "2026/12/23 01:00:02.500000"},
			{"a client's line with no time", `[TRC] 127.0.0.1:40001 - cid:9 - <<- [PUB $JS.API.STREAM.NAMES _INBOX.x 2]`, "", false, true, ""},
			{"route forward", `[TRC] 127.0.0.1:40001 - rid:9 - <<- [PUB $JS.API.STREAM.NAMES _INBOX.x 2]`, "", false, false, ""},
			{"route HMSG", `[TRC] 127.0.0.1:40001 - rid:9 - <<- [HMSG RUN01 $JS.API.STREAM.NAMES 2 4]`, "", false, false, ""},
			{"system connection", `[TRC] SYSTEM - <<- [PUB $JS.API.STREAM.NAMES _INBOX.x 2]`, "", false, false, ""},
			{"outgoing", `[TRC] 127.0.0.1:40001 - cid:9 - ->> [MSG $JS.API.STREAM.NAMES 1 2]`, "", false, false, ""},
			{"payload is not ingress", `[TRC] 127.0.0.1:40001 - cid:9 - <<- MSG_PAYLOAD: ["$JS.API.STREAM.NAMES"]`, "", false, false, ""},
			{"bad PUB arity", `[TRC] 127.0.0.1:40001 - cid:9 - <<- [PUB $JS.API.STREAM.NAMES]`, "", false, true, ""},
			{"bad byte count", `[TRC] 127.0.0.1:40001 - cid:9 - <<- [PUB $JS.API.STREAM.NAMES _INBOX.x nope]`, "", false, true, ""},
			{"unparseable endpoint", `[TRC] localhost:40001 - cid:9 - <<- [PUB $JS.API.STREAM.NAMES _INBOX.x 2]`, "", false, true, ""},
		} {
			t.Run(row.name, func(t *testing.T) {
				got, ok, err := parseIngress("n1", 17, row.line)
				if ok != row.want || (err != nil) != row.bad || got.subject != row.subject {
					t.Fatalf("observation = %+v, %t, %v", got, ok, err)
				}
				if ok && got.source != "n1:17" {
					t.Fatalf("source = %q", got.source)
				}
				if ok && got.at.Format(traceTime) != row.at {
					t.Fatalf("traced at %s, want %s", got.at.Format(traceTime), row.at)
				}
			})
		}
		for _, subject := range []string{"$JS.API.STREAM.", "$JS.API.STREAM.INFO", "$JS.API.STREAM.MSG.GET", "$JS.API.STREAM.NAMES.extra", "$JS.API.STREAM.SNAPSHOT.S"} {
			if _, ok := streamRequest(subject); ok {
				t.Errorf("classified malformed or unknown subject %q", subject)
			}
		}
		acc := &runAccount{name: "RUN01", public: "ADMIN"}
		for _, conn := range []connection{{Account: "RUN01", User: "ADMIN"}, {Account: "$SYS", User: "system"}, {Account: "HUB", User: "hub"}, {Account: "RUN01", Name: adminName(acc)}} {
			if !rigConnection(conn, acc) {
				t.Errorf("rig connection counted as process: %+v", conn)
			}
		}
		if rigConnection(connection{Account: "RUN01", User: "dispatch/machine", Name: "dispatch"}, acc) {
			t.Fatal("the process's own connection was excluded")
		}
		var evidence result
		evidence.observeSubject("$JS.API.STREAM.SNAPSHOT.S", sourceSubscriber)
		if len(evidence.ObservationProblems) != 1 {
			t.Fatal("unknown raw evidence disappeared")
		}
	})
	t.Run("serving process lifetime", func(t *testing.T) {
		for _, row := range []struct {
			name   string
			starts []startReport
			want   int
		}{
			{"zero exit after serving", []startReport{{ServedAfter: "1s", ReadinessRead: true, Exited: true, ExitCode: 0}}, 1},
			{"nonzero exit after serving", []startReport{{ServedAfter: "1s", ReadinessRead: true, Exited: true, ExitCode: 7}}, 1},
			{"target stops serving process", []startReport{{ServedAfter: "1s", ReadinessRead: true, ExitCode: 0}}, 0},
			{"empty hub refuses start", []startReport{{Exited: true, ExitCode: 1}}, 0},
			{"restart exits too", []startReport{{ServedAfter: "1s", ReadinessRead: true}, {ServedAfter: "1s", ReadinessRead: true, Exited: true}}, 1},
		} {
			t.Run(row.name, func(t *testing.T) {
				if got := servingExits(row.starts); len(got) != row.want {
					t.Fatalf("judgment = %v, want %d failures", got, row.want)
				}
			})
		}
	})
	t.Run("a start that serves without a store names it at least twice in two log periods", func(t *testing.T) {
		const store = "KV_envoy_merge_state"
		for _, row := range []struct {
			name   string
			starts []startReport
			want   int
		}{
			{"two lines in each start", []startReport{{ServedAfter: "1s", NamedServing: new(2), Observation: audit.Observation{Served: 2 * logPeriod}}, {ServedAfter: "1s", NamedServing: new(3), Observation: audit.Observation{Served: 3 * logPeriod}}}, 0},
			{"one line in the restart", []startReport{{ServedAfter: "1s", NamedServing: new(2), Observation: audit.Observation{Served: 2 * logPeriod}}, {ServedAfter: "1s", NamedServing: new(1), Observation: audit.Observation{Served: 2 * logPeriod}}}, 1},
			{"a start shorter than two log periods", []startReport{{ServedAfter: "1s", NamedServing: new(2), Observation: audit.Observation{Served: 2*logPeriod - time.Millisecond}}}, 1},
			{"starts that serve no point", []startReport{{}, {}}, 0},
		} {
			if got := repeatProblems(row.starts, store); len(got) != row.want {
				t.Errorf("%s: judgment = %q, want %d failures", row.name, got, row.want)
			}
		}
		output := `{"time":"2026-12-25T02:33:56.9Z","level":"WARN","msg":"a missing store"}` + "\n" +
			`time=2026-12-25T02:33:57.000Z level=WARN msg="a missing store"` + "\n" +
			`{"time":"2026-12-25T02:33:58Z","level":"WARN","msg":"a missing store"}` + "\n" +
			`{"time":"2026-12-25T02:33:59Z","level":"INFO","msg":"another line"}` + "\n"
		names := func(line string) bool { return strings.Contains(line, "a missing store") }
		if got, err := namedSince(output, names, time.Date(2026, 12, 25, 2, 33, 57, 0, time.UTC)); len(got) != 2 || err != nil {
			t.Errorf("the lines at the serving point and after it are %v (%v), want 2", got, err)
		}
	})
	t.Run("a start that serves counts the lines that name each store its hub lacks, and a missing-alone run's its one store's too", func(t *testing.T) {
		const silent, named = "KV_envoy_merge_state", "KV_envoy_private_projects"
		message := func(store string) missingMessage {
			return missingMessage{text: store + notMadeByTheVariable + topologyJobRepair, answered: true}
		}
		line := func(at string) string {
			return "time=" + at + ` level=WARN msg="dispatch: the private-projects bucket is missing" error="` + message(named).text + ` (nats: bucket not found)"` + "\n"
		}
		output := line("2026-12-25T02:33:56.9Z") + line("2026-12-25T02:33:57.1Z") + line("2026-12-25T02:34:00.1Z")
		served := time.Date(2026, 12, 25, 2, 33, 57, 0, time.UTC)
		both, alone := map[string]missingMessage{silent: message(silent), named: message(named)}, map[string]missingMessage{named: message(named)}
		const lines = `{"store":"KV_envoy_private_projects","lines":2,"at":["2026-12-25T02:33:57.1Z","2026-12-25T02:34:00.1Z"]}`
		for _, row := range []struct {
			name       string
			r          run
			served     time.Time
			each, only string
		}{
			{"an own-hub run", run{missing: both}, served, `[{"store":"KV_envoy_merge_state","lines":0,"at":[]},` + lines + `]`, ""},
			{"a missing-alone run", run{missing: alone, lacks: named}, served, `[` + lines + `]`, "2"},
			{"a missing-alone run's start that served no point", run{missing: alone, lacks: named}, time.Time{}, "", "0"},
			{"a run whose hub lacks no store", run{}, served, "", ""},
		} {
			var start startReport
			if err := countNaming(&start, row.r, output, row.served); err != nil {
				t.Fatal(err)
			}
			encoded, err := json.Marshal(start)
			if err != nil {
				t.Fatal(err)
			}
			var report map[string]json.RawMessage
			if err := json.Unmarshal(encoded, &report); err != nil {
				t.Fatal(err)
			}
			if each, only := string(report["missing_stores_named_after_serving"]), string(report["naming_lines_after_serving"]); each != row.each || only != row.only {
				t.Errorf("%s: the report counts %s and %q for the one store, want %s and %q", row.name, each, only, row.each, row.only)
			}
		}
	})
	t.Run("a missing-alone run's report says that a start may stop only where it may", func(t *testing.T) {
		list := register(t)
		for _, name := range audit.Switched {
			p := processNamed(t, list, name)
			for _, store := range audit.MissingAloneStores(list, p) {
				must := missingAloneRun(t, list, p, store, untagged).required.Serves
				for _, b := range builds {
					r := missingAloneRun(t, list, p, store, b)
					if says := strings.Contains(strings.Join(r.notes, "\n"), "may stop"); says != (!r.required.Read && !must) {
						t.Errorf("%s %s without %s: the notes %q say that a start may stop: %t, where each untagged start must serve: %t", name, b, store, r.notes, says, must)
					}
				}
			}
		}
	})
	t.Run("a missing-alone run serves, holds, repeats and retries as its store's opens do", func(t *testing.T) {
		list := register(t)
		for _, name := range audit.Switched {
			p := processNamed(t, list, name)
			for _, store := range audit.MissingAloneStores(list, p) {
				r := missingAloneRun(t, list, p, store, untagged)
				got := storedPhases{serves: r.required.Serves, read: r.required.Read, hold: r.required.Hold,
					serving: r.required.Serving, event: strings.Join(r.required.RetryEvents, " ")}
				want := storedMissing[name][store]
				want.event, _, _ = strings.Cut(want.event, ":")
				if got != want {
					t.Errorf("%s without %s: the rig observes %+v, want %+v", name, store, got, want)
				}
			}
		}
	})
	t.Run("a line a start writes as it stops names no store", func(t *testing.T) {
		const served = `{"level":"INFO","msg":"listener opened KV_envoy_sessions"}`
		const stopping = `{"level":"WARN","msg":"session reaper could not settle the session bucket's maximum age","error":"KV_envoy_sessions STREAM.INFO: no send answered when the wait ended: context canceled"}`
		cmd := exec.Command("/bin/sh", "-c", `trap 'echo "$STOPPING"; exit 0' TERM; echo "$SERVED"; while :; do sleep 0.1; done`)
		cmd.Env = append(os.Environ(), "SERVED="+served, "STOPPING="+stopping)
		s := &started{Process: cmdtest.Start(t, "a start that writes as it stops", cmd), began: time.Now()}
		s.WaitForOutput(t, served)
		if s.stop(t) {
			t.Fatal("the start exited before the rig stopped it")
		}
		stores := []string{"KV_envoy_sessions"}
		if all := namingLines(s.Output.String(), stores); !slices.Equal(all, []string{served, stopping}) {
			t.Fatalf("the start's lines that name a store are %q, want the one it ran with and the one it stopped with", all)
		}
		if named := namingLines(s.beforeStop(), stores); !slices.Equal(named, []string{served}) {
			t.Fatalf("the start's lines before its stop that name a store are %q, want only %q", named, served)
		}
	})
	t.Run("an account problem fails a storeaudit run too", func(t *testing.T) {
		judged := &errorsOf{TB: t}
		judgeRun(judged, &result{Report: audit.Report{Process: storesites.WebhookListener, Build: storeaudit, Account: "RUN01", AccountProblems: []string{"a connection in RUN02"}}})
		if !slices.ContainsFunc(judged.errors, func(e string) bool { return strings.Contains(e, "a connection in RUN02") }) {
			t.Fatalf("the storeaudit run's judgment is %q, which names no account problem", judged.errors)
		}
	})
	t.Run("a storeaudit run fails on each site it reached whose row lists no reach of its process under the run's settings", func(t *testing.T) {
		list := register(t)
		run := productionRun(processNamed(t, list, storesites.Dispatch), firstHub, storeaudit, true).settings
		without := run.With(storesites.Settings{"DISPATCH_APP_CLIENT_ID": ""})
		var listed, conditional, foreign storesites.SiteKey
		for _, site := range list.Sites {
			switch {
			case len(site.Reached) == 0:
			case !slices.ContainsFunc(site.Reached, func(r storesites.Reach) bool { return r.Process == storesites.Dispatch }):
				foreign = site.SiteKey
			case len(reachesOf(site, storesites.Dispatch, run)) == 0:
			case len(reachesOf(site, storesites.Dispatch, without)) == 0:
				conditional = site.SiteKey
			default:
				listed = site.SiteKey
			}
		}
		none := storesites.SiteKey{}
		if listed == none || conditional == none || foreign == none {
			t.Fatalf("the register holds no site of each form: listed %q, under a setting %q, of other processes alone %q", listed, conditional, foreign)
		}
		for _, row := range []struct {
			name     string
			settings storesites.Settings
			want     []storesites.SiteKey
		}{
			{"the settings each listed reach needs", run, []storesites.SiteKey{foreign}},
			{"no App client id", without, []storesites.SiteKey{conditional, foreign}},
		} {
			t.Run(row.name, func(t *testing.T) {
				judged := &errorsOf{TB: t}
				judgeRun(judged, &result{Report: audit.Report{Process: storesites.Dispatch, Build: storeaudit, Hub: firstHub, Account: "RUN01", Settings: row.settings}, reached: map[storesites.SiteKey]bool{listed: true, conditional: true, foreign: true}})
				if len(judged.errors) != len(row.want) {
					t.Fatalf("the judgment is %q, want one failure for each of %q", judged.errors, row.want)
				}
				for _, site := range row.want {
					if !slices.ContainsFunc(judged.errors, func(e string) bool {
						return strings.HasPrefix(e, storesites.Dispatch+" ") && strings.Contains(e, site.String())
					}) {
						t.Errorf("the judgment is %q, which names no reach of %s by %s", judged.errors, site, storesites.Dispatch)
					}
				}
			})
		}
	})
	t.Run("a run of the added-settings pair that requests no store fails the pair", func(t *testing.T) {
		none, some := &result{}, &result{requested: map[storeVerb]bool{{store: "KV_envoy_sessions"}: true}}
		if problems := addedSettingsProblems("webhook-listener", none, none); len(problems) != 2 {
			t.Fatalf("two runs that request no store fail with %q, want both runs named", problems)
		}
		if problems := addedSettingsProblems("webhook-listener", some, some); len(problems) != 0 {
			t.Fatalf("two runs that request the same store fail with %q", problems)
		}
	})
	t.Run("each start on a hub that holds every store its process needs at its start serves, in either build", func(t *testing.T) {
		served := startReport{ServedAfter: "1s", PeriodCapLine: dispatchCapLine}
		unserved := startReport{PeriodCapLine: dispatchCapLine}
		exited := startReport{PeriodCapLine: dispatchCapLine, Exited: true, ExitCode: 1}
		for _, row := range []struct {
			name        string
			process     string
			starts      []startReport
			startsServe bool
			failures    int
		}{
			{"each start served", storesites.WebhookListener, []startReport{served, served}, true, 0},
			{"a restart that served no point", storesites.WebhookListener, []startReport{served, unserved}, true, 1},
			{"starts that exited before serving", storesites.Dispatch, []startReport{exited, exited}, true, 2},
			{"a hub that lacks a store the process needs at its start", storesites.WebhookListener, []startReport{unserved, unserved}, false, 0},
		} {
			for _, b := range builds {
				t.Run(row.name+", "+string(b), func(t *testing.T) {
					judged := &errorsOf{TB: t}
					judgeRun(judged, &result{Report: audit.Report{Process: row.process, Build: b, Hub: firstHub, Account: "RUN01", Starts: row.starts}, startsServe: row.startsServe})
					if len(judged.errors) != row.failures {
						t.Fatalf("the judgment is %q, want %d failures", judged.errors, row.failures)
					}
				})
			}
		}
	})
	t.Run("each start of a run opened a connection", func(t *testing.T) {
		began := []time.Time{time.Unix(100, 0), time.Unix(200, 0)}
		for _, row := range []struct {
			name     string
			opened   []time.Time
			failures int
		}{
			{"one in each start", []time.Time{time.Unix(101, 0), time.Unix(201, 0)}, 0},
			{"none in the restart", []time.Time{time.Unix(101, 0), time.Unix(102, 0)}, 1},
			{"none at all, as a binary that exits at its start opens none", nil, 2},
		} {
			judged := &errorsOf{TB: t}
			judgeRun(judged, &result{Report: audit.Report{Process: storesites.Dispatch, Build: storeaudit, Hub: emptyHub, Account: "RUN01", AccountProblems: unconnectedStarts(row.opened, began)}})
			if len(judged.errors) != row.failures {
				t.Errorf("%s: the judgment is %q, want %d failures", row.name, judged.errors, row.failures)
			}
		}
	})
	t.Run("a start that served was read for readiness at least once, where the run reads it", func(t *testing.T) {
		read := startReport{ServedAfter: "1s", PeriodCapLine: dispatchCapLine, ReadinessRead: true, ReadinessReads: 60}
		unread := startReport{ServedAfter: "1s", PeriodCapLine: dispatchCapLine}
		for _, row := range []struct {
			name        string
			build       build
			starts      []startReport
			readsJudged bool
			failures    int
		}{
			{"each start read", untagged, []startReport{read, read}, true, 0},
			{"a restart read not once", untagged, []startReport{read, unread}, true, 1},
			{"a run that reads no readiness", untagged, []startReport{unread, unread}, false, 0},
			{"a storeaudit run, which only records sites", storeaudit, []startReport{unread, unread}, true, 0},
		} {
			judged := &errorsOf{TB: t}
			judgeRun(judged, &result{Report: audit.Report{Process: storesites.Dispatch, Build: row.build, Hub: firstHub, Account: "RUN01", Starts: row.starts}, startsServe: true, readsJudged: row.readsJudged})
			if len(judged.errors) != row.failures {
				t.Errorf("%s: the judgment is %q, want %d failures", row.name, judged.errors, row.failures)
			}
		}
	})
	t.Run("a run's starts last its floor together, but for a process that stopped its last start", func(t *testing.T) {
		served := startReport{ServedAfter: "1s", PeriodCapLine: dispatchCapLine}
		waits := startReport{PeriodCapLine: dispatchCapLine}
		stopped := startReport{PeriodCapLine: dispatchCapLine, Exited: true, ExitCode: 1}
		for _, row := range []struct {
			name        string
			starts      []startReport
			startsServe bool
			lasted      time.Duration
			failures    int
			excused     bool
		}{
			{"starts that lasted it", []startReport{served, served}, true, 30 * time.Second, 0, false},
			{"starts shorter than it", []startReport{served, served}, true, 12 * time.Second, 1, false},
			{"a process that waited for less than it", []startReport{waits, waits}, false, 12 * time.Second, 1, false},
			{"a process that stopped both starts, as one that lacks a store may", []startReport{stopped, stopped}, false, 220 * time.Millisecond, 0, true},
			{"a process that stopped its first start and waited in its last", []startReport{stopped, waits}, false, 12 * time.Second, 1, false},
			{"a process that stopped its last start, where each must serve", []startReport{served, stopped}, true, 12 * time.Second, 2, false},
		} {
			for _, b := range builds {
				judged := &errorsOf{TB: t}
				res := &result{Report: audit.Report{Process: storesites.Dispatch, Build: b, Hub: ownHub, Account: "RUN01", Starts: row.starts}, startsServe: row.startsServe, floor: 30 * time.Second, lasted: row.lasted}
				judgeRun(judged, res)
				if len(judged.errors) != row.failures {
					t.Errorf("%s, %s: the judgment is %q, want %d failures", row.name, b, judged.errors, row.failures)
				}
				if row.failures > 0 && !strings.Contains(strings.Join(judged.errors, "\n"), "lasted "+row.lasted.String()+" together, less than the run's floor of 30s") {
					t.Errorf("%s, %s: the judgment %q gives no figure", row.name, b, judged.errors)
				}
				if excused := floorExcuse(res) != ""; excused != row.excused {
					t.Errorf("%s, %s: the report says that the floor is not judged: %t, want %t", row.name, b, excused, row.excused)
				}
			}
		}
	})
	t.Run("each start warns that the rig's timing setting caps its periods", func(t *testing.T) {
		listener, dispatch := map[string]string{"ENVOY_PERIOD_CAP": periodCap.String()}, map[string]string{"DISPATCH_PERIOD_CAP": periodCap.String()}
		other := `time=2026-12-25T02:35:37.562Z level=INFO msg="dispatch: no connection budget is set"` + "\n"
		for _, row := range []struct {
			name, output string
			timing       map[string]string
			failures     int
		}{
			{"a listener's warning", listenerCapLine + "\n", listener, 0},
			{"Dispatch's warning among its lines", other + dispatchCapLine + "\n" + other, dispatch, 0},
			{"no warning", other, dispatch, 1},
			{"a start that failed before it read the setting", "", listener, 1},
			{"the other program's warning", dispatchCapLine + "\n", listener, 1},
			{"another cap", strings.Replace(dispatchCapLine, "cap="+periodCap.String(), "cap=30s", 1) + "\n", dispatch, 1},
			{"no warning's level", strings.Replace(dispatchCapLine, "level=WARN", "level=INFO", 1) + "\n", dispatch, 1},
		} {
			for _, b := range builds {
				judged := &errorsOf{TB: t}
				judgeRun(judged, &result{Report: audit.Report{Process: storesites.Dispatch, Build: b, Hub: emptyHub, Account: "RUN01", Timing: row.timing, Starts: []startReport{{PeriodCapLine: periodCapLine(row.output, row.timing)}}}})
				if len(judged.errors) != row.failures {
					t.Errorf("%s, %s: the judgment is %q, want %d failures", row.name, b, judged.errors, row.failures)
				}
			}
		}
	})
	t.Run("a run on the first hub fails on each store it needs that it never requested, and in the storeaudit pass on each open site it never reached", func(t *testing.T) {
		list := register(t)
		for _, name := range []string{storesites.WebhookListener, storesites.Dispatch} {
			p := processNamed(t, list, name)
			settings := productionRun(p, firstHub, untagged, true).settings
			needed, opens := audit.NeededStores(list, p.Name, settings), opensOf(list, p.Name, settings)
			if len(needed) < 2 || len(opens) < 2 {
				t.Fatalf("%s needs %v and opens them at %v, fewer than two", p.Name, needed, opens)
			}
			start := startReport{ServedAfter: "1s", PeriodCapLine: dispatchCapLine}
			showed := result{Report: audit.Report{Process: p.Name, Hub: firstHub, Account: "RUN01", Settings: settings, Starts: []startReport{start, start}}, startsServe: true}
			for _, b := range builds {
				res := showed
				res.Build = b
				want := "never requested " + needed[0] + ","
				for _, store := range needed[1:] {
					res.Requested = append(res.Requested, "INFO "+store)
				}
				if b == storeaudit {
					res.Requested = append(res.Requested, "INFO "+needed[0])
					res.reached = map[storesites.SiteKey]bool{}
					for _, site := range opens[1:] {
						res.reached[site] = true
					}
					want = "reached no open site " + opens[0].String() + ";"
				}
				judged := &errorsOf{TB: t}
				judgeFirstHub(judged, list, &res)
				if len(judged.errors) != 1 || !strings.Contains(judged.errors[0], want) {
					t.Errorf("%s %s: the judgment is %q, want one failure that says %q", p.Name, b, judged.errors, want)
				}
			}
		}
	})
	t.Run("a control sees a create or update a listed site of its process sends in each source its grant can show one in", func(t *testing.T) {
		list := register(t)
		p := processNamed(t, list, storesites.Dispatch)
		settings := productionRun(p, controlHub, untagged, false).settings
		const store = "KV_envoy_webhook_redelivery"
		create, update := storeVerb{store: store, verb: storesites.VerbCreate}, storeVerb{store: store, verb: storesites.VerbUpdate}
		if !gatedWrites(list, p.Name, settings)[create] {
			t.Fatalf("the register lists no create of %s by %s", store, p.Name)
		}
		permits, refuses := releaseGrant(t, p, settings), natsgrant.Permissions{Publish: []string{"$JS.API.INFO"}}
		if !create.allowed(permits) || create.allowed(refuses) {
			t.Fatalf("the release's grant allows the create of %s: %t, and a grant of $JS.API.INFO alone: %t", store, create.allowed(permits), create.allowed(refuses))
		}
		both := []string{sourceAuditEvents, sourceSubscriber}
		for _, row := range []struct {
			name     string
			grant    natsgrant.Permissions
			written  []storeVerb
			by       []string
			failures int
		}{
			{"a delete alone", permits, []storeVerb{{store: store, verb: storesites.VerbDelete}}, both, 2},
			{"a restore alone", permits, []storeVerb{{store: store, verb: storesites.VerbRestore}}, both, 2},
			{"a create of a store no listed site of the process creates", permits, []storeVerb{{store: "KV_envoy_sessions", verb: storesites.VerbCreate}}, both, 2},
			{"a delete and the create a listed site sends", permits, []storeVerb{{store: store, verb: storesites.VerbDelete}, create}, both, 0},
			{"the update a listed site sends", permits, []storeVerb{update}, both, 0},
			{"a permitted create no audit event shows", permits, []storeVerb{create}, []string{sourceSubscriber}, 1},
			{"a permitted create the request subscriber misses", permits, []storeVerb{create}, []string{sourceAuditEvents}, 1},
			{"a refused create a violations line shows", refuses, []storeVerb{create}, []string{sourceViolations}, 0},
			{"a refused create no violations line shows", refuses, nil, nil, 1},
		} {
			t.Run(row.name, func(t *testing.T) {
				res := &result{Report: audit.Report{Process: p.Name, Build: untagged, Settings: settings, Writes: map[string][]string{}}, requested: map[storeVerb]bool{}, written: map[string]map[storeVerb]bool{}}
				for _, source := range row.by {
					for _, write := range row.written {
						res.observeRequest(write, source, write.String())
					}
				}
				judged := &errorsOf{TB: t}
				judgeControlWrites(judged, list, res, row.grant)
				if len(judged.errors) != row.failures {
					t.Fatalf("the control's judgment of %v seen by %v is %q, want %d failures", row.written, row.by, judged.errors, row.failures)
				}
			})
		}
	})
	t.Run("a create a real server refuses shows in its violations line alone, and a permitted one in the other two sources", func(t *testing.T) {
		list := register(t)
		p := processNamed(t, list, storesites.WebhookListener)
		id := identityOf(p, p.Settings)
		grant := releaseGrant(t, p, p.Settings)
		refused := storeVerb{store: "KV_" + consumernames.SessionBucket, verb: storesites.VerbCreate}
		permitted := storeVerb{store: "KV_" + bus.DPoPProofBucket, verb: storesites.VerbCreate}
		if refused.allowed(grant) || !permitted.allowed(grant) {
			t.Fatalf("%s's grant allows %s: %t, and %s: %t", p.Name, refused, refused.allowed(grant), permitted, permitted.allowed(grant))
		}
		seed, public := testnats.User(t)
		acc := &runAccount{name: "RUN01", seed: seed, public: public}
		password := rand.Text()
		c := oneMember(t, acc, id, password, grant)
		l := c.subscribe(t, acc)
		marks := c.outputMarks()
		conn, err := nats.Connect(c.URLs[0], nats.UserInfo(id.user(), password), nats.Name(p.Name), nats.ErrorHandler(func(*nats.Conn, *nats.Subscription, error) {}))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(conn.Close)
		for _, create := range []storeVerb{refused, permitted} {
			config := fmt.Sprintf(`{"name":%q,"subjects":["$KV.%s.>"],"storage":"memory"}`, create.store, strings.TrimPrefix(create.store, "KV_"))
			if err := conn.PublishRequest("$JS.API.STREAM.CREATE."+create.store, nats.NewInbox(), []byte(config)); err != nil {
				t.Fatal(err)
			}
		}
		if err := conn.Flush(); err != nil {
			t.Fatal(err)
		}
		testwait.Until(t, "the audit event of the permitted create", func() (int, bool) { return len(l.events.messages), len(l.events.messages) > 0 })
		c.drained(t, l, acc)
		res := &result{Report: audit.Report{Process: p.Name, Build: untagged, Hub: ownHub, Account: acc.name, Writes: map[string][]string{}}, requested: map[storeVerb]bool{}, written: map[string]map[storeVerb]bool{}}
		c.readWrites(t, res, l, marks, acc)
		for source, want := range map[string]storeVerb{sourceViolations: refused, sourceAuditEvents: permitted, sourceSubscriber: permitted} {
			if got := res.written[source]; len(got) != 1 || !got[want] {
				t.Errorf("the %s show the writes %v, want %s alone", source, got, want)
			}
		}
		judged := &errorsOf{TB: t}
		judgeNoWrites(judged, res)
		if len(res.ObservationProblems) != 0 || !slices.ContainsFunc(judged.errors, func(e string) bool {
			return strings.Contains(e, sourceViolations) && strings.Contains(e, refused.store)
		}) {
			t.Errorf("the judgment of a run that sent the refused create is %q (problems %q), which names it by no violations line; the server's output:\n%s", judged.errors, res.ObservationProblems, c.Members[0].Output.String())
		}
	})
	t.Run("the first hub's Apply is held to each key of a configuration as the server answers it", func(t *testing.T) {
		before := json.RawMessage(`{"name":"KV_x","num_replicas":1,"allow_atomic":true,"allow_batched":true,"metadata":{"_nats.ver":"2.15.4"}}`)
		after := json.RawMessage(`{"name":"KV_x","num_replicas":3,"metadata":{"_nats.ver":"2.15.4","_nats.level":"1"}}`)
		want := []string{"allow_atomic true -> <nil>", "allow_batched true -> <nil>", "num_replicas 1 -> 3"}
		if got := configChanges(t, before, after); !slices.Equal(got, want) {
			t.Fatalf("the changes are %q, want %q", got, want)
		}
	})
	t.Run("the first hub's makers run until it holds each store the owning code makes", func(t *testing.T) {
		owned := ownedStores(register(t), firstHubMakers(t, register(t)))
		before := map[string]json.RawMessage{}
		for _, store := range owned {
			before[store] = json.RawMessage(`{}`)
		}
		if unmade := unmadeStores(owned, before); len(unmade) != 0 {
			t.Fatalf("a hub that holds each of %v lacks %v", owned, unmade)
		}
		for _, bucket := range []string{bus.MergeStateBucket, bus.WebhookRedeliveryBucket} {
			store := "KV_" + bucket
			lacking := maps.Clone(before)
			delete(lacking, store)
			if unmade := unmadeStores(owned, lacking); !slices.Equal(unmade, []string{store}) {
				t.Errorf("a hub that lacks %s, which the owning code makes, lacks %v of the stores it is waited for", store, unmade)
			}
		}
	})
	t.Run("only a line that says a store is missing names it so", func(t *testing.T) {
		source, err := os.ReadFile(filepath.Join(moduleRoot, "internal", "bus", "start_wait.go"))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(source), strconv.Quote(leaderWait)) {
			t.Fatalf("internal/bus logs no wait for a leader as %q", leaderWait)
		}
		const store = "KV_envoy_merge_state"
		waits := `time=2026-12-25T02:31:51.1Z level=WARN msg="` + leaderWait + `" stream=` + store + ` behind="the stream has no leader yet" retry_in=25ms`
		missing := `time=2026-12-25T02:31:51.1Z level=WARN msg="merge state pass could not list the records" loop=merge-state error="` + store + notMadeByTheVariable + topologyJobRepair + ` (nats: bucket not found)"`
		applied := `time=2026-12-25T02:31:51.1Z level=WARN msg="envoy nats kv bucket not applied yet, waiting" bucket=envoy_merge_state retry_in=25ms`
		if got := waitedLines([]string{waits, missing, applied}, []string{store}, nil); !slices.Equal(got, []string{missing, applied}) {
			t.Fatalf("the lines that name %s as missing or waited for are %q, want the last two of three", store, got)
		}
		list := register(t)
		p := processNamed(t, list, storesites.WebhookListener)
		messages := missingMessages(t, list, p.Name, productionRun(p, appliedHub, untagged, true).settings)
		opened := func(bucket, cause string) string {
			return `{"level":"ERROR","msg":"legion agent registry unavailable: could not open the ` + bucket + ` bucket (a missing grant is the usual cause)","bucket":"` + bucket + `","error":"` + cause + `"}`
		}
		const agents, sessions = "KV_legion_agents", "KV_envoy_sessions"
		for _, row := range []struct {
			name, line, store string
			missing           bool
		}{
			{"an open that timed out, in a line that says a missing grant is the usual cause", opened("legion_agents", "context deadline exceeded"), agents, false},
			{"an open that found the bucket missing", opened("legion_agents", agents+notMadeByTheVariable+topologyJobRepair+" (nats: bucket not found)"), agents, true},
			{"a store whose row the process's table lacks, which names another repair", opened("legion_agents", agents+notMadeByTheVariable+sessionListenerRepair+" (nats: bucket not found)"), agents, true},
			{"a copied bucket's own message", opened("envoy_sessions", sessions+": "+bus.ErrBucketMissing.Error()), sessions, true},
			{"a copied bucket's open that timed out", opened("envoy_sessions", "context deadline exceeded"), sessions, false},
		} {
			if got := waitedLines([]string{row.line}, []string{row.store}, messages); len(got) > 0 != row.missing {
				t.Errorf("%s: the lines that name %s as missing are %q, want one: %t", row.name, row.store, got, row.missing)
			}
		}
	})
	t.Run("each start on a hub that lacks a store names it, and runs on for the hold after that", func(t *testing.T) {
		list := register(t)
		p := processNamed(t, list, storesites.Dispatch)
		messages := missingMessages(t, list, p.Name, productionRun(p, emptyHub, untagged, true).settings)
		const store = "ENVOY_NOTIFICATIONS"
		names := []string{`time=2026-12-25T11:16:36.267Z level=ERROR msg="dispatch: refusing the start" stream=` + store + ` error="` + messages[store].text + ` (nats: stream not found)"`}
		other := []string{`time=2026-12-25T11:16:36.267Z level=INFO msg="dispatch: reads the stream" stream=` + store}
		crashed := startReport{Exited: true, ExitCode: 2}
		for _, row := range []struct {
			name   string
			waited [][]string
			failed []string
		}{
			{"both starts name it", [][]string{names, names}, nil},
			{"a restart that ended with no line", [][]string{names, nil}, []string{"start 2"}},
			{"a first start whose lines say no store is missing", [][]string{other, names}, []string{"start 1"}},
		} {
			problems := unnamedStarts(&result{Report: audit.Report{Starts: []startReport{crashed, crashed}}, waitedEach: row.waited}, messages)
			if !slices.EqualFunc(problems, row.failed, strings.HasPrefix) {
				t.Errorf("%s: the judgment is %q, want one failure of each of %v", row.name, problems, row.failed)
			}
		}
		const hold = 4 * time.Second
		long, short := startReport{Observation: audit.Observation{Barrier: audit.BarrierNamed, Lasted: hold}}, startReport{Observation: audit.Observation{Barrier: audit.BarrierNamed, Lasted: time.Second}}
		for _, row := range []struct {
			name   string
			starts []startReport
			failed []string
		}{
			{"starts that ran on for it", []startReport{long, long}, nil},
			{"a start stopped before it", []startReport{long, short}, []string{"start 2"}},
			{"a start the rig saw no line of", []startReport{{}, long}, []string{"start 1"}},
			{"a start that ended by itself", []startReport{{Exited: true}, long}, nil},
		} {
			if problems := shortHolds(row.starts, hold); !slices.EqualFunc(problems, row.failed, strings.HasPrefix) {
				t.Errorf("%s: the judgment is %q, want one failure of each of %v", row.name, problems, row.failed)
			}
		}
	})
	t.Run("persisted retry evidence", func(t *testing.T) {
		proof := audit.RetryProgress{EventID: 42, Initial: 4, Final: 4, NamedAt: "2026-12-24T04:57:01.875Z"}
		if proof.Complete() {
			t.Fatal("the naming attempt counted as a retry")
		}
		proof.Final = 5
		if proof.Complete() {
			t.Fatal("one subsequent attempt counted as two retries")
		}
		proof.Final, proof.Failures = 6, 1
		if proof.Complete() {
			t.Fatal("another failure counted as a missing-store retry")
		}
		proof.Failures = 2
		if !proof.Complete() {
			t.Fatal("two subsequent attempts were not enough")
		}
		list := register(t)
		p := processNamed(t, list, storesites.Dispatch)
		settings := productionRun(p, appliedHub, untagged, true).settings
		const store = "KV_envoy_sessions"
		only := map[string]missingMessage{store: missingMessages(t, list, p.Name, settings)[store]}
		names := func(line string) bool { return namesMissing(line, only) }
		const failure = "read role holder session: KV_envoy_sessions: bucket is missing; only `envoy-infra buckets create` creates it, with `--break-glass` until the auth service's cutover, and needs no writer stopped: nats: bucket not found"
		attemptLines := func(at string, published string) string {
			return `time=` + at + ` level=ERROR msg="dispatch outbox: a role's holder cannot be read while a store it needs is missing" role=reviewer error="` + failure + `"` + "\n" +
				`time=` + published + ` level=ERROR msg="dispatch outbox: publish event" event_id=3 error="relay delivery intent \"c8cd4096-fb9a-4b9e-af73-9de1389b461a\": envoy listener: GET /v1/roles/reviewer: connection refused"` + "\n"
		}
		clock := func(at string) time.Time {
			parsed, err := time.Parse(time.RFC3339Nano, at)
			if err != nil {
				t.Fatal(err)
			}
			return parsed
		}
		first := attemptLines("2026-12-24T04:57:01.875Z", "2026-12-24T04:57:01.879Z")
		second := attemptLines("2026-12-24T04:57:17.097Z", "2026-12-24T04:57:17.101Z")
		third := attemptLines("2026-12-24T04:57:33.106Z", "2026-12-24T04:57:33.136Z")
		written := []eventAttempt{
			{4, clock("2026-12-24T04:57:01.883Z")},
			{5, clock("2026-12-24T04:57:17.105Z")},
			{6, clock("2026-12-24T04:57:33.140Z")},
		}
		for _, row := range []struct {
			name     string
			output   string
			attempts []eventAttempt
			initial  int
			ordinals []int
		}{
			{"each retry names the store", first + second + third, written, 4, []int{5, 6}},
			{"retries with no naming line of their own", first, written, 4, nil},
			{"naming lines with no attempt", first + second + third, written[:1], 4, nil},
			{"an attempt before the naming line", second + third, written, 5, []int{6}},
			{"a naming line credits only the attempt it precedes", first + third, written, 4, []int{6}},
		} {
			t.Run(row.name, func(t *testing.T) {
				named, err := namingMoments(row.output, names)
				if err != nil {
					t.Fatal(err)
				}
				p := audit.RetryProgress{EventID: 3, Final: row.attempts[len(row.attempts)-1].number, NamedAt: named[0].Format(time.RFC3339Nano)}
				countRetries(&p, row.attempts, named)
				if p.Initial != row.initial || p.Failures != len(row.ordinals) || !slices.Equal(p.Ordinals, row.ordinals) {
					t.Fatalf("counted %+v, want the naming attempt %d and the retries %v", p, row.initial, row.ordinals)
				}
				if want := len(row.ordinals) >= 2; p.Complete() != want {
					t.Fatalf("complete = %t for %+v, want %t", p.Complete(), p, want)
				}
			})
		}
		named, err := namingMoments(first+second+third, names)
		if err != nil {
			t.Fatal(err)
		}
		again := audit.RetryProgress{EventID: 3, Final: 6}
		countRetries(&again, written, named)
		countRetries(&again, written, named)
		if again.Failures != 2 || !slices.Equal(again.Ordinals, []int{5, 6}) {
			t.Fatalf("a second count of the same attempts gave %+v, want the retries 5 and 6 once", again)
		}
		proof = audit.RetryProgress{Initial: 0, Final: 2}
		if proof.Complete() {
			t.Fatal("an unknown event counted as retry evidence")
		}
		at, err := namingMoment(strings.TrimSuffix(second, "\n"), store, names)
		if err != nil || at.Format(time.RFC3339Nano) != "2026-12-24T04:57:17.097Z" {
			t.Fatalf("naming moment = %s (%v)", at, err)
		}
		rowForm := store + notMadeByTheVariable + topologyJobRepair + " (stream not found)"
		if _, err := namingMoment(`time=2026-12-24T04:57:17.097Z level=ERROR error="`+rowForm+`"`, store, names); err == nil {
			t.Fatal("a line in another store's message form named the copied bucket")
		}
		if _, err := namingMoment(failure, store, names); err == nil {
			t.Fatal("an undated naming line supplied retry timing")
		}
		if got, err := audit.RepeatedEventsReaching(list, p.Name, settings, store); err != nil || !slices.Equal(got, []string{"role-routed-outbox"}) {
			t.Fatalf("repeated events = %v (%v)", got, err)
		}
	})
	t.Run("relay redeliveries after a restart", func(t *testing.T) {
		list := register(t)
		p := processNamed(t, list, storesites.WebhookListener)
		settings := productionRun(p, appliedHub, untagged, true).settings
		const store = "ENVOY_CI_COPIES"
		only := map[string]missingMessage{store: missingMessages(t, list, p.Name, settings)[store]}
		names := func(line string) bool { return namesMissing(line, only) }
		lines, err := relayNamingLines(relayLineAsWritten, names)
		if err != nil || len(lines) != 1 {
			t.Fatalf("the relay's own line names %s %d times: %v", store, len(lines), err)
		}
		namedAt := lines[0].at
		gets := []time.Time{namedAt.Add(-4 * time.Millisecond), namedAt.Add(relayRedeliveryMax), namedAt.Add(2 * relayRedeliveryMax)}
		named := relayLineAsWritten + "\n"
		for _, row := range []struct {
			name     string
			output   string
			gets     []time.Time
			initial  int
			ordinals []int
		}{
			{"a redelivered reference named after the restart", named, gets, 1, []int{2, 3}},
			{"redeliveries with no naming line after the restart", "", gets, 0, nil},
			{"one redelivery after the naming line", named, gets[:2], 1, []int{2}},
		} {
			t.Run(row.name, func(t *testing.T) {
				lines, err := relayNamingLines(row.output, names)
				if err != nil {
					t.Fatal(err)
				}
				var p audit.RetryProgress
				if len(lines) > 0 {
					p.NamedAt = lines[0].at.Format(time.RFC3339Nano)
				}
				countRedeliveries(&p, row.gets, lines)
				if p.Initial != row.initial || !slices.Equal(p.Ordinals, row.ordinals) {
					t.Fatalf("counted %+v, want the naming read %d and the redeliveries %v", p, row.initial, row.ordinals)
				}
				if want := len(row.ordinals) >= 2; p.Complete() != want {
					t.Fatalf("complete = %t for %+v, want %t", p.Complete(), p, want)
				}
			})
		}
		textForm := `time=2026-12-24T09:00:00.104Z level=WARN msg="listener could not resolve a CI copy reference; the consumer will retry it" error="` + store + notMadeByTheVariable + topologyJobRepair + ` (nats: stream not found)"`
		if _, err := relayNamingLines(textForm, names); err == nil {
			t.Fatal("a naming line in another form than the listener's gave a time")
		}
		if got, err := audit.RepeatedEventsReaching(list, p.Name, settings, store); err != nil || !slices.Equal(got, []string{"ci-copy-reference"}) {
			t.Fatalf("repeated events = %v (%v)", got, err)
		}
	})
	t.Run("a relay GET counts at the time its member traced it", func(t *testing.T) {
		list := register(t)
		p := processNamed(t, list, storesites.WebhookListener)
		settings := productionRun(p, appliedHub, untagged, true).settings
		const store = "ENVOY_CI_COPIES"
		only := map[string]missingMessage{store: missingMessages(t, list, p.Name, settings)[store]}
		names := func(line string) bool { return namesMissing(line, only) }
		lines, err := relayNamingLines(relayLineAsWritten, names)
		if err != nil || len(lines) != 1 {
			t.Fatalf("the relay's own line names %s %d times: %v", store, len(lines), err)
		}
		namedAt := lines[0].at
		traced := func(subject string, at time.Time) streamObservation {
			line := fmt.Sprintf(`[7] %s [TRC] 127.0.0.1:40001 - cid:9 - <<- [PUB %s _INBOX.x 2]`, at.In(time.Local).Format(traceTime), subject)
			observation, ok, err := parseIngress("n1", 0, line)
			if !ok || err != nil {
				t.Fatalf("the trace line %q reads as %+v, %t, %v", line, observation, ok, err)
			}
			return observation
		}
		get := "$JS.API.STREAM.MSG.GET." + store
		observed := []streamObservation{
			traced(get, namedAt.Add(-time.Hour)),
			traced(get, namedAt.Add(-time.Millisecond)),
			traced("$JS.API.STREAM.MSG.GET.ENVOY_CI_EVENTS", namedAt.Add(time.Second)),
			traced(get, namedAt.Add(2*relayRedeliveryMax)),
			traced(get, namedAt.Add(relayRedeliveryMax)),
		}
		o := &redeliveryObserver{store: store, names: names, ingress: func(testing.TB) []streamObservation { return observed }, startedAt: namedAt.Add(-time.Minute)}
		proof := o.baseline(t, relayLineAsWritten+"\n")
		if got := proof[0]; got.Initial != 1 || !slices.Equal(got.Ordinals, []int{2, 3}) || !got.Complete() {
			t.Fatalf("counted %+v from GETs traced before and after the naming line, want the naming read 1 and the redeliveries 2 and 3", got)
		}
	})
	t.Run("each connection a kick drops needs a reconnect line of its own name", func(t *testing.T) {
		const listener = "envoy-listener audit-host-1"
		jsonLine := func(message, name string) string {
			line, err := json.Marshal(map[string]string{"time": "2026-12-24T22:43:57.1Z", "level": "INFO", "msg": message, "name": name, "server": "2 of 3"})
			if err != nil {
				t.Fatal(err)
			}
			return string(line) + "\n"
		}
		textLine := func(name string) string {
			return `time=2026-12-24T22:43:57.100Z level=INFO msg="envoy nats reconnected" name=` + name + ` server="2 of 3"` + "\n"
		}
		defaultLine := `2026/12/24 22:43:57 INFO envoy nats reconnected name="` + listener + `" server="2 of 3"` + "\n"
		kicked := []string{listener, "envoy-role-lane", "envoy-session-consumers"}
		for _, row := range []struct {
			name, output string
			missing      []string
		}{
			{"a line of each, in slog's JSON, text and default forms", jsonLine("envoy nats reconnected", "envoy-role-lane") + textLine("envoy-session-consumers") + defaultLine, nil},
			{"two reconnects of one connection, and none of another", defaultLine + defaultLine + jsonLine("envoy nats reconnected", "envoy-role-lane"), []string{"envoy-session-consumers"}},
			{"a disconnect line, which is no reconnect", jsonLine("envoy nats disconnected", "envoy-role-lane") + textLine("envoy-session-consumers") + defaultLine, []string{"envoy-role-lane"}},
		} {
			t.Run(row.name, func(t *testing.T) {
				if got := unreconnected(kicked, row.output); !slices.Equal(got, row.missing) {
					t.Fatalf("the connections with no reconnect line of their own are %q, want %q", got, row.missing)
				}
			})
		}
	})
	t.Run("a readiness read that waits for its answer delays no read after it", func(t *testing.T) {
		const answer = 600 * time.Millisecond
		arrivals := make(chan time.Time, 64)
		target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			arrivals <- time.Now()
			select {
			case <-time.After(answer):
			case <-r.Context().Done():
			}
		}))
		t.Cleanup(target.Close)
		l := &launch{name: "a process whose readiness answers slowly", process: storesites.Process{Readiness: &storesites.Readiness{Path: "/healthz", Pass: "2xx", Timeout: "3s"}}}
		stop := make(chan struct{})
		reads := l.readiness(t, &started{port: target.Listener.Addr().(*net.TCPAddr).Port, began: time.Now()}, stop)
		var seen []time.Time
		for range 8 {
			seen = append(seen, testwait.Receive(t, "a readiness read of the slow target", arrivals))
		}
		close(stop)
		if read := <-reads; len(read.failed) > 0 || read.count < len(seen) {
			t.Fatalf("the reads showed %+v, want %d or more and none failed", read, len(seen))
		}
		const slack = 150 * time.Millisecond
		for i := 1; i < len(seen); i++ {
			if gap := seen[i].Sub(seen[i-1]); gap > 100*time.Millisecond+slack {
				t.Fatalf("read %d came %s after the one before it, whose answer takes %s: past the 100 ms cadence and %s of slack", i+1, gap, answer, slack)
			}
		}
	})
	t.Run("a probe reads the whole answer within its timeout, as production's does", func(t *testing.T) {
		target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte("ok"))
			if r.URL.Path == "/stalls" {
				_ = http.NewResponseController(w).Flush()
				<-r.Context().Done()
			}
		}))
		t.Cleanup(target.Close)
		s := &started{port: target.Listener.Addr().(*net.TCPAddr).Port}
		if status, err := s.probe("/whole", "", 10*time.Second); status != http.StatusOK || err != nil {
			t.Fatalf("the probe of a whole answer = %d, %v", status, err)
		}
		if status, err := s.probe("/stalls", "", 300*time.Millisecond); err == nil {
			t.Fatalf("the probe of an answer whose body never ends passed with %d", status)
		}
	})
	t.Run("a naming line does not suppress the corresponding serving probe", func(t *testing.T) {
		for _, status := range []int{http.StatusOK, http.StatusServiceUnavailable} {
			t.Run(strconv.Itoa(status), func(t *testing.T) {
				requests := make(chan struct{}, 1)
				target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					select {
					case requests <- struct{}{}:
					default:
					}
					w.WriteHeader(status)
				}))
				t.Cleanup(target.Close)
				l := &launch{process: storesites.Process{ServingPoint: "/healthz"}}
				s := &started{Process: &cmdtest.Process{Exited: make(chan struct{})},
					port: target.Listener.Addr().(*net.TCPAddr).Port, began: time.Now()}
				_, served := l.servingPoint(t, s, time.Second, func() bool { return true })
				if served != (status == http.StatusOK) {
					t.Fatalf("serving observation = %t for endpoint status %d", served, status)
				}
				select {
				case <-requests:
				default:
					t.Fatal("the naming stop suppressed the endpoint probe")
				}
			})
		}
	})
	t.Run("the naming probe keeps the remaining serving bound", func(t *testing.T) {
		requests := make(chan struct{}, 1)
		target := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			select {
			case requests <- struct{}{}:
			default:
			}
			<-r.Context().Done()
		}))
		t.Cleanup(target.Close)
		l := &launch{process: storesites.Process{ServingPoint: "/healthz"}}
		s := &started{Process: &cmdtest.Process{Exited: make(chan struct{})},
			port: target.Listener.Addr().(*net.TCPAddr).Port, began: time.Now()}
		began := time.Now()
		if _, served := l.servingPoint(t, s, 100*time.Millisecond, func() bool { return true }); served {
			t.Fatal("the blocked endpoint was observed serving")
		}
		if elapsed := time.Since(began); elapsed > time.Second {
			t.Fatalf("the 100ms serving bound took %s", elapsed)
		}
		select {
		case <-requests:
		default:
			t.Fatal("the naming stop suppressed the bounded endpoint probe")
		}
	})
	t.Run("a start that never serves is given up on before the binary's alarm", func(t *testing.T) {
		target := httptest.NewServer(http.NotFoundHandler())
		t.Cleanup(target.Close)
		l := &launch{process: storesites.Process{ServingPoint: "/healthz"}}
		s := &started{Process: &cmdtest.Process{Exited: make(chan struct{})}, port: target.Listener.Addr().(*net.TCPAddr).Port, began: time.Now()}
		alarm := time.Now().Add(testwait.Margin() + 500*time.Millisecond)
		if after, ok := l.servingPoint(ending{t, alarm}, s, time.Minute, nil); ok || time.Now().After(alarm) {
			t.Fatalf("the wait ended %s after the alarm, served %t after %s", time.Since(alarm), ok, after)
		}
	})
	t.Run("a kick waits for every candidate's terminal line", func(t *testing.T) {
		candidate := `{"id":1,"event":"candidate","subject":"$JS.API.STREAM.INFO.KV_envoy_merge_state","store":"KV_envoy_merge_state","local_addr":"127.0.0.1:40001","remote_addr":"127.0.0.1:4222"}` + "\n"
		ended := `{"id":1,"event":"confirmed"}` + "\n"
		path := filepath.Join(t.TempDir(), "sites.jsonl")
		if err := os.WriteFile(path, []byte(candidate), 0o600); err != nil {
			t.Fatal(err)
		}
		kicked := make(chan bool, 1)
		go func() {
			if !testwait.Holds(10*time.Second, 10*time.Millisecond, func() bool {
				_, err := os.Stat(path + ".gate")
				return err == nil
			}) {
				t.Error("the recorder's gate stayed open while a candidate was open")
				return
			}
			select {
			case <-kicked:
				t.Error("the kick came before the open candidate's terminal line")
			default:
			}
			file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
			if err != nil {
				t.Error(err)
				return
			}
			_, _ = file.WriteString(ended)
			_ = file.Close()
		}()
		if _, open := gatedKick(t, path, 10*time.Second, func() {
			if open := openCandidates(t, path); len(open) > 0 {
				t.Errorf("kicked while a candidate was still open: %s", describeCandidates(open))
			}
			kicked <- true
		}); len(open) > 0 {
			t.Fatalf("a candidate that ended was still open at the kick: %s", describeCandidates(open))
		}
		select {
		case <-kicked:
		default:
			t.Fatal("no kick once every candidate had ended")
		}
		if _, err := os.Stat(path + ".gate"); err == nil {
			t.Fatal("the gate stayed after the kick")
		}
		if err := os.WriteFile(path, []byte(candidate), 0o600); err != nil {
			t.Fatal(err)
		}
		_, open := gatedKick(t, path, 300*time.Millisecond, func() { t.Fatal("kicked while a candidate was still open") })
		if got := describeCandidates(open); got != "KV_envoy_merge_state ($JS.API.STREAM.INFO.KV_envoy_merge_state) on 127.0.0.1:40001 to 127.0.0.1:4222" {
			t.Fatalf("the candidates open at the bound are %q", got)
		}
	})
	t.Run("a stop waits for the requests that are open, then lets the process send its last ones", func(t *testing.T) {
		const open = `{"id":1,"event":"candidate","subject":"$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS","store":"ENVOY_NOTIFICATIONS","local_addr":"127.0.0.1:40001","remote_addr":"127.0.0.1:4222"}`
		const ended = `{"id":1,"event":"confirmed"}`
		const named = "ENVOY_NOTIFICATIONS ($JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS) on 127.0.0.1:40001 to 127.0.0.1:4222"
		for _, row := range []struct {
			name, script, record, open string
			bound                      time.Duration
		}{
			{"a request that ends after the stop began, in a process that the signal kills",
				`echo "$OPEN" >> "$RECORD"; echo ready; sleep 0.3; echo "$ENDED" >> "$RECORD"; while :; do sleep 0.1; done`,
				open + "\n" + ended + "\n", "", 10 * time.Second},
			{"a request that a process sends as it stops",
				`trap 'while [ -e "$RECORD.gate" ]; do sleep 0.01; done; echo "$OPEN" >> "$RECORD"; echo "$ENDED" >> "$RECORD"; exit 0' TERM; echo ready; while :; do sleep 0.1; done`,
				open + "\n" + ended + "\n", "", 10 * time.Second},
			{"a request that never ends",
				`echo "$OPEN" >> "$RECORD"; echo ready; while :; do sleep 0.1; done`,
				open + "\n", named, 300 * time.Millisecond},
		} {
			t.Run(row.name, func(t *testing.T) {
				path := filepath.Join(t.TempDir(), "sites.jsonl")
				if err := os.WriteFile(path, nil, 0o600); err != nil {
					t.Fatal(err)
				}
				cmd := exec.Command("/bin/sh", "-c", row.script)
				cmd.Env = append(os.Environ(), "RECORD="+path, "OPEN="+open, "ENDED="+ended)
				s := &started{Process: cmdtest.Start(t, row.name, cmd), began: time.Now()}
				s.WaitForOutput(t, "ready")
				exited, held, still := s.stopRecorded(t, path, row.bound)
				if exited {
					t.Fatal("the process exited before the rig stopped it")
				}
				if got := describeCandidates(still); got != row.open {
					t.Errorf("the requests open at the bound are %q, want %q", got, row.open)
				}
				if got := string(recordFile(t, path)); got != row.record {
					t.Errorf("the record holds\n%s\nwant\n%s", got, row.record)
				}
				if drained := held.Drained != ""; drained != (row.open == "") || held.Closed == "" || held.Opened == "" {
					t.Errorf("the recorder's gate before the stop was %+v", held)
				}
				if _, err := os.Stat(path + ".gate"); err == nil {
					t.Error("the gate stayed after the stop")
				}
			})
		}
	})
	t.Run("a driven session's consumer is no bind of the process", func(t *testing.T) {
		fixedName, _ := bus.SessionConsumerName(ciFollower)
		otherName, _ := bus.SessionConsumerName("another-session")
		fixed, fresh, other, own := bus.Stream+"/"+fixedName, bus.Stream+"/session~abc", bus.Stream+"/"+otherName, bus.Stream+"/listener-gke"
		sessionOf := map[string]string{}
		for name, metadata := range map[string]map[string]string{fixed: nil, fresh: {consumernames.SessionIDMetadataKey: ciFollower}, other: nil, own: nil} {
			_, durable, _ := strings.Cut(name, "/")
			if session := consumerSession(durable, metadata); session != "" {
				sessionOf[name] = session
			}
		}
		rest, sessions := sessionsBound([]string{fixed, fresh, other, own}, sessionOf, []string{ciFollower})
		if !slices.Equal(sessions, []string{fixed, fresh}) || !slices.Equal(rest, []string{other, own}) {
			t.Fatalf("left out %v as the driven session's and judged %v as the process's binds", sessions, rest)
		}
	})
	t.Run("a refused read names a store only where the grant alone hides it", func(t *testing.T) {
		list := register(t)
		release, err := storesites.R()
		if err != nil {
			t.Fatal(err)
		}
		p := processNamed(t, list, storesites.Dispatch)
		settings := audit.OwnHubRuns(list, p)[0].Settings
		const later, inR = "KV_envoy_later", "KV_envoy_private_projects"
		needed := audit.NeededStores(list, p.Name, settings)
		list.Stores = append(list.Stores, storesites.Store{Name: later, NeededBy: []storesites.Need{{Process: p.Name}}, Maker: storesites.Maker{Kind: storesites.MakerRow}})
		list.Sites = append(list.Sites, storesites.Site{SiteKey: storesites.SiteKey{Package: modulePath + "/fixture", Function: "openLater", Store: later}, Verbs: []storesites.Verb{storesites.VerbInfo},
			Reached: []storesites.Reach{{Process: p.Name, Use: storesites.UseOpen, When: storesites.WhenAfterReadiness, By: storesites.ByLoop + "later"}}})
		if !slices.Contains(release.Needed(p.Name, settings), inR) || !slices.Contains(needed, inR) {
			t.Fatalf("R's copy and the register do not both name %s as needed by %s", inR, p.Name)
		}
		var bound []string
		for _, bind := range list.Binds {
			if bind.Process == p.Name && bind.Kind != storesites.BindOutbox && bind.Settings.Satisfied(settings) {
				bound = append(bound, bindName(t, bind, identityOf(p, settings)))
			}
		}
		refusal := func(store string) string {
			return `time=2026-12-25T02:36:15.266Z level=ERROR msg="envoy nats async error" name=envoy error="nats: permissions violation: Permissions Violation for Publish to \"$JS.API.STREAM.INFO.` + store + `\""` + "\n"
		}
		missing := `time=2026-12-25T02:36:15.266Z level=WARN msg="a loop waits for its store" error="` + later + notMadeByTheVariable + topologyJobRepair + ` (nats: stream not found)"` + "\n"
		for _, row := range []struct {
			name, grant, output string
			lacks               string
			failures            int
		}{
			{"a refused read of a store added after R, under the reduced grant", grantLessAbsent, refusal(later), later, 0},
			{"no line that names the store", grantLessAbsent, refusal("KV_envoy_other"), later, 1},
			{"its missing-store message, under the release's grant", grantRelease, missing, later, 0},
			{"a refused read under the release's grant, which must allow it", grantRelease, refusal(later), later, 1},
			{"a refused read of a store R's copy names, which the reduced grant keeps", grantLessAbsent, refusal(inR), inR, 1},
		} {
			t.Run(row.name, func(t *testing.T) {
				held := slices.DeleteFunc(append(slices.Clone(needed), later), func(store string) bool { return store == row.lacks })
				judged := &errorsOf{TB: t}
				judgeOwnHub(judged, list, release, p, settings, held, &result{Report: audit.Report{Process: p.Name, Build: untagged, Grant: row.grant, Account: "RUN01"}},
					&ownHubWatch{sessionOf: map[string]string{}, starts: []watchedStart{{bound: bound, output: row.output}}})
				if len(judged.errors) != row.failures {
					t.Fatalf("the judgment is %q, want %d failures", judged.errors, row.failures)
				}
			})
		}
	})
	t.Run("an event that only probes a store is driven where the run's settings reach the probe", func(t *testing.T) {
		list := register(t)
		for _, row := range []struct {
			name, process string
			over          storesites.Settings
			want          []string
		}{
			{"CI copies on with the webhooks open", storesites.WebhookListener, storesites.Settings{"ENVOY_GITHUB_CI_COPIES": "on"},
				[]string{"ci-copy-reference", "ci-copy-webhook-delivery", "reconnect"}},
			{"CI copies off", storesites.WebhookListener, storesites.Settings{"ENVOY_GITHUB_CI_COPIES": ""},
				[]string{"ci-copy-reference", "reconnect"}},
			{"CI copies on with no webhook open", storesites.WebhookListener, storesites.Settings{"ENVOY_GITHUB_CI_COPIES": "on", "ENVOY_WEBHOOKS": ""},
				[]string{"ci-copy-reference", "reconnect"}},
			{"an event that opens a store, under settings no reach of it has", storesites.Dispatch, storesites.Settings{"DISPATCH_APP_CLIENT_ID": "", "DISPATCH_APP_PEM_B64": ""},
				[]string{"ci-state-recreated", "ci-verification-read", "role-routed-outbox"}},
		} {
			p := processNamed(t, list, row.process)
			selected := audit.RunSelection{Scenario: audit.ScenarioOwn, Process: p.Name, Settings: audit.ProductionSettings(p, true).With(row.over)}
			required, err := audit.Requirements(list, p, selected)
			if err != nil || !slices.Equal(required.Events, row.want) {
				t.Errorf("%s: the run drives %q (%v), want %q", row.name, required.Events, err, row.want)
			}
		}
	})
	t.Run("an event whose driver failed fails the run and is not driven", func(t *testing.T) {
		r := run{process: storesites.Process{Name: storesites.WebhookListener}, build: untagged, hub: firstHub}
		target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "no store", http.StatusServiceUnavailable) }))
		t.Cleanup(target.Close)
		steps, registered, err := (&cluster{}).ciCopyReference(t, &runAccount{}, &launch{}, &started{port: target.Listener.Addr().(*net.TCPAddr).Port})
		if err == nil || registered {
			t.Fatalf("a listener that answers the registration 503 gave the steps %q, registered %t, and no error", steps, registered)
		}
		judged := &errorsOf{TB: t}
		if driven := droveEvent(judged, r, "RUN01", []string{"reconnect: done"}, "ci-copy-reference", steps, err); len(judged.errors) != 1 || !slices.Equal(driven, []string{"reconnect: done"}) {
			t.Fatalf("the failed event left %q driven and the judgment %q, want one failure", driven, judged.errors)
		}
		judged = &errorsOf{TB: t}
		if driven := droveEvent(judged, r, "RUN01", nil, "ci-copy-reference", "resolved", nil); len(judged.errors) != 0 || !slices.Equal(driven, []string{"ci-copy-reference: resolved"}) {
			t.Fatalf("the driven event left %q driven and the judgment %q", driven, judged.errors)
		}
		steps, err = (&cluster{}).ciCopyWebhookDelivery(t, &runAccount{}, &launch{}, &started{port: target.Listener.Addr().(*net.TCPAddr).Port})
		judged = &errorsOf{TB: t}
		if driven := droveEvent(judged, r, "RUN01", nil, "ci-copy-webhook-delivery", steps, err); len(judged.errors) != 1 || len(driven) != 0 {
			t.Fatalf("a listener that answers the webhook 503 left %q driven and the judgment %q, want one failure", driven, judged.errors)
		}
	})
	t.Run("the run without the added settings is held to the tasks the run with them showed", func(t *testing.T) {
		list := register(t)
		p := processNamed(t, list, storesites.Dispatch)
		settings := productionRun(p, firstHub, untagged, true).settings
		requested := map[storeVerb]bool{}
		for _, store := range audit.NeededStores(list, p.Name, settings) {
			requested[storeVerb{store: store, verb: storesites.VerbInfo}] = true
		}
		watches := `time=2026-12-25T02:31:51.1Z level=INFO msg="ci verify requests cache warm-up" outcome=complete` + "\n" +
			`time=2026-12-25T02:31:51.2Z level=INFO msg="dispatch delivery: the CI record watch attached and marked every issue with an open head" mark_all=false` + "\n"
		revisions := `time=2026-12-25T02:31:51.2Z level=INFO msg="cistore: the CI record revision watch attached"` + "\n"
		reconcile := `time=2026-12-25T02:31:51.3Z level=INFO msg="ci reconcile pass" heads_unread=0 heads_recorded=0` + "\n"
		lines := watches + revisions + reconcile
		with := &result{requested: requested, tasks: shownTasks(list, p.Name, settings, requested, lines)}
		if problems := addedSettingsProblems(p.Name, with, with); len(problems) != 0 {
			t.Fatalf("a run that showed each task, held to itself, fails with %q", problems)
		}
		skipped := maps.Clone(requested)
		delete(skipped, storeVerb{store: "KV_envoy_private_projects", verb: storesites.VerbInfo})
		unopened := `time=2026-12-25T02:31:51.4Z level=INFO msg="ci reconcile pass bound no CI record writer" error="KV_envoy_ci_state: bucket is missing"` + "\n"
		for task, output := range map[string]string{"private-projects-writer": lines, "ci-reconcile": watches + revisions + unopened, "ci-record-revisions": watches + reconcile} {
			held := requested
			if task == "private-projects-writer" {
				held = skipped
			}
			without := &result{requested: held, tasks: shownTasks(list, p.Name, settings, held, output)}
			problems := addedSettingsProblems(p.Name, with, without)
			if len(problems) != 1 || !strings.Contains(problems[0], "no pass of the periodic task "+task+",") {
				t.Errorf("a run whose %s never opened its store fails with %q, want its task named", task, problems)
			}
			if problems := addedSettingsProblems(p.Name, without, with); !slices.ContainsFunc(problems, func(problem string) bool { return strings.Contains(problem, "held to none") }) {
				t.Errorf("a run held to one that showed no pass of %s fails with %q, want the task held to none named", task, problems)
			}
		}
		if shown := shownTasks(list, p.Name, settings, requested, ""); shown["ci-reconcile"] != "" || shown["ci-verify"] != "" || shown["intake-takeover"] != "" || shown["ci-record-revisions"] != "" {
			t.Errorf("a request of a bucket four tasks and an event open shows one of them ran: %q", shown)
		}
		reached := map[storesites.SiteKey]bool{}
		for _, site := range opensOf(list, p.Name, settings) {
			reached[site] = true
		}
		if shown := reachedTasks(list, p.Name, settings, reached, watches+unopened); shown["ci-reconcile"] != "no line of its own" || shown["ci-record-revisions"] != "no line of its own" || shown["private-projects-writer"] != "a site reached" {
			t.Errorf("a storeaudit run whose reconcile pass never opened the bucket that the verify loop opens at the same site shows %q", shown)
		}
	})
	t.Run("the small test names each per-merge run without one store that the register no longer makes", func(t *testing.T) {
		tests := topLevels(t, register(t))
		if unmarked := unmarkedPerMerge(tests); len(unmarked) != 0 {
			t.Fatalf("the ci job does not run %q", unmarked)
		}
		for _, name := range audit.Switched {
			store := perMergeLacks[name]
			made := slices.DeleteFunc(slices.Clone(tests), func(test topLevel) bool {
				return test.ci && strings.HasPrefix(test.call, "eachNeededStoreMissingAloneIsNamed(t, "+processWords[name].ident+",")
			})
			if len(made) != len(tests)-1 {
				t.Errorf("the ci job runs %d runs of %s without one store, want 1", len(tests)-len(made), name)
			}
			if unmarked := unmarkedPerMerge(made); len(unmarked) != 1 || !strings.Contains(unmarked[0], processWords[name].ident+", "+strconv.Quote(store)) {
				t.Errorf("with the run of %s without %s gone, the small test names %q", name, store, unmarked)
			}
		}
	})
	t.Run("a command line that selects no test of the binary fails", func(t *testing.T) {
		out, err := exec.Command(os.Args[0], "-test.run", "^TestNoSuchTest$").CombinedOutput()
		if err == nil || !strings.Contains(string(out), "selects no test of the binary") {
			t.Fatalf("the binary ran no test and ended with %v:\n%s", err, out)
		}
	})
	t.Run("missing semantic attribution index is refused", func(t *testing.T) {
		if _, err := audit.LoadAttributor(audit.AttributionFiles{Index: filepath.Join(t.TempDir(), "absent.json")}, moduleRoot, register(t), storesites.AuditSelection()); err == nil || !strings.Contains(err.Error(), "semantic index") {
			t.Fatalf("missing index error = %v", err)
		}
	})
}

var storedBinaries = map[string]map[build]string{
	"github.com/sjawhar/envoy/cmd/dispatch": {untagged: strings.Repeat("1", 64), storeaudit: strings.Repeat("2", 64)},
	"github.com/sjawhar/envoy/cmd/listener": {untagged: strings.Repeat("3", 64), storeaudit: strings.Repeat("4", 64)},
}

func storedInputs() audit.BuildInputs {
	one := func(path string) []audit.BuildInput {
		return []audit.BuildInput{{Path: path, SHA256: strings.Repeat("a", 64)}}
	}
	link := func(tags ...string) audit.LinkOptions {
		return audit.LinkOptions{Pure: "on", GOOS: "linux", GOARCH: "amd64", GoTags: append([]string{}, tags...), XDefs: map[string]string{}, GCLinkopts: []string{}, ToolchainGCLinkopts: []string{}}
	}
	inputs := audit.BuildInputs{Sources: one("internal/bus/nats.go"), Inventory: one("internal/bus"), Dependencies: one("go.sum"), Workspace: one("go.work"),
		Tools: one("instrument"), SDK: audit.BuildSDK{Version: "go1.27.3", Files: one("bin/go")}, IndexSHA256: strings.Repeat("b", 64), TransformOptions: []string{}}
	for _, root := range slices.Sorted(maps.Keys(storedBinaries)) {
		inputs.Roots = append(inputs.Roots, audit.BuildRootInput{Root: root, MapInputSHA256: strings.Repeat("c", 64), Original: link(), Tagged: link("storeaudit")})
	}
	bindNative(&inputs)
	return inputs
}

func storedManifest(t testing.TB, inputs audit.BuildInputs) *audit.BuildManifest {
	t.Helper()
	prelink, err := audit.PrelinkIdentity(inputs)
	if err != nil {
		t.Fatal(err)
	}
	manifest := &audit.BuildManifest{Version: audit.BuildManifestVersion, Prelink: prelink, Inputs: inputs}
	for _, root := range slices.Sorted(maps.Keys(storedBinaries)) {
		manifest.Roots = append(manifest.Roots, audit.BuildRoot{Root: root, MapSHA256: strings.Repeat("d", 64),
			OriginalSHA256: storedBinaries[root][untagged], TaggedSHA256: storedBinaries[root][storeaudit],
			OriginalArchives: nativeArchives(untagged), TaggedArchives: nativeArchives(storeaudit)})
	}
	return manifest
}

var storedEvents = map[string][]string{
	storesites.WebhookListener:  {"ci-copy-reference: resolved", "reconnect: 3 connections dropped"},
	storesites.DispatchListener: {"reconnect: 3 connections dropped"},
	storesites.Dispatch:         {"ci-verification-read: 404", "role-routed-outbox: published", "ci-state-recreated: made again"},
}

type storedPhases struct {
	serves, read  bool
	hold, serving time.Duration
	event         string
}

var storedMissing = map[string]map[string]storedPhases{
	storesites.WebhookListener: {
		"ENVOY_CI_COPIES":      {serves: true, read: true, serving: 6 * time.Second, event: "ci-copy-reference: resolved"},
		"ENVOY_CI_EVENTS":      {hold: 4 * time.Second, serving: 6 * time.Second},
		"ENVOY_NOTIFICATIONS":  {hold: 4 * time.Second, serving: 6 * time.Second},
		"KV_envoy_ci_state":    {hold: 4 * time.Second},
		"KV_envoy_dpop_proofs": {hold: 4 * time.Second, serving: 6 * time.Second},
		"KV_envoy_interests":   {hold: 4 * time.Second},
		"KV_envoy_merge_state": {serves: true, read: true, hold: 4 * time.Second, serving: 6 * time.Second},
		"KV_envoy_roles":       {hold: 4 * time.Second},
		"KV_envoy_sessions":    {hold: 4 * time.Second},
		"KV_legion_agents":     {serves: true, hold: 4 * time.Second, serving: 6 * time.Second},
	},
	storesites.DispatchListener: {
		"ENVOY_NOTIFICATIONS":  {hold: 4 * time.Second, serving: 6 * time.Second},
		"KV_envoy_dpop_proofs": {hold: 4 * time.Second, serving: 6 * time.Second},
		"KV_envoy_interests":   {hold: 4 * time.Second},
		"KV_envoy_roles":       {hold: 4 * time.Second},
		"KV_envoy_sessions":    {hold: 4 * time.Second},
		"KV_legion_agents":     {serves: true, hold: 4 * time.Second, serving: 6 * time.Second},
	},
	storesites.Dispatch: {
		"ENVOY_CI_COPIES":             {serves: true, hold: 4 * time.Second, serving: 6 * time.Second},
		"ENVOY_CI_RECEIPTS":           {serves: true, hold: 4 * time.Second, serving: 6 * time.Second},
		"ENVOY_NOTIFICATIONS":         {serving: 6 * time.Second},
		"KV_envoy_ci_state":           {hold: 6 * time.Second},
		"KV_envoy_merge_state":        {serves: true, hold: 6 * time.Second, serving: 6 * time.Second},
		"KV_envoy_private_projects":   {serves: true, read: true, hold: 6 * time.Second, serving: 6 * time.Second},
		"KV_envoy_sessions":           {serves: true, read: true, event: "role-routed-outbox: published"},
		"KV_envoy_webhook_redelivery": {serves: true, hold: 6 * time.Second, serving: 6 * time.Second},
	},
}

func storedMissingStart(process string, phases storedPhases, reached string) audit.StartReport {
	start := audit.StartReport{Began: "2026-12-26T10:00:00Z", Ended: "2026-12-26T10:00:15Z",
		ReadinessRead: phases.read, Observation: audit.Observation{Barrier: audit.BarrierNamed, Reached: reached,
			Plan: audit.ObservationPlan{Window: phases.hold, Serving: phases.serving, Retries: phases.event != ""}, Lasted: phases.hold}}
	if start.ReadinessRead {
		start.ReadinessReads = 2
	}
	if phases.serves {
		start.ServedAfter, start.Observation.Served = "300ms", 8*time.Second
	}
	if phases.event != "" {
		proof := audit.RetryProgress{EventID: 3, Initial: 1, Final: 3, Failures: 2, NamedAt: reached, Ordinals: []int{2, 3}}
		if process == storesites.WebhookListener {
			proof.EventID, proof.StreamSeq = 0, 2
		}
		start.Retries, start.Observation.Lasted = []audit.RetryProgress{proof}, 7*time.Second
	}
	return start
}

func storedReport(run audit.RunSelection, b build, identity audit.BuildIdentity, stores []string) *audit.Report {
	const reached = "2026-12-26T10:00:05Z"
	report := &audit.Report{Process: run.Process, Build: b, Identity: identity, Command: []string{"envoy-listener"}, Settings: run.Settings,
		Hub: run.Hub, Grant: run.Grant, Stores: stores, Complete: true,
		Operations: []audit.StoreOperation{{Verb: storesites.VerbNames}, {Store: "KV_envoy_sessions", Verb: storesites.VerbInfo}}}
	if run.Process == storesites.Dispatch {
		report.Command = []string{"envoy-dispatch"}
	}
	report.Timing = map[string]string{audit.TimingSettings[report.Command[0]]: audit.PeriodCap.String()}
	window := audit.ObservationPlan{Window: 6 * time.Second}
	start := audit.StartReport{ServedAfter: "300ms", ReadinessRead: true, ReadinessReads: 2,
		Observation: audit.Observation{Barrier: audit.BarrierServing, Reached: reached, Plan: window, Lasted: 6 * time.Second, Served: 7 * time.Second}}
	switch run.Scenario {
	case audit.ScenarioEmpty:
		start = audit.StartReport{Exited: true, ExitCode: 1, Observation: audit.Observation{Barrier: audit.BarrierStart, Reached: reached, Plan: window, Lasted: 100 * time.Millisecond}}
	case audit.ScenarioControl:
		start = audit.StartReport{Observation: audit.Observation{Barrier: audit.BarrierStart, Reached: reached, Plan: window, Lasted: 6 * time.Second}}
	case audit.ScenarioMissing:
		phases := storedMissing[run.Process][run.Variant]
		start = storedMissingStart(run.Process, phases, reached)
		report.Starts = []audit.StartReport{start, start}
		report.Starts[1].Retries = slices.Clone(start.Retries)
		if phases.event != "" {
			report.Events, report.Starts[0].EventsCompleted = []string{phases.event}, reached
		}
		return report
	}
	start.Began, start.Ended = "2026-12-26T10:00:00Z", "2026-12-26T10:00:15Z"
	report.Starts = []audit.StartReport{start, start}
	if run.Scenario == audit.ScenarioOwn {
		report.Starts[0].Observation.Plan.Serving, report.Starts[0].Observation.Served = 18*time.Second, 19*time.Second
		report.Starts[0].Ended = "2026-12-26T10:00:20Z"
		report.Starts[1].Observation.Plan.Serving, report.Starts[1].Observation.Served = 12*time.Second, 13*time.Second
	}
	if start.ServedAfter != "" {
		report.Events = slices.Clone(storedEvents[run.Process])
		if run.Process == storesites.WebhookListener && run.Variant == "ENVOY_GITHUB_CI_COPIES=on" {
			report.Events = append(report.Events, "ci-copy-webhook-delivery: POST /webhook/github 200")
		}
		report.Starts[0].Observation.Barrier = audit.BarrierEvents
		report.Starts[0].EventsCompleted = reached
	}
	if first := &report.Starts[0]; b == storeaudit && slices.Contains(report.Events, "reconnect: 3 connections dropped") {
		first.Gates = []audit.RecorderGate{{Event: "reconnect", Closed: "2026-12-26T10:00:01Z", Drained: "2026-12-26T10:00:02Z", Opened: "2026-12-26T10:00:03Z"}}
	}
	return report
}

type stored map[string]map[build]*audit.ReportRecord

func (s stored) report(run string, b build) *audit.Report { return s[run][b].Report }

func (s stored) skip(run, reason string, stores []string, builds ...build) {
	for _, b := range builds {
		record := s[run][b]
		record.Skip = &audit.Skip{Build: b, Identity: record.Report.Identity, Reason: reason, Stores: stores}
		record.Report = nil
	}
}

func boundStoredReports(t *testing.T) {
	list := register(t)
	release, err := storesites.R()
	if err != nil {
		t.Fatal(err)
	}
	runs, err := audit.Runs(list)
	if err != nil {
		t.Fatal(err)
	}
	for _, run := range runs {
		if _, ok := storedMissing[run.Process][run.Variant]; run.Scenario == audit.ScenarioMissing && !ok {
			t.Fatalf("the stored reports give no phases of the run %s", run.ID)
		}
	}
	manifest := storedManifest(t, storedInputs())
	digest, err := manifest.Digest()
	if err != nil {
		t.Fatal(err)
	}
	other := storedInputs()
	other.Sources[0].SHA256 = strings.Repeat("e", 64)
	another := storedManifest(t, other)
	anotherDigest, err := another.Digest()
	if err != nil {
		t.Fatal(err)
	}
	const (
		first   = "first/webhook-listener/release"
		reduced = "first/webhook-listener/less-absent"
		empty   = "empty/dispatch/release"
		control = "control/dispatch-listener/release"
		own     = "own/dispatch/production/less-absent"
		copies  = "own/webhook-listener/ENVOY_GITHUB_CI_COPIES=on/release"
		missing = "missing/dispatch/KV_envoy_sessions/release"
		waits   = "missing/dispatch/KV_envoy_merge_state/release"
		stops   = "missing/webhook-listener/ENVOY_NOTIFICATIONS/release"
		beside  = "beside-without-added/dispatch/release"
	)
	webhook := processNamed(t, list, storesites.WebhookListener)
	_, removed, err := audit.ReducedGrant(list, release, webhook, audit.ProductionSettings(webhook, true), nil)
	if err != nil || len(removed) == 0 {
		t.Fatalf("the webhook listener's grant on a hub of no store loses %q (%v), want a subject at least", removed, err)
	}
	var full []string
	for _, line := range removed {
		_, store, _ := strings.Cut(line, " (")
		full = append(full, strings.TrimSuffix(store, ")"))
	}
	slices.Sort(full)
	full = slices.Compact(full)
	complete := func() stored {
		records := stored{}
		for _, run := range runs {
			records[run.ID] = map[build]*audit.ReportRecord{}
			root := "github.com/sjawhar/envoy/cmd/listener"
			if run.Process == storesites.Dispatch {
				root = "github.com/sjawhar/envoy/cmd/dispatch"
			}
			for _, b := range builds {
				if run.ID == beside && b == storeaudit {
					continue
				}
				identity := audit.BuildIdentity{ManifestSHA256: digest, Prelink: manifest.Prelink, Root: root, BinarySHA256: storedBinaries[root][b]}
				stores := slices.Clone(full)
				switch run.Scenario {
				case audit.ScenarioEmpty:
					stores = nil
				case audit.ScenarioMissing:
					stores = slices.DeleteFunc(stores, func(store string) bool { return store == run.Variant })
				}
				records[run.ID][b] = &audit.ReportRecord{Run: run, Report: storedReport(run, b, identity, stores)}
			}
		}
		return records
	}
	gateless := list
	gateless.Sites = nil
	for _, site := range list.Sites {
		if slices.ContainsFunc(site.Reached, func(r storesites.Reach) bool { return r.Process == storesites.DispatchListener }) {
			site.Verbs = slices.DeleteFunc(slices.Clone(site.Verbs), storesites.Verb.Write)
		}
		gateless.Sites = append(gateless.Sites, site)
	}
	longerProbe := list
	longerProbe.Processes = slices.Clone(list.Processes)
	for i := range longerProbe.Processes {
		p := &longerProbe.Processes[i]
		if p.Name == storesites.Dispatch {
			probe := *p.Readiness
			probe.Period = "11s"
			p.Readiness = &probe
		}
	}
	higherThreshold := list
	higherThreshold.Processes = slices.Clone(list.Processes)
	for i := range higherThreshold.Processes {
		p := &higherThreshold.Processes[i]
		if p.Name == storesites.Dispatch {
			probe := *p.Readiness
			probe.FailureThreshold = 4
			p.Readiness = &probe
		}
	}
	both := func(records stored, run string, change func(*audit.Report)) {
		for _, b := range builds {
			change(records.report(run, b))
		}
	}
	for _, row := range []struct {
		name   string
		list   storesites.List
		change func(records stored)
		want   string
	}{
		{"every pair equal", list, func(stored) {}, ""},
		{"the same set in another order", list, func(r stored) { slices.Reverse(r.report(first, storeaudit).Operations) }, ""},
		{"a reduced grant that loses nothing, skipped in both", list, func(r stored) { r.skip(reduced, audit.SkipSameGrant, full, builds...) }, ""},
		{"a control with no write to see, skipped in both", gateless, func(r stored) { r.skip(control, audit.SkipNoGatedWrite, nil, builds...) }, ""},
		{"a control skip holds unsorted stores", gateless, func(r stored) {
			r.skip(control, audit.SkipNoGatedWrite, []string{"KV_z", "KV_a"}, builds...)
		}, control},

		{"a run with no record in a build", list, func(r stored) { delete(r[first], storeaudit) }, first + " storeaudit: the run left 0 records"},
		{"the run beside the one without the added settings with no record", list, func(r stored) { delete(r[beside], untagged) }, beside + " untagged: the run left 0 records"},
		{"a run the register does not call for", list, func(r stored) { r[first][untagged].Run.ID = "first/session-listener/release" }, "the register calls for no such run"},
		{"a record of another run than its name", list, func(r stored) { r[first][untagged].Run.Hub = "applied" }, "the record is of the run"},

		{"a skip in one build", list, func(r stored) { r.skip(reduced, audit.SkipSameGrant, full, untagged) }, "one build made the run and the other skipped it"},
		{"a skip on a hub whose absent stores the grant loses", list, func(r stored) { r.skip(reduced, audit.SkipSameGrant, nil, builds...) }, "on a hub of [] the grant loses"},
		{"a skip of the run under the release's grant", list, func(r stored) { r.skip(first, audit.SkipSameGrant, full, builds...) }, "it takes no such skip"},
		{"a skip of an own-hub run", list, func(r stored) { r.skip(own, audit.SkipSameGrant, full, builds...) }, "it takes no such skip"},
		{"a skip whose release-grant run held other stores", list, func(r stored) {
			r.skip(reduced, audit.SkipSameGrant, full, builds...)
			both(r, first, func(report *audit.Report) { report.Stores = full[1:] })
		}, "stands for the skipped run"},
		{"a skip of a control that has a write to see", list, func(r stored) { r.skip(control, audit.SkipNoGatedWrite, nil, builds...) }, "the register names"},
		{"a skip of another run as a control", gateless, func(r stored) { r.skip(empty, audit.SkipNoGatedWrite, nil, builds...) }, "it is no control"},
		{"a skip for another reason", list, func(r stored) { r.skip(reduced, "the target is slow", full, builds...) }, "no reason the audit has"},

		{"equal requests of another build", list, func(r stored) {
			both(r, first, func(report *audit.Report) { report.Identity.ManifestSHA256 = anotherDigest })
		}, "the manifest is"},
		{"equal requests of other inputs", list, func(r stored) {
			both(r, first, func(report *audit.Report) { report.Identity.Prelink = another.Prelink })
		}, "the pre-link identity is"},
		{"equal requests of another binary", list, func(r stored) {
			both(r, first, func(report *audit.Report) { report.Identity.BinarySHA256 = strings.Repeat("9", 64) })
		}, "and the manifest records"},
		{"the storeaudit pass of the untagged binary", list, func(r stored) {
			r.report(first, storeaudit).Identity.BinarySHA256 = r.report(first, untagged).Identity.BinarySHA256
		}, "and the manifest records"},
		{"equal requests of the other program", list, func(r stored) {
			both(r, first, func(report *audit.Report) {
				report.Identity.Root = "github.com/sjawhar/envoy/cmd/dispatch"
				report.Identity.BinarySHA256 = storedBinaries[report.Identity.Root][report.Build]
			})
		}, "the binary is of the root"},
		{"equal skips of another build", list, func(r stored) {
			both(r, reduced, func(report *audit.Report) { report.Identity.ManifestSHA256 = anotherDigest })
			r.skip(reduced, audit.SkipSameGrant, full, builds...)
		}, "the manifest is"},
		{"equal skips of another binary", list, func(r stored) {
			both(r, reduced, func(report *audit.Report) { report.Identity.BinarySHA256 = strings.Repeat("9", 64) })
			r.skip(reduced, audit.SkipSameGrant, full, builds...)
		}, "and the manifest records"},

		{"a read one build did not send", list, func(r stored) {
			report := r.report(first, storeaudit)
			report.Operations = append(report.Operations, audit.StoreOperation{Store: "KV_envoy_sessions", Verb: storesites.VerbMsgGet})
		}, "the storeaudit build alone [MSG.GET KV_envoy_sessions]"},
		{"a names request one build did not send", list, func(r stored) {
			report := r.report(first, storeaudit)
			report.Operations = report.Operations[1:]
		}, "the untagged build alone sent [NAMES]"},
		{"no request in either build", list, func(r stored) {
			both(r, first, func(report *audit.Report) { report.Operations = nil })
		}, "shows no store request"},
		{"a request of a verb the register does not know", list, func(r stored) {
			both(r, first, func(report *audit.Report) {
				report.Operations = append(report.Operations, audit.StoreOperation{Store: "S", Verb: "SNAPSHOT"})
			})
		}, "do not decode"},
		{"a read of no store", list, func(r stored) {
			both(r, first, func(report *audit.Report) { report.Operations[1].Store = "" })
		}, "do not decode"},
		{"an observation the rig could not classify", list, func(r stored) {
			r.report(first, storeaudit).ObservationProblems = []string{"unclassifiable"}
		}, "not all classified"},
		{"a connection in another account", list, func(r stored) {
			r.report(first, storeaudit).AccountProblems = []string{"a connection in RUN02"}
		}, "account was not its own"},
		{"a run that did not reach its end", list, func(r stored) { r.report(first, storeaudit).Complete = false }, "did not reach its end"},

		{"other settings", list, func(r stored) {
			report := r.report(first, storeaudit)
			report.Settings = storesites.Settings(report.Settings).With(storesites.Settings{"ENVOY_NATS_REPLICAS": "3"})
		}, "the run's settings are"},
		{"another command", list, func(r stored) { r.report(first, storeaudit).Command = []string{"envoy-listener", "--check"} }, "the run is of"},
		{"another grant", list, func(r stored) { r.report(first, storeaudit).Grant = grantLessAbsent }, "the run's grant is"},
		{"another hub", list, func(r stored) { r.report(first, storeaudit).Hub = appliedHub }, "the run's hub is"},
		{"a hub of other stores", list, func(r stored) { r.report(first, storeaudit).Stores = full[1:] }, "the hubs held other stores"},
		{"another cap on the periods", list, func(r stored) { r.report(first, storeaudit).Timing = map[string]string{"ENVOY_PERIOD_CAP": "5s"} }, first + " storeaudit"},
		{"an event one build did not drive", list, func(r stored) {
			report := r.report(first, storeaudit)
			report.Events = report.Events[:1]
		}, `the run drove the events ["ci-copy-reference"]`},
		{"the events in another order", list, func(r stored) { slices.Reverse(r.report(first, storeaudit).Events) }, "drove other events"},
		{"the webhook delivery left out of both builds of a run with CI copies on", list, func(r stored) {
			both(r, copies, func(report *audit.Report) { report.Events = slices.Clone(storedEvents[storesites.WebhookListener]) })
		}, `the run drove the events ["ci-copy-reference" "reconnect"], want ["ci-copy-reference" "ci-copy-webhook-delivery" "reconnect"]`},
		{"the webhook delivery driven in both builds of a run with CI copies off", list, func(r stored) {
			both(r, first, func(report *audit.Report) {
				report.Events = append(report.Events, "ci-copy-webhook-delivery: POST /webhook/github 200")
			})
		}, `the run drove the events ["ci-copy-reference" "ci-copy-webhook-delivery" "reconnect"], want ["ci-copy-reference" "reconnect"]`},
		{"a run with no restart", list, func(r stored) {
			both(r, first, func(report *audit.Report) { report.Starts = report.Starts[:1] })
		}, "the run has 1 starts"},

		{"unequal windows", list, func(r stored) {
			observed := &r.report(first, storeaudit).Starts[1].Observation
			observed.Plan.Window, observed.Lasted = 24*time.Second, 24*time.Second
		}, "start 2 was observed otherwise"},
		{"windows after other barriers", list, func(r stored) {
			r.report(first, storeaudit).Starts[0].Observation.Barrier = audit.BarrierServing
		}, first},
		{"a control's restart that served in one build", list, func(r stored) {
			restart := &r.report(control, storeaudit).Starts[1]
			restart.ServedAfter, restart.Observation.Barrier, restart.Observation.Served = "300ms", audit.BarrierServing, 7*time.Second
		}, "one build's run served at start 2"},
		{"windows from the serving point, before the driven events ended, in both", list, func(r stored) {
			both(r, first, func(report *audit.Report) {
				report.Starts[0].Observation.Barrier = audit.BarrierServing
				report.Starts[0].EventsCompleted = "2026-12-26T10:00:06Z"
			})
		}, first},
		{"windows from the start, before the driven events ended, in both", list, func(r stored) {
			both(r, first, func(report *audit.Report) {
				report.Starts[0].Observation.Barrier = audit.BarrierStart
				report.Starts[0].EventsCompleted = "2026-12-26T10:00:06Z"
			})
		}, first},
		{"a first start named in both on a hub that lacks no store, with no window", list, func(r stored) {
			both(r, first, func(report *audit.Report) {
				observed := &report.Starts[0].Observation
				observed.Barrier, observed.Plan.Window, observed.Lasted = audit.BarrierNamed, 0, 0
			})
		}, first},
		{"a restart named in both on a hub that lacks no store, with no window", list, func(r stored) {
			both(r, first, func(report *audit.Report) {
				observed := &report.Starts[1].Observation
				observed.Barrier, observed.Plan.Window, observed.Lasted = audit.BarrierNamed, 0, 0
			})
		}, first},
		{"windows planned shorter in both than the run's periodic tasks take", list, func(r stored) {
			both(r, first, func(report *audit.Report) {
				for i := range report.Starts {
					report.Starts[i].Observation.Plan.Window, report.Starts[i].Observation.Lasted = time.Second, time.Second
				}
			})
		}, first},
		{"a window cut short in both", list, func(r stored) {
			both(r, first, func(report *audit.Report) { report.Starts[1].Observation.Lasted = 5 * time.Second })
		}, "less than its window of 6s"},
		{"a window after no barrier", list, func(r stored) {
			both(r, first, func(report *audit.Report) { report.Starts[0].Observation.Barrier = "" })
		}, first},
		{"a start that ran on too little from its serving point", list, func(r stored) {
			both(r, first, func(report *audit.Report) { report.Starts[1].Observation.Plan.Serving = 12 * time.Second })
		}, "after its serving point, less than 12s"},
		{"own-hub plans shortened equally in both builds", list, func(r stored) {
			both(r, own, func(report *audit.Report) {
				report.Floor = "1ns"
				for i := range report.Starts {
					report.Starts[i].Observation.Plan.Serving = 6 * time.Second
				}
			})
		}, "own-hub starts plan to serve for 12s together, less than the register's readiness floor of 30s"},
		{"own-hub windows that reach the floor with no time planned from the serving points", list, func(r stored) {
			both(r, own, func(report *audit.Report) {
				for i := range report.Starts {
					report.Starts[i].Observation.Plan = audit.ObservationPlan{Window: 15 * time.Second}
					report.Starts[i].Observation.Lasted = 15 * time.Second
				}
			})
		}, "own-hub starts plan to serve for 0s together, less than the register's readiness floor of 30s"},
		{"own-hub starts that share the floor otherwise in one build", list, func(r stored) {
			starts := r.report(own, storeaudit).Starts
			starts[0].Observation.Plan.Serving, starts[1].Observation.Plan.Serving = 17*time.Second, 13*time.Second
		}, "start 1 was observed otherwise"},
		{"own-hub serving shorter than the registered probe floor", list, func(r stored) {
			both(r, own, func(report *audit.Report) {
				report.Floor = "1ns"
				report.Starts[0].Observation.Served = 18 * time.Second
				report.Starts[1].Observation.Served = 11 * time.Second
			})
		}, "start 2: the start ran on 11s after its serving point, less than 12s"},
		{"own-hub floor follows the registered probe", longerProbe, func(stored) {}, "less than the register's readiness floor of 33s"},
		{"own-hub floor follows the registered failure threshold", higherThreshold, func(stored) {}, "less than the register's readiness floor of 40s"},
		{"own-hub floor does not read the free-form note", list, func(r stored) {
			both(r, own, func(report *audit.Report) { report.Floor = "not a duration" })
		}, ""},
		{"own-hub observation and serving meet the registered floor exactly", list, func(r stored) {
			both(r, own, func(report *audit.Report) {
				report.Starts[0].Observation.Served = 18 * time.Second
				report.Starts[1].Observation.Served = 12 * time.Second
			})
		}, ""},
		{"event completion inside both observation windows", list, func(r stored) {
			both(r, first, func(report *audit.Report) { report.Starts[0].EventsCompleted = "2026-12-26T10:00:06Z" })
		}, "events completed after the start's observation barrier"},
		{"event completion missing in both reports", list, func(r stored) {
			both(r, first, func(report *audit.Report) { report.Starts[0].EventsCompleted = "" })
		}, "the start gives no completion time of its events"},
		{"event completion malformed in both reports", list, func(r stored) {
			both(r, first, func(report *audit.Report) { report.Starts[0].EventsCompleted = "not a time" })
		}, "the start gives no completion time of its events"},
		{"event completion at the observation barrier", list, func(r stored) {
			both(r, first, func(report *audit.Report) { report.Starts[0].EventsCompleted = "2026-12-26T10:00:05Z" })
		}, ""},
		{"event completion before the observation barrier", list, func(r stored) {
			both(r, first, func(report *audit.Report) { report.Starts[0].EventsCompleted = "2026-12-26T10:00:04Z" })
		}, ""},
		{"a driven event retried once in both", list, func(r stored) {
			both(r, missing, func(report *audit.Report) {
				report.Starts[0].Retries[0].Failures = 1
			})
		}, "before two retries"},
		{"a missing store named before its driven event completed", list, func(r stored) {
			both(r, missing, func(report *audit.Report) { report.Starts[0].EventsCompleted = "2026-12-26T10:00:06Z" })
		}, ""},
		{"a missing store named after its driven event completed", list, func(r stored) {
			both(r, missing, func(report *audit.Report) { report.Starts[0].EventsCompleted = "2026-12-26T10:00:04Z" })
		}, ""},
		{"the retries of a driven event left out of both", list, func(r stored) {
			both(r, missing, func(report *audit.Report) {
				for i := range report.Starts {
					report.Starts[i].Observation.Plan.Retries, report.Starts[i].Retries = false, nil
				}
			})
		}, missing},
		{"the serving point, the driven event and its retries left out of both", list, func(r stored) {
			both(r, missing, func(report *audit.Report) {
				report.Events = nil
				for i := range report.Starts {
					observed := report.Starts[i].Observation
					report.Starts[i] = audit.StartReport{Observation: audit.Observation{Barrier: observed.Barrier, Reached: observed.Reached}}
				}
			})
		}, missing},
		{"a start that served without a store, was read for readiness and ended by itself in both", list, func(r stored) {
			both(r, missing, func(report *audit.Report) { report.Starts[1].Exited = true })
		}, missing},
		{"the hold after the naming line left out of both", list, func(r stored) {
			both(r, waits, func(report *audit.Report) {
				for i := range report.Starts {
					report.Starts[i].Observation.Plan.Window, report.Starts[i].Observation.Lasted = 0, 0
				}
			})
		}, waits},
		{"the log periods after the serving point left out of both", list, func(r stored) {
			both(r, waits, func(report *audit.Report) {
				for i := range report.Starts {
					report.Starts[i].Observation.Plan.Serving, report.Starts[i].Observation.Served = 0, time.Second
				}
			})
		}, waits},
		{"the whole plan of a run whose store is missing left out of both", list, func(r stored) {
			both(r, waits, func(report *audit.Report) {
				for i := range report.Starts {
					report.Starts[i].Observation.Plan, report.Starts[i].Observation.Lasted = audit.ObservationPlan{}, 0
				}
			})
		}, waits},
		{"a start that served without a store and ended by itself inside its hold in both", list, func(r stored) {
			both(r, waits, func(report *audit.Report) {
				report.Starts[1].Exited, report.Starts[1].Observation.Lasted = true, time.Second
			})
		}, waits},
		{"a start that stopped in both without a store it must serve without", list, func(r stored) {
			both(r, waits, func(report *audit.Report) {
				stopped := &report.Starts[1]
				stopped.ServedAfter, stopped.Exited, stopped.ExitCode = "", true, 1
				stopped.Observation.Served, stopped.Observation.Lasted = 0, 100*time.Millisecond
			})
		}, waits},
		{"starts that stopped in both without a store they wait for", list, func(r stored) {
			both(r, stops, func(report *audit.Report) {
				for i := range report.Starts {
					stopped := &report.Starts[i]
					stopped.Exited, stopped.ExitCode, stopped.Observation.Lasted = true, 1, 100*time.Millisecond
				}
			})
		}, ""},
		{"a start that served in neither build where it must", list, func(r stored) {
			both(r, first, func(report *audit.Report) { report.Starts[1].ServedAfter = "" })
		}, "start 2 reached no serving point"},
		{"a start that served and ended by itself in both", list, func(r stored) {
			both(r, first, func(report *audit.Report) { report.Starts[1].Exited = true })
		}, "served and ended by itself"},
		{"a start that ended by itself in one build", list, func(r stored) {
			observed := &r.report(empty, storeaudit).Starts[1]
			observed.Exited, observed.Observation.Lasted = false, 6*time.Second
		}, "start 2 ended otherwise"},
		{"a start whose readiness one build did not read", list, func(r stored) { r.report(first, storeaudit).Starts[1].ReadinessRead = false }, first + " storeaudit"},
		{"a control's readiness observation differs", list, func(r stored) { r.report(control, storeaudit).Starts[1].ReadinessRead = true }, "read the readiness probe at start 2"},
		{"a recorder's gate inside the window", list, func(r stored) {
			r.report(first, storeaudit).Starts[0].Gates[0].Opened = "2026-12-26T10:00:06Z"
		}, "not an interval before the start's window"},
		{"a recorder's gate in the untagged build", list, func(r stored) {
			r.report(first, untagged).Starts[0].Gates = r.report(first, storeaudit).Starts[0].Gates
		}, "the untagged build has no recorder"},
	} {
		t.Run(row.name, func(t *testing.T) {
			held := complete()
			row.change(held)
			var records []audit.ReportRecord
			for _, run := range slices.Sorted(maps.Keys(held)) {
				for _, record := range held[run] {
					records = append(records, *record)
				}
			}
			err := audit.CompareReports(manifest, row.list, release, records)
			if row.want == "" && err != nil || row.want != "" && (err == nil || !strings.Contains(err.Error(), row.want)) {
				t.Fatalf("the comparison answers %v, want %q", err, row.want)
			}
		})
	}
	t.Run("shared requirement mutations", func(t *testing.T) {
		const relay = "missing/webhook-listener/ENVOY_CI_COPIES/release"
		compare := func(records stored) error {
			var all []audit.ReportRecord
			for _, run := range records {
				for _, record := range run {
					all = append(all, *record)
				}
			}
			return audit.CompareReports(manifest, list, release, all)
		}
		if err := compare(complete()); err != nil {
			t.Fatalf("valid companion reports: %v", err)
		}
		for _, row := range []struct {
			name   string
			change func(stored)
			accept bool
		}{
			{"periodic window at six seconds", func(r stored) {
				both(r, first, func(report *audit.Report) {
					report.Starts[1].Observation.Plan.Window, report.Starts[1].Observation.Lasted = 6*time.Second, 6*time.Second
				})
			}, true},
			{"periodic plan one nanosecond below six seconds", func(r stored) {
				both(r, first, func(report *audit.Report) { report.Starts[1].Observation.Plan.Window = 6*time.Second - time.Nanosecond })
			}, false},
			{"periodic observation one nanosecond below six seconds", func(r stored) {
				both(r, first, func(report *audit.Report) { report.Starts[1].Observation.Lasted = 6*time.Second - time.Nanosecond })
			}, false},
			{"two log periods at six seconds", func(r stored) {
				both(r, waits, func(report *audit.Report) { report.Starts[1].Observation.Served = 6 * time.Second })
			}, true},
			{"two log period plan one nanosecond below six seconds", func(r stored) {
				both(r, waits, func(report *audit.Report) {
					report.Starts[1].Observation.Plan.Serving = 6*time.Second - time.Nanosecond
				})
			}, false},
			{"two log period observation one nanosecond below six seconds", func(r stored) {
				both(r, waits, func(report *audit.Report) { report.Starts[1].Observation.Served = 6*time.Second - time.Nanosecond })
			}, false},
			{"outbox proof has a stream sequence", func(r stored) {
				both(r, missing, func(report *audit.Report) { report.Starts[0].Retries[0].StreamSeq = 2 })
			}, false},
			{"outbox proof substitutes redelivery identity", func(r stored) {
				both(r, missing, func(report *audit.Report) {
					proof := &report.Starts[0].Retries[0]
					proof.EventID, proof.StreamSeq = 0, 2
				})
			}, false},
			{"redelivery proof has an event identity", func(r stored) {
				both(r, relay, func(report *audit.Report) { report.Starts[0].Retries[0].EventID = 3 })
			}, false},
			{"redelivery proof substitutes outbox identity", func(r stored) {
				both(r, relay, func(report *audit.Report) {
					proof := &report.Starts[0].Retries[0]
					proof.EventID, proof.StreamSeq = 3, 0
				})
			}, false},
			{"retry proof has no naming time", func(r stored) {
				both(r, missing, func(report *audit.Report) { report.Starts[0].Retries[0].NamedAt = "" })
			}, false},
			{"retry proof has a malformed naming time", func(r stored) {
				both(r, relay, func(report *audit.Report) { report.Starts[0].Retries[0].NamedAt = "not a time" })
			}, false},
			{"retry proof is absent", func(r stored) {
				both(r, missing, func(report *audit.Report) { report.Starts[0].Retries = nil })
			}, false},
			{"retry proof is duplicated", func(r stored) {
				both(r, missing, func(report *audit.Report) {
					report.Starts[0].Retries = append(slices.Clone(report.Starts[0].Retries), report.Starts[0].Retries[0])
				})
			}, false},
			{"required readiness observation absent in both builds", func(r stored) {
				both(r, first, func(report *audit.Report) { report.Starts[1].ReadinessRead = false })
			}, false},
			{"required readiness observation absent while naming", func(r stored) {
				both(r, missing, func(report *audit.Report) { report.Starts[1].ReadinessRead = false })
			}, false},
			{"untagged readiness count is zero", func(r stored) {
				r.report(first, untagged).Starts[1].ReadinessReads = 0
			}, false},
			{"tagged readiness count is zero", func(r stored) {
				r.report(first, storeaudit).Starts[1].ReadinessReads = 0
			}, true},
			{"tagged readiness flag absent despite positive count", func(r stored) {
				r.report(first, storeaudit).Starts[1].ReadinessRead = false
			}, false},
			{"legacy timing key in both builds", func(r stored) {
				both(r, first, func(report *audit.Report) { report.Timing = map[string]string{"PERIOD_CAP": "3s"} })
			}, false},
			{"wrong timing value in both builds", func(r stored) {
				both(r, first, func(report *audit.Report) { report.Timing["ENVOY_PERIOD_CAP"] = "5s" })
			}, false},
			{"no timing setting in both builds", func(r stored) {
				both(r, first, func(report *audit.Report) { report.Timing = nil })
			}, false},
			{"extra timing key in both builds", func(r stored) {
				both(r, first, func(report *audit.Report) { report.Timing["PERIOD_CAP"] = "3s" })
			}, false},
			{"other program timing key in both builds", func(r stored) {
				both(r, first, func(report *audit.Report) { report.Timing = map[string]string{"DISPATCH_PERIOD_CAP": "3s"} })
			}, false},
			{"Dispatch timing value is wrong in both builds", func(r stored) {
				both(r, missing, func(report *audit.Report) { report.Timing["DISPATCH_PERIOD_CAP"] = "5s" })
			}, false},
			{"tagged reconnect gate absent", func(r stored) {
				r.report(first, storeaudit).Starts[0].Gates = nil
			}, false},
			{"tagged gate belongs to another event", func(r stored) {
				r.report(first, storeaudit).Starts[0].Gates[0].Event = "ci-copy-reference"
			}, false},
			{"empty hub holds a store in both reports", func(r stored) {
				both(r, empty, func(report *audit.Report) { report.Stores = []string{"ENVOY_NOTIFICATIONS"} })
			}, false},
			{"missing hub holds its absent store in both reports", func(r stored) {
				both(r, missing, func(report *audit.Report) {
					report.Stores = slices.Compact(slices.Sorted(slices.Values(append(slices.Clone(report.Stores), "KV_envoy_sessions"))))
				})
			}, false},
			{"report stores are unsorted in both builds", func(r stored) {
				both(r, first, func(report *audit.Report) { slices.Reverse(report.Stores) })
			}, false},
			{"report stores are duplicated in both builds", func(r stored) {
				both(r, first, func(report *audit.Report) { report.Stores = append(report.Stores, report.Stores[len(report.Stores)-1]) })
			}, false},
			{"valid same grant skips", func(r stored) {
				r.skip(reduced, audit.SkipSameGrant, full, builds...)
			}, true},
			{"same grant skip stores are unsorted", func(r stored) {
				stores := slices.Clone(full)
				slices.Reverse(stores)
				both(r, first, func(report *audit.Report) { report.Stores = slices.Clone(stores) })
				r.skip(reduced, audit.SkipSameGrant, stores, builds...)
			}, false},
			{"same grant skip stores are duplicated", func(r stored) {
				stores := append(slices.Clone(full), full[len(full)-1])
				both(r, first, func(report *audit.Report) { report.Stores = slices.Clone(stores) })
				r.skip(reduced, audit.SkipSameGrant, stores, builds...)
			}, false},
			{"empty hub same grant skip holds stores", func(r stored) {
				const run = "empty/webhook-listener/release"
				both(r, run, func(report *audit.Report) { report.Stores = slices.Clone(full) })
				r.skip("empty/webhook-listener/less-absent", audit.SkipSameGrant, full, builds...)
			}, false},
			{"named event completion after the barrier but before the end", func(r stored) {
				both(r, missing, func(report *audit.Report) { report.Starts[0].EventsCompleted = "2026-12-26T10:00:06Z" })
			}, true},
			{"named event completion at the end", func(r stored) {
				both(r, missing, func(report *audit.Report) { report.Starts[0].EventsCompleted = "2026-12-26T10:00:15Z" })
			}, true},
			{"named event completion after the end", func(r stored) {
				both(r, missing, func(report *audit.Report) { report.Starts[0].EventsCompleted = "2026-12-26T10:00:15.000000001Z" })
			}, false},
			{"named event completion has no end time", func(r stored) {
				both(r, missing, func(report *audit.Report) { report.Starts[0].Ended = "" })
			}, false},
			{"optional named phases both unobserved", func(r stored) {
				both(r, "missing/webhook-listener/KV_envoy_sessions/release", func(report *audit.Report) {
					report.Starts[1].ServedAfter, report.Starts[1].Observation.Served = "", 0
				})
			}, true},
			{"optional named phases both observed", func(r stored) {
				both(r, "missing/webhook-listener/KV_envoy_sessions/release", func(report *audit.Report) {
					report.Starts[1].ServedAfter = "300ms"
					report.Starts[1].Observation.Served = 8 * time.Second
				})
			}, true},
			{"optional named serving phase lacks corresponding evidence", func(r stored) {
				r.report("missing/webhook-listener/KV_envoy_sessions/release", storeaudit).Starts[1].ServedAfter = "300ms"
			}, false},
			{"optional serving on a control differs", func(r stored) {
				start := &r.report(control, storeaudit).Starts[1]
				start.ServedAfter, start.Observation.Barrier, start.Observation.Served = "300ms", audit.BarrierServing, 7*time.Second
			}, false},
		} {
			t.Run(row.name, func(t *testing.T) {
				records := complete()
				row.change(records)
				if err := compare(records); (err == nil) != row.accept {
					t.Fatalf("comparison = %v, accept = %t", err, row.accept)
				}
			})
		}
	})
	t.Run("two records of one run", func(t *testing.T) {
		held := complete()
		var records []audit.ReportRecord
		for _, run := range held {
			for _, record := range run {
				records = append(records, *record)
			}
		}
		records = append(records, *held[first][untagged])
		if err := audit.CompareReports(manifest, list, release, records); err == nil || !strings.Contains(err.Error(), first+" untagged: the run left 2 records") {
			t.Fatalf("the comparison answers %v", err)
		}
	})
	t.Run("records read back from a target's test outputs", func(t *testing.T) { storedRecordsReadBack(t, complete()[first]) })
	t.Run("a build's manifest binds its inputs and its files", buildManifestBindsFiles)
}

func storedRecordsReadBack(t *testing.T, records map[build]*audit.ReportRecord) {
	outputs := t.TempDir()
	for _, b := range builds {
		dir := filepath.Join(outputs, string(b))
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := audit.WriteRecord(dir, *records[b]); err != nil {
			t.Fatal(err)
		}
		if err := audit.WriteRecord(dir, *records[b]); err == nil {
			t.Errorf("a second record of the %s run replaced the first", b)
		}
	}
	if err := os.WriteFile(filepath.Join(outputs, "services-start.jsonl"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "testlogs")
	if err := os.Symlink(outputs, link); err != nil {
		t.Fatal(err)
	}
	archived := t.TempDir()
	file, err := os.Create(filepath.Join(archived, "outputs.zip"))
	if err != nil {
		t.Fatal(err)
	}
	archive := zip.NewWriter(file)
	if err := archive.AddFS(os.DirFS(outputs)); err != nil {
		t.Fatal(err)
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{link, archived} {
		read, err := audit.ReadRecords(dir)
		if err != nil || len(read) != len(builds) {
			t.Fatalf("read %d records of %s: %v", len(read), dir, err)
		}
		for _, record := range read {
			want := *records[record.Report.Build]
			want.Version = audit.RecordVersion
			if !reflect.DeepEqual(record, want) {
				t.Errorf("read %+v, want %+v", record, want)
			}
		}
	}
	if _, err := audit.ReadRecords(t.TempDir()); err == nil {
		t.Error("a directory of no record gave no error")
	}
	if err := os.WriteFile(filepath.Join(outputs, "cut.storeaudit.json"), []byte(`{"version":"storeaudit-record-v1","run":{`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := audit.ReadRecords(outputs); err == nil {
		t.Error("a record cut short gave no error")
	}
}

func buildManifestBindsFiles(t *testing.T) {
	const root = "github.com/sjawhar/envoy/cmd/listener"
	dir := t.TempDir()
	put := func(name string, data []byte) (string, string) {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		return path, fmt.Sprintf("%x", sha256.Sum256(data))
	}
	encode := func(value any) []byte {
		t.Helper()
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	generated := storesites.GeneratedMap{Version: storesites.GeneratedMapVersion, Root: root,
		Origins: []storesites.GeneratedOrigin{{ID: "o2", Reason: "no direct recover"}, {ID: "o1", Relay: true, Reason: "an interface's method"}}}
	index, indexDigest := put("index.json", []byte("the index"))
	original, originalDigest := put("listener_audited", []byte("the untagged binary"))
	tagged, taggedDigest := put("listener_storeaudit", []byte("the storeaudit binary"))
	inputs := storedInputs()
	inputs.IndexSHA256 = indexDigest
	for i := range inputs.Roots {
		if inputs.Roots[i].Root == root {
			inputs.Roots[i].MapInputSHA256 = fmt.Sprintf("%x", sha256.Sum256(encode(generated)))
		}
	}
	manifest := storedManifest(t, inputs)
	generated.Prelink = manifest.Prelink
	mapped, mapDigest := put("map.json", encode(generated))
	for i := range manifest.Roots {
		if manifest.Roots[i].Root == root {
			manifest.Roots[i].MapSHA256, manifest.Roots[i].OriginalSHA256, manifest.Roots[i].TaggedSHA256 = mapDigest, originalDigest, taggedDigest
			manifest.Roots[i].HasRelay = true
			manifest.Roots[i].Origins = []audit.RelayDecision{{Origin: "o1", Relay: true, Reason: "an interface's method"}, {Origin: "o2", Reason: "no direct recover"}}
		}
	}
	path := filepath.Join(dir, "manifest.json")
	if err := audit.WriteBuildManifest(path, manifest); err != nil {
		t.Fatal(err)
	}
	read, err := audit.ReadBuildManifest(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := read.VerifyArtifacts(root, index, mapped, original, tagged); err != nil {
		t.Fatalf("the build's own files are refused: %v", err)
	}
	files := audit.AttributionFiles{Index: index, Map: mapped, Manifest: path, Original: original, Tagged: tagged}
	for _, b := range builds {
		binary, want := original, originalDigest
		if b == storeaudit {
			binary, want = tagged, taggedDigest
		}
		identity, err := verifyBuildIdentity(files, root, b, binary)
		if err != nil || identity.BinarySHA256 != want {
			t.Fatalf("%s identity from a digest-bound non-semantic index = %+v (%v)", b, identity, err)
		}
	}
	identity, err := read.Identity(root, storeaudit, tagged)
	if err != nil || identity.BinarySHA256 != taggedDigest || identity.Root != root {
		t.Fatalf("the storeaudit binary is %+v (%v)", identity, err)
	}
	if err := manifest.VerifyIdentity(identity, storeaudit); err != nil {
		t.Errorf("the manifest as written refuses an identity of it as read: %v", err)
	}
	if err := read.VerifyIdentity(identity, untagged); err == nil {
		t.Error("the storeaudit binary's identity passes as the untagged build's")
	}
	for _, row := range []struct {
		name, root, path string
		build            build
	}{
		{"the storeaudit binary as the untagged build", root, tagged, untagged},
		{"the listener as Dispatch", "github.com/sjawhar/envoy/cmd/dispatch", tagged, storeaudit},
		{"a root the manifest does not hold", "github.com/sjawhar/envoy/cmd/mcp", tagged, storeaudit},
		{"a binary that is not there", root, filepath.Join(dir, "absent"), storeaudit},
	} {
		if identity, err := read.Identity(row.root, row.build, row.path); err == nil {
			t.Errorf("%s has the identity %+v", row.name, identity)
		}
	}
	changed, _ := put("changed", []byte("other bytes"))
	unbound := generated
	unbound.Prelink = strings.Repeat("0", 64)
	stale, _ := put("stale.json", encode(unbound))
	for _, row := range []struct {
		name  string
		files [4]string
	}{
		{"another index", [4]string{changed, mapped, original, tagged}},
		{"a map of another build", [4]string{index, stale, original, tagged}},
		{"another untagged binary", [4]string{index, mapped, changed, tagged}},
		{"the binaries exchanged", [4]string{index, mapped, tagged, original}},
	} {
		if err := read.VerifyArtifacts(root, row.files[0], row.files[1], row.files[2], row.files[3]); err == nil {
			t.Errorf("%s passes as the build's own", row.name)
		}
	}
	for _, row := range []struct {
		name   string
		change func(*audit.BuildManifest)
	}{
		{"a source", func(m *audit.BuildManifest) { m.Inputs.Sources[0].SHA256 = strings.Repeat("e", 64) }},
		{"the source inventory", func(m *audit.BuildManifest) { m.Inputs.Inventory[0].SHA256 = strings.Repeat("e", 64) }},
		{"the SDK", func(m *audit.BuildManifest) { m.Inputs.SDK.Files[0].SHA256 = strings.Repeat("e", 64) }},
		{"the SDK's version", func(m *audit.BuildManifest) { m.Inputs.SDK.Version = "go1.27.4" }},
		{"the transform", func(m *audit.BuildManifest) { m.Inputs.Tools[0].SHA256 = strings.Repeat("e", 64) }},
		{"a root's map", func(m *audit.BuildManifest) { m.Inputs.Roots[1].MapInputSHA256 = strings.Repeat("e", 64) }},
		{"native transform output", func(m *audit.BuildManifest) { m.Inputs.Native[0].SHA256 = strings.Repeat("e", 64) }},
		{"an original NATS archive on the tagged side", func(m *audit.BuildManifest) { m.Roots[1].TaggedArchives = m.Roots[1].OriginalArchives }},
		{"a missing NATS archive", func(m *audit.BuildManifest) { m.Roots[1].TaggedArchives = nil }},
		{"a competing NATS archive", func(m *audit.BuildManifest) {
			m.Roots[1].TaggedArchives = append(m.Roots[1].TaggedArchives, m.Roots[1].TaggedArchives[0])
		}},
		{"an external importer with generated sources", func(m *audit.BuildManifest) {
			m.Roots[1].TaggedArchives[1].Sources[1].Path = "generated/jetstream.go"
		}},
		{"a link option", func(m *audit.BuildManifest) {
			m.Inputs.Roots[1].Tagged.XDefs = map[string]string{"runtime.godebugDefault": "panicnil=1"}
		}},
		{"a toolchain's link option", func(m *audit.BuildManifest) {
			m.Inputs.Roots[1].Original.ToolchainGCLinkopts = []string{"-X=runtime.godebugDefault=panicnil=1"}
		}},
		{"an undeclared list of link options", func(m *audit.BuildManifest) { m.Inputs.Roots[1].Tagged.GCLinkopts = nil }},
		{"a relay decision apart from the whole", func(m *audit.BuildManifest) { m.Roots[1].HasRelay = false }},
		{"a root with no finished binary", func(m *audit.BuildManifest) { m.Roots[1].TaggedSHA256 = "" }},
	} {
		m, err := audit.ReadBuildManifest(path)
		if err != nil {
			t.Fatal(err)
		}
		row.change(m)
		if err := m.Validate(); err == nil {
			t.Errorf("a manifest with %s changed is valid", row.name)
		}
	}
}

type errorsOf struct {
	testing.TB
	errors []string
}

func (e *errorsOf) Errorf(format string, args ...any) {
	e.errors = append(e.errors, fmt.Sprintf(format, args...))
}

func (e *errorsOf) Error(args ...any) { e.errors = append(e.errors, fmt.Sprint(args...)) }

type ending struct {
	testing.TB
	at time.Time
}

func (e ending) Deadline() (time.Time, bool) { return e.at, true }

func oneMember(t *testing.T, acc *runAccount, id identity, password string, grant natsgrant.Permissions) *cluster {
	t.Helper()
	subjects := func(list []string) string {
		quoted := make([]string, len(list))
		for i, subject := range list {
			quoted[i] = strconv.Quote(subject)
		}
		return "[" + strings.Join(quoted, ", ") + "]"
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "nats.conf")
	conf := fmt.Sprintf(`listen: "127.0.0.1:-1"
trace: true
max_traced_msg_len: 1
jetstream { store_dir: %q }
accounts {
  %q {
    jetstream: enabled
    users = [
      { nkey: %q, permissions: { publish: { allow: [">"] }, subscribe: { allow: [">"] } } }
      { user: %q, password: %q, permissions: { publish: { allow: %s, deny: %s }, subscribe: { allow: %s, deny: %s } } }
    ]
  }
}
`, filepath.Join(dir, "store"), acc.name, acc.public, id.user(), password, subjects(grant.Publish), subjects(grant.PublishDeny), subjects(grant.Subscribe), subjects(grant.SubscribeDeny))
	if err := os.WriteFile(path, []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(processhub.FindBinaries(t, moduleRoot).Server, "-c", path)
	cmd.Env = processhub.CleanEnvironment()
	member := cmdtest.Start(t, "n1", cmd)
	member.WaitForOutput(t, "Server is ready")
	_, address, listening := strings.Cut(member.Output.String(), "Listening for client connections on ")
	address, _, _ = strings.Cut(address, "\n")
	if !listening {
		t.Fatalf("the server names no client address:\n%s", member.Output.String())
	}
	return &cluster{Hub: &processhub.Hub{URLs: []string{"nats://" + address}, Members: []*cmdtest.Process{member}}, name: "one member"}
}
