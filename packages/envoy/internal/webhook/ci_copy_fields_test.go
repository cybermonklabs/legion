package webhook

import (
	"bytes"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
)

// ciCopyReads names, for each event GitHub's lane copies, every member of the event's body that
// Dispatch's copy intake (packages/envoy/internal/dispatch/cievents) reads, and the follower relay
// routes a copy by (repository.full_name, or repository.owner.login and repository.name where the
// body names no full name: cmd/listener's ciFrameRepository): a JSON path from the body's top, with
// [] for each item of an array. The intake reads a check suite's pull requests only for whether
// there is one. It applies no merge_group or pull_request copy (cievents.ciCopyKind), and a receipt
// names the copy of each, so their copies keep the action and the repository alone. The action, or
// a status's state, is the copy subject's last token, which the intake reads again when it replays
// a parked copy (cievents.copyToken). The list is written out, not read from githubbody's shapes,
// so a member left out of a shape fails TestTheStoredCICopyHoldsTheFieldsDispatchReads.
var ciCopyReads = map[string][]string{
	"check_run": {"action", "repository.id", "repository.full_name", "repository.name", "repository.owner.login",
		"check_run.id", "check_run.head_sha", "check_run.name", "check_run.status", "check_run.conclusion",
		"check_run.started_at", "check_run.completed_at", "check_run.html_url", "check_run.app.id", "check_run.app.slug",
		"check_run.check_suite.id", "check_run.check_suite.created_at", "check_run.output.title", "check_run.output.summary"},
	"check_suite": {"action", "repository.id", "repository.full_name", "repository.name", "repository.owner.login",
		"check_suite.id", "check_suite.head_sha", "check_suite.created_at", "check_suite.updated_at", "check_suite.status",
		"check_suite.conclusion", "check_suite.head_branch", "check_suite.latest_check_runs_count", "check_suite.app.id",
		"check_suite.app.slug", "check_suite.pull_requests[]"},
	"workflow_job": {"action", "repository.full_name", "repository.name", "repository.owner.login", "workflow_job.id",
		"workflow_job.run_id", "workflow_job.run_attempt", "workflow_job.head_sha", "workflow_job.status",
		"workflow_job.conclusion", "workflow_job.started_at", "workflow_job.completed_at"},
	"workflow_run": {"action", "repository.full_name", "repository.default_branch", "repository.name",
		"repository.owner.login", "workflow_run.id", "workflow_run.run_attempt", "workflow_run.head_sha",
		"workflow_run.check_suite_id", "workflow_run.path", "workflow_run.event", "workflow_run.status",
		"workflow_run.conclusion", "workflow_run.head_branch", "workflow_run.run_started_at", "workflow_run.updated_at"},
	"status": {"id", "sha", "context", "state", "created_at", "target_url", "description", "repository.id",
		"repository.full_name", "repository.name", "repository.owner.login"},
	"merge_group":  {"action", "repository.full_name", "repository.name", "repository.owner.login"},
	"pull_request": {"action", "repository.full_name", "repository.name", "repository.owner.login"},
}

// The output members whose text a copy cuts, and the items the intake counts but does not read.
var (
	ciCopyCutText = []string{"check_run.output.title", "check_run.output.summary"}
	ciCopyCounted = []string{"check_suite.pull_requests[]"}
)

// outputRunes is cievidence.OutputRunes, written out for the same reason as ciCopyReads.
const outputRunes = 2000

// legionCIDeliveries are cybermonklabs/legion's CI objects as GitHub sends them in a webhook body,
// one of each event GitHub's lane copies (scripts/fixtures/github/recorded/SOURCES.md).
func legionCIDeliveries(t *testing.T) []ciCopyDelivery {
	t.Helper()
	var rows []ciCopyDelivery
	for _, row := range []struct{ event, name string }{
		{"check_run", "check_run-completed"},
		{"check_run", "check_run-completed-output"},
		{"check_suite", "check_suite-completed"},
		{"workflow_job", "workflow_job-completed"},
		{"workflow_run", "workflow_run-completed"},
		{"status", "status-failure"},
		{"merge_group", "merge_group-checks_requested"},
		{"pull_request", "pull_request-enqueued"},
	} {
		body := githubFixtureBody(t, "recorded/legion-"+row.name+".json")
		rows = append(rows, ciCopyDelivery{name: "legion " + row.name, event: row.event, body: body, copy: "copied"})
	}
	return rows
}

// TestTheStoredCICopyHoldsTheFieldsDispatchReads stores a delivery of each CI event GitHub's lane
// copies, from cybermonklabs/legion's objects and GitHub's examples. The copy holds no member that
// Dispatch's intake does not read (ciCopyReads), and each that it reads as the body holds it: a
// check run's output text cut to its first 2,000 characters but U+0000, all the intake keeps of
// it, and a check suite's pull requests as empty objects, as many as the body lists. The receipt
// pair is the one the whole body gives.
func TestTheStoredCICopyHoldsTheFieldsDispatchReads(t *testing.T) {
	t.Parallel()
	rows := legionCIDeliveries(t)
	for _, row := range ciCopyDeliveries(t) {
		if row.copy != "" {
			rows = append(rows, row)
		}
	}
	long := bodyVariant(t, githubFixtureBody(t, "recorded/legion-check_run-completed-output.json"), func(body map[string]any) {
		output := body["check_run"].(map[string]any)["output"].(map[string]any)
		output["title"] = strings.Repeat("\x00", 3) + strings.Repeat("é", outputRunes+5)
		output["summary"] = strings.Repeat("ab\x00", outputRunes)
	})
	rows = append(rows, ciCopyDelivery{name: "a check run with an output longer than Dispatch keeps", event: "check_run", body: long, copy: "copied"})
	kinds := map[string]bool{}
	for _, row := range rows {
		kinds[row.event] = true
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			reads, ok := ciCopyReads[row.event]
			if !ok {
				t.Fatalf("no members are listed for %s copies", row.event)
			}
			var epoch int64
			rig := newCILaneRig(t, smallStream, WithCICopies(true, func() int64 { return epoch }, copyEpochRead(&epoch)))
			epoch = addCopyStream(t, rig.js, 12*time.Hour)
			delivery := uuid.NewString()
			if rec := rig.postFrom(t, row.event, delivery, row.body, "integration", ciCopyStatusApp); rec.Code != http.StatusOK {
				t.Fatalf("post: HTTP %d: %s", rec.Code, rec.Body.String())
			}
			copies := rig.streamMessages(t, "ENVOY_CI_COPIES")
			if len(copies) != 1 {
				t.Fatalf("the copy stream holds %d messages, want 1", len(copies))
			}
			stored := envelopeOf(t, copies[0]).Payload
			whole, kept := decodeNumbers(t, row.body), decodeNumbers(t, []byte(stored))
			for path := range leafPaths(kept, "") {
				if !readUnder(reads, path) {
					t.Errorf("the copy holds %s, which Dispatch does not read", path)
				}
			}
			for _, path := range reads {
				want, got := valuesAt(whole, path), valuesAt(kept, path)
				if len(got) != len(want) {
					t.Errorf("the copy holds %d values at %s, the body %d", len(got), path, len(want))
					continue
				}
				for i := range want {
					if !keptAs(path, want[i], got[i]) {
						t.Errorf("the copy holds %s as %#v, the body as %#v", path, got[i], want[i])
					}
				}
			}
			if len(stored) > len(row.body) {
				t.Errorf("the copy is %d bytes, the body %d", len(stored), len(row.body))
			}
			var body map[string]any
			if err := json.Unmarshal(row.body, &body); err != nil {
				t.Fatal(err)
			}
			want, err := contracts.GitHubCIAcceptedCopy(contracts.GithubEnvelopeInput{Event: row.event, Delivery: delivery, Body: body}, copies[0].Sequence, epoch)
			if err != nil {
				t.Fatal(err)
			}
			receipts := rig.streamMessages(t, "ENVOY_CI_RECEIPTS")
			if len(receipts) != 2 || envelopeOf(t, receipts[1]).Payload != want.Payload {
				t.Fatalf("the receipts stream holds %d messages, want the receipt pair, the second the whole body's receipt %s", len(receipts), want.Payload)
			}
		})
	}
	for event := range ciCopyReads {
		if !kinds[event] {
			t.Errorf("no delivery of %s is stored", event)
		}
	}
}

// decodeNumbers decodes JSON with each number as GitHub sent it, so that an id that became a
// string, or a number re-encoded, compares unequal.
func decodeNumbers(t *testing.T, raw []byte) any {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
	return v
}

// leafPaths is each path of v below prefix that holds no member: a scalar, null, or an empty
// object or array.
func leafPaths(v any, prefix string) map[string]bool {
	paths := map[string]bool{}
	var walk func(v any, path string)
	walk = func(v any, path string) {
		switch v := v.(type) {
		case map[string]any:
			if len(v) == 0 {
				paths[path] = true
			}
			for key, item := range v {
				walk(item, strings.TrimPrefix(path+"."+key, "."))
			}
		case []any:
			if len(v) == 0 {
				paths[path] = true
			}
			for _, item := range v {
				walk(item, path+"[]")
			}
		default:
			paths[path] = true
		}
	}
	walk(v, prefix)
	return paths
}

// readUnder reports whether path is a read member, or a member that holds one.
func readUnder(reads []string, path string) bool {
	for _, read := range reads {
		if read == path || strings.HasPrefix(read, path+".") || strings.HasPrefix(read, path+"[]") {
			return true
		}
	}
	return false
}

// valuesAt is every value at path in v, each item's where the path names an array's.
func valuesAt(v any, path string) []any {
	values := []any{v}
	for _, step := range strings.Split(strings.ReplaceAll(path, "[]", ".[]"), ".") {
		var next []any
		for _, value := range values {
			if step == "[]" {
				items, _ := value.([]any)
				next = append(next, items...)
				continue
			}
			if object, ok := value.(map[string]any); ok {
				if member, ok := object[step]; ok {
					next = append(next, member)
				}
			}
		}
		values = next
	}
	return values
}

// keptAs reports whether got is how a copy keeps want, the body's value at path.
func keptAs(path string, want, got any) bool {
	if slices.Contains(ciCopyCounted, path) {
		object, isObject := want.(map[string]any)
		kept, keptObject := got.(map[string]any)
		if isObject && object != nil {
			return keptObject && len(kept) == 0
		}
	}
	if text, ok := want.(string); ok && slices.Contains(ciCopyCutText, path) {
		want = cutText(text)
	}
	return jsonEqual(want, got)
}

// cutText is text's shortest head that holds outputRunes characters other than U+0000.
func cutText(text string) string {
	kept := 0
	for i, r := range text {
		if kept == outputRunes {
			return text[:i]
		}
		if r != 0 {
			kept++
		}
	}
	return text
}

func jsonEqual(a, b any) bool {
	x, errA := json.Marshal(a)
	y, errB := json.Marshal(b)
	return errA == nil && errB == nil && bytes.Equal(x, y)
}

// A workflow job delivered without its status is answered as one with it: HTTP 200, one copy, and
// the receipt pair the whole body gives. The listener checks no member Dispatch reads, as when it stored
// the whole body; the copy lacks the status as the body does, and Dispatch parks it.
func TestAWorkflowJobWithoutItsStatusIsAnsweredAsOneWithIt(t *testing.T) {
	t.Parallel()
	recorded := githubFixtureBody(t, "recorded/workflow_job-waiting.json")
	unstated := bodyVariant(t, recorded, func(body map[string]any) {
		delete(body["workflow_job"].(map[string]any), "status")
	})
	for name, raw := range map[string][]byte{"with its status": recorded, "without its status": unstated} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var epoch int64
			rig := newCILaneRig(t, smallStream, WithCICopies(true, func() int64 { return epoch }, copyEpochRead(&epoch)))
			epoch = addCopyStream(t, rig.js, 12*time.Hour)
			delivery := uuid.NewString()
			if rec := rig.postFrom(t, "workflow_job", delivery, raw, "integration", ciCopyStatusApp); rec.Code != http.StatusOK {
				t.Fatalf("post: HTTP %d: %s, want 200", rec.Code, rec.Body.String())
			}
			copies := rig.streamMessages(t, "ENVOY_CI_COPIES")
			if len(copies) != 1 {
				t.Fatalf("the copy stream holds %d messages, want 1", len(copies))
			}
			whole, kept := decodeNumbers(t, raw), decodeNumbers(t, []byte(envelopeOf(t, copies[0]).Payload))
			if want, got := valuesAt(whole, "workflow_job.status"), valuesAt(kept, "workflow_job.status"); len(got) != len(want) {
				t.Errorf("the copy holds %d statuses, the body %d", len(got), len(want))
			}
			var body map[string]any
			if err := json.Unmarshal(raw, &body); err != nil {
				t.Fatal(err)
			}
			want, err := contracts.GitHubCIAcceptedCopy(contracts.GithubEnvelopeInput{Event: "workflow_job", Delivery: delivery, Body: body}, copies[0].Sequence, epoch)
			if err != nil {
				t.Fatal(err)
			}
			if receipts := rig.streamMessages(t, "ENVOY_CI_RECEIPTS"); len(receipts) != 2 || envelopeOf(t, receipts[1]).Payload != want.Payload {
				t.Fatalf("the receipts stream holds %d messages, want the receipt pair, the second the whole body's receipt %s", len(receipts), want.Payload)
			}
		})
	}
}
