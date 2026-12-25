package storeaudit_test

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/token"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/storesites"
	"github.com/sjawhar/envoy/internal/testwait"
)

// relayLineAsWritten is a line, verbatim, of the webhook listener's output: its relay's line for a
// copy reference it could not resolve on a hub that lacks ENVOY_CI_COPIES, as the binary writes it.
const relayLineAsWritten = `{"time":"2026-12-24T09:19:24.402874029Z","level":"WARN","msg":"listener could not resolve a CI copy reference; the consumer will retry it","machine_id":"gke","instance":"legion-rt-5bp6q-8gsl9","ts":"2026-12-24T09:19:24.402865377Z","session_id":"storeaudit-ci-follower","subject":"notifications.github.storeaudit.audit.ci.workflow_job.completed","stream_seq":2,"error":"ENVOY_CI_COPIES is missing, and ENVOY_STREAMS_OPERATOR_MADE=1 makes no store: the topology Job makes it from its table, and a change to the Job's pod template runs the Job again (nats: stream not found)"}`

// TestTheAuditRequiresObservedRequestsAndCompleteRuns holds the audit's judgments to their inputs,
// without a hub: a server-observed request needs a confirmed record of its own connection and
// subject, and its failure names the record files' candidates of both; a trace line the rig cannot
// read or tie to a connection fails, and one it reads keeps the time its member traced it; a
// serving start that exits before the target stops it fails, and so does an untagged start that
// does not serve on a hub that holds every store its process needs at its start, and an untagged
// first-hub run that never requests a store it needs; a line a start writes once the rig signalled
// it to stop names no store; a missing-store hold needs two persisted retries, or two redeliveries
// of the relay's, after the naming line, each relay read at the time its member traced it; a kick
// waits until every candidate has ended and fails naming one that never does, and each connection
// it drops needs a reconnect line of its own name; a control needs a create or update a listed site
// of its process sends; the first hub's Apply is held to each key of a configuration as the server
// answers it; a readiness read that waits for its answer delays no read after it; a driven
// session's consumer is no bind of the process, and an aliased call keeps its site. Each row fails
// where its judgment is removed.
func TestTheAuditRequiresObservedRequestsAndCompleteRuns(t *testing.T) {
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
			{"two lines in each start", []startReport{{ServedAfter: "1s", NamedServing: 2, servedFor: 2 * logPeriod}, {ServedAfter: "1s", NamedServing: 3, servedFor: 3 * logPeriod}}, 0},
			{"one line in the restart", []startReport{{ServedAfter: "1s", NamedServing: 2, servedFor: 2 * logPeriod}, {ServedAfter: "1s", NamedServing: 1, servedFor: 2 * logPeriod}}, 1},
			{"a start shorter than two log periods", []startReport{{ServedAfter: "1s", NamedServing: 2, servedFor: 2*logPeriod - time.Millisecond}}, 1},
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
		if got, err := namedSince(output, names, time.Date(2026, 12, 25, 2, 33, 57, 0, time.UTC)); got != 2 || err != nil {
			t.Errorf("the lines at the serving point and after it are %d (%v), want 2", got, err)
		}
	})
	t.Run("a line a start writes as it stops names no store", func(t *testing.T) {
		const served = `{"level":"INFO","msg":"listener opened KV_envoy_sessions"}`
		const stopping = `{"level":"WARN","msg":"session reaper could not settle the session bucket's maximum age","error":"KV_envoy_sessions STREAM.INFO: no send answered when the wait ended: context canceled"}`
		cmd := exec.Command("/bin/sh", "-c", `trap 'kill $!; echo "$STOPPING"; exit 0' TERM; echo "$SERVED"; sleep 600 >/dev/null 2>&1 & wait`)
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
	t.Run("an untagged start on a hub that holds every store its process needs at its start serves", func(t *testing.T) {
		served := startReport{ServedAfter: "1s"}
		for _, row := range []struct {
			name        string
			process     string
			starts      []startReport
			startsServe bool
			failures    int
		}{
			{"each start served", storesites.WebhookListener, []startReport{served, served}, true, 0},
			{"a restart that served no point", storesites.WebhookListener, []startReport{served, {}}, true, 1},
			{"starts that exited before serving", storesites.Dispatch, []startReport{{Exited: true, ExitCode: 1}, {Exited: true, ExitCode: 1}}, true, 2},
			{"a hub that lacks a store the process needs at its start", storesites.WebhookListener, []startReport{{}, {}}, false, 0},
		} {
			t.Run(row.name, func(t *testing.T) {
				judged := &errorsOf{TB: t}
				judgeRun(judged, &result{Process: row.process, Build: untagged, Hub: firstHub, Account: "RUN01", Starts: row.starts, startsServe: row.startsServe})
				if len(judged.errors) != row.failures {
					t.Fatalf("the judgment is %q, want %d failures", judged.errors, row.failures)
				}
			})
		}
	})
	t.Run("an untagged first-hub run fails on each store it needs that it never requested", func(t *testing.T) {
		list := register(t)
		p := processNamed(t, list, storesites.WebhookListener)
		settings := productionRun(p, firstHub, untagged, true).settings
		needed := neededStores(list, p.Name, settings)
		if len(needed) < 2 {
			t.Fatalf("%s needs %v, fewer than two stores", p.Name, needed)
		}
		res := &result{Process: p.Name, Build: untagged, Hub: firstHub, Account: "RUN01", Settings: settings,
			Starts: []startReport{{ServedAfter: "1s"}, {ServedAfter: "1s"}}, startsServe: true}
		for _, store := range needed[1:] {
			res.Requested = append(res.Requested, "INFO "+store)
		}
		judged := &errorsOf{TB: t}
		judgeFirstHub(judged, list, res)
		if len(judged.errors) != 1 || !strings.Contains(judged.errors[0], "never requested "+needed[0]+",") {
			t.Fatalf("the judgment of a run that requested all but %s is %q", needed[0], judged.errors)
		}
	})
	t.Run("a control sees a create or update a listed site of its process sends, which no delete or restore is", func(t *testing.T) {
		list := register(t)
		p := processNamed(t, list, storesites.Dispatch)
		settings := productionRun(p, controlHub, untagged, false).settings
		const store = "KV_envoy_webhook_redelivery"
		if !gatedWrites(list, p.Name, settings)[storeVerb{store: store, verb: storesites.VerbCreate}] {
			t.Fatalf("the register lists no create of %s by %s", store, p.Name)
		}
		for _, row := range []struct {
			name    string
			written []storeVerb
			fails   bool
		}{
			{"a delete alone", []storeVerb{{store: store, verb: storesites.VerbDelete}}, true},
			{"a restore alone", []storeVerb{{store: store, verb: storesites.VerbRestore}}, true},
			{"a create of a store no listed site of the process creates", []storeVerb{{store: "KV_envoy_sessions", verb: storesites.VerbCreate}}, true},
			{"a delete and the create a listed site sends", []storeVerb{{store: store, verb: storesites.VerbDelete}, {store: store, verb: storesites.VerbCreate}}, false},
			{"the update a listed site sends", []storeVerb{{store: store, verb: storesites.VerbUpdate}}, false},
		} {
			t.Run(row.name, func(t *testing.T) {
				res := &result{Process: p.Name, Build: untagged, Settings: settings, written: map[storeVerb]bool{}}
				for _, write := range row.written {
					res.written[write] = true
				}
				judged := &errorsOf{TB: t}
				judgeControlWrites(judged, list, res)
				if failed := len(judged.errors) > 0; failed != row.fails {
					t.Fatalf("the control's judgment of %v is %q, want a failure %t", row.written, judged.errors, row.fails)
				}
			})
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
		const listener = "envoy-listener legion-rt-kg7sb-zxnht"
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
	t.Run("listed aliases keep attribution", func(t *testing.T) {
		root := t.TempDir()
		if err := os.Mkdir(filepath.Join(root, "fixture"), 0o700); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(root, "fixture", "alias.go")
		if err := os.WriteFile(path, []byte("package fixture\nfunc read(js any) {\n lookup := js.StreamInfo\n lookup(\"S\")\n lookup(\"S\")\n}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		old := moduleRoot
		moduleRoot = root
		defer func() { moduleRoot = old }()
		sources := syntax{fset: token.NewFileSet(), files: map[string]*ast.File{}}
		for i, line := range []int{4, 5} {
			ordinals, _ := sources.callsAt(modulePath+"/fixture", path, line)
			if ordinal, ok := ordinals["StreamInfo"]; !ok || ordinal != i {
				t.Errorf("alias at line %d = %v, want StreamInfo ordinal %d", line, ordinals, i)
			}
			record := siteRecord{Subject: "$JS.API.STREAM.INFO.S", Store: "S", Frames: []recordFrame{{Function: modulePath + "/fixture.read", File: path, Line: line}}}
			key := storesites.SiteKey{Package: modulePath + "/fixture", Function: "read", Call: "(github.com/nats-io/nats.go.JetStreamContext).StreamInfo", Store: "S", Ordinal: i}
			reached, unlisted := attribute(t, storesites.List{Sites: []storesites.Site{{SiteKey: key}}}, storesites.Process{Command: []string{"envoy-listener"}}, []siteRecord{record})
			if !reached[key] || len(unlisted) != 0 {
				t.Fatalf("alias record reached %v, unlisted %v", reached, unlisted)
			}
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
