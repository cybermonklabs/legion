package delivery

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"regexp"
	"strconv"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

// ciRevisionsRig is one test's standalone revisions server, its database, and its own JetStream
// context, which makes the stream and durables, publishes and reads them.
type ciRevisionsRig struct {
	pool *store.Pool
	ctx  context.Context
	url  string
	conn *natsgo.Conn
	js   natsgo.JetStreamContext
}

// newCIRevisionsStream makes the declared stream (testnats.CIRevisions) and no durable.
// The standalone server's file store limit covers the declared stream's reservation without
// changing that stream's byte limit.
func newCIRevisionsStream(t *testing.T) *ciRevisionsRig {
	t.Helper()
	pool, ctx := deliveryTestPool(t)
	_, url := testnats.LargeFileStoreLimit.Start(t)
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	stream, _ := testnats.CIRevisions(t)
	if _, err := js.AddStream(&stream); err != nil {
		t.Fatalf("make the revisions stream: %v", err)
	}
	return &ciRevisionsRig{pool: pool, ctx: ctx, url: url, conn: conn, js: js}
}

// newCIRevisionsRig makes the declared stream and Dispatch's durable on it
// (testnats.CIRevisions), with one replica for the fixture's single server.
func newCIRevisionsRig(t *testing.T) *ciRevisionsRig {
	t.Helper()
	rig := newCIRevisionsStream(t)
	rig.addDurable(t, cievidence.DispatchDurable)
	return rig
}

// addDurable makes a durable named name in the declared shape, as provisioning makes Dispatch's.
func (rig *ciRevisionsRig) addDurable(t *testing.T, name string) {
	t.Helper()
	_, durable := testnats.CIRevisions(t)
	durable.Durable = name
	if _, err := rig.js.AddConsumer(cievidence.RevisionsStream, &durable); err != nil {
		t.Fatalf("make the durable %s: %v", name, err)
	}
}

// publish publishes rev as intake does, its contract's text on its head's subject, and answers its
// stream sequence.
func (rig *ciRevisionsRig) publish(t *testing.T, rev cievidence.Revision) uint64 {
	t.Helper()
	data, err := cievidence.EncodeRevision(rev)
	if err != nil {
		t.Fatalf("encode revision %d of %s: %v", rev.Seq, rev.Head(), err)
	}
	return rig.publishOn(t, cievidence.HeadSubject(rev.Head()), data)
}

func (rig *ciRevisionsRig) publishOn(t *testing.T, subject string, data []byte) uint64 {
	t.Helper()
	ack, err := rig.js.Publish(subject, data)
	if err != nil {
		t.Fatalf("publish on %s: %v", subject, err)
	}
	return ack.Sequence
}

// recordedCIRevision is one fixture message's subject, exact payload and decoded contract.
type recordedCIRevision struct {
	subject  string
	data     []byte
	revision cievidence.Revision
}

// readRecordedCIRevision reads lineNumber of the committed recording: one JSON object with only
// subject and data, the payload's standard base64. The contract decodes the original payload;
// replay publishes those same bytes, not an encoding of the decoded revision.
func readRecordedCIRevision(t *testing.T, lineNumber int) recordedCIRevision {
	t.Helper()
	const path = "testdata/ci-revisions.jsonl"
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	lines := bytes.Split(data, []byte("\n"))
	if lineNumber < 1 || lineNumber > len(lines) {
		t.Fatalf("%s has no line %d", path, lineNumber)
	}
	var given struct {
		Subject *string `json:"subject"`
		Data    *string `json:"data"`
	}
	decoder := json.NewDecoder(bytes.NewReader(lines[lineNumber-1]))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&given); err != nil {
		t.Fatalf("%s:%d is no object {subject, data}: %v", path, lineNumber, err)
	}
	if _, err := decoder.Token(); err != io.EOF {
		t.Fatalf("%s:%d holds more than the one object {subject, data}: %v", path, lineNumber, err)
	}
	if given.Subject == nil || given.Data == nil {
		t.Fatalf("%s:%d must hold both subject and data", path, lineNumber)
	}
	payload, err := base64.StdEncoding.DecodeString(*given.Data)
	if err != nil {
		t.Fatalf("%s:%d data is no standard base64: %v", path, lineNumber, err)
	}
	revision, err := cievidence.DecodeRevision(*given.Subject, payload)
	if err != nil {
		t.Fatalf("%s:%d is no revision of %s: %v", path, lineNumber, *given.Subject, err)
	}
	return recordedCIRevision{subject: *given.Subject, data: payload, revision: revision}
}

func (rig *ciRevisionsRig) stream(t *testing.T) *natsgo.StreamInfo {
	t.Helper()
	info, err := rig.js.StreamInfo(cievidence.RevisionsStream)
	if err != nil {
		t.Fatalf("read the revisions stream: %v", err)
	}
	return info
}

func (rig *ciRevisionsRig) durable(t *testing.T, name string) *natsgo.ConsumerInfo {
	t.Helper()
	info, err := rig.js.ConsumerInfo(cievidence.RevisionsStream, name)
	if err != nil {
		t.Fatalf("read the durable %s: %v", name, err)
	}
	return info
}

// awaitDurableSettled waits for the durable name to hold nothing pending and nothing waiting for
// its acknowledgement: every message delivered and acknowledged.
func (rig *ciRevisionsRig) awaitDurableSettled(t *testing.T, name string) {
	t.Helper()
	testwait.Until(t, "the durable "+name+" to hold every message delivered and acknowledged", func() (string, bool) {
		info := rig.durable(t, name)
		return fmt.Sprintf("%d pending, %d awaiting acknowledgement", info.NumPending, info.NumAckPending), info.NumPending == 0 && info.NumAckPending == 0
	})
}

// ciReader is one process's reader of the revisions on a test's database: its connection, whose
// inboxes are under the reader's prefix (natsgrant.DispatchCIRevisionsInbox), its fake clock, which
// its hour's line and its waits run on and whose Now reads the wall clock (clocktest.Held), its
// metrics registry, its log, one JSON object a line, and what it did with each message, in order
// (handled), which outcomes is handed too while it has room, for a wait that takes a channel. stop
// ends the context its Run runs on, as a process's shutdown does, and returned closes once Run has
// returned.
type ciReader struct {
	reader   *CIRevisions
	conn     *natsgo.Conn
	clock    *clocktest.Fake
	registry *metrics.Registry
	logs     *logtest.Buffer
	handled  testwait.Stream[ciRevisionHandled]
	outcomes chan ciRevisionHandled
	stop     context.CancelFunc
	returned chan struct{}
}

// startCIReader starts a reader on pool, binding the durable durable gives at each bind, or the
// production name where durable is nil, and stops it when the test ends, if the test has not
// stopped it already (ciReader.stop).
func (rig *ciRevisionsRig) startCIReader(t *testing.T, pool *store.Pool, durable func() string) *ciReader {
	t.Helper()
	conn, err := natsgo.Connect(rig.url, natsgo.Name(t.Name()+"/ci-revisions"), natsgo.CustomInboxPrefix(natsgrant.DispatchCIRevisionsInbox))
	if err != nil {
		t.Fatalf("connect the reader: %v", err)
	}
	r := &ciReader{conn: conn, clock: clocktest.Held(), registry: metrics.New(), logs: &logtest.Buffer{}, outcomes: make(chan ciRevisionHandled, 16)}
	r.reader = NewCIRevisions(conn, pool, refs.Renames{}, r.registry, r.clock, slog.New(slog.NewJSONHandler(r.logs, nil)))
	if durable != nil {
		r.reader.durable = durable
	}
	r.reader.handled = func(handled ciRevisionHandled) {
		r.handled.Add(handled)
		select {
		case r.outcomes <- handled:
		default:
		}
	}
	ctx, stop := context.WithCancel(context.WithoutCancel(rig.ctx))
	r.stop, r.returned = stop, make(chan struct{})
	go func() {
		defer close(r.returned)
		r.reader.Run(ctx)
	}()
	t.Cleanup(func() {
		stop()
		testwait.Receive(t, "the reader's Run to return once its context ended", r.returned)
		conn.Close()
	})
	return r
}

// next waits for what the reader did with its next message, and fails the test where it is not
// want.
func (r *ciReader) next(t *testing.T, want ciRevisionOutcome, what string) ciRevisionHandled {
	t.Helper()
	handled := r.took(t, what)
	if handled.outcome != want {
		t.Fatalf("%s: the reader's outcome is %s (%+v), want %s", what, ciRevisionOutcomeNames[handled.outcome], handled, ciRevisionOutcomeNames[want])
	}
	return handled
}

// took waits for the reader to be done with its next message, whatever it did with it, for a row
// whose judge of the outcome is another record of it.
func (r *ciReader) took(t *testing.T, what string) ciRevisionHandled {
	t.Helper()
	return testwait.Next(t, what, &r.handled, func(ciRevisionHandled) bool { return true })
}

// line waits for the reader's next line whose message is msg, and answers it decoded.
func (r *ciReader) line(t *testing.T, msg string) map[string]any {
	t.Helper()
	logged := testwait.Next(t, "the reader's line "+msg, r.logs.Stream(), func(line string) bool {
		decoded, ok := decodedLine(line)
		return ok && decoded["msg"] == msg
	})
	decoded, _ := decodedLine(logged)
	return decoded
}

// lines is every line of the reader's log so far whose message is msg, decoded.
func (r *ciReader) lines(t *testing.T, msg string) []map[string]any {
	t.Helper()
	var matched []map[string]any
	for _, line := range logtest.JSONLines(t, r.logs.String()) {
		if line["msg"] == msg {
			matched = append(matched, line)
		}
	}
	return matched
}

// hour moves the reader's clock past the end of the hour its line counts, once that hour's end is
// armed, and answers the line it logs.
func (r *ciReader) hour(t *testing.T) map[string]any {
	t.Helper()
	r.clock.AwaitArmed(t, "the end of the reader's hour", 1)
	r.clock.Advance(time.Hour)
	return r.line(t, ciRevisionsHourLine)
}

// notRevisions is what the reader's counter of messages that were no revision holds.
func (r *ciReader) notRevisions(t *testing.T) int64 {
	t.Helper()
	series := ciNotARevisionSeries.FindStringSubmatch(string(r.registry.Text(ciNotARevisionMetric)))
	if series == nil {
		return 0
	}
	count, err := strconv.ParseInt(series[1], 10, 64)
	if err != nil {
		t.Fatalf("read %s: %v", ciNotARevisionMetric, err)
	}
	return count
}

// ciNotARevisionSeries is the one series of envoy_dispatch_ci_not_a_revision_total as /metrics
// serves it: no label.
var ciNotARevisionSeries = regexp.MustCompile(`(?m)^envoy_dispatch_ci_not_a_revision_total (\d+)$`)

func decodedLine(line string) (map[string]any, bool) {
	var decoded map[string]any
	return decoded, json.Unmarshal([]byte(line), &decoded) == nil
}

// wantHourCounts fails the test for each count of the hour's line that is not want's, naming it.
func wantHourCounts(t *testing.T, line map[string]any, want [ciRevisionOutcomes]int) {
	t.Helper()
	for outcome, name := range ciRevisionOutcomeNames {
		if got, _ := line[name].(float64); int(got) != want[outcome] {
			t.Errorf("the hour's line %s counts %v %s, want %d: %v", ciRevisionsHourLine, line[name], name, want[outcome], line)
		}
	}
}

// ciTestStart is the moment every test run's times are counted from: GitHub's start of a run.
var ciTestStart = time.Date(2026, time.December, 9, 9, 0, 0, 0, time.UTC)

// ciTestHead is the head of acme/widgets whose commit is n, written as 40 hex digits.
func ciTestHead(n int) cievidence.Head {
	return cievidence.Head{Owner: "acme", Repo: "widgets", SHA: fmt.Sprintf("%040x", n)}
}

func ciKeyOf(head cievidence.Head) CIHead {
	return CIHeadOf(refs.Renames{}, head.Owner+"/"+head.Repo, head.SHA)
}

// ciTestRun is check run id of go-checks, of GitHub Actions' App, at status with conclusion,
// started a minute after ciTestStart unless it is queued and completed five minutes after unless it
// is not completed, as the record took it at its sequence seq.
func ciTestRun(id int64, status cievidence.RunStatus, conclusion cievidence.Conclusion, seq uint64) cievidence.CheckRun {
	run := cievidence.CheckRun{
		ID: id, AppID: 15368, AppSlug: "github-actions", Name: "go-checks", Status: status, Conclusion: conclusion,
		URL: fmt.Sprintf("https://github.com/acme/widgets/runs/%d", id), CheckSuiteID: 9100 + id, WorkflowEvent: "pull_request",
		Output: cievidence.Output{Title: "go-checks " + string(status), Summary: "The checks of run " + strconv.FormatInt(id, 10) + "."},
		Seq:    seq,
	}
	if status != cievidence.RunQueued {
		run.StartedAt = ciTestStart.Add(time.Minute)
	}
	if status == cievidence.RunCompleted {
		run.CompletedAt = ciTestStart.Add(5 * time.Minute)
	}
	return run
}

// ciTestStatus is the status id of context deploy/preview, in state, created at createdAt.
func ciTestStatus(id int64, state cievidence.StatusState, createdAt time.Time) cievidence.Status {
	return cievidence.Status{
		ID: id, Context: "deploy/preview", State: state, CreatedAt: createdAt,
		TargetURL: fmt.Sprintf("https://preview.example/%d", id), Description: "Preview " + string(state),
		CreatorLogin: "deploy-bot", CreatorID: 4000 + id,
	}
}

// ciTestRevision is revision seq of head, carrying its one change, with runs and statuses.
func ciTestRevision(head cievidence.Head, seq uint64, runs []cievidence.CheckRun, statuses ...cievidence.Status) cievidence.Revision {
	return cievidence.Revision{
		Seq: seq, LowestSeq: seq, Settled: true, Complete: true,
		Record: cievidence.Record{Head: head, CheckRuns: runs, Statuses: statuses},
	}
}

// copied is what the copy holds of head, its checks of go-checks among it.
func (rig *ciRevisionsRig) copied(t *testing.T, head cievidence.Head) CopiedHead {
	t.Helper()
	copies, err := ReadCIHeadCopies(rig.ctx, rig.pool, []CIHead{ciKeyOf(head)}, []string{"go-checks"})
	if err != nil {
		t.Fatalf("read the copy of %s: %v", head, err)
	}
	return copies[ciKeyOf(head)]
}

// copiedRun returns the head's one copied check run named go-checks, failing the test if the
// name-filtered read (copied) returns any other number.
func (rig *ciRevisionsRig) copiedRun(t *testing.T, head cievidence.Head) CopiedCheck {
	t.Helper()
	copied := rig.copied(t, head)
	if len(copied.Checks) != 1 {
		t.Fatalf("the copy holds %d checks of %s, want 1: %+v", len(copied.Checks), head, copied.Checks)
	}
	return copied.Checks[0]
}

// copiedStatuses is each status the copy holds of head, by its context.
func (rig *ciRevisionsRig) copiedStatuses(t *testing.T, head cievidence.Head) map[string]CopiedStatus {
	t.Helper()
	key := ciKeyOf(head)
	rows, err := rig.pool.Query(rig.ctx, `
		select context, state, target_url, description, created_at, status_id, creator_login, coalesce(creator_id, 0), revision
		from ci_head_statuses where repo = $1 and head_sha = $2`, key.Repo, key.HeadSHA)
	if err != nil {
		t.Fatalf("read the statuses of %s: %v", head, err)
	}
	defer rows.Close()
	statuses := map[string]CopiedStatus{}
	for rows.Next() {
		var status CopiedStatus
		if err := rows.Scan(&status.Context, &status.State, &status.TargetURL, &status.Description, &status.CreatedAt,
			&status.ID, &status.CreatorLogin, &status.CreatorID, &status.Revision); err != nil {
			t.Fatalf("read the statuses of %s: %v", head, err)
		}
		statuses[status.Context] = status
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the statuses of %s: %v", head, err)
	}
	return statuses
}

func (rig *ciRevisionsRig) headRows(t *testing.T) int {
	t.Helper()
	var count int
	if err := rig.pool.QueryRow(rig.ctx, `select count(*) from ci_heads`).Scan(&count); err != nil {
		t.Fatalf("count the copy's heads: %v", err)
	}
	return count
}

// wantCopiedRun fails the test for each field of got, a check of the copy, that is not run's, as
// the copy keeps each of them, or whose unresolved state or revision is not the one given.
func wantCopiedRun(t *testing.T, got CopiedCheck, run cievidence.CheckRun, unresolved bool, revision int64) {
	t.Helper()
	wantRead := "none"
	if run.Read != nil {
		wantRead = fmt.Sprintf("%d at %s", run.Read.Boundary, run.Read.ReadAt.UTC().Format(time.RFC3339Nano))
	}
	gotRead := "none"
	if got.Read != nil {
		gotRead = fmt.Sprintf("%d at %s", got.Read.Boundary, got.Read.ReadAt.UTC().Format(time.RFC3339Nano))
	}
	for _, field := range []struct {
		name      string
		got, want any
	}{
		{"check-run id", got.ID, run.ID},
		{"App id", got.AppID, run.AppID},
		{"App slug", got.AppSlug, run.AppSlug},
		{"name", got.Name, run.Name},
		{"status", got.Status, run.Status},
		{"conclusion", got.Conclusion, run.Conclusion},
		{"start", got.StartedAt.UTC(), run.StartedAt.UTC()},
		{"completion", got.CompletedAt.UTC(), run.CompletedAt.UTC()},
		{"URL", got.URL, run.URL},
		{"check-suite id", got.CheckSuiteID, run.CheckSuiteID},
		{"workflow event", got.WorkflowEvent, run.WorkflowEvent},
		{"output title", got.Output.Title, run.Output.Title},
		{"output summary", got.Output.Summary, run.Output.Summary},
		{"record sequence", got.Seq, run.Seq},
		{"read point", gotRead, wantRead},
		{"unresolved", got.Unresolved, unresolved},
		{"revision", got.Revision, revision},
	} {
		if field.got != field.want {
			t.Errorf("the copy's run %d has the %s %v, want %v", got.ID, field.name, field.got, field.want)
		}
	}
}

// wantCopiedStatus fails the test for each field of got, a status of the copy, that is not
// status's, as the copy keeps each of them, or whose revision is not revision.
func wantCopiedStatus(t *testing.T, got CopiedStatus, status cievidence.Status, revision int64) {
	t.Helper()
	for _, field := range []struct {
		name      string
		got, want any
	}{
		{"context", got.Context, status.Context},
		{"state", got.State, status.State},
		{"target URL", got.TargetURL, status.TargetURL},
		{"description", got.Description, status.Description},
		{"created_at", got.CreatedAt.UTC(), status.CreatedAt.UTC()},
		{"status id", got.ID, status.ID},
		{"creator login", got.CreatorLogin, status.CreatorLogin},
		{"creator id", got.CreatorID, status.CreatorID},
		{"revision", got.Revision, revision},
	} {
		if field.got != field.want {
			t.Errorf("the copy's status of %s has the %s %v, want %v", got.Context, field.name, field.got, field.want)
		}
	}
}

// wantHeadAt fails the test where the copy's head is not held at revision with the flags given.
func wantHeadAt(t *testing.T, copied CopiedHead, revision int64, settled, complete bool) {
	t.Helper()
	if !copied.Known || !copied.Held || copied.Revision != revision || copied.Settled != settled || copied.Complete != complete {
		t.Errorf("the copy's head is known %t, held %t, at revision %d, settled %t, complete %t; want it held at revision %d, settled %t, complete %t",
			copied.Known, copied.Held, copied.Revision, copied.Settled, copied.Complete, revision, settled, complete)
	}
}
