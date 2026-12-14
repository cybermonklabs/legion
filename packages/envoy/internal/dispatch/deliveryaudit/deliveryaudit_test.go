package deliveryaudit_test

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/csv"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/deliveryaudit"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/session"
	envoystore "github.com/sjawhar/envoy/internal/store"
)

func TestMain(m *testing.M) { os.Exit(storetest.MainEager(m)) }

// commentColumns is comments.sql's output contract, in order.
var commentColumns = []string{
	"comment_id", "event_id", "owner", "created_at", "published_at", "author", "shape", "reopened",
	"target", "owed_reasons", "addressed", "mention_session_id", "mention_envelope_ids",
	"mention_btw_reply_id", "mention_modes", "mention_state", "mention_error",
	"route_used", "claim_used", "route_source", "mention_attempt_session_id",
}

// recorder is the outbox's NATS boundary: it accepts every envelope, a role forward's included, and
// records each topic under the event it carries, so a test can hold what the outbox sent against
// what it recorded. It is always connected, so its connection never changes.
type recorder struct {
	mu     sync.Mutex
	topics map[string][]string
}

func (r *recorder) WindowUntil(func() time.Time) bus.Sender { return r }

func (r *recorder) Connected() bool { return true }

func (r *recorder) ConnectionChanged() <-chan struct{} { return nil }

func (r *recorder) PublishAsync(item contracts.Envelope) <-chan error {
	r.mu.Lock()
	r.topics[item.SourceEventID] = append(r.topics[item.SourceEventID], item.Topic)
	r.mu.Unlock()
	accepted := make(chan error, 1)
	accepted <- nil
	return accepted
}

// Request takes a role forward to the role's holder, recording the envelope, whose topic is still
// the role's.
func (r *recorder) Request(_ string, item contracts.Envelope, _ bus.RequestOptions) <-chan error {
	return r.PublishAsync(item)
}

// PublishStoredAsync takes a role route kept on the role's kept lane, recording the envelope,
// whose topic is still the role's.
func (r *recorder) PublishStoredAsync(_ string, item contracts.Envelope, _ string) <-chan error {
	return r.PublishAsync(item)
}

func (r *recorder) Probe(time.Duration) error { return nil }

func (r *recorder) sent(eventID string) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.topics[eventID])
}

// heldRoles is the role and session buckets the outbox resolves a role route's holder from
// (outbox.Deps.RoleClaims and Sessions): every role is held by s-heard, a live self-subscribed
// session, so a role route is forwarded to it with a Request the recorder takes. It judges that
// session on the package's own windows, as roles.Buckets does (roles.Windows).
type heldRoles struct{ roles.Windows }

func (heldRoles) RoleClaim(context.Context, string) (envoystore.RoleClaim, error) {
	return envoystore.RoleClaim{HolderSessionID: "s-heard"}, nil
}

func (heldRoles) Holder(context.Context, string) (session.SessionEntry, error) {
	return session.SessionEntry{SelfSubscribed: true, UpdatedAt: time.Now().UnixMilli()}, nil
}

func (heldRoles) LastSeen(string) int64 { return 0 }

// heardEnvelope is the id the listener minted for the accepted mentions in the capture.
const heardEnvelope = "envelope-heard-1"

//go:embed testdata/rows.sql
var fixtureRows string

type rig struct {
	database *store.Store
	broker   *events.Broker
	sent     *recorder
}

func (r *rig) loadRows(t *testing.T, sql string) {
	t.Helper()
	if _, err := r.database.Pool.Exec(t.Context(), sql); err != nil {
		t.Fatalf("load audit fixture: %v", err)
	}
}

// publishAll runs the real outbox until every event is published.
func (r *rig) publishAll(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		outbox.New(outbox.Deps{
			Store: r.database, Publisher: r.sent, Broker: r.broker, Listen: r.database.Pool.Listener,
			RoleClaims: heldRoles{}, Sessions: heldRoles{},
		}).Run(ctx)
	}()
	defer func() {
		cancel()
		<-stopped
	}()
	deadline := time.Now().Add(20 * time.Second)
	for {
		var unpublished int
		if err := r.database.Pool.QueryRow(context.Background(), `
			select count(*) from events
			where published_at is null and coalesce(payload ->> 'pending', 'false') <> 'true'
		`).Scan(&unpublished); err != nil {
			t.Fatalf("count unpublished events: %v", err)
		}
		if unpublished == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the outbox left %d events unpublished", unpublished)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// query runs one statement and returns its column names and its rows, every column read as text.
func (r *rig) query(t *testing.T, statement string, args ...any) ([]string, []map[string]string) {
	t.Helper()
	rows, err := r.database.Pool.Query(context.Background(), statement, args...)
	if err != nil {
		t.Fatalf("run statement: %v\n%s", err, statement)
	}
	defer rows.Close()
	var columns []string
	for _, field := range rows.FieldDescriptions() {
		columns = append(columns, field.Name)
	}
	var result []map[string]string
	for rows.Next() {
		values := make([]string, len(columns))
		targets := make([]any, len(columns))
		for index := range values {
			targets[index] = &values[index]
		}
		if err := rows.Scan(targets...); err != nil {
			t.Fatalf("scan row: %v", err)
		}
		row := map[string]string{}
		for index, column := range columns {
			row[column] = values[index]
		}
		result = append(result, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read rows: %v", err)
	}
	return columns, result
}

// audit runs comments.sql over [from, to) as `envoy-dispatch delivery-audit comments` runs it
// (deliveryaudit.Run, each time in UTC) and reads its CSV back: its one result, whose columns must
// be commentColumns, and that result's rows.
func (r *rig) audit(t *testing.T, from, to time.Time) []map[string]string {
	t.Helper()
	results := readResults(t, r.run(t, deliveryaudit.CommentsSQL, map[string]string{
		"from": from.UTC().Format(time.RFC3339Nano), "to": to.UTC().Format(time.RFC3339Nano),
	}), "comment_id")
	if len(results) != 1 {
		t.Fatalf("comments.sql wrote %d results, want 1", len(results))
	}
	if !slices.Equal(results[0].columns, commentColumns) {
		t.Fatalf("comments.sql columns = %v, want %v", results[0].columns, commentColumns)
	}
	return results[0].rows
}

// run runs script on the rig's database through the subcommand's runner (deliveryaudit.Run), with
// variables as its psql variables, and returns the CSV it wrote.
func (r *rig) run(t *testing.T, script string, variables map[string]string) []byte {
	t.Helper()
	var out bytes.Buffer
	if err := deliveryaudit.Run(context.Background(), r.database.Pool.Config().ConnString(), script, variables, &out); err != nil {
		t.Fatalf("run the script: %v", err)
	}
	return out.Bytes()
}

// result is one statement's result as the runner wrote it: its header, and its rows, each read by
// column name.
type result struct {
	columns []string
	rows    []map[string]string
}

// readResults reads the runner's CSV back with encoding/csv, one result for each header in it: a
// record whose first field is first starts a result, and every record after it, up to the next
// header, is one of its rows, with exactly one field for each of the header's columns.
func readResults(t *testing.T, output []byte, first string) []result {
	t.Helper()
	reader := csv.NewReader(bytes.NewReader(output))
	reader.FieldsPerRecord = -1
	records, err := reader.ReadAll()
	if err != nil {
		t.Fatalf("read the runner's CSV: %v\n%s", err, output)
	}
	var results []result
	for _, record := range records {
		if record[0] == first {
			results = append(results, result{columns: record})
			continue
		}
		if len(results) == 0 {
			t.Fatalf("the runner's CSV has a row before its first header: %q", record)
		}
		current := &results[len(results)-1]
		if len(record) != len(current.columns) {
			t.Fatalf("a row of %d fields under a header of %d: %q under %q", len(record), len(current.columns), record, current.columns)
		}
		row := map[string]string{}
		for index, column := range current.columns {
			row[column] = record[index]
		}
		current.rows = append(current.rows, row)
	}
	return results
}

func (r *rig) eventSeq(t *testing.T, issue, eventType string) int {
	t.Helper()
	var seq int
	if err := r.database.Pool.QueryRow(context.Background(),
		`select max(seq) from events where issue_key = $1 and type = $2`, issue, eventType).Scan(&seq); err != nil {
		t.Fatalf("read %s's %s sequence: %v", issue, eventType, err)
	}
	return seq
}

// rowsFor returns the audit rows of one comment.
func rowsFor(rows []map[string]string, commentID string) []map[string]string {
	var found []map[string]string
	for _, row := range rows {
		if row["comment_id"] == commentID {
			found = append(found, row)
		}
	}
	return found
}

// targetRow returns the single row of commentID for target, failing when there is not exactly one.
func targetRow(t *testing.T, rows []map[string]string, commentID, target string) map[string]string {
	t.Helper()
	var found []map[string]string
	for _, row := range rowsFor(rows, commentID) {
		if row["target"] == target {
			found = append(found, row)
		}
	}
	if len(found) != 1 {
		t.Fatalf("rows of comment %s for target %q = %v, want one (all its rows: %v)", commentID, target, found, rowsFor(rows, commentID))
	}
	return found[0]
}

// expect checks the named columns of row.
func expect(t *testing.T, row map[string]string, want map[string]string) {
	t.Helper()
	for _, column := range slices.Sorted(maps.Keys(want)) {
		if row[column] != want[column] {
			t.Errorf("comment %s target %q: %s = %q, want %q (row %v)", row["comment_id"], row["target"], column, row[column], want[column], row)
		}
	}
}

// expectAddressedAsRecorded checks that the row's addressed column says whether its target's
// subject is a destination the outbox recorded on the comment's event, and that those recorded
// destinations are exactly the topics the outbox sent the event to.
func (r *rig) expectAddressedAsRecorded(t *testing.T, row map[string]string) {
	t.Helper()
	var recorded []string
	if err := r.database.Pool.QueryRow(context.Background(),
		`select published_destinations from events where id = $1::bigint`, row["event_id"]).Scan(&recorded); err != nil {
		t.Fatalf("read event %s's destinations: %v", row["event_id"], err)
	}
	sent := r.sent.sent(row["event_id"])
	if !slices.Equal(slices.Sorted(slices.Values(recorded)), slices.Sorted(slices.Values(sent))) {
		t.Errorf("event %s recorded destinations %v, but the outbox sent it to %v", row["event_id"], recorded, sent)
	}
	subject := ""
	if session, ok := strings.CutPrefix(row["target"], "session:"); ok {
		subject = contracts.LegacyAgentSubject(session)
	} else if role, ok := strings.CutPrefix(row["target"], "role:"); ok {
		subject = contracts.RoleTopicPrefix + role
	}
	want := fmt.Sprint(subject != "" && slices.Contains(recorded, subject))
	if row["addressed"] != want {
		t.Errorf("comment %s target %q: addressed = %q, want %q (destinations %v)", row["comment_id"], row["target"], row["addressed"], want, recorded)
	}
}

func agent(session string) string { return "session:" + session }

// history names the captured issues, document, and comments that the tests read.
type history struct {
	// from precedes the first captured comment: a window from it holds every comment.
	from time.Time
	// (a) The reported case's shape: the issue, the person's anchored root, the session's reply,
	// and the person's reply that reopened the thread the session had resolved.
	threadIssue, root, sessionReply, personReply string
	// (b) The mention whose two attempts the listener refused.
	mention string
	// (c) The person's reply on an ask's thread.
	askReply string
	// (d) The routed issue and its comment.
	routedIssue, routed string
	// (e) The issue whose claim was released, and its comment.
	releasedIssue, released string
	// (f) The project document a session wrote, and a person's comment on it.
	document, documentComment string
	// (g) The comment the outbox has not published.
	unpublished string
	// (h) The ask-thread reply whose BTW mention the listener accepted and the session answered.
	heardReply string
	// (i) The mention of a role.
	roleMention string
	// (j) The comment that mentions its issue's claimant.
	claimantMention string
	// (k) The role mention whose newest attempt is kept for the role's first holder.
	keptMention string
}

// seedHistory restores the API's captured rows, runs the real outbox, then restores the rows
// captured after publication.
func seedHistory(t *testing.T) (*rig, history) {
	t.Helper()
	r := &rig{database: storetest.Open(t), broker: events.NewBroker(), sent: &recorder{topics: map[string][]string{}}}
	before, after, ok := strings.Cut(fixtureRows, "-- After the outbox stops.\n")
	if !ok {
		t.Fatal("audit fixture has no boundary between the rows before and after publication")
	}
	r.loadRows(t, before)
	r.publishAll(t)
	r.loadRows(t, after)

	return r, history{
		from:            time.Date(2026, 12, 2, 21, 59, 0, 0, time.UTC),
		threadIssue:     "ACME-1",
		root:            "cf542b8a-ea8b-40b4-be67-d499258acb60",
		sessionReply:    "3a86c30b-872b-4ff0-b850-c135b698d89d",
		personReply:     "54dd62f0-d24c-40fa-8253-b80e439d123e",
		mention:         "02c9d510-a749-4d66-9751-8175a1946a81",
		askReply:        "0ca69c3b-2693-4f79-ba39-6a0a9993b62f",
		routedIssue:     "ACME-4",
		routed:          "d05708b8-c80d-482f-a409-6d9f56cd7bce",
		releasedIssue:   "ACME-5",
		released:        "6757fb25-0628-4b96-a3eb-06801995c225",
		document:        "fd4eb3ab-71a6-4f74-b361-6cc4d39329bd",
		documentComment: "45217d80-27d8-4235-8a3b-399c3efae15c",
		unpublished:     "3c28302a-e787-49b5-9484-ee76352c80ba",
		heardReply:      "d6fcfac7-839e-466c-8525-28aa0590f977",
		roleMention:     "28540500-7684-45d7-a641-aba10dce722e",
		claimantMention: "602e493f-50f0-41bf-991d-9ddf59431435",
		keptMention:     "ec9fa004-d785-4659-88ef-6e5f979fd634",
	}
}

func TestCommentsSQLReadsWhomEachPersonsCommentWasOwedAndWhomItReached(t *testing.T) {
	r, h := seedHistory(t)
	rows := r.audit(t, h.from, time.Now().Add(time.Minute))
	ordered := slices.IsSortedFunc(rows, func(a, b map[string]string) int {
		return strings.Compare(a["created_at"]+a["comment_id"]+"\x00"+a["target"], b["created_at"]+b["comment_id"]+"\x00"+b["target"])
	})
	if !ordered {
		t.Errorf("rows are not ordered by created_at, comment_id, target: %v", rows)
	}
	for _, row := range rows {
		if row["author"] != "alice" {
			t.Errorf("row of a comment by %q: %v; only a person's comments are listed", row["author"], row)
		}
	}
	threadClaim := fmt.Sprintf("%d;claim=%d", r.eventSeq(t, h.threadIssue, "issue.created"), r.eventSeq(t, h.threadIssue, "issue.claimed"))

	t.Run("a person's reply that reopens a session's resolved thread is owed to the claimant", func(t *testing.T) {
		if got := rowsFor(rows, h.personReply); len(got) != 1 {
			t.Fatalf("rows of the person's reply = %v, want one: the claimant", got)
		}
		row := targetRow(t, rows, h.personReply, agent("s-claimant"))
		expect(t, row, map[string]string{
			"owner": h.threadIssue, "shape": "reply", "reopened": "true",
			"owed_reasons": "claimant", "route_used": "", "claim_used": "session:s-claimant",
			"route_source": threadClaim, "mention_state": "", "mention_error": "",
			"mention_session_id": "", "mention_envelope_ids": "", "mention_btw_reply_id": "", "mention_modes": "",
			"mention_attempt_session_id": "",
		})
		if row["event_id"] == "" || row["published_at"] == "" {
			t.Errorf("the reply's row names no published event: %v", row)
		}
		// The outbox sends a person's comment on a claimed, unrouted issue to the claimant, so the
		// row reads addressed, as the event's published_destinations records it.
		r.expectAddressedAsRecorded(t, row)
		expect(t, row, map[string]string{"addressed": "true"})
		rootRow := targetRow(t, rows, h.root, agent("s-claimant"))
		expect(t, rootRow, map[string]string{"shape": "anchored", "reopened": "false", "owed_reasons": "claimant"})
		if rows := rowsFor(rows, h.sessionReply); len(rows) != 0 {
			t.Errorf("the session's reply is listed: %v", rows)
		}
	})

	t.Run("a mention whose attempts failed lists each attempt's mode, with an empty envelope id for each", func(t *testing.T) {
		row := targetRow(t, rows, h.mention, agent("s-mention"))
		expect(t, row, map[string]string{
			"shape": "conversation", "owed_reasons": "mention", "mention_session_id": "s-mention",
			"mention_state": "failed", "mention_modes": "steer,btw", "mention_envelope_ids": ",",
			"mention_btw_reply_id": "", "claim_used": "", "route_used": "", "mention_attempt_session_id": "s-mention",
		})
		if row["mention_error"] == "" {
			t.Errorf("the failed mention's row carries no error: %v", row)
		}
		r.expectAddressedAsRecorded(t, row)
	})

	t.Run("a sent BTW mention carries the envelope the listener minted, the mode and the side turn's reply", func(t *testing.T) {
		row := targetRow(t, rows, h.heardReply, agent("s-heard"))
		expect(t, row, map[string]string{
			"shape": "ask_thread", "owed_reasons": "mention", "mention_session_id": "s-heard",
			"mention_state": "sent", "mention_error": "", "mention_modes": "btw",
			"mention_envelope_ids": heardEnvelope, "mention_attempt_session_id": "s-heard",
		})
		_, recorded := r.query(t, `
			select envelope_id, delivery, reply_id::text as reply_id from comment_deliveries
			where comment_id = $1 and target = 'session:s-heard' order by attempt
		`, h.heardReply)
		if len(recorded) != 1 || recorded[0]["reply_id"] == "" || recorded[0]["reply_id"] != row["mention_btw_reply_id"] {
			t.Errorf("comment_deliveries = %v, want one attempt whose reply is the row's mention_btw_reply_id: %v", recorded, row)
		}
		asker := targetRow(t, rows, h.heardReply, agent("s-heard-asker"))
		expect(t, asker, map[string]string{
			"owed_reasons": "asker;follower", "mention_state": "", "mention_session_id": "",
			"mention_envelope_ids": "", "mention_btw_reply_id": "", "mention_modes": "", "mention_attempt_session_id": "",
		})
	})

	t.Run("a mention of a role is the role's pair and names the session it resolved to", func(t *testing.T) {
		got := rowsFor(rows, h.roleMention)
		if len(got) != 1 {
			t.Fatalf("rows of the role mention = %v, want one: the role", got)
		}
		row := targetRow(t, rows, h.roleMention, "role:lead")
		expect(t, row, map[string]string{
			"owed_reasons": "mention", "mention_session_id": "s-heard", "mention_state": "sent",
			"mention_envelope_ids": heardEnvelope, "mention_modes": "steer", "mention_btw_reply_id": "",
			"mention_attempt_session_id": "s-heard",
		})
		r.expectAddressedAsRecorded(t, row)
	})

	t.Run("a claimant the comment also mentions is one pair owed for both reasons", func(t *testing.T) {
		got := rowsFor(rows, h.claimantMention)
		if len(got) != 1 {
			t.Fatalf("rows of the comment that mentions its claimant = %v, want one", got)
		}
		row := targetRow(t, rows, h.claimantMention, agent("s-heard"))
		expect(t, row, map[string]string{
			"owed_reasons": "claimant;mention", "claim_used": "session:s-heard", "mention_session_id": "s-heard",
			"mention_state": "sent", "mention_envelope_ids": heardEnvelope, "mention_modes": "steer",
			"mention_attempt_session_id": "s-heard",
		})
		r.expectAddressedAsRecorded(t, row)
	})

	t.Run("a role mention whose newest attempt is kept for the role names no attempt session, though it resolved to one", func(t *testing.T) {
		row := targetRow(t, rows, h.keptMention, "role:lead")
		expect(t, row, map[string]string{
			"mention_session_id": "s-heard", "mention_attempt_session_id": "", "mention_state": "queued",
			"mention_modes": "steer,steer",
		})
	})

	t.Run("an ask-thread reply is owed to the asker and the followers as they stood when it was published", func(t *testing.T) {
		got := rowsFor(rows, h.askReply)
		targets := []string{}
		for _, row := range got {
			targets = append(targets, row["target"])
		}
		sort.Strings(targets)
		if want := []string{agent("s-asker"), agent("s-stay")}; !slices.Equal(targets, want) {
			t.Fatalf("targets of the ask reply = %v, want %v: not s-gone, who left before it, nor s-late, who joined after", targets, want)
		}
		asker := targetRow(t, rows, h.askReply, agent("s-asker"))
		expect(t, asker, map[string]string{"shape": "ask_thread", "owed_reasons": "asker;follower", "addressed": "true"})
		r.expectAddressedAsRecorded(t, asker)
		stay := targetRow(t, rows, h.askReply, agent("s-stay"))
		expect(t, stay, map[string]string{"owed_reasons": "follower", "addressed": "true"})
		r.expectAddressedAsRecorded(t, stay)
	})

	t.Run("a routed issue's comment is owed to the route, and its claimant is addressed without being owed", func(t *testing.T) {
		got := rowsFor(rows, h.routed)
		if len(got) != 2 {
			t.Fatalf("rows of the routed comment = %v, want two: the route, and the claimant #2225's claimant route reaches", got)
		}
		row := targetRow(t, rows, h.routed, "role:reviewer")
		expect(t, row, map[string]string{
			"owed_reasons": "route", "addressed": "true",
			"route_used": "role:reviewer", "claim_used": "session:s-worker",
			"route_source": fmt.Sprint(r.eventSeq(t, h.routedIssue, "issue.updated")),
		})
		r.expectAddressedAsRecorded(t, row)
		claimant := targetRow(t, rows, h.routed, agent("s-worker"))
		expect(t, claimant, map[string]string{"owed_reasons": "addressed-only", "addressed": "true"})
		r.expectAddressedAsRecorded(t, claimant)
	})

	t.Run("a comment on an unrouted issue with its claim released has one row and no target", func(t *testing.T) {
		got := rowsFor(rows, h.released)
		if len(got) != 1 {
			t.Fatalf("rows of the comment on the released issue = %v, want one", got)
		}
		expect(t, got[0], map[string]string{
			"target": "", "owed_reasons": "", "addressed": "false",
			"route_used": "", "claim_used": "",
			"route_source": fmt.Sprintf("%d;claim=%d", r.eventSeq(t, h.releasedIssue, "issue.created"), r.eventSeq(t, h.releasedIssue, "issue.released")),
		})
	})

	t.Run("a comment on a project document is addressed to the session that wrote it, owed to nobody", func(t *testing.T) {
		var slug string
		if err := r.database.Pool.QueryRow(context.Background(), `select slug from artifacts where id = $1`, h.document).Scan(&slug); err != nil {
			t.Fatalf("read the document's slug: %v", err)
		}
		row := targetRow(t, rows, h.documentComment, agent("s-writer"))
		expect(t, row, map[string]string{
			"owner": "ACME/" + slug, "shape": "anchored", "owed_reasons": "addressed-only", "addressed": "true",
			"route_used": "", "claim_used": "", "route_source": "",
		})
		r.expectAddressedAsRecorded(t, row)
	})

	t.Run("an unpublished comment has no published_at and is read as at its event's creation", func(t *testing.T) {
		row := targetRow(t, rows, h.unpublished, agent("s-claimant"))
		expect(t, row, map[string]string{
			"published_at": "", "owed_reasons": "claimant", "addressed": "false", "route_source": threadClaim,
		})
		if row["event_id"] == "" {
			t.Errorf("the unpublished comment's row names no event: %v", row)
		}
	})

	t.Run("a window that ends before the comments lists none of them", func(t *testing.T) {
		if early := r.audit(t, h.from.Add(-time.Hour), h.from); len(early) != 0 {
			t.Errorf("rows before any comment = %v", early)
		}
	})
}

// traceSections is trace.sql's five results, in the order it writes them: each one's section, the
// value of the first column of each of its rows, and its header.
var traceSections = []struct {
	section string
	columns []string
}{
	{"transaction_events", []string{"section", "event_id", "seq", "type", "actor", "notify", "created_at", "published_at", "published_destinations", "refused_destinations"}},
	{"comment_mentions", []string{"section", "target", "delivery", "resolved_session_id"}},
	{"comment_deliveries", []string{"section", "target", "attempt", "delivery", "session_id", "state", "error", "resolve_error", "envelope_id", "duplicate", "created_at"}},
	{"issue_state", []string{"section", "issue", "as_of", "route_used", "route_source", "claim_used", "claim_source", "route_now", "claim_now", "closed_now"}},
	{"thread", []string{"section", "kind", "id", "is_comment", "author", "created_at", "resolved", "resolved_by", "resolved_at", "ask_state"}},
}

// trace.sql, run as `envoy-dispatch delivery-audit trace` runs it (deliveryaudit.Run), writes its
// five results one after the other, each with its header, as psql does: a result with no row is
// its header alone, and every row stands under the header of its own section. Over the history
// the comments test reads, the person's reply that reopened its thread shows its transaction, the
// claimant it was owed to and its thread, and the refused mention shows its mention and both of
// its refused attempts.
func TestTheTraceWritesItsFiveSectionsInOrder(t *testing.T) {
	r, h := seedHistory(t)
	trace := func(t *testing.T, comment string) map[string][]map[string]string {
		t.Helper()
		results := readResults(t, r.run(t, deliveryaudit.TraceSQL, map[string]string{"comment": comment}), "section")
		if len(results) != len(traceSections) {
			t.Fatalf("trace.sql wrote %d results, want %d", len(results), len(traceSections))
		}
		sections := map[string][]map[string]string{}
		for index, want := range traceSections {
			got := results[index]
			if !slices.Equal(got.columns, want.columns) {
				t.Errorf("result %d's header = %v, want %s's %v", index+1, got.columns, want.section, want.columns)
			}
			for _, row := range got.rows {
				if row["section"] != want.section {
					t.Errorf("result %d, %s, holds a row of section %q: %v", index+1, want.section, row["section"], row)
				}
			}
			sections[want.section] = got.rows
		}
		return sections
	}
	column := func(rows []map[string]string, columns ...string) []string {
		values := []string{}
		for _, row := range rows {
			var parts []string
			for _, name := range columns {
				parts = append(parts, row[name])
			}
			values = append(values, strings.Join(parts, " "))
		}
		return values
	}

	t.Run("the reply that reopened its thread shows its transaction, the claimant and its thread, and no mention", func(t *testing.T) {
		sections := trace(t, h.personReply)
		if got, want := column(sections["transaction_events"], "type"), []string{"comment.reopened", "comment.created"}; !slices.Equal(got, want) {
			t.Errorf("the reply's transaction = %v, want %v", got, want)
		}
		if state := sections["issue_state"]; len(state) != 1 || state[0]["claim_used"] != "session:s-claimant" || state[0]["route_used"] != "" {
			t.Errorf("issue_state = %v, want the claimant and no route", state)
		}
		if got, want := column(sections["thread"], "kind", "author"), []string{"root user:alice", "reply session:s-claimant", "reply user:alice"}; !slices.Equal(got, want) {
			t.Errorf("thread = %v, want %v", got, want)
		}
		if mentions := sections["comment_mentions"]; len(mentions) != 0 {
			t.Errorf("the reply mentioned nobody, but comment_mentions = %v", mentions)
		}
		if deliveries := sections["comment_deliveries"]; len(deliveries) != 0 {
			t.Errorf("the reply mentioned nobody, but comment_deliveries = %v", deliveries)
		}
	})

	t.Run("the refused mention shows its mention and both of its attempts, each with its error", func(t *testing.T) {
		sections := trace(t, h.mention)
		if got, want := column(sections["comment_mentions"], "target", "resolved_session_id"), []string{"session:s-mention s-mention"}; !slices.Equal(got, want) {
			t.Errorf("comment_mentions = %v, want %v", got, want)
		}
		deliveries := sections["comment_deliveries"]
		if got, want := column(deliveries, "target", "attempt", "delivery", "state"), []string{"session:s-mention 1 steer failed", "session:s-mention 2 btw failed"}; !slices.Equal(got, want) {
			t.Errorf("comment_deliveries = %v, want %v", got, want)
		}
		for _, attempt := range deliveries {
			if attempt["error"] == "" && attempt["resolve_error"] == "" {
				t.Errorf("a refused attempt carries no error: %v", attempt)
			}
		}
		if got := column(sections["transaction_events"], "type"); !slices.Contains(got, "comment.created") {
			t.Errorf("the mention's transaction = %v, want its comment.created", got)
		}
		if got, want := column(sections["thread"], "kind", "author", "is_comment"), []string{"root user:alice true"}; !slices.Equal(got, want) {
			t.Errorf("thread = %v, want %v", got, want)
		}
	})
}

// psqlFixture is the query whose psql --csv output testdata/psql-csv.csv holds.
const psqlFixture = `select null::text as a, ''::text as b, ' s'::text as c, 't '::text as d, 'x,y'::text as e, 'q"q'::text as f, E'l\nl'::text as g, true as h, 1.5 as i, array['a','b'] as j, array['a b','c,d'] as k, '2026-10-01T00:00:00Z'::timestamptz at time zone 'UTC' as l, ''::text as "m n"`

// The runner writes a result in the bytes psql --csv writes. testdata/psql-csv.csv is what the
// real psql (PostgreSQL 18.7) wrote for psqlFixture over a test Postgres, run as
//
//	psql "$LEGION_TEST_PG_DSN" -X -q --csv -c "select null::text as a, ''::text as b, ' s'::text as c, 't '::text as d, 'x,y'::text as e, 'q\"q'::text as f, E'l\nl'::text as g, true as h, 1.5 as i, array['a','b'] as j, array['a b','c,d'] as k, '2026-10-01T00:00:00Z'::timestamptz at time zone 'UTC' as l, ''::text as \"m n\""
//
// A NULL and an empty text are both an empty field; a leading or a trailing space is written bare;
// a comma, a double quote or a line break quotes its field, a double quote doubled; true is t, and
// a number, an array and a timestamp are the server's text form. psql also quotes a field that is
// exactly \. and no other backslash, and a CR: the second row is what the same psql wrote for
//
//	psql "$LEGION_TEST_PG_DSN" -X -q --csv -c "select '\\.' as x, 'a\\b' as y, E'c\\rd' as z"
func TestTheAuditWritesCSVAsPsqlDoes(t *testing.T) {
	databaseURL := storetest.Open(t).Pool.Config().ConnString()
	fixture, err := os.ReadFile(filepath.Join("testdata", "psql-csv.csv"))
	if err != nil {
		t.Fatalf("read psql's output: %v", err)
	}
	for _, row := range []struct {
		query string
		psql  string
	}{
		{psqlFixture, string(fixture)},
		{`select '\.' as x, 'a\b' as y, E'c\rd' as z`, "x,y,z\n\"\\.\",a\\b,\"c\rd\"\n"},
	} {
		var out bytes.Buffer
		if err := deliveryaudit.Run(context.Background(), databaseURL, row.query, nil, &out); err != nil {
			t.Fatalf("run %s: %v", row.query, err)
		}
		if out.String() != row.psql {
			t.Errorf("the runner wrote %q for %s, psql wrote %q", out.String(), row.query, row.psql)
		}
	}
}

// The runner runs a script in one read-only transaction: a statement that writes is refused with
// SQLSTATE 25006 (read_only_sql_transaction), the error the runner returns unwraps to it, the
// result of the statement before it stays written, and the write is not made.
func TestTheAuditRunsInAReadOnlyTransaction(t *testing.T) {
	database := storetest.Open(t)
	var out bytes.Buffer
	err := deliveryaudit.Run(context.Background(), database.Pool.Config().ConnString(),
		"select 'kept' as earlier;\ncreate table delivery_audit_wrote (id int);\n", nil, &out)
	var refusal *pgconn.PgError
	if !errors.As(err, &refusal) || refusal.Code != "25006" {
		t.Fatalf("a script that writes: err = %v, want a refusal with SQLSTATE 25006 (read_only_sql_transaction)", err)
	}
	if out.String() != "earlier\nkept\n" {
		t.Errorf("the runner wrote %q, want the result of the statement before the write", out.String())
	}
	var absent bool
	if err := database.Pool.QueryRow(context.Background(), `select to_regclass('delivery_audit_wrote') is null`).Scan(&absent); err != nil {
		t.Fatalf("look for the table the script would have made: %v", err)
	}
	if !absent {
		t.Error("the table the refused statement would have made exists")
	}
}

// A statement that fails after Postgres has sent its header and its first row writes nothing of
// its result to out; the result of the statement before it stays written, as psql's does.
func TestAStatementThatFailsWritesNothingOfItsResult(t *testing.T) {
	database := storetest.Open(t)
	var out bytes.Buffer
	err := deliveryaudit.Run(context.Background(), database.Pool.Config().ConnString(),
		"select 1 as a;\nselect 1/(x-2) as b from generate_series(1,3) as g(x);\n", nil, &out)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "22012" {
		t.Fatalf("a statement that divides by zero: err = %v, want a *pgconn.PgError with SQLSTATE 22012", err)
	}
	if out.String() != "a\n1\n" {
		t.Errorf("the runner wrote %q, want %q (only the first statement's result)", out.String(), "a\n1\n")
	}
}
