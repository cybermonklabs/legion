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

func testPool(t *testing.T) (*store.Pool, context.Context) {
	t.Helper()
	pool, ctx := bareTestPool(t)
	activatedLongAgo(t, pool)
	return pool, ctx
}

func bareTestPool(t *testing.T) (*store.Pool, context.Context) {
	t.Helper()
	return storetest.Open(t).Pool, t.Context()
}

var laneActivatedAt = time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)

func activatedLongAgo(t *testing.T, pool *store.Pool) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `insert into ci_lane_controls (generation, op, id, digest, recorded_at, stream_epoch, stream_seq, delivery, control, published_at)
		values (1, 'activate', 'test-long-ago', 'test', $1, $2, 0, 'lane-control:1:test-long-ago', '{}', (select applied_at from schema_migrations where version = 20261228151437) + interval '1 hour')`, laneActivatedAt, testEpoch); err != nil {
		t.Fatalf("record the lane's activation: %v", err)
	}
}

type testRun struct {
	id, suite int64
	sha       string
	repo      string
}

func newTestRun(id int64) testRun {
	return testRun{id: id, suite: id + 500000, sha: fmt.Sprintf("%040x", id), repo: testRepo}
}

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

func at(seq uint64) time.Time { return testStart.Add(time.Duration(seq) * time.Second) }

func delivery(t *testing.T, body []byte, seq uint64) Message {
	t.Helper()
	return deliveryOf(t, contracts.GithubCheckRun, body, seq)
}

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

func readAnswer(run testRun, body json.RawMessage, boundary uint64, readAt time.Time) contracts.RepairInput {
	return contracts.RepairInput{
		Kind: contracts.GithubCheckRun, Repo: run.repo, ObjectID: run.id, Need: "4", HeadSHA: run.sha,
		Reason: contracts.RepairUnresolved, Boundary: boundary, BoundaryEpoch: testEpoch, ReadAt: readAt,
		Status: 200, Phase: contracts.RepairPhaseObject, Body: body,
	}
}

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

func markerOf(t *testing.T, body []byte, seq uint64) Message {
	t.Helper()
	return markerOfKind(t, contracts.GithubCheckRun, body, seq)
}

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

func mustStored(t *testing.T, pool *store.Pool, id int64) storedRun {
	t.Helper()
	r, ok := stored(t, pool, id)
	if !ok {
		t.Fatalf("the record holds no row of check run %d", id)
	}
	return r
}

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

func deref[T any](p *T) any {
	if p == nil {
		return "null"
	}
	return *p
}

var laneReasons = []string{GapLaneNotActive, GapLaneSuspended, GapBeforeActivation, GapHeadBeforeActivation}

func ownRecord(head Head) Head {
	head.Missing = slices.DeleteFunc(slices.Clone(head.Missing), func(gap Gap) bool { return slices.Contains(laneReasons, gap.Reason) })
	return head
}
