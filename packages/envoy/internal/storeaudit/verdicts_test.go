package storeaudit_test

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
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

// relayLineAsWritten is a line of the webhook listener's output, as the binary writes it but for a
// made-up instance: its relay's line for a copy reference it could not resolve on a hub that lacks
// ENVOY_CI_COPIES.
const relayLineAsWritten = `{"time":"2026-12-24T09:19:24.402874029Z","level":"WARN","msg":"listener could not resolve a CI copy reference; the consumer will retry it","machine_id":"gke","instance":"audit-host-1","ts":"2026-12-24T09:19:24.402865377Z","session_id":"storeaudit-ci-follower","subject":"notifications.github.storeaudit.audit.ci.workflow_job.completed","stream_seq":2,"error":"ENVOY_CI_COPIES is missing, and ENVOY_STREAMS_OPERATOR_MADE=1 makes no store: the topology Job makes it from its table, and a change to the Job's pod template runs the Job again (nats: stream not found)"}`

// The warnings with which each program, run with its timing setting at periodCap, says that the
// setting caps its periods, as the binaries write them but for a made-up instance.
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
// consumer is no bind of the process, and an aliased call keeps its site. One row starts a
// nats-server of its own, for the lines a real server writes. Each row fails where its judgment is
// removed.
func TestTheAuditRequiresObservedRequestsAndCompleteRuns(t *testing.T) {
	t.Run("production Bazel prerequisites", productionAttributionRequiresBazelPrerequisites)
	if os.Getenv("ENVOY_TEST_INDEX_ROUTE_CHILD") != "" {
		return
	}
	t.Run("confirmed exact socket requests", func(t *testing.T) {
		candidate := siteRecord{ID: 1, Event: "candidate", Package: "github.com/nats-io/nats.go", Type: "JetStream", Method: "Subscribe", Subject: "$JS.API.STREAM.NAMES", Verb: "NAMES", LocalAddr: "127.0.0.1:40001", RemoteAddr: "127.0.0.1:4222"}
		observed := streamObservation{member: "n1", client: "127.0.0.1:40001", subject: "$JS.API.STREAM.NAMES", source: "n1:100"}
		confirmed := siteRecord{ID: 1, Event: "confirmed"}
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
			{"two real requests need two candidates", []siteRecord{candidate, confirmed}, []streamObservation{observed, {member: "n1", client: observed.client, subject: observed.subject, source: "n1:200"}}, 1},
			{"another socket cannot substitute", []siteRecord{candidate, confirmed}, []streamObservation{{member: "n1", client: "127.0.0.1:40002", subject: observed.subject, source: "n1:100"}}, 1},
			{"another member cannot substitute", []siteRecord{candidate, confirmed}, []streamObservation{{member: "n2", client: observed.client, subject: observed.subject, source: "n2:100"}}, 1},
			{"another exact subject cannot substitute", []siteRecord{candidate, confirmed}, []streamObservation{{member: "n1", client: observed.client, subject: "$JS.API.STREAM.INFO.KV_envoy_sessions", source: "n1:100"}}, 1},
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
			records, problems := resolveRecords([]siteRecord{candidate, confirmed, second, {ID: 2, Event: "confirmed"}})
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
			{"two lines in each start", []startReport{{ServedAfter: "1s", NamedServing: new(2), servedFor: 2 * logPeriod}, {ServedAfter: "1s", NamedServing: new(3), servedFor: 3 * logPeriod}}, 0},
			{"one line in the restart", []startReport{{ServedAfter: "1s", NamedServing: new(2), servedFor: 2 * logPeriod}, {ServedAfter: "1s", NamedServing: new(1), servedFor: 2 * logPeriod}}, 1},
			{"a start shorter than two log periods", []startReport{{ServedAfter: "1s", NamedServing: new(2), servedFor: 2*logPeriod - time.Millisecond}}, 1},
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
			if err := start.countNaming(row.r, output, row.served); err != nil {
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
		for _, name := range switched {
			p := processNamed(t, list, name)
			for _, store := range missingAloneStores(t, list, name) {
				must := missingAloneRun(t, list, p, store, untagged).mustServe
				for _, b := range builds {
					r := missingAloneRun(t, list, p, store, b)
					if says := strings.Contains(strings.Join(r.notes, "\n"), "may stop"); says != (r.unread && !must) {
						t.Errorf("%s %s without %s: the notes %q say that a start may stop: %t, where each untagged start must serve: %t", name, b, store, r.notes, says, must)
					}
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
		judgeRun(judged, &result{Process: storesites.WebhookListener, Build: storeaudit, Account: "RUN01", AccountProblems: []string{"a connection in RUN02"}})
		if !slices.ContainsFunc(judged.errors, func(e string) bool { return strings.Contains(e, "a connection in RUN02") }) {
			t.Fatalf("the storeaudit run's judgment is %q, which names no account problem", judged.errors)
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
					judgeRun(judged, &result{Process: row.process, Build: b, Hub: firstHub, Account: "RUN01", Starts: row.starts, startsServe: row.startsServe})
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
			judgeRun(judged, &result{Process: storesites.Dispatch, Build: storeaudit, Hub: emptyHub, Account: "RUN01", AccountProblems: unconnectedStarts(row.opened, began)})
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
			judgeRun(judged, &result{Process: storesites.Dispatch, Build: row.build, Hub: firstHub, Account: "RUN01", Starts: row.starts, startsServe: true, readsJudged: row.readsJudged})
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
				res := &result{Process: storesites.Dispatch, Build: b, Hub: ownHub, Account: "RUN01", Starts: row.starts, startsServe: row.startsServe, floor: 30 * time.Second, lasted: row.lasted}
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
				judgeRun(judged, &result{Process: storesites.Dispatch, Build: b, Hub: emptyHub, Account: "RUN01", Timing: row.timing, Starts: []startReport{{PeriodCapLine: periodCapLine(row.output, row.timing)}}})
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
			needed, opens := neededStores(list, p.Name, settings), opensOf(list, p.Name, settings)
			if len(needed) < 2 || len(opens) < 2 {
				t.Fatalf("%s needs %v and opens them at %v, fewer than two", p.Name, needed, opens)
			}
			start := startReport{ServedAfter: "1s", PeriodCapLine: dispatchCapLine}
			showed := result{Process: p.Name, Hub: firstHub, Account: "RUN01", Settings: settings, Starts: []startReport{start, start}, startsServe: true}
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
		permits, refuses := releaseGrant(t, identityOf(p, settings)), natsgrant.Permissions{Publish: []string{"$JS.API.INFO"}}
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
				res := &result{Process: p.Name, Build: untagged, Settings: settings, Writes: map[string][]string{}, requested: map[storeVerb]bool{}, written: map[string]map[storeVerb]bool{}}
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
		grant := releaseGrant(t, id)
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
		res := &result{Process: p.Name, Build: untagged, Hub: ownHub, Account: acc.name, Writes: map[string][]string{}, requested: map[storeVerb]bool{}, written: map[string]map[storeVerb]bool{}}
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
			problems := unnamedStarts(&result{Starts: []startReport{crashed, crashed}, waitedEach: row.waited}, messages)
			if !slices.EqualFunc(problems, row.failed, strings.HasPrefix) {
				t.Errorf("%s: the judgment is %q, want one failure of each of %v", row.name, problems, row.failed)
			}
		}
		const hold = 4 * time.Second
		long, short := startReport{namingHold: hold}, startReport{namingHold: time.Second}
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
		proof := retryProgress{EventID: 42, Initial: 4, Final: 4}
		if proof.complete() {
			t.Fatal("the naming attempt counted as a retry")
		}
		proof.Final = 5
		if proof.complete() {
			t.Fatal("one subsequent attempt counted as two retries")
		}
		proof.Final, proof.Failures = 6, 1
		if proof.complete() {
			t.Fatal("another failure counted as a missing-store retry")
		}
		proof.Failures = 2
		if !proof.complete() {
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
				p := retryProgress{EventID: 3, Final: row.attempts[len(row.attempts)-1].number}
				p.count(row.attempts, named)
				if p.Initial != row.initial || p.Failures != len(row.ordinals) || !slices.Equal(p.Ordinals, row.ordinals) {
					t.Fatalf("counted %+v, want the naming attempt %d and the retries %v", p, row.initial, row.ordinals)
				}
				if want := len(row.ordinals) >= 2; p.complete() != want {
					t.Fatalf("complete = %t for %+v, want %t", p.complete(), p, want)
				}
			})
		}
		named, err := namingMoments(first+second+third, names)
		if err != nil {
			t.Fatal(err)
		}
		again := retryProgress{EventID: 3, Final: 6}
		again.count(written, named)
		again.count(written, named)
		if again.Failures != 2 || !slices.Equal(again.Ordinals, []int{5, 6}) {
			t.Fatalf("a second count of the same attempts gave %+v, want the retries 5 and 6 once", again)
		}
		proof = retryProgress{Initial: 0, Final: 2}
		if proof.complete() {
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
		if got := repeatedEventsReaching(t, list, p.Name, settings, store); !slices.Equal(got, []string{"role-routed-outbox"}) {
			t.Fatalf("repeated events = %v", got)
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
				var p retryProgress
				p.countRedeliveries(row.gets, lines)
				if p.Initial != row.initial || !slices.Equal(p.Ordinals, row.ordinals) {
					t.Fatalf("counted %+v, want the naming read %d and the redeliveries %v", p, row.initial, row.ordinals)
				}
				if want := len(row.ordinals) >= 2; p.complete() != want {
					t.Fatalf("complete = %t for %+v, want %t", p.complete(), p, want)
				}
			})
		}
		textForm := `time=2026-12-24T09:00:00.104Z level=WARN msg="listener could not resolve a CI copy reference; the consumer will retry it" error="` + store + notMadeByTheVariable + topologyJobRepair + ` (nats: stream not found)"`
		if _, err := relayNamingLines(textForm, names); err == nil {
			t.Fatal("a naming line in another form than the listener's gave a time")
		}
		if got := repeatedEventsReaching(t, list, p.Name, settings, store); !slices.Equal(got, []string{"ci-copy-reference"}) {
			t.Fatalf("repeated events = %v", got)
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
		proof := o.read(t, []retryProgress{{}}, relayLineAsWritten+"\n")
		if got := proof[0]; got.Initial != 1 || !slices.Equal(got.Ordinals, []int{2, 3}) || !got.complete() {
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
		if open := gatedKick(t, path, 10*time.Second, func() {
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
		open := gatedKick(t, path, 300*time.Millisecond, func() { t.Fatal("kicked while a candidate was still open") })
		if got := describeCandidates(open); got != "KV_envoy_merge_state ($JS.API.STREAM.INFO.KV_envoy_merge_state) on 127.0.0.1:40001 to 127.0.0.1:4222" {
			t.Fatalf("the candidates open at the bound are %q", got)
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
		settings := ownHubRuns(list, p)[0].settings
		const later, inR = "KV_envoy_later", "KV_envoy_private_projects"
		needed := neededStores(list, p.Name, settings)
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
				judgeOwnHub(judged, list, release, p, settings, held, &result{Process: p.Name, Build: untagged, Grant: row.grant, Account: "RUN01"},
					&ownHubWatch{sessionOf: map[string]string{}, starts: []watchedStart{{bound: bound, output: row.output}}})
				if len(judged.errors) != row.failures {
					t.Fatalf("the judgment is %q, want %d failures", judged.errors, row.failures)
				}
			})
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
	})
	t.Run("the run without the added settings is held to the tasks the run with them showed", func(t *testing.T) {
		list := register(t)
		p := processNamed(t, list, storesites.Dispatch)
		settings := productionRun(p, firstHub, untagged, true).settings
		requested := map[storeVerb]bool{}
		for _, store := range neededStores(list, p.Name, settings) {
			requested[storeVerb{store: store, verb: storesites.VerbInfo}] = true
		}
		watches := `time=2026-12-25T02:31:51.1Z level=INFO msg="ci verify requests cache warm-up" outcome=complete` + "\n" +
			`time=2026-12-25T02:31:51.2Z level=INFO msg="dispatch delivery: the CI record watch attached and marked every issue with an open head" mark_all=false` + "\n"
		lines := watches + `time=2026-12-25T02:31:51.3Z level=INFO msg="ci reconcile pass" heads_unread=0 heads_recorded=0` + "\n"
		with := &result{requested: requested, tasks: shownTasks(list, p.Name, settings, requested, lines)}
		if problems := addedSettingsProblems(p.Name, with, with); len(problems) != 0 {
			t.Fatalf("a run that showed each task, held to itself, fails with %q", problems)
		}
		skipped := maps.Clone(requested)
		delete(skipped, storeVerb{store: "KV_envoy_private_projects", verb: storesites.VerbInfo})
		unopened := `time=2026-12-25T02:31:51.4Z level=INFO msg="ci reconcile pass bound no CI record writer" error="KV_envoy_ci_state: bucket is missing"` + "\n"
		for task, output := range map[string]string{"private-projects-writer": lines, "ci-reconcile": watches + unopened} {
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
		if shown := shownTasks(list, p.Name, settings, requested, ""); shown["ci-reconcile"] != "" || shown["ci-verify"] != "" || shown["intake-takeover"] != "" {
			t.Errorf("a request of a bucket three tasks and an event open shows one of them ran: %q", shown)
		}
		reached := map[storesites.SiteKey]bool{}
		for _, site := range opensOf(list, p.Name, settings) {
			reached[site] = true
		}
		if shown := reachedTasks(list, p.Name, settings, reached, watches+unopened); shown["ci-reconcile"] != "no line of its own" || shown["private-projects-writer"] != "a site reached" {
			t.Errorf("a storeaudit run whose reconcile pass never opened the bucket that the verify loop opens at the same site shows %q", shown)
		}
	})
	t.Run("the small test names each per-merge run without one store that the register no longer makes", func(t *testing.T) {
		tests := topLevels(t, register(t))
		if unmarked := unmarkedPerMerge(tests); len(unmarked) != 0 {
			t.Fatalf("the ci job does not run %q", unmarked)
		}
		for _, name := range switched {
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
	t.Run("listed aliases keep attribution", func(t *testing.T) {
		root := modulePath + "/fixture"
		const nativePackage = "github.com/nats-io/nats.go"
		key := storesites.SiteKey{Package: root, Function: "read", Call: "(github.com/nats-io/nats.go.JetStreamManager).StreamInfo", Store: "S"}
		binding := storesites.Source{Package: root, Function: "read", Origin: storesites.Origin{Path: "fixture/alias.go", Line: 3, Column: 15}}
		target := storesites.Source{Package: nativePackage, Function: "JetStreamManager.StreamInfo"}
		var locations []storesites.Location
		for _, line := range []int{4, 5} {
			at := storesites.Invocation{Package: root, Function: "read", Path: "fixture/alias.go", Line: line, EndLine: line}
			locations = append(locations, storesites.Location{
				Path: at.Path, Line: line, EndLine: line, Package: root, Function: "read", Binding: &binding, Target: &target,
				Edges: []storesites.Call{{At: at, Package: target.Package, Function: target.Function}},
			})
		}
		index := &storesites.Index{Version: storesites.IndexVersion, Sites: []storesites.IndexedSite{{
			Package: root, Function: "read", Call: key.Call, Origin: binding.Origin,
			Verbs: []storesites.Verb{storesites.VerbInfo}, NativeAPI: nativePackage, NativeCalls: []string{key.Call},
			Runtime: locations, Keys: []storesites.SiteKey{key},
		}}}
		consumer, err := audit.NewAttributor(index)
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range []int{4, 5} {
			reached, unlisted, err := consumer.Attribute(root, []audit.Record{{Store: "S", Verb: storesites.VerbInfo, Frames: []audit.Frame{
				{Function: "github.com/nats-io/nats%2ego.(*js).StreamInfo", File: "jsm.go", Line: 1},
				{Function: root + ".read", File: "alias.go", Line: line},
			}}})
			if err != nil || !reached[key] || len(reached) != 1 || len(unlisted) != 0 {
				t.Fatalf("alias at line %d reached %v, unlisted %v, error %v", line, reached, unlisted, err)
			}
		}
	})
	t.Run("missing semantic attribution index is refused", func(t *testing.T) {
		if _, err := audit.LoadAttributor(filepath.Join(t.TempDir(), "absent.json"), moduleRoot, register(t), storesites.AuditSelection()); err == nil || !strings.Contains(err.Error(), "semantic index") {
			t.Fatalf("missing index error = %v", err)
		}
	})
}

// errorsOf is a test whose Error and Errorf calls are kept rather than reported, so a check can
// show which failures a judgment reports.
type errorsOf struct {
	testing.TB
	errors []string
}

func (e *errorsOf) Errorf(format string, args ...any) {
	e.errors = append(e.errors, fmt.Sprintf(format, args...))
}

func (e *errorsOf) Error(args ...any) { e.errors = append(e.errors, fmt.Sprint(args...)) }

// ending is a test whose binary's alarm comes at at.
type ending struct {
	testing.TB
	at time.Time
}

func (e ending) Deadline() (time.Time, bool) { return e.at, true }

// oneMember is a cluster of one nats-server, the one the rig runs, whose account acc holds acc's
// admin and the user id with grant, for what a server does alone: it starts without the wait for a
// meta leader that three members need.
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
