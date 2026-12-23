package cievents

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The one App, repository and stream every test's messages name. testEpoch is a stream's created
// time in microseconds, as the intake reads it (bus.StreamEpoch), from a time with nanosecond digits.
const (
	testApp     = 15368
	testAppSlug = "github-actions"
	testRepo    = "octo-org/octo-repo"
	testRepoID  = 1296269
)

var (
	testCreated = time.Date(2026, 12, 19, 1, 2, 3, 456789123, time.UTC)
	testEpoch   = testCreated.UnixMicro()
	testStart   = time.Date(2026, 12, 19, 2, 0, 0, 0, time.UTC)
)

// testPool is the pool of a database of the test's own, carrying every migration (storetest.Open),
// with the test's context, on a lane activated long before any GitHub time a test writes
// (activatedLongAgo): a test of the record's other rules reads its facts as made after the
// activation. It skips the test where DISPATCH_TEST_DATABASE_URL is unset. The lane's own tests
// start from bareTestPool.
func testPool(t *testing.T) (*store.Pool, context.Context) {
	t.Helper()
	pool, ctx := bareTestPool(t)
	activatedLongAgo(t, pool)
	return pool, ctx
}

// bareTestPool is testPool with no lane control applied: the record reads no head whole.
func bareTestPool(t *testing.T) (*store.Pool, context.Context) {
	t.Helper()
	return storetest.Open(t).Pool, t.Context()
}

// laneActivatedAt is the time of the activation activatedLongAgo records: before every GitHub time
// the tests write.
var laneActivatedAt = time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)

// activatedLongAgo records an activation of the lane, generation 1, at laneActivatedAt, as the
// intake writes one (LaneControlHandler) but for its time, which a test cannot set through the
// handler.
func activatedLongAgo(t *testing.T, pool *store.Pool) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `insert into ci_lane_controls (generation, op, id, digest, recorded_at, stream_epoch, stream_seq, delivery, control)
		values (1, 'activate', 'test-long-ago', 'test', $1, $2, 0, 'lane-control:1:test-long-ago', '{}')`, laneActivatedAt, testEpoch); err != nil {
		t.Fatalf("record the lane's activation: %v", err)
	}
}

// testRun names the check run of one test: its id, its suite and its head.
type testRun struct {
	id, suite int64
	sha       string
	repo      string
}

func newTestRun(id int64) testRun {
	return testRun{id: id, suite: id + 500000, sha: fmt.Sprintf("%040x", id), repo: testRepo}
}

// recorded is the recorded check_run delivery of action (scripts/fixtures/github/recorded), rewritten
// to run's id, suite, head and repository and to the test's one App, then changed by edit, which
// takes the body and its check_run member.
func recorded(t *testing.T, action string, run testRun, edit func(body, checkRun map[string]any)) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "scripts", "fixtures", "github", "recorded", "check_run-"+action+".json"))
	if err != nil {
		t.Fatalf("read the recorded check_run %s: %v", action, err)
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	body := map[string]any{}
	if err := decoder.Decode(&body); err != nil {
		t.Fatalf("decode the recorded check_run %s: %v", action, err)
	}
	checkRun := body["check_run"].(map[string]any)
	app := map[string]any{"id": testApp, "slug": testAppSlug, "name": "GitHub Actions"}
	checkRun["id"] = run.id
	checkRun["head_sha"] = run.sha
	checkRun["app"] = app
	checkRun["html_url"] = fmt.Sprintf("https://github.com/%s/actions/runs/1/job/%d", run.repo, run.id)
	suite := checkRun["check_suite"].(map[string]any)
	suite["id"] = run.suite
	suite["head_sha"] = run.sha
	suite["app"] = app
	repository := body["repository"].(map[string]any)
	owner, name, _ := strings.Cut(run.repo, "/")
	repository["id"] = testRepoID
	repository["full_name"] = run.repo
	repository["name"] = name
	if login, ok := repository["owner"].(map[string]any); ok {
		login["login"] = owner
	}
	if edit != nil {
		edit(body, checkRun)
	}
	out, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// restAnswer is GitHub's REST answer for the run a delivery body names: its check_run member.
func restAnswer(t *testing.T, body []byte) json.RawMessage {
	t.Helper()
	var delivery struct {
		CheckRun json.RawMessage `json:"check_run"`
	}
	if err := json.Unmarshal(body, &delivery); err != nil {
		t.Fatal(err)
	}
	return delivery.CheckRun
}

// at is the publish time of the stream's message seq, one second a sequence after testStart.
func at(seq uint64) time.Time { return testStart.Add(time.Duration(seq) * time.Second) }

// delivery is the GitHub-lane copy of the check_run delivery body (deliveryOf).
func delivery(t *testing.T, body []byte, seq uint64) Message {
	t.Helper()
	return deliveryOf(t, contracts.GithubCheckRun, body, seq)
}

// deliveryOf is the GitHub-lane copy of body, a delivery of event, as the listener publishes it and
// the intake reads it: GitHub's body whole under the delivery's GUID, on its copy subject
// (copyTopic), at (testEpoch, seq), published at(seq), its claim the delivery's GUID.
func deliveryOf(t *testing.T, event string, body []byte, seq uint64) Message {
	t.Helper()
	decoded := map[string]any{}
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatal(err)
	}
	guid := fmt.Sprintf("delivery-%d", seq)
	envelope := contracts.GithubCIEnvelope(contracts.GithubEnvelopeInput{Event: event, Delivery: guid, Body: decoded}, body)
	envelope.Topic = copyTopic(t, event, decoded, body)
	return Message{
		Subject: envelope.Topic, Kind: event, StreamEpoch: testEpoch, StreamSeq: seq,
		PublishedAt: at(seq), ID: guid, Envelope: envelope,
	}
}

// copyTopic is the copy subject of the delivery of event decoded, whose bytes are body: its
// repository's owner and name, and its action.
func copyTopic(t *testing.T, event string, decoded map[string]any, body []byte) string {
	t.Helper()
	repository, _ := decoded["repository"].(map[string]any)
	fullName, _ := repository["full_name"].(string)
	owner, repo, ok := strings.Cut(fullName, "/")
	if !ok {
		t.Fatalf("the delivery names no repository: %s", body)
	}
	return contracts.GithubCICopySubject(owner, repo, event, copyToken(event, body))
}

// repairOf is the CI-lane message of a repair answer built from in (contracts.GithubCIRepairEnvelope)
// at (testEpoch, seq), published at(seq), and read back through its payload's JSON as the intake
// reads it (contracts.DecodeCIRepair).
func repairOf(t *testing.T, in contracts.RepairInput, seq uint64) Message {
	t.Helper()
	envelope := contracts.GithubCIRepairEnvelope(in)
	read, err := contracts.DecodeCIRepair([]byte(envelope.Payload))
	if err != nil {
		t.Fatalf("decode the repair payload %s: %v", envelope.Payload, err)
	}
	return Message{
		Subject: envelope.Topic, Kind: read.Kind, StreamEpoch: testEpoch, StreamSeq: seq,
		PublishedAt: at(seq), ID: envelope.SourceEventID, Envelope: envelope, Repair: &read,
	}
}

// readAnswer is the repair answer GitHub's body gives of run, read at readAt with the stream's last
// sequence boundary of testEpoch when the read began.
func readAnswer(run testRun, body json.RawMessage, boundary uint64, readAt time.Time) contracts.RepairInput {
	return contracts.RepairInput{
		Kind: contracts.GithubCheckRun, Repo: run.repo, ObjectID: run.id, Need: "4", HeadSHA: run.sha,
		Reason: contracts.RepairUnresolved, Boundary: boundary, BoundaryEpoch: testEpoch, ReadAt: readAt,
		Status: 200, Phase: contracts.RepairPhaseObject, Body: body,
	}
}

// storedRun is every column of a ci_check_runs row; a stub's null state reads empty.
type storedRun struct {
	CheckRunID, RepositoryID            int64
	Repo, HeadSHA, Name                 string
	AppID                               int64
	AppSlug                             string
	CheckSuiteID                        int64
	Status, Conclusion                  string
	StartedAt, CompletedAt              *time.Time
	HTMLURL, OutputTitle, OutputSummary string
	Unresolved                          bool
	UnresolvedAt                        *time.Time
	BodyOmitted, Gone                   bool
	FirstStoredAt                       time.Time
	FirstDeliveryAt, LastDeliveryAt     *time.Time
	LastMessageAt                       time.Time
	ReadAt                              *time.Time
	ReadStatus                          *int32
	ReadPhase                           *string
	ReadBoundary, ReadBoundaryEpoch     *int64
	ReadBoundaryAt                      *time.Time
	StreamSeq, StreamEpoch              int64
	Delivery                            string
	Stub                                bool
	ListedAttempt                       *int16
	SuiteCreatedAt                      *time.Time
}

// stored is run id's row, and whether the record holds one.
func stored(t *testing.T, pool *store.Pool, id int64) (storedRun, bool) {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select `+runSelect+` from ci_check_runs where check_run_id = $1`, id)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return storedRun{}, false
	}
	var r storedRun
	if err := rows.Scan(&r.CheckRunID, &r.RepositoryID, &r.Repo, &r.HeadSHA, &r.Name, &r.AppID, &r.AppSlug,
		&r.CheckSuiteID, &r.Status, &r.Conclusion, &r.StartedAt, &r.CompletedAt, &r.HTMLURL, &r.OutputTitle,
		&r.OutputSummary, &r.Unresolved, &r.UnresolvedAt, &r.BodyOmitted, &r.Gone, &r.FirstStoredAt,
		&r.FirstDeliveryAt, &r.LastDeliveryAt, &r.LastMessageAt, &r.ReadAt, &r.ReadStatus, &r.ReadPhase,
		&r.ReadBoundary, &r.ReadBoundaryEpoch, &r.ReadBoundaryAt, &r.StreamSeq, &r.StreamEpoch, &r.Delivery,
		&r.Stub, &r.ListedAttempt, &r.SuiteCreatedAt); err != nil {
		t.Fatal(err)
	}
	return r, true
}

// markerOf is the marker envelope of the check_run delivery body (markerOfKind).
func markerOf(t *testing.T, body []byte, seq uint64) Message {
	t.Helper()
	return markerOfKind(t, contracts.GithubCheckRun, body, seq)
}

// markerOfKind is the marker envelope (contracts.GithubCIMarkerEnvelope) the listener publishes for
// the delivery body of event when the lane cannot take it whole, at (testEpoch, seq), published
// at(seq).
func markerOfKind(t *testing.T, event string, body []byte, seq uint64) Message {
	t.Helper()
	decoded := map[string]any{}
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatal(err)
	}
	guid := fmt.Sprintf("delivery-%d", seq)
	envelope := contracts.GithubCIMarkerEnvelope(contracts.GithubEnvelopeInput{Event: event, Delivery: guid, Body: decoded},
		2_000_000, "past the hub's max payload of 1048576 bytes")
	envelope.Topic = copyTopic(t, event, decoded, body)
	return Message{Subject: envelope.Topic, Kind: event, StreamEpoch: testEpoch, StreamSeq: seq,
		PublishedAt: at(seq), ID: guid, Envelope: envelope}
}

// mustStored is run id's row; the test fails where the record holds none.
func mustStored(t *testing.T, pool *store.Pool, id int64) storedRun {
	t.Helper()
	r, ok := stored(t, pool, id)
	if !ok {
		t.Fatalf("the record holds no row of check run %d", id)
	}
	return r
}

// state is the run's state as a reader serves it: GitHub's fields and the record's marks, none of
// the times the intake keeps of its messages.
func (r storedRun) state() string {
	return fmt.Sprintf("%s/%s started %v completed %v name %q app %d %q suite %d url %q output %q %q unresolved %t body_omitted %t gone %t",
		r.Status, r.Conclusion, timeText(r.StartedAt), timeText(r.CompletedAt), r.Name, r.AppID, r.AppSlug, r.CheckSuiteID,
		r.HTMLURL, r.OutputTitle, r.OutputSummary, r.Unresolved, r.BodyOmitted, r.Gone)
}

func timeText(t *time.Time) string {
	if t == nil {
		return "null"
	}
	return t.UTC().Format(time.RFC3339Nano)
}

func sameTime(got *time.Time, want time.Time) bool { return got != nil && got.Equal(want) }

// deref is *p for a message, or "null" for nil.
func deref[T any](p *T) any {
	if p == nil {
		return "null"
	}
	return *p
}

// laneReasons are the gaps of the lane's activation rules (lanestart.go), which their own tests
// read; a test of another rule of the record reads its head without them (ownRecord).
var laneReasons = []string{GapLaneNotActive, GapLaneSuspended, GapBeforeActivation, GapHeadBeforeActivation}

// ownRecord is head without the lane's gaps: what the record's other rules leave of it, for a test
// of one of those rules whose fixture holds facts with no GitHub source time (a null run start, a
// status marker), which the lane's rules hold by design.
func ownRecord(head Head) Head {
	head.Missing = slices.DeleteFunc(slices.Clone(head.Missing), func(gap Gap) bool { return slices.Contains(laneReasons, gap.Reason) })
	return head
}
