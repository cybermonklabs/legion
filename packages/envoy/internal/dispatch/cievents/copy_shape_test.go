package cievents

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// projectCopy is the copy the listener stores of a CI delivery of event whose body is body.
var projectCopy = func(_ string, body []byte) (string, error) { return string(body), nil }

// copyReads names, for each kind the intake applies, the members of its body the intake reads.
var copyReads = map[string][]string{
	contracts.GithubCheckRun: {"action", "repository.id", "repository.full_name", "check_run.id", "check_run.head_sha",
		"check_run.name", "check_run.status", "check_run.conclusion", "check_run.started_at", "check_run.completed_at",
		"check_run.html_url", "check_run.app", "check_run.app.id", "check_run.app.slug", "check_run.check_suite",
		"check_run.check_suite.id", "check_run.check_suite.created_at", "check_run.output", "check_run.output.title",
		"check_run.output.summary"},
	contracts.GithubCheckSuite: {"action", "repository.id", "repository.full_name", "check_suite.id", "check_suite.head_sha",
		"check_suite.created_at", "check_suite.updated_at", "check_suite.status", "check_suite.conclusion",
		"check_suite.head_branch", "check_suite.latest_check_runs_count", "check_suite.app", "check_suite.app.id",
		"check_suite.app.slug", "check_suite.pull_requests"},
	contracts.GithubWorkflowJob: {"action", "repository", "repository.full_name", "workflow_job", "workflow_job.id",
		"workflow_job.run_id", "workflow_job.run_attempt", "workflow_job.head_sha", "workflow_job.status",
		"workflow_job.conclusion", "workflow_job.started_at", "workflow_job.completed_at"},
	contracts.GithubWorkflowRun: {"action", "repository", "repository.full_name", "repository.default_branch", "workflow_run",
		"workflow_run.id", "workflow_run.run_attempt", "workflow_run.head_sha", "workflow_run.check_suite_id",
		"workflow_run.path", "workflow_run.event", "workflow_run.status", "workflow_run.conclusion",
		"workflow_run.head_branch", "workflow_run.run_started_at", "workflow_run.updated_at"},
	contracts.GithubStatusKind: {"id", "sha", "context", "state", "created_at", "target_url", "description", "repository",
		"repository.id", "repository.full_name", "repository.name", "repository.owner", "repository.owner.login"},
}

// copyTimes are the members a kind's newer delivery is told by, which a body made from another
// moves a second on, so the intake applies it onto the row the first one wrote.
var copyTimes = map[string]string{
	contracts.GithubCheckSuite:  "check_suite.updated_at",
	contracts.GithubWorkflowRun: "workflow_run.updated_at",
}

// The record's columns of the database's clock, which differ between two databases however equal
// their writes, and the parked payload, which is the copy or the body as stored.
var recordClockColumns = map[string][]string{
	"applied_deliveries":   {"applied_at"},
	"ci_event_parked":      {"parked_at", "not_before", "payload", "error"},
	"ci_event_held":        {"held_at"},
	"ci_event_gaps":        {"detected_at"},
	"ci_event_projections": {"applied_at"},
	"ci_lane_head_holds":   {"held_at"},
	"ci_event_positions":   {"last_commit_at"},
}

// Each delivery of cybermonklabs/legion's and GitHub's CI bodies, and each body made from one by
// deleting, nulling or retyping a member the intake reads, applied onto the record the body left,
// writes the same record when its copy holds the fields the listener keeps (githubbody.ProjectCICopy)
// as when it holds the whole body, as the listener stored before: every row of every CI table and
// of applied_deliveries, but for the database's clock and the parked payload. Each message comes
// with its receipt, built from the whole body, as the listener publishes them. Each row logs a
// digest of both records, and each body the copy's whole record, so a run of the whole bodies on
// another build compares with it. Mutant: the copy of a member named null written as absent, which
// the rows of a nulled member fail.
func TestACopyWritesTheRecordItsWholeBodyWrites(t *testing.T) {
	t.Parallel()
	for _, fixture := range []struct{ event, name string }{
		{contracts.GithubCheckRun, "legion-check_run-completed"},
		{contracts.GithubCheckRun, "legion-check_run-completed-output"},
		{contracts.GithubCheckRun, "check_run-created"},
		{contracts.GithubCheckSuite, "legion-check_suite-completed"},
		{contracts.GithubCheckSuite, "check_suite-requested"},
		{contracts.GithubWorkflowJob, "legion-workflow_job-completed"},
		{contracts.GithubWorkflowJob, "workflow_job-queued"},
		{contracts.GithubWorkflowRun, "legion-workflow_run-completed"},
		{contracts.GithubWorkflowRun, "workflow_run-requested"},
		{contracts.GithubStatusKind, "legion-status-failure"},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			t.Parallel()
			raw, err := os.ReadFile(filepath.Join("..", "..", "..", "scripts", "fixtures", "github", "recorded", fixture.name+".json"))
			if err != nil {
				t.Fatal(err)
			}
			var compact bytes.Buffer
			if err := json.Compact(&compact, raw); err != nil {
				t.Fatal(err)
			}
			base := compact.Bytes()
			wholePool, _ := testPool(t)
			copiedPool, _ := testPool(t)
			dump := recordDump(t, wholePool)
			var seq uint64
			applied, cases := 0, 0
			apply := func(label string, bodies ...[]byte) {
				t.Helper()
				var wholeRaws, copiedRaws []Raw
				for _, body := range bodies {
					seq++
					delivery := fmt.Sprintf("%s-%d", fixture.name, seq)
					wholeRaws = append(wholeRaws, copyMessages(t, fixture.event, body, nil, delivery, seq)...)
					copiedRaws = append(copiedRaws, copyMessages(t, fixture.event, body, projectCopy, delivery, seq)...)
				}
				if len(wholeRaws) == 0 {
					return
				}
				cases++
				for i, result := range applyCommitted(t, wholePool, Default(), wholeRaws...) {
					if result.Err == nil && result.Parked == "" && result.Refused == "" && strings.HasPrefix(wholeRaws[i].Subject, cievidence.CopiesSubjectPrefix) {
						applied++
					}
				}
				applyCommitted(t, copiedPool, Default(), copiedRaws...)
				whole, copied := dump(wholePool), dump(copiedPool)
				t.Logf("RECORD fixture=%s case=%d label=%q whole=%s copy=%s", fixture.name, cases, label, digest(whole), digest(copied))
				if whole != copied {
					t.Fatalf("%s: the copy wrote a record other than the whole body's:\n%s", label, recordDiff(whole, copied))
				}
			}
			apply("as recorded", base)
			for n, path := range copyReads[fixture.event] {
				for _, variant := range []struct {
					name  string
					value any
				}{{"deleted", deleted}, {"null", nil}, {"a string", "x"}, {"an object", map[string]any{"k": 1}}} {
					edited := editedBody(t, base, path, variant.value, fixture.event, n)
					if edited == nil {
						continue
					}
					apply(path+" "+variant.name, base, edited)
				}
			}
			if applied < cases {
				t.Errorf("only %d of the %d rows applied a copy", applied, cases)
			}
			t.Logf("RECORDDUMP fixture=%s %s", fixture.name, dump(copiedPool))
			var parked string
			if err := wholePool.QueryRow(t.Context(), `select coalesce(jsonb_agg((to_jsonb(p) - array['parked_at','not_before','payload']) order by (to_jsonb(p) - array['parked_at','not_before','payload'])::text), '[]')::text from ci_event_parked p`).Scan(&parked); err != nil {
				t.Fatal(err)
			}
			t.Logf("PARKEDFINAL fixture=%s %s", fixture.name, parked)
		})
	}
}

// deleted stands for a member a body made from another leaves out.
var deleted = &struct{}{}

// editedBody is base with the member at path set to value (deleted: removed), and the kind's time
// (copyTimes) moved n+1 seconds on where path is not it; nil where base holds no object at path's
// parent.
func editedBody(t *testing.T, base []byte, path string, value any, event string, n int) []byte {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(base))
	dec.UseNumber()
	var body map[string]any
	if err := dec.Decode(&body); err != nil {
		t.Fatal(err)
	}
	set := func(path string, change func(parent map[string]any, key string)) bool {
		keys := strings.Split(path, ".")
		parent := body
		for _, key := range keys[:len(keys)-1] {
			next, ok := parent[key].(map[string]any)
			if !ok {
				return false
			}
			parent = next
		}
		change(parent, keys[len(keys)-1])
		return true
	}
	if !set(path, func(parent map[string]any, key string) {
		if value == deleted {
			delete(parent, key)
			return
		}
		parent[key] = value
	}) {
		return nil
	}
	if at, ok := copyTimes[event]; ok && at != path {
		set(at, func(parent map[string]any, key string) {
			if text, ok := parent[key].(string); ok {
				if moved, err := time.Parse(time.RFC3339, text); err == nil {
					parent[key] = moved.Add(time.Duration(n+1) * time.Second).Format(time.RFC3339)
				}
			}
		})
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}

const (
	copyStreamEpoch    int64 = 1_797_000_000_000_101
	receiptStreamEpoch int64 = 1_797_000_000_000_202
)

// copyMessages are the receipt and the copy the listener stores of a delivery of event with body,
// at stream sequence seq of each dedicated stream: the copy holds project's fields of the body, or
// the whole body where project is nil. A body of which the listener stores no copy has none.
func copyMessages(t *testing.T, event string, body []byte, project func(string, []byte) (string, error), delivery string, seq uint64) []Raw {
	t.Helper()
	var decoded map[string]any
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatal(err)
	}
	input := contracts.GithubEnvelopeInput{Event: event, Delivery: delivery, Body: decoded, EventID: "event-" + delivery, TraceID: "trace-" + delivery}
	item, ok := contracts.GithubCICopy(input, body)
	if !ok {
		return nil
	}
	if project != nil {
		fields, err := project(event, body)
		if err != nil {
			t.Fatal(err)
		}
		item.Payload = fields
	}
	item.Topic = contracts.GitHubCICopyReferenceStreamSubject(item.Topic)
	copied := envelopeRaw(t, item, copyStreamEpoch, seq)
	copied.Stream = cievidence.CopiesStream
	receipt, err := contracts.GitHubCIReceiptForCopy(input, seq, copyStreamEpoch)
	if err != nil {
		return []Raw{copied}
	}
	dispatchReceipt := envelopeRaw(t, contracts.GitHubCIReceiptForDispatch(item, receipt), receiptStreamEpoch, seq)
	dispatchReceipt.Stream = cievidence.ReceiptsStream
	return []Raw{dispatchReceipt, copied}
}

// recordDump answers a reader of pool's CI record: each CI table's and applied_deliveries' rows as
// JSON, in a stable order, without recordClockColumns.
func recordDump(t *testing.T, pool *store.Pool) func(*store.Pool) string {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select table_name from information_schema.tables
		where table_schema = current_schema() and table_type = 'BASE TABLE'
			and (table_name like 'ci\_%' or table_name = 'applied_deliveries') order by table_name`)
	if err != nil {
		t.Fatal(err)
	}
	var parts []string
	for rows.Next() {
		var table string
		if err := rows.Scan(&table); err != nil {
			t.Fatal(err)
		}
		strip := "'{}'::text[]"
		if columns := recordClockColumns[table]; len(columns) > 0 {
			strip = "array['" + strings.Join(columns, "','") + "']"
		}
		parts = append(parts, fmt.Sprintf(`'%s', (select coalesce(jsonb_agg(r order by r::text), '[]') from (select to_jsonb(t) - %s as r from %s t) s)`, table, strip, table))
	}
	if err := rows.Err(); err != nil || len(parts) < 5 {
		t.Fatalf("read the CI tables: %d, %v", len(parts), err)
	}
	query := "select jsonb_build_object(" + strings.Join(parts, ", ") + ")::text"
	return func(pool *store.Pool) string {
		t.Helper()
		var dump string
		if err := pool.QueryRow(t.Context(), query).Scan(&dump); err != nil {
			t.Fatal(err)
		}
		return dump
	}
}

func digest(dump string) string {
	sum := sha256.Sum256([]byte(dump))
	return hex.EncodeToString(sum[:8])
}

// recordDiff names each table whose rows differ between two dumps, with both sets of rows.
func recordDiff(want, got string) string {
	var a, b map[string]json.RawMessage
	if json.Unmarshal([]byte(want), &a) != nil || json.Unmarshal([]byte(got), &b) != nil {
		return "whole: " + want + "\ncopy: " + got
	}
	var out strings.Builder
	for table, rows := range a {
		if !bytes.Equal(rows, b[table]) {
			fmt.Fprintf(&out, "%s\n  whole: %s\n  copy:  %s\n", table, rows, b[table])
		}
	}
	return out.String()
}
