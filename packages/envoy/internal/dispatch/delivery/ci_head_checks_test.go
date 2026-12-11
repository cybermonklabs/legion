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
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

// ci_head_checks_test.go holds the reader of intake's CI evidence revisions (ci_head_checks.go) to
// its rules: it binds Dispatch's durable on the revisions stream and makes none, stores each
// revision in intake's source order by the contract's own order of observations, writes nothing of
// a revision that is not newer than the head's stored one, acknowledges a revision only once its
// rows commit, applies two revisions of one head one after the other, acknowledges, counts and logs
// a message that is no revision and writes nothing of it, and logs its counts each hour. Each test
// runs on a NATS account and a database of its own, with the stream and the durable made as the
// declaration makes them (declaredCIRevisions), and publishes each revision as intake does: its
// recorded bytes or the contract's own text (cievidence.EncodeRevision) on the head's subject.

// declaredCIRevisions is the revisions stream and Dispatch's durable on it as the topology table
// declares them, every setting a test's stream and durable are made with. It is an interim fixture
// of that declaration, not a second source: the table's one source, topology.Declared() of
// github.com/sjawhar/envoy/topology, is not on this change's base, and whichever of this change and
// that package merges second replaces this helper with topology.Declared() and removes these
// values. The stream: every head's subject, interest retention, so a revision stays until each of
// its consumers acknowledges it, file storage, DiscardNew, so a full stream refuses a publication
// rather than drop a stored revision, no age limit, a two-minute duplicate window and a finite byte
// limit. The durable: explicit acknowledgement on every head's subject, a two-minute
// acknowledgement wait and no redelivery limit. Replicas are 1, all the test's one server holds.
func declaredCIRevisions() (natsgo.StreamConfig, natsgo.ConsumerConfig) {
	return natsgo.StreamConfig{
		Name:       cievidence.RevisionsStream,
		Subjects:   []string{cievidence.RevisionsSubjects},
		Retention:  natsgo.InterestPolicy,
		Storage:    natsgo.FileStorage,
		Discard:    natsgo.DiscardNew,
		MaxAge:     0,
		Duplicates: 2 * time.Minute,
		MaxBytes:   64 << 20,
		Replicas:   1,
	}, natsgo.ConsumerConfig{
		Durable:       cievidence.DispatchDurable,
		AckPolicy:     natsgo.AckExplicitPolicy,
		DeliverPolicy: natsgo.DeliverAllPolicy,
		FilterSubject: cievidence.RevisionsSubjects,
		AckWait:       2 * time.Minute,
	}
}

// ciRevisionsRig is one test's revisions stream, on the test's own NATS account, its database, and
// the test's own JetStream context, which makes the stream and durables, publishes and reads them.
type ciRevisionsRig struct {
	pool *store.Pool
	ctx  context.Context
	url  string
	conn *natsgo.Conn
	js   natsgo.JetStreamContext
}

// newCIRevisionsStream makes the declared stream (declaredCIRevisions) and no durable.
func newCIRevisionsStream(t *testing.T) *ciRevisionsRig {
	t.Helper()
	pool, ctx := deliveryTestPool(t)
	url := testnats.URL(t)
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	stream, _ := declaredCIRevisions()
	if _, err := js.AddStream(&stream); err != nil {
		t.Fatalf("make the revisions stream: %v", err)
	}
	return &ciRevisionsRig{pool: pool, ctx: ctx, url: url, conn: conn, js: js}
}

// newCIRevisionsRig makes the declared stream and Dispatch's durable on it (declaredCIRevisions).
func newCIRevisionsRig(t *testing.T) *ciRevisionsRig {
	t.Helper()
	rig := newCIRevisionsStream(t)
	rig.addDurable(t, cievidence.DispatchDurable)
	return rig
}

// addDurable makes a durable named name in the declared shape, as provisioning makes Dispatch's.
func (rig *ciRevisionsRig) addDurable(t *testing.T, name string) {
	t.Helper()
	_, durable := declaredCIRevisions()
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

// publishOn publishes data on subject and answers its stream sequence.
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

// stream is the revisions stream as the server holds it.
func (rig *ciRevisionsRig) stream(t *testing.T) *natsgo.StreamInfo {
	t.Helper()
	info, err := rig.js.StreamInfo(cievidence.RevisionsStream)
	if err != nil {
		t.Fatalf("read the revisions stream: %v", err)
	}
	return info
}

// durable is the durable name as the server holds it.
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

// decodedLine is line, one JSON object, decoded, and whether it was one.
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

// ciKeyOf is head's key in the copy.
func ciKeyOf(head cievidence.Head) CIHead {
	return CIHeadOf(head.Owner+"/"+head.Repo, head.SHA)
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

// copiedRun is the one check of the copy's head, failing the test where the copy holds another
// number of them.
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
			&status.StatusID, &status.CreatorLogin, &status.CreatorID, &status.Revision); err != nil {
			t.Fatalf("read the statuses of %s: %v", head, err)
		}
		statuses[status.Context] = status
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the statuses of %s: %v", head, err)
	}
	return statuses
}

// headRows is how many rows ci_heads holds.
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
		{"check-run id", got.CheckRunID, run.ID},
		{"App id", got.AppID, run.AppID},
		{"App slug", got.AppSlug, run.AppSlug},
		{"name", got.Name, run.Name},
		{"status", got.Status, string(run.Status)},
		{"conclusion", got.Conclusion, string(run.Conclusion)},
		{"start", got.StartedAt.UTC(), run.StartedAt.UTC()},
		{"completion", got.CompletedAt.UTC(), run.CompletedAt.UTC()},
		{"URL", got.URL, run.URL},
		{"check-suite id", got.CheckSuiteID, run.CheckSuiteID},
		{"workflow event", got.WorkflowEvent, run.WorkflowEvent},
		{"output title", got.OutputTitle, run.Output.Title},
		{"output summary", got.OutputSummary, run.Output.Summary},
		{"record sequence", got.Seq, run.Seq},
		{"read point", gotRead, wantRead},
		{"unresolved", got.Unresolved, unresolved},
		{"revision", got.Revision, revision},
	} {
		if field.got != field.want {
			t.Errorf("the copy's run %d has the %s %v, want %v", got.CheckRunID, field.name, field.got, field.want)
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
		{"state", got.State, string(status.State)},
		{"target URL", got.TargetURL, status.TargetURL},
		{"description", got.Description, status.Description},
		{"created_at", got.CreatedAt.UTC(), status.CreatedAt.UTC()},
		{"status id", got.StatusID, status.ID},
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

// TestARevisionIsStoredInIntakesSourceOrder: R1. One run of a head moves through its states in
// intake's revisions, each stored as the revision holds it: queued, in progress, completed. A later
// revision of a new record series, which intake started after its record of the head expired,
// carries the run in progress again, from a webhook GitHub sent late: the contract's order puts
// that observation before the completed one, so the copy keeps the completed run. A read answer of
// the same completed observation then moves the run nowhere and gives it the answer's fields and
// read point, which the copy takes.
func TestARevisionIsStoredInIntakesSourceOrder(t *testing.T) {
	t.Parallel()
	rig := newCIRevisionsRig(t)
	reader := rig.startCIReader(t, rig.pool, nil)
	head := ciTestHead(1)
	answered := ciTestRun(7, cievidence.RunCompleted, cievidence.ConclusionFailure, 3)
	answered.Output = cievidence.Output{Title: "go-checks failed", Summary: "The read answer's summary."}
	answered.Read = &cievidence.ReadPoint{Boundary: 3, ReadAt: ciTestStart.Add(time.Hour)}
	for index, step := range []struct {
		name    string
		carried cievidence.CheckRun
		kept    cievidence.CheckRun
		wrote   int64
	}{
		{"queued", ciTestRun(7, cievidence.RunQueued, "", 1), ciTestRun(7, cievidence.RunQueued, "", 1), 1},
		{"in progress", ciTestRun(7, cievidence.RunInProgress, "", 2), ciTestRun(7, cievidence.RunInProgress, "", 2), 2},
		{"completed", ciTestRun(7, cievidence.RunCompleted, cievidence.ConclusionFailure, 3), ciTestRun(7, cievidence.RunCompleted, cievidence.ConclusionFailure, 3), 3},
		{"in progress again, from a new record series", ciTestRun(7, cievidence.RunInProgress, "", 1), ciTestRun(7, cievidence.RunCompleted, cievidence.ConclusionFailure, 3), 3},
		{"the read answer of the completed run", answered, answered, 5},
	} {
		number := uint64(index + 1)
		rig.publish(t, ciTestRevision(head, number, []cievidence.CheckRun{step.carried}))
		reader.next(t, ciRevisionApplied, "revision "+strconv.FormatUint(number, 10)+": "+step.name)
		wantHeadAt(t, rig.copied(t, head), int64(number), true, true)
		wantCopiedRun(t, rig.copiedRun(t, head), step.kept, false, step.wrote)
	}
}

// TestAnEqualObservationKeepsItsNewSeriesSequence exercises full records across record-series
// resets, not the publisher's handling of a duplicate observation. The copy keeps the incoming
// sequence in either direction for later read boundaries, while an equal ordinary observation
// cannot clear an unresolved run.
func TestAnEqualObservationKeepsItsNewSeriesSequence(t *testing.T) {
	t.Parallel()
	rig := newCIRevisionsRig(t)
	reader := rig.startCIReader(t, rig.pool, nil)
	for index, tc := range []struct {
		name       string
		seq        uint64
		unresolved bool
		olderRead  bool
	}{
		{"a higher sequence", 1, false, true},
		{"a lower sequence from a new series", 10, false, false},
		{"an equal ordinary observation of an unresolved run", 1, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			head := ciTestHead(1400 + index)
			first := ciTestRun(int64(81+index), cievidence.RunCompleted, cievidence.ConclusionSuccess, tc.seq)
			first.Unresolved = tc.unresolved
			rev := ciTestRevision(head, 10, []cievidence.CheckRun{first})
			rev.Settled = !tc.unresolved
			rig.publish(t, rev)
			reader.next(t, ciRevisionApplied, "the prior record series")

			equal := first
			equal.Seq, equal.Unresolved = 2, false
			rev = ciTestRevision(head, 11, []cievidence.CheckRun{equal})
			rev.Settled = !tc.unresolved
			rig.publish(t, rev)
			reader.next(t, ciRevisionApplied, "the equal ordinary observation")
			wantHeadAt(t, rig.copied(t, head), 11, !tc.unresolved, true)
			wantCopiedRun(t, rig.copiedRun(t, head), equal, tc.unresolved, 11)

			if tc.olderRead {
				early := ciTestRun(first.ID, cievidence.RunCompleted, cievidence.ConclusionFailure, 3)
				early.Read = &cievidence.ReadPoint{Boundary: 1, ReadAt: ciTestStart.Add(time.Hour)}
				rev = ciTestRevision(head, 12, []cievidence.CheckRun{early})
				rev.Settled, rev.AnswersRead = false, true
				rig.publish(t, rev)
				reader.next(t, ciRevisionApplied, "the differing read before the new sequence")
				wrote := int64(12)
				if tc.unresolved {
					wrote = 11
				}
				wantHeadAt(t, rig.copied(t, head), 12, false, true)
				wantCopiedRun(t, rig.copiedRun(t, head), equal, true, wrote)
			}

			answered := ciTestRun(first.ID, cievidence.RunCompleted, cievidence.ConclusionFailure, 4)
			answered.Read = &cievidence.ReadPoint{Boundary: 2, ReadAt: ciTestStart.Add(2 * time.Hour)}
			rev = ciTestRevision(head, 13, []cievidence.CheckRun{answered})
			rev.AnswersRead = true
			rig.publish(t, rev)
			reader.next(t, ciRevisionApplied, "the differing read covering the new sequence")
			wantHeadAt(t, rig.copied(t, head), 13, true, true)
			wantCopiedRun(t, rig.copiedRun(t, head), answered, false, 13)
		})
	}
}

// TestAnOlderObservationNeverMovesACheckBack: R1. Revision 1 holds a run of a head completed with a
// failure. Intake's record of the head then expires, and a later revision of the new record series
// carries the same run completed with a pass, an observation GitHub made before the failure and
// sent late. Neither completed observation settles the other by the contract's order, so the copy
// keeps the failure, unresolved, and the results read derives no pass from it: a newer fail stays
// a fail.
func TestAnOlderObservationNeverMovesACheckBack(t *testing.T) {
	t.Parallel()
	rig := newCIRevisionsRig(t)
	reader := rig.startCIReader(t, rig.pool, nil)
	head := ciTestHead(2)
	failed := ciTestRun(25, cievidence.RunCompleted, cievidence.ConclusionFailure, 4)
	failed.CompletedAt = ciTestStart.Add(20 * time.Minute)
	rig.publish(t, ciTestRevision(head, 1, []cievidence.CheckRun{failed}))
	reader.next(t, ciRevisionApplied, "revision 1, the failure")
	passed := ciTestRun(25, cievidence.RunCompleted, cievidence.ConclusionSuccess, 1)
	passed.CompletedAt = ciTestStart.Add(10 * time.Minute)
	rig.publish(t, ciTestRevision(head, 2, []cievidence.CheckRun{passed}))
	reader.next(t, ciRevisionApplied, "revision 2, the old pass of a new record series")

	wantHeadAt(t, rig.copied(t, head), 2, true, true)
	wantCopiedRun(t, rig.copiedRun(t, head), failed, true, 2)
}

// TestARedeliveredRevisionWritesNothingNew: R1. Revisions 1 and 2 of a head are applied. Revision 2
// then comes again, as NATS delivers a revision again whose acknowledgement it never had, and so
// does revision 1: neither is newer than the head's stored revision, so each writes no row, which
// keeps the transaction id that last wrote it (xmin), and each is acknowledged.
func TestARedeliveredRevisionWritesNothingNew(t *testing.T) {
	t.Parallel()
	rig := newCIRevisionsRig(t)
	reader := rig.startCIReader(t, rig.pool, nil)
	head := ciTestHead(3)
	first := ciTestRevision(head, 1, []cievidence.CheckRun{ciTestRun(31, cievidence.RunInProgress, "", 1)},
		ciTestStatus(1, cievidence.StatePending, ciTestStart))
	second := ciTestRevision(head, 2, []cievidence.CheckRun{ciTestRun(31, cievidence.RunCompleted, cievidence.ConclusionSuccess, 2)},
		ciTestStatus(2, cievidence.StateSuccess, ciTestStart.Add(time.Minute)))
	rig.publish(t, first)
	reader.next(t, ciRevisionApplied, "revision 1")
	rig.publish(t, second)
	reader.next(t, ciRevisionApplied, "revision 2")
	written := rig.rowVersions(t, head)

	rig.publish(t, second)
	reader.next(t, ciRevisionNotNewer, "revision 2 again")
	rig.publish(t, first)
	reader.next(t, ciRevisionNotNewer, "revision 1 again")
	rig.awaitDurableSettled(t, cievidence.DispatchDurable)

	if again := rig.rowVersions(t, head); again != written {
		t.Errorf("the copy's rows of %s were written again (xmin of the head, its checks and its statuses %s, then %s); a revision not newer writes nothing", head, written, again)
	}
	wantHeadAt(t, rig.copied(t, head), 2, true, true)
	wantCopiedRun(t, rig.copiedRun(t, head), second.Record.CheckRuns[0], false, 2)
	wantCopiedStatus(t, rig.copiedStatuses(t, head)["deploy/preview"], second.Record.Statuses[0], 2)
}

// rowVersions is the transaction id that last wrote each row of head in the copy (xmin), the head's
// row, then its checks', then its statuses'.
func (rig *ciRevisionsRig) rowVersions(t *testing.T, head cievidence.Head) string {
	t.Helper()
	key := ciKeyOf(head)
	var versions string
	if err := rig.pool.QueryRow(rig.ctx, `
		select (select string_agg(xmin::text, ',') from ci_heads where repo = $1 and head_sha = $2) || '/' ||
			(select string_agg(xmin::text, ',' order by check_run_id) from ci_head_checks where repo = $1 and head_sha = $2) || '/' ||
			(select string_agg(xmin::text, ',' order by context) from ci_head_statuses where repo = $1 and head_sha = $2)`,
		key.Repo, key.HeadSHA).Scan(&versions); err != nil {
		t.Fatalf("read the row versions of %s: %v", head, err)
	}
	return versions
}

// holdAtCommit holds the transaction a statement of which runs on its pool at that transaction's
// commit, until release is closed, and closes held as it holds it: just before the commit is sent,
// the transaction's rows written and not yet committed, or, where afterCommit is set, once the
// commit has gone through, before its caller has the commit's answer.
type holdAtCommit struct {
	afterCommit bool
	once        sync.Once
	held        chan struct{}
	release     chan struct{}
}

func (h *holdAtCommit) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !h.afterCommit && data.SQL == "commit" {
		h.hold()
	}
	return ctx
}

func (h *holdAtCommit) TraceQueryEnd(_ context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if h.afterCommit && data.Err == nil && data.CommandTag.String() == "COMMIT" {
		h.hold()
	}
}

// hold closes held and waits for release, the first time it is called.
func (h *holdAtCommit) hold() {
	h.once.Do(func() {
		close(h.held)
		<-h.release
	})
}

// TestARevisionIsAcknowledgedOnlyAfterItsRowsCommit: R1. The reader's transaction of a revision is
// held once its rows are written, just before its commit. Meanwhile no reader of the database sees
// the head, and the durable holds the revision delivered and unacknowledged, which a reader whose
// connection has reached the server would have acknowledged; once the commit goes through, the
// head's rows are there and the revision is acknowledged.
func TestARevisionIsAcknowledgedOnlyAfterItsRowsCommit(t *testing.T) {
	t.Parallel()
	rig := newCIRevisionsRig(t)
	hold := &holdAtCommit{held: make(chan struct{}), release: make(chan struct{})}
	release := sync.OnceFunc(func() { close(hold.release) })
	reader := rig.startCIReader(t, storetest.Traced(t, rig.pool, hold, nil), nil)
	// Registered after the reader's stop, so it runs first: a reader held at its commit returns
	// from Run only once the hold is let go.
	t.Cleanup(release)
	head := ciTestHead(4)
	rev := ciTestRevision(head, 1, []cievidence.CheckRun{ciTestRun(41, cievidence.RunCompleted, cievidence.ConclusionSuccess, 1)})
	rig.publish(t, rev)
	testwait.Receive(t, "the reader's transaction of revision 1 to reach its commit", hold.held)

	if got := readCIHeadRows(t, rig.ctx, rig.pool, ciKeyOf(head)); got != (ciHeadRows{}) {
		t.Fatalf("the copy holds %+v of %s before the reader commits its revision", got, head)
	}
	if err := reader.conn.Flush(); err != nil {
		t.Fatalf("flush the reader's connection: %v", err)
	}
	if info := rig.durable(t, cievidence.DispatchDurable); info.NumAckPending != 1 || info.NumPending != 0 {
		t.Fatalf("before the reader's commit the durable holds %d messages awaiting acknowledgement and %d pending, want the revision delivered and unacknowledged: the reader acknowledged it before its rows committed",
			info.NumAckPending, info.NumPending)
	}

	release()
	reader.next(t, ciRevisionApplied, "revision 1, once its commit goes through")
	rig.awaitDurableSettled(t, cievidence.DispatchDurable)
	if got := readCIHeadRows(t, rig.ctx, rig.pool, ciKeyOf(head)); got != (ciHeadRows{heads: 1, checks: 1}) {
		t.Errorf("once the reader committed, the copy holds %+v of %s, want its row and its one check", got, head)
	}
}

// TestAHeadWithNoCheckRunIsHeldApartFromAnUnknownHead: R1. A revision of a head whose record holds
// no check run makes the head held, at its revision, with no run of any name: intake holds the head
// and no run of that name. A head no revision reached is not held, whether a results read enrolled
// it or the copy has never heard of it. A head whose record holds statuses and no check run holds
// them under its row.
func TestAHeadWithNoCheckRunIsHeldApartFromAnUnknownHead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		statuses []cievidence.Status
	}{
		{"a record of no check run and no status", nil},
		{"a record of statuses and no check run", []cievidence.Status{ciTestStatus(1, cievidence.StateSuccess, ciTestStart)}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newCIRevisionsRig(t)
			reader := rig.startCIReader(t, rig.pool, nil)
			held, enrolled, unknown := ciTestHead(51), ciTestHead(52), ciTestHead(53)
			enrollCIHeads(t, rig.ctx, rig.pool, ciTestStart, ciKeyOf(enrolled))
			rig.publish(t, ciTestRevision(held, 1, nil, row.statuses...))
			reader.next(t, ciRevisionApplied, "revision 1 of the head of no check run")

			copies, err := ReadCIHeadCopies(rig.ctx, rig.pool, []CIHead{ciKeyOf(held), ciKeyOf(enrolled), ciKeyOf(unknown)}, []string{"go-checks"})
			if err != nil {
				t.Fatalf("read the copy: %v", err)
			}
			wantHeadAt(t, copies[ciKeyOf(held)], 1, true, true)
			if checks := copies[ciKeyOf(held)].Checks; len(checks) != 0 {
				t.Errorf("the head of no check run holds the checks %+v", checks)
			}
			if copied := copies[ciKeyOf(enrolled)]; !copied.Known || copied.Held {
				t.Errorf("the enrolled head no revision reached is known %t, held %t; want it known and not held, a gap of the copy", copied.Known, copied.Held)
			}
			if copied := copies[ciKeyOf(unknown)]; copied.Known || copied.Held {
				t.Errorf("the head the copy never heard of is known %t, held %t; want neither", copied.Known, copied.Held)
			}
			statuses := rig.copiedStatuses(t, held)
			if len(statuses) != len(row.statuses) {
				t.Fatalf("the head holds %d statuses, want %d: %+v", len(statuses), len(row.statuses), statuses)
			}
			for _, status := range row.statuses {
				wantCopiedStatus(t, statuses[status.Context], status, 1)
			}
		})
	}
}

// TestARecordedRevisionKeepsEveryFieldTheResultsReadTakes: R1, R6. The reader stores the fixture's
// exact payload and keeps each run's App id and slug, check-run and check-suite ids, workflow event,
// name, status, conclusion, start and completion times, URL, output title and summary, unresolved
// state, record sequence and read point, and the run's and head's revision. The chosen revision
// holds a suite and workflow event, a completed run with output, and a queued or in-progress run.
func TestARecordedRevisionKeepsEveryFieldTheResultsReadTakes(t *testing.T) {
	t.Parallel()
	recorded := readRecordedCIRevision(t, 11)
	rev := recorded.revision
	var hasSuiteAndEvent, hasCompletedOutput, hasUnsettled bool
	names := make([]string, 0, len(rev.Record.CheckRuns))
	for _, run := range rev.Record.CheckRuns {
		hasSuiteAndEvent = hasSuiteAndEvent || run.CheckSuiteID != 0 && run.WorkflowEvent != ""
		hasCompletedOutput = hasCompletedOutput || run.Status == cievidence.RunCompleted && run.Output.Title != "" && run.Output.Summary != ""
		hasUnsettled = hasUnsettled || run.Status == cievidence.RunQueued || run.Status == cievidence.RunInProgress
		names = append(names, run.Name)
	}
	if !hasSuiteAndEvent || !hasCompletedOutput || !hasUnsettled {
		t.Fatalf("fixture line 11 has a check-suite id and workflow event %t, completed output title and summary %t, queued or in-progress run %t; want each",
			hasSuiteAndEvent, hasCompletedOutput, hasUnsettled)
	}
	t.Logf("fixture line 11: %s revision %d, %d check runs", rev.Head(), rev.Seq, len(rev.Record.CheckRuns))
	rig := newCIRevisionsRig(t)
	reader := rig.startCIReader(t, rig.pool, nil)
	rig.publishOn(t, recorded.subject, recorded.data)
	reader.next(t, ciRevisionApplied, "the recorded revision of check runs")
	rig.awaitDurableSettled(t, cievidence.DispatchDurable)

	key := ciKeyOf(rev.Head())
	copies, err := ReadCIHeadCopies(rig.ctx, rig.pool, []CIHead{key}, names)
	if err != nil {
		t.Fatalf("read the copy of %s: %v", rev.Head(), err)
	}
	copied := copies[key]
	wantHeadAt(t, copied, int64(rev.Seq), rev.Settled, rev.Complete)
	if len(copied.Checks) != len(rev.Record.CheckRuns) {
		t.Fatalf("the copy holds %d check runs, want the fixture's %d", len(copied.Checks), len(rev.Record.CheckRuns))
	}
	byID := make(map[[2]int64]CopiedCheck, len(copied.Checks))
	for _, check := range copied.Checks {
		byID[[2]int64{check.AppID, check.CheckRunID}] = check
	}
	for _, run := range rev.Record.CheckRuns {
		check, ok := byID[[2]int64{run.AppID, run.ID}]
		if !ok {
			t.Errorf("the copy lacks App %d's check run %d", run.AppID, run.ID)
			continue
		}
		// Postgres stores the record's read point to microseconds. GitHub's run fields
		// remain the decoded values, and replay still sends the original payload.
		if run.Read != nil {
			read := *run.Read
			read.ReadAt = read.ReadAt.Truncate(time.Microsecond)
			run.Read = &read
		}
		wantCopiedRun(t, check, run, run.Unresolved, int64(rev.Seq))
	}
}

// TestAStatusIsStoredInGitHubsCreatedAtOrder: R1. Two statuses of one context arrive in two
// revisions of its head, and the copy keeps the newer by GitHub's created_at, whatever its state:
// a newer pending status replaces an older success, and a newer success an older failure. Of two
// statuses created at one moment, the higher status id is the newer.
func TestAStatusIsStoredInGitHubsCreatedAtOrder(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name          string
		older, newer  cievidence.Status
		newerRevision bool
	}{
		{"a newer pending after an older success",
			ciTestStatus(1, cievidence.StateSuccess, ciTestStart), ciTestStatus(2, cievidence.StatePending, ciTestStart.Add(time.Minute)), true},
		{"a newer success after an older failure",
			ciTestStatus(3, cievidence.StateFailure, ciTestStart), ciTestStatus(4, cievidence.StateSuccess, ciTestStart.Add(time.Minute)), true},
		{"of one created_at, the higher status id",
			ciTestStatus(5, cievidence.StateFailure, ciTestStart), ciTestStatus(6, cievidence.StatePending, ciTestStart), true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newCIRevisionsRig(t)
			reader := rig.startCIReader(t, rig.pool, nil)
			head := ciTestHead(6)
			rig.publish(t, ciTestRevision(head, 1, nil, row.older))
			reader.next(t, ciRevisionApplied, "revision 1, the older status")
			rig.publish(t, ciTestRevision(head, 2, nil, row.newer))
			reader.next(t, ciRevisionApplied, "revision 2, the newer status")
			wantCopiedStatus(t, rig.copiedStatuses(t, head)["deploy/preview"], row.newer, 2)
		})
	}
}

// TestAnOlderStatusNeverMovesAContextBack: R1. Revision 1 holds a context's failure. A later
// revision of a new record series carries an older success of the same context, created before
// the failure: the copy keeps the failure, as revision 1 wrote it, and a newer failure stays a
// failure.
func TestAnOlderStatusNeverMovesAContextBack(t *testing.T) {
	t.Parallel()
	rig := newCIRevisionsRig(t)
	reader := rig.startCIReader(t, rig.pool, nil)
	head := ciTestHead(7)
	failure := ciTestStatus(12, cievidence.StateFailure, ciTestStart.Add(10*time.Minute))
	rig.publish(t, ciTestRevision(head, 1, nil, failure))
	reader.next(t, ciRevisionApplied, "revision 1, the failure")
	rig.publish(t, ciTestRevision(head, 2, nil, ciTestStatus(11, cievidence.StateSuccess, ciTestStart)))
	reader.next(t, ciRevisionApplied, "revision 2, the older success")

	wantHeadAt(t, rig.copied(t, head), 2, true, true)
	wantCopiedStatus(t, rig.copiedStatuses(t, head)["deploy/preview"], failure, 1)
}

// TestARecordedRevisionKeepsEveryFieldOfAStatus: R1. The reader stores the fixture's success
// and then pending status, keeping each context's state, target URL, description, created_at,
// status id, creator login and creator id, and its revision. Each decoded status names a creator,
// so dropping either creator field cannot pass on an empty value in the fixture.
func TestARecordedRevisionKeepsEveryFieldOfAStatus(t *testing.T) {
	t.Parallel()
	rig := newCIRevisionsRig(t)
	reader := rig.startCIReader(t, rig.pool, nil)
	for _, lineNumber := range []int{31, 32} {
		recorded := readRecordedCIRevision(t, lineNumber)
		rev := recorded.revision
		if rev.Head().SHA != "cbbfe0f20fa9e310a8ee618ef1f4974968509cd8" || len(rev.Record.Statuses) == 0 {
			t.Fatalf("fixture line %d must hold the recorded head's statuses, got %s with %d statuses",
				lineNumber, rev.Head(), len(rev.Record.Statuses))
		}
		for _, status := range rev.Record.Statuses {
			if status.CreatorLogin == "" || status.CreatorID == 0 {
				t.Fatalf("fixture line %d status %d has creator login %q and id %d, want both",
					lineNumber, status.ID, status.CreatorLogin, status.CreatorID)
			}
		}
		t.Logf("fixture line %d: %s revision %d, %d statuses", lineNumber, rev.Head(), rev.Seq, len(rev.Record.Statuses))
		rig.publishOn(t, recorded.subject, recorded.data)
		reader.next(t, ciRevisionApplied, "the recorded revision of statuses")
		rig.awaitDurableSettled(t, cievidence.DispatchDurable)

		wantHeadAt(t, rig.copied(t, rev.Head()), int64(rev.Seq), rev.Settled, rev.Complete)
		statuses := rig.copiedStatuses(t, rev.Head())
		if len(statuses) != len(rev.Record.Statuses) {
			t.Fatalf("the copy holds %d statuses, want the fixture's %d", len(statuses), len(rev.Record.Statuses))
		}
		for _, status := range rev.Record.Statuses {
			wantCopiedStatus(t, statuses[status.Context], status, int64(rev.Seq))
		}
	}
}

// holdAfterCIHeadLock holds a reader's transaction once the batch that carries its locked read of
// the head's row (lockCIHeadStatement) has ended, and hands the test that reader's connection then,
// idle in the transaction that holds the lock, so the test can ask the holder's backend what waits
// behind it (heldTx). The package's pauseAfterQuery holds inside the batch, while the batch holds
// the connection and no statement could be sent on it.
type holdAfterCIHeadLock struct {
	once    sync.Once
	held    chan *pgx.Conn
	release chan struct{}
}

// lockedReadBatch marks the context of a batch that carries the locked read.
type lockedReadBatch struct{}

func (h *holdAfterCIHeadLock) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

func (h *holdAfterCIHeadLock) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (h *holdAfterCIHeadLock) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, query := range data.Batch.QueuedQueries {
		if query.SQL == lockCIHeadStatement {
			return context.WithValue(ctx, lockedReadBatch{}, true)
		}
	}
	return ctx
}

func (h *holdAfterCIHeadLock) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (h *holdAfterCIHeadLock) TraceBatchEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchEndData) {
	if ctx.Value(lockedReadBatch{}) == nil || data.Err != nil {
		return
	}
	h.once.Do(func() {
		h.held <- conn
		<-h.release
	})
}

// heldTx is the transaction of a reader holdAfterCIHeadLock holds, as storetest's lock waits read
// it: each sends QueryRow alone, which runs on the held backend, inside its transaction.
type heldTx struct {
	pgx.Tx
	conn *pgx.Conn
}

func (h heldTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return h.conn.QueryRow(ctx, sql, args...)
}

// TestTwoConsumersOfOneHeadKeepTheNewestRevision: R1. Two processes read the durable. The head's
// row stands at revision 1. The first process's reader is held with revision 2 once it has read the
// head's stored revision under the lock of its row. The second process's reader then takes revision
// 3 and waits for that lock behind the first. Once the first is let go, it writes revision 2 and
// commits, and the second then reads revision 2 as the head's and writes revision 3 over it: the
// head holds revision 3's number, flags and evidence.
func TestTwoConsumersOfOneHeadKeepTheNewestRevision(t *testing.T) {
	t.Parallel()
	rig := newCIRevisionsRig(t)
	head := ciTestHead(8)
	seedCIRevision(t, rig.ctx, rig.pool, ciTestRevision(head, 1, []cievidence.CheckRun{ciTestRun(81, cievidence.RunQueued, "", 1)}))

	hold := &holdAfterCIHeadLock{held: make(chan *pgx.Conn, 1), release: make(chan struct{})}
	release := sync.OnceFunc(func() { close(hold.release) })
	first := rig.startCIReader(t, storetest.Traced(t, rig.pool, hold, nil), nil)
	// Registered after the first reader's stop, so it runs first: a reader held after its locked
	// read returns from Run only once the hold is let go.
	t.Cleanup(release)
	second := ciTestRevision(head, 2, []cievidence.CheckRun{ciTestRun(81, cievidence.RunInProgress, "", 2)})
	second.Settled, second.Complete = false, false
	rig.publish(t, second)
	holder := heldTx{conn: testwait.Receive(t, "the first reader to hold the head's row with revision 2", hold.held)}

	secondPool, secondPID := oneConnectionPool(t, rig.pool)
	other := rig.startCIReader(t, secondPool, nil)
	third := ciTestRevision(head, 3, []cievidence.CheckRun{ciTestRun(81, cievidence.RunCompleted, cievidence.ConclusionSuccess, 3)})
	rig.publish(t, third)
	handled, early := storetest.WaitForQueuedBehind(t, holder, secondPID, other.outcomes)
	if early {
		t.Errorf("the second reader finished revision 3 (%s) while the first held the head's row with revision 2: it did not wait for the lock of the head's row",
			ciRevisionOutcomeNames[handled.outcome])
	}

	release()
	first.next(t, ciRevisionApplied, "the first reader's revision 2")
	if !early {
		handled = testwait.Receive(t, "the second reader's revision 3", other.outcomes)
	}
	if handled.outcome != ciRevisionApplied {
		t.Fatalf("the second reader's revision 3 is %s, want applied", ciRevisionOutcomeNames[handled.outcome])
	}
	wantHeadAt(t, rig.copied(t, head), 3, true, true)
	wantCopiedRun(t, rig.copiedRun(t, head), third.Record.CheckRuns[0], false, 3)
}

// seedCIRevision applies rev to the copy in a transaction of its own, as the reader applies a
// revision it takes from the durable at the stream time ciTestStart.
func seedCIRevision(t *testing.T, ctx context.Context, pool *store.Pool, rev cievidence.Revision) {
	t.Helper()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin revision %d of %s: %v", rev.Seq, rev.Head(), err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	applied, err := ApplyCIHeadRevision(ctx, tx, ciHeadRevisionOf(refs.Renames{}, rev, ciTestStart), ciCheckByContract, ciStatusByContract)
	if err != nil || !applied.Applied {
		t.Fatalf("apply revision %d of %s = %+v, %v; want it applied", rev.Seq, rev.Head(), applied, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit revision %d of %s: %v", rev.Seq, rev.Head(), err)
	}
}

// refuseCIHead makes every write of head's row in the copy fail, as a database that refuses the
// write fails it: a trigger of the test's own database raises on it.
func refuseCIHead(t *testing.T, ctx context.Context, pool *store.Pool, head CIHead) {
	t.Helper()
	for _, statement := range []string{
		`create function ci_test_refuse_head() returns trigger language plpgsql as $$
		begin
			raise exception 'this test refuses the write of %', new.head_sha;
		end;
		$$`,
		fmt.Sprintf(`create trigger ci_test_refuse_head before insert or update on ci_heads for each row
			when (new.head_sha = '%s') execute function ci_test_refuse_head()`, head.HeadSHA),
	} {
		if _, err := pool.Exec(ctx, statement); err != nil {
			t.Fatalf("refuse the writes of %s@%s: %v", head.Repo, head.HeadSHA, err)
		}
	}
}

// TestEachHourLogsTheConsumersRevisionCounts: R1, R7. The reader logs one line ci_revisions_hour
// for each span it counts over. At the hour's end: in one hour the reader applies a revision, takes
// the same revision again, which is not newer and writes nothing, takes a message on a head's
// subject that is no revision, and fails to write a revision of another head, which the database
// refuses; at the hour's end it logs one line that counts one of each. At a stop: the reader's
// context ends while a revision is still in its hand, its commit gone through and the write held
// before it returns, so the revision is not yet acknowledged; once the write is let go, the reader
// acknowledges the revision and Run returns, and the one line it logged, of the part of the hour
// before the stop, counts the revision applied.
func TestEachHourLogsTheConsumersRevisionCounts(t *testing.T) {
	t.Parallel()
	t.Run("at the hour's end", func(t *testing.T) {
		t.Parallel()
		rig := newCIRevisionsRig(t)
		refused := ciTestHead(92)
		refuseCIHead(t, rig.ctx, rig.pool, ciKeyOf(refused))
		reader := rig.startCIReader(t, rig.pool, nil)
		head := ciTestHead(91)
		rev := ciTestRevision(head, 1, []cievidence.CheckRun{ciTestRun(911, cievidence.RunCompleted, cievidence.ConclusionSuccess, 1)})
		rig.publish(t, rev)
		reader.took(t, "the revision")
		rig.publish(t, rev)
		reader.took(t, "the same revision again")
		rig.publishOn(t, cievidence.HeadSubject(head), []byte(`{}`))
		reader.took(t, "the message that is no revision")
		rig.publish(t, ciTestRevision(refused, 1, nil))
		reader.took(t, "the revision whose write the database refuses")

		wantHourCounts(t, reader.hour(t), [ciRevisionOutcomes]int{ciRevisionApplied: 1, ciRevisionNotNewer: 1, ciNotARevision: 1, ciRevisionFailed: 1})
	})
	t.Run("at a stop with a revision in hand", func(t *testing.T) {
		t.Parallel()
		rig := newCIRevisionsRig(t)
		hold := &holdAtCommit{afterCommit: true, held: make(chan struct{}), release: make(chan struct{})}
		release := sync.OnceFunc(func() { close(hold.release) })
		reader := rig.startCIReader(t, storetest.Traced(t, rig.pool, hold, nil), nil)
		// Registered after the reader's stop, so it runs first: a reader held after its commit
		// returns from Run only once the hold is let go.
		t.Cleanup(release)
		rig.publish(t, ciTestRevision(ciTestHead(93), 1, []cievidence.CheckRun{ciTestRun(931, cievidence.RunCompleted, cievidence.ConclusionSuccess, 1)}))
		testwait.Receive(t, "the reader's commit of the revision to go through", hold.held)

		reader.stop()
		if err := reader.conn.Flush(); err != nil {
			t.Fatalf("flush the reader's connection: %v", err)
		}
		if info := rig.durable(t, cievidence.DispatchDurable); info.NumAckPending != 1 || info.NumPending != 0 {
			t.Fatalf("once the reader's context ended the durable holds %d messages awaiting acknowledgement and %d pending, want the revision delivered and unacknowledged, still in the reader's hand",
				info.NumAckPending, info.NumPending)
		}
		release()
		reader.next(t, ciRevisionApplied, "the revision in hand at the stop, once its write is let go")
		testwait.Receive(t, "the reader's Run to return once the revision in hand is done with", reader.returned)

		lines := reader.lines(t, ciRevisionsHourLine)
		if len(lines) != 1 {
			t.Fatalf("the stopped reader logged %d lines %s, want one, of the part of the hour before its stop: %v", len(lines), ciRevisionsHourLine, lines)
		}
		wantHourCounts(t, lines[0], [ciRevisionOutcomes]int{ciRevisionApplied: 1})
	})
}

// TestTheRevisionsStreamKeepsARevisionUntilDispatchAcknowledgesIt: R1. The revisions stream, as the
// declaration makes it, has no age limit, refuses a publication when full rather than drop a stored
// revision, and keeps each revision until its consumers acknowledge it (interest retention). A
// revision published while no reader runs stays on the stream, pending on the durable; once the
// reader applies it and acknowledges it, the stream holds it no more.
func TestTheRevisionsStreamKeepsARevisionUntilDispatchAcknowledgesIt(t *testing.T) {
	t.Parallel()
	rig := newCIRevisionsRig(t)
	config := rig.stream(t).Config
	if config.MaxAge != 0 {
		t.Errorf("the revisions stream keeps a message for at most %s, want no age limit: an unacknowledged revision would expire", config.MaxAge)
	}
	if config.Discard != natsgo.DiscardNew {
		t.Errorf("the revisions stream discards %s when full, want %s: a full stream would drop a stored revision", config.Discard, natsgo.DiscardNew)
	}
	if config.Retention != natsgo.InterestPolicy {
		t.Errorf("the revisions stream's retention is %s, want %s: a revision would go before its consumer acknowledged it", config.Retention, natsgo.InterestPolicy)
	}

	head := ciTestHead(10)
	seq := rig.publish(t, ciTestRevision(head, 1, []cievidence.CheckRun{ciTestRun(101, cievidence.RunQueued, "", 1)}))
	if state := rig.stream(t).State; state.Msgs != 1 || state.LastSeq != seq {
		t.Fatalf("with no reader running the stream holds %d messages, the last at %d, want the revision at %d", state.Msgs, state.LastSeq, seq)
	}
	if info := rig.durable(t, cievidence.DispatchDurable); info.NumPending != 1 {
		t.Fatalf("with no reader running the durable holds %d messages pending, want the revision", info.NumPending)
	}

	reader := rig.startCIReader(t, rig.pool, nil)
	reader.next(t, ciRevisionApplied, "the revision, once a reader runs")
	rig.awaitDurableSettled(t, cievidence.DispatchDurable)
	testwait.Until(t, "the stream to hold no message once the reader acknowledged the revision", func() (uint64, bool) {
		msgs := rig.stream(t).State.Msgs
		return msgs, msgs == 0
	})
}

// TestAMessageThatIsNotARevisionIsAcknowledgedAndSkipped: R1. Between revisions 1 and 2 of one
// head, the durable takes a message that is no revision: in each row one of the server's own
// answer to a JetStream API request ($JS.API.INFO) whose reply subject was a subject of the stream,
// the JSON object {} on the head's subject, and bytes that are not JSON there. The reader writes
// nothing of it: both revisions are in the copy in their order, and the copy holds no other head.
// It acknowledges it, counts it (envoy_dispatch_ci_not_a_revision_total, and the hour's line), and
// logs it at ERROR with its subject and stream sequence; within 5 seconds of revision 2's commit
// the durable holds nothing pending and nothing unacknowledged. The acknowledgement wait is 2
// minutes, so a message left unacknowledged stays so through those 5 seconds.
func TestAMessageThatIsNotARevisionIsAcknowledgedAndSkipped(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// publish puts the message on the stream at stream sequence 2, and answers its subject.
		publish func(t *testing.T, rig *ciRevisionsRig, head cievidence.Head) string
	}{
		{"the server's answer to $JS.API.INFO", func(t *testing.T, rig *ciRevisionsRig, _ cievidence.Head) string {
			const forged = cievidence.RevisionsSubjectPrefix + "forged"
			if err := rig.conn.PublishRequest("$JS.API.INFO", forged, nil); err != nil {
				t.Fatalf("ask the JetStream API for its info, answered on %s: %v", forged, err)
			}
			testwait.Until(t, "the server's answer to be stored on the stream", func() (uint64, bool) {
				last := rig.stream(t).State.LastSeq
				return last, last == 2
			})
			return forged
		}},
		{"the JSON object {}", func(t *testing.T, rig *ciRevisionsRig, head cievidence.Head) string {
			rig.publishOn(t, cievidence.HeadSubject(head), []byte(`{}`))
			return cievidence.HeadSubject(head)
		}},
		{"bytes that are not JSON", func(t *testing.T, rig *ciRevisionsRig, head cievidence.Head) string {
			rig.publishOn(t, cievidence.HeadSubject(head), []byte("\x00not JSON at all"))
			return cievidence.HeadSubject(head)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newCIRevisionsRig(t)
			head := ciTestHead(11)
			first := ciTestRevision(head, 1, []cievidence.CheckRun{ciTestRun(111, cievidence.RunInProgress, "", 1)})
			second := ciTestRevision(head, 2, []cievidence.CheckRun{ciTestRun(111, cievidence.RunCompleted, cievidence.ConclusionFailure, 2)})
			rig.publish(t, first)
			subject := row.publish(t, rig, head)
			rig.publish(t, second)

			reader := rig.startCIReader(t, rig.pool, nil)
			counted := reader.notRevisions(t)
			reader.next(t, ciRevisionApplied, "revision 1")
			skipped := reader.took(t, "the message that is no revision")
			reader.next(t, ciRevisionApplied, "revision 2")
			committed := time.Now()
			settled := false
			for !settled {
				info := rig.durable(t, cievidence.DispatchDurable)
				if settled = info.NumAckPending == 0 && info.NumPending == 0; !settled && time.Since(committed) > 5*time.Second {
					t.Fatalf("5 seconds after revision 2's rows committed the durable holds %d messages awaiting acknowledgement and %d pending, want none: the message that is no revision was not acknowledged",
						info.NumAckPending, info.NumPending)
				}
				if !settled {
					testwait.Pause(20 * time.Millisecond)
				}
			}

			if skipped.subject != subject || skipped.streamSeq != 2 {
				t.Errorf("the reader skipped the message on %s at %d, want the one on %s at 2", skipped.subject, skipped.streamSeq, subject)
			}
			wantHeadAt(t, rig.copied(t, head), 2, true, true)
			wantCopiedRun(t, rig.copiedRun(t, head), second.Record.CheckRuns[0], false, 2)
			if heads := rig.headRows(t); heads != 1 {
				t.Errorf("the copy holds %d heads, want only the revisions' one: the message that is no revision wrote a head", heads)
			}
			if grew := reader.notRevisions(t) - counted; grew != 1 {
				t.Errorf("%s grew by %d, want 1", ciNotARevisionMetric, grew)
			}
			logged := false
			for _, line := range reader.lines(t, ciNotARevisionLine) {
				if line["level"] == "ERROR" && line["subject"] == subject && line["stream_seq"] == float64(2) {
					logged = true
				}
			}
			if !logged {
				t.Errorf("the reader logged no ERROR line %q naming the subject %s and the stream sequence 2: %s", ciNotARevisionLine, subject, reader.logs.Lines(ciNotARevisionLine))
			}
			wantHourCounts(t, reader.hour(t), [ciRevisionOutcomes]int{ciRevisionApplied: 2, ciNotARevision: 1})
		})
	}
}

// TestTheFirstRevisionOfAnAskedHeadIsLogged: R2, R7. A results read enrolled a head, and the
// backfill asked intake for it ten minutes ago. The reader's first revision of that head logs one
// line ci_head_backfilled with the repository, the head, the revision number, its complete flag
// and the time since the ask. Its next revision logs none, and neither does the first revision of
// a head the backfill never asked for.
func TestTheFirstRevisionOfAnAskedHeadIsLogged(t *testing.T) {
	t.Parallel()
	rig := newCIRevisionsRig(t)
	asked, unasked := ciTestHead(121), ciTestHead(122)
	askedAt := time.Now().Add(-10 * time.Minute)
	enrollCIHeads(t, rig.ctx, rig.pool, askedAt.Add(-time.Hour), ciKeyOf(asked), ciKeyOf(unasked))
	if err := MarkCIHeadsAsked(rig.ctx, rig.pool, []CIHead{ciKeyOf(asked)}, askedAt); err != nil {
		t.Fatalf("record the ask of %s: %v", asked, err)
	}
	reader := rig.startCIReader(t, rig.pool, nil)
	first := ciTestRevision(asked, 4, nil)
	first.Complete = false
	rig.publish(t, first)
	reader.next(t, ciRevisionApplied, "the asked head's first revision")

	line := reader.line(t, ciHeadBackfilledLine)
	key := ciKeyOf(asked)
	if line["repo"] != key.Repo || line["head"] != key.HeadSHA || line["revision"] != float64(4) || line["complete"] != false {
		t.Errorf("the line %s names %v@%v at revision %v, complete %v; want %s@%s at revision 4, not complete",
			ciHeadBackfilledLine, line["repo"], line["head"], line["revision"], line["complete"], key.Repo, key.HeadSHA)
	}
	if since, _ := line["since_ask"].(float64); time.Duration(since) < 10*time.Minute {
		t.Errorf("the line %s gives %v since the ask, want at least the 10 minutes since it: %v", ciHeadBackfilledLine, time.Duration(since), line)
	}

	rig.publish(t, ciTestRevision(asked, 5, nil))
	reader.next(t, ciRevisionApplied, "the asked head's next revision")
	rig.publish(t, ciTestRevision(unasked, 1, nil))
	reader.next(t, ciRevisionApplied, "the first revision of a head never asked for")
	if lines := reader.lines(t, ciHeadBackfilledLine); len(lines) != 1 {
		t.Errorf("the reader logged %d lines %s, want the one of the asked head's first revision: %v", len(lines), ciHeadBackfilledLine, lines)
	}
}

// TestAnAbsentDurableIsBoundAMinuteLaterAndNoneIsMade: R1. The stream holds no durable of
// Dispatch's. The reader logs the durable's name at ERROR, makes no consumer, and binds again a
// minute later; once provisioning has made the durable, that bind takes the revision waiting on it.
func TestAnAbsentDurableIsBoundAMinuteLaterAndNoneIsMade(t *testing.T) {
	t.Parallel()
	rig := newCIRevisionsStream(t)
	reader := rig.startCIReader(t, rig.pool, nil)
	line := reader.line(t, ciRevisionsUnboundLine)
	if line["level"] != "ERROR" || line["durable"] != cievidence.DispatchDurable {
		t.Errorf("the reader's line of its absent durable is %v, want it at ERROR naming %s", line, cievidence.DispatchDurable)
	}
	reader.clock.AwaitArmed(t, "the end of the reader's hour and its next bind", 2)
	if consumers := rig.stream(t).State.Consumers; consumers != 0 {
		t.Fatalf("the stream holds %d consumers after the reader found its durable absent, want none: the reader makes no consumer", consumers)
	}

	rig.addDurable(t, cievidence.DispatchDurable)
	head := ciTestHead(13)
	rig.publish(t, ciTestRevision(head, 1, nil))
	reader.clock.Advance(time.Minute)
	reader.next(t, ciRevisionApplied, "the revision, once the reader binds the durable a minute later")
	if consumers := rig.stream(t).State.Consumers; consumers != 1 {
		t.Errorf("the stream holds %d consumers, want the durable provisioning made alone", consumers)
	}
}

// TestALostDurableIsBoundAgainUnderTheNameItsFunctionThenGives: R1. The reader takes a revision
// from the durable its name function gives. Provisioning then makes a replacement in the declared
// shape, the function's selection moves to it, and the first durable is deleted. With no restart,
// the reader binds the replacement and takes the next revision from it.
func TestALostDurableIsBoundAgainUnderTheNameItsFunctionThenGives(t *testing.T) {
	t.Parallel()
	rig := newCIRevisionsRig(t)
	var selected atomic.Value
	selected.Store(cievidence.DispatchDurable)
	reader := rig.startCIReader(t, rig.pool, func() string { return selected.Load().(string) })
	head := ciTestHead(14)
	rig.publish(t, ciTestRevision(head, 1, nil))
	reader.next(t, ciRevisionApplied, "revision 1, from the first durable")
	rig.awaitDurableSettled(t, cievidence.DispatchDurable)

	const replacement = cievidence.DispatchDurable + "~next"
	rig.addDurable(t, replacement)
	selected.Store(replacement)
	if err := rig.js.DeleteConsumer(cievidence.RevisionsStream, cievidence.DispatchDurable); err != nil {
		t.Fatalf("delete the first durable: %v", err)
	}
	rig.publish(t, ciTestRevision(head, 2, nil))
	reader.next(t, ciRevisionApplied, "revision 2, from the replacement")
	rig.awaitDurableSettled(t, replacement)
	wantHeadAt(t, rig.copied(t, head), 2, true, true)
}
