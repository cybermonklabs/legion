package delivery

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// windowCopyIntake uses the real head writer and window routing, without delivery settings.
// The truncated body makes attribution incomplete, so these checks need no GitHub read.
func windowCopyIntake(t *testing.T, pool *store.Pool) *Intake {
	t.Helper()
	in := newIntake(tuningFor(t), nil, pool, nil, nil, nil, nil, windowAttributor())
	in.windowRepos = []string{"acme/widgets"}
	return in
}

func windowCopyHeadPayload(head string) map[string]string {
	return map[string]string{
		"kind": "pr", "action": "synchronize", "repo": "acme/widgets", "number": "7",
		"head_sha": head, "head_ref": "feature", "base_ref": "main", "head_repo": "acme/widgets",
		"state": "open", "merged": "false", "draft": "false", "body_truncated": "true",
	}
}

func routeWindowCopyHead(t *testing.T, ctx context.Context, in *Intake, head string) {
	t.Helper()
	raw, err := json.Marshal(windowCopyHeadPayload(head))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := in.route(ctx, nil, &contracts.Envelope{Payload: string(raw)}); err != nil {
		t.Fatalf("route the pull request head: %v", err)
	}
}

// windowCopyConsumer is the production revision writer on a held clock. Its write method
// applies the contract's order and commits the same transaction that the stream handler uses.
func windowCopyConsumer(pool *store.Pool) *CIRevisions {
	return NewCIRevisions(nil, pool, refs.Renames{}, nil, clocktest.New(ciTestStart), nil)
}

func writeWindowCopyRevision(t *testing.T, ctx context.Context, consumer *CIRevisions, rev cievidence.Revision) {
	t.Helper()
	if _, err := consumer.write(ctx, &natsgo.Msg{}, ciHeadRevisionOf(refs.Renames{}, rev, ciTestStart)); err != nil {
		t.Fatalf("the consumer's write of revision %d: %v", rev.Seq, err)
	}
}

// windowCopyReconcile retains the listener-backed seam until the server's adapter switches.
// Its green listener answer deliberately disagrees with the copy seeded by each test.
func windowCopyReconcile(t *testing.T) *WindowReconcile {
	t.Helper()
	r, _ := newWindowTestReconcile(t, &windowTestCI{present: true})
	return r
}

func windowCopyRun(id int64, status cievidence.RunStatus, conclusion cievidence.Conclusion, seq uint64) cievidence.CheckRun {
	run := ciTestRun(id, status, conclusion, seq)
	run.Name = "ci-ok"
	return run
}

// assertWindowCopyRow reads the persisted checks row, not a cached reconcile answer.
func assertWindowCopyRow(t *testing.T, ctx context.Context, pool *store.Pool, head, wantRuns, wantResults string, wantUnread bool) {
	t.Helper()
	var raw []byte
	var failed []string
	var unread bool
	err := pool.QueryRow(ctx, `select settlement, failed_checks, unread from pull_request_window_checks
		where repo = 'acme/widgets' and number = 7 and head_sha = $1`, head).Scan(&raw, &failed, &unread)
	if errors.Is(err, pgx.ErrNoRows) {
		t.Errorf("the window has no checks row for acme/widgets#7 at %s; want %s, %s, unread=%t from intake's copy", head, wantRuns, wantResults, wantUnread)
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	var view cistore.Summary
	if err := json.Unmarshal(raw, &view); err != nil {
		t.Fatalf("decode the stored checks row: %v", err)
	}
	var runs []string
	for _, run := range view.CheckRuns {
		runs = append(runs, fmt.Sprintf("%s#%d=%s", run.Name, run.ID, run.Conclusion))
	}
	slices.Sort(runs)
	if got := strings.Join(runs, ", "); got != wantRuns {
		t.Errorf("the stored runs = %q, want %q from intake's copy", got, wantRuns)
	}
	failedFromView, passed, running := windowCheckResults(view)
	if got := fmt.Sprintf("failed=%v passed=%v running=%v", failedFromView, passed, running); got != wantResults {
		t.Errorf("the stored checks = %s, want %s from intake's copy", got, wantResults)
	}
	if !slices.Equal(failed, failedFromView) {
		t.Errorf("failed_checks = %v, but the stored view says %v", failed, failedFromView)
	}
	if unread != wantUnread {
		t.Errorf("the stored checks' unread = %t, want %t", unread, wantUnread)
	}
}

func TestTheWindowRecordsChecksFromIntakesRecord(t *testing.T) {
	t.Parallel()
	for _, order := range []string{"revision then head", "head then revision"} {
		t.Run(order, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			in := windowCopyIntake(t, pool)
			head := ciTestHead(7401)
			rev := ciTestRevision(head, 1, []cievidence.CheckRun{windowCopyRun(101, cievidence.RunCompleted, cievidence.ConclusionFailure, 1)})
			if order == "revision then head" {
				seedCIRevision(t, ctx, pool, rev)
				routeWindowCopyHead(t, ctx, in, head.SHA)
			} else {
				routeWindowCopyHead(t, ctx, in, head.SHA)
				writeWindowCopyRevision(t, ctx, windowCopyConsumer(pool), rev)
			}
			assertWindowCopyRow(t, ctx, pool, head.SHA, "ci-ok#101=failure", "failed=[ci-ok] passed=[] running=[]", false)

			// The daemon still receives settlements, but their payload is no longer the
			// window's evidence. Even a higher listener attempt must not replace the copy.
			payload := fmt.Sprintf(`{"kind":"checks","repo":"acme/widgets","number":"7","sha":%q,"generation":999,"snapshot":"listener-only","check_runs":[{"name":"ci-ok","id":999,"conclusion":"success"}]}`, head.SHA)
			if _, err := in.route(ctx, nil, &contracts.Envelope{Payload: payload}); err != nil {
				t.Fatalf("route the listener's settlement: %v", err)
			}
			assertWindowCopyRow(t, ctx, pool, head.SHA, "ci-ok#101=failure", "failed=[ci-ok] passed=[] running=[]", false)
		})
	}
	t.Run("the checks envelope is not decoded for the window", func(t *testing.T) {
		t.Parallel()
		pool, ctx := deliveryTestPool(t)
		wrote, err := RecordWindowEnvelope(ctx, pool, []string{"acme/widgets"},
			`{"kind":"checks","repo":"acme/widgets","number":"7","sha":"head-7","check_runs":false}`)
		if err != nil || wrote {
			t.Errorf("the window decoded a checks envelope: wrote %t, %v; want no write and no error", wrote, err)
		}
		var count int
		if err := pool.QueryRow(ctx, `select count(*) from pull_request_window_checks`).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count != 0 {
			t.Errorf("a checks envelope created %d window rows without copied evidence", count)
		}
	})
}

func TestTheWindowReconcileReadsIntakesRecord(t *testing.T) {
	t.Parallel()
	for _, settled := range []bool{true, false} {
		t.Run(fmt.Sprintf("settled=%t", settled), func(t *testing.T) {
			t.Parallel()
			r := windowCopyReconcile(t)
			ctx := t.Context()
			head := cievidence.Head{Owner: "acme", Repo: "widgets", SHA: "head-7"}
			run := windowCopyRun(901, cievidence.RunCompleted, cievidence.ConclusionFailure, 1)
			wantRuns, wantResults := "ci-ok#901=failure", "failed=[ci-ok] passed=[] running=[]"
			if !settled {
				run = windowCopyRun(901, cievidence.RunInProgress, "", 1)
				wantRuns, wantResults = "ci-ok#901=", "failed=[] passed=[] running=[ci-ok]"
			}
			rev := ciTestRevision(head, 1, []cievidence.CheckRun{run})
			rev.Settled = settled
			seedCIRevision(t, ctx, r.pool, rev)
			if err := r.Pass(ctx); err != nil {
				t.Fatalf("the window's complete pass: %v", err)
			}
			assertWindowCopyRow(t, ctx, r.pool, head.SHA, wantRuns, wantResults, false)
		})
	}
	t.Run("a copy observation replaces the same run in an older release's view", func(t *testing.T) {
		t.Parallel()
		r := windowCopyReconcile(t)
		ctx := t.Context()
		storeOldWindowChecksRow(t, ctx, r.pool, "head-7", oldWindowChecksRow(t))
		head := cievidence.Head{Owner: "acme", Repo: "widgets", SHA: "head-7"}
		seedCIRevision(t, ctx, r.pool, ciTestRevision(head, 1,
			[]cievidence.CheckRun{windowCopyRun(100, cievidence.RunCompleted, cievidence.ConclusionFailure, 1)}))
		if err := r.Pass(ctx); err != nil {
			t.Fatalf("the pass over the older release's view: %v", err)
		}
		assertWindowCopyRow(t, ctx, r.pool, head.SHA, "ci-ok#100=failure", "failed=[ci-ok legacy] passed=[] running=[]", false)
		var generation int64
		var before string
		if err := r.pool.QueryRow(ctx, `select (settlement->>'generation')::bigint, xmin::text from pull_request_window_checks
			where repo = 'acme/widgets' and number = 7 and head_sha = 'head-7'`).Scan(&generation, &before); err != nil {
			t.Fatal(err)
		}
		if generation != 5 {
			t.Errorf("the copy changed the legacy generation to %d, want the held generation 5", generation)
		}
		if err := r.Pass(ctx); err != nil {
			t.Fatalf("the next pass with the same copied content: %v", err)
		}
		var after string
		if err := r.pool.QueryRow(ctx, `select xmin::text from pull_request_window_checks
			where repo = 'acme/widgets' and number = 7 and head_sha = 'head-7'`).Scan(&after); err != nil {
			t.Fatal(err)
		}
		if after != before {
			t.Errorf("unchanged copied content rewrote the window row: xmin %s became %s", before, after)
		}
	})
}

func TestAHeadTheCopyDoesNotHoldMarksTheWindowsChecksUnread(t *testing.T) {
	t.Parallel()
	for _, enrolled := range []bool{false, true} {
		t.Run(fmt.Sprintf("enrolled=%t", enrolled), func(t *testing.T) {
			t.Parallel()
			r := windowCopyReconcile(t)
			ctx := t.Context()
			// A held revision of another head is not evidence of head-7.
			seedCIRevision(t, ctx, r.pool, ciTestRevision(ciTestHead(7402), 1,
				[]cievidence.CheckRun{windowCopyRun(100, cievidence.RunCompleted, cievidence.ConclusionSuccess, 1)}))
			if enrolled {
				if _, err := RecordCIParity(ctx, r.pool, nil, []CIHead{CIHeadOf("acme/widgets", "head-7")}, ciTestStart); err != nil {
					t.Fatal(err)
				}
			}
			raw := oldWindowChecksRow(t)
			storeOldWindowChecksRow(t, ctx, r.pool, "head-7", raw)
			if err := r.Pass(ctx); err != nil {
				t.Fatalf("the window's pass with no copied revision of its head: %v", err)
			}
			assertWindowCopyRow(t, ctx, r.pool, "head-7", "ci-ok#100=success", "failed=[legacy] passed=[ci-ok] running=[]", true)
			var stored []byte
			if err := r.pool.QueryRow(ctx, `select settlement from pull_request_window_checks
				where repo = 'acme/widgets' and number = 7 and head_sha = 'head-7'`).Scan(&stored); err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(bytes.TrimSpace(stored), bytes.TrimSpace(raw)) {
				t.Errorf("an unread head replaced the prior release's checks row:\n%s\nwant unchanged:\n%s", stored, raw)
			}
		})
	}
}

func oldWindowChecksRow(t *testing.T) []byte {
	t.Helper()
	raw, err := os.ReadFile("testdata/window_checks_previous_release.json")
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func storeOldWindowChecksRow(t *testing.T, ctx context.Context, pool *store.Pool, head string, raw []byte) {
	t.Helper()
	if _, err := pool.Exec(ctx, `insert into pull_request_window_checks
		(repo, number, head_sha, settlement, failed_checks, updated_at)
		values ('acme/widgets', 7, $1, $2, '{legacy}', clock_timestamp() - interval '1 hour')`, head, raw); err != nil {
		t.Fatalf("store a checks row from the previous release: %v", err)
	}
}

// The fixture is the stored view after window_facts_test.go's "a later commit status,
// then an older one" case. Keep its JSON bytes, including null lists and empty identity fields.
func TestAWindowRowWrittenByTheReleaseBeforeDecodes(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	raw := oldWindowChecksRow(t)
	seedApprovedSeven(t, ctx, pool, "h1")
	storeOldWindowChecksRow(t, ctx, pool, "h1", raw)
	if got, want := windowCurrentChecks(t, ctx, pool), "checks=h1 failed=[legacy] passed=[ci-ok] running=[] unread=false"; got != want {
		t.Errorf("the prior release's checks decode as %s, want %s", got, want)
	}
	var view cistore.Summary
	if err := json.Unmarshal(raw, &view); err != nil {
		t.Fatalf("decode the prior release's view: %v", err)
	}
	encoded, err := json.Marshal(view)
	if err != nil {
		t.Fatal(err)
	}
	var same bool
	if err := pool.QueryRow(ctx, `select $1::jsonb = $2::jsonb`, raw, encoded).Scan(&same); err != nil {
		t.Fatal(err)
	}
	if !same {
		t.Errorf("the checks type changed the prior release's JSON fields:\n%s\nwant:\n%s", encoded, raw)
	}
}

func TestTheCIRecordsAnswerKeepsEachFieldFromTheCopy(t *testing.T) {
	t.Parallel()
	r := windowCopyReconcile(t)
	ctx := t.Context()
	head := cievidence.Head{Owner: "acme", Repo: "widgets", SHA: "head-7"}
	first := windowCopyRun(701, cievidence.RunCompleted, cievidence.ConclusionFailure, 1)
	second := windowCopyRun(702, cievidence.RunInProgress, "", 2)
	second.AppID, second.AppSlug, second.CheckSuiteID, second.WorkflowEvent = 222, "other-ci", 9902, "push"
	older := ciTestStatus(801, cievidence.StateSuccess, ciTestStart)
	newer := ciTestStatus(802, cievidence.StatePending, ciTestStart.Add(time.Minute))
	seedCIRevision(t, ctx, r.pool, ciTestRevision(head, 1, []cievidence.CheckRun{first}, older))
	rev := ciTestRevision(head, 2, []cievidence.CheckRun{first, second}, newer)
	rev.Settled = false
	seedCIRevision(t, ctx, r.pool, rev)

	state, present, err := r.ci.Head(ctx, "acme", "widgets", "7", head.SHA)
	if err != nil || !present {
		t.Fatalf("CIRecords.Head = present %t, %v; want intake's copied head", present, err)
	}
	// Assert every run field this base's CIRecords answer exposes. The fixture also
	// holds suite, workflow, output and creator fields for the copy-backed answer.
	for _, run := range []cievidence.CheckRun{first, second} {
		found := false
		for _, got := range state.Checks {
			if int64(got.CheckRunID) != run.ID {
				continue
			}
			found = true
			observed := run.CompletedAt
			if observed.IsZero() {
				observed = run.StartedAt
			}
			if got.Name != run.Name || got.AppID != strconv.FormatInt(run.AppID, 10) || got.URL != run.URL ||
				got.Status != string(run.Status) || got.Conclusion != string(run.Conclusion) || got.ObservedAt != observed.Format(time.RFC3339) {
				t.Errorf("CIRecords lost fields of run %d: got %+v, want %+v", run.ID, got, run)
			}
		}
		if !found {
			t.Errorf("CIRecords lost candidate run %d of %q from intake's copy", run.ID, run.Name)
		}
	}
	got, present := state.Statuses[newer.Context]
	if !present || got.Context != newer.Context || got.State != string(newer.State) || got.CreatedAt != newer.CreatedAt.Format(time.RFC3339) ||
		got.URL != newer.TargetURL || got.Description != newer.Description {
		t.Errorf("CIRecords status = %+v, present %t; want the newest pending status from intake's copy: %+v", got, present, newer)
	}
}
