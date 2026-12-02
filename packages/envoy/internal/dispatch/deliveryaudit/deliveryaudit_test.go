package deliveryaudit_test

import (
	"context"
	_ "embed"
	"fmt"
	"maps"
	"os"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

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

func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }

// commentColumns is comments.sql's output contract, in order.
var commentColumns = []string{
	"comment_id", "event_id", "owner", "created_at", "published_at", "author", "shape", "reopened",
	"target", "owed_reasons", "addressed", "mention_session_id", "mention_envelope_ids",
	"mention_btw_reply_id", "mention_modes", "mention_state", "mention_error",
	"route_used", "claim_used", "route_source",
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

func (r *rig) audit(t *testing.T, from, to time.Time) []map[string]string {
	t.Helper()
	statement, err := bind(deliveryaudit.CommentsSQL, "from", "to")
	if err != nil {
		t.Fatalf("bind comments.sql: %v", err)
	}
	columns, rows := r.query(t, statement, from, to)
	if !slices.Equal(columns, commentColumns) {
		t.Fatalf("comments.sql columns = %v, want %v", columns, commentColumns)
	}
	return rows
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

func TestCommentsSQLReadsWhomEachPersonsCommentWasOwedAndWhomItReached(t *testing.T) {
	r := &rig{database: storetest.Open(t), broker: events.NewBroker(), sent: &recorder{topics: map[string][]string{}}}
	before, after, ok := strings.Cut(fixtureRows, "-- After the outbox stops.\n")
	if !ok {
		t.Fatal("audit fixture has no boundary between the rows before and after publication")
	}
	r.loadRows(t, before)
	r.publishAll(t)
	r.loadRows(t, after)

	const (
		threadIssue     = "ACME-1"
		root            = "cf542b8a-ea8b-40b4-be67-d499258acb60"
		sessionReply    = "3a86c30b-872b-4ff0-b850-c135b698d89d"
		personReply     = "54dd62f0-d24c-40fa-8253-b80e439d123e"
		mention         = "02c9d510-a749-4d66-9751-8175a1946a81"
		askReply        = "0ca69c3b-2693-4f79-ba39-6a0a9993b62f"
		routedIssue     = "ACME-4"
		routed          = "d05708b8-c80d-482f-a409-6d9f56cd7bce"
		releasedIssue   = "ACME-5"
		released        = "6757fb25-0628-4b96-a3eb-06801995c225"
		document        = "fd4eb3ab-71a6-4f74-b361-6cc4d39329bd"
		documentComment = "45217d80-27d8-4235-8a3b-399c3efae15c"
		heardReply      = "d6fcfac7-839e-466c-8525-28aa0590f977"
		roleMention     = "28540500-7684-45d7-a641-aba10dce722e"
		claimantMention = "602e493f-50f0-41bf-991d-9ddf59431435"
		unpublished     = "3c28302a-e787-49b5-9484-ee76352c80ba"
	)
	from := time.Date(2026, 12, 2, 21, 59, 0, 0, time.UTC)
	rows := r.audit(t, from, time.Now().Add(time.Minute))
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
	threadClaim := fmt.Sprintf("%d;claim=%d", r.eventSeq(t, threadIssue, "issue.created"), r.eventSeq(t, threadIssue, "issue.claimed"))

	t.Run("a person's reply that reopens a session's resolved thread is owed to the claimant", func(t *testing.T) {
		if got := rowsFor(rows, personReply); len(got) != 1 {
			t.Fatalf("rows of the person's reply = %v, want one: the claimant", got)
		}
		row := targetRow(t, rows, personReply, agent("s-claimant"))
		expect(t, row, map[string]string{
			"owner": threadIssue, "shape": "reply", "reopened": "true",
			"owed_reasons": "claimant", "route_used": "", "claim_used": "session:s-claimant",
			"route_source": threadClaim, "mention_state": "", "mention_error": "",
			"mention_session_id": "", "mention_envelope_ids": "", "mention_btw_reply_id": "", "mention_modes": "",
		})
		if row["event_id"] == "" || row["published_at"] == "" {
			t.Errorf("the reply's row names no published event: %v", row)
		}
		// The outbox sends a person's comment on a claimed, unrouted issue to the claimant, so the
		// row reads addressed, as the event's published_destinations records it.
		r.expectAddressedAsRecorded(t, row)
		expect(t, row, map[string]string{"addressed": "true"})
		rootRow := targetRow(t, rows, root, agent("s-claimant"))
		expect(t, rootRow, map[string]string{"shape": "anchored", "reopened": "false", "owed_reasons": "claimant"})
		if rows := rowsFor(rows, sessionReply); len(rows) != 0 {
			t.Errorf("the session's reply is listed: %v", rows)
		}
	})

	t.Run("a mention whose attempts failed lists each attempt's mode, with an empty envelope id for each", func(t *testing.T) {
		row := targetRow(t, rows, mention, agent("s-mention"))
		expect(t, row, map[string]string{
			"shape": "conversation", "owed_reasons": "mention", "mention_session_id": "s-mention",
			"mention_state": "failed", "mention_modes": "steer,btw", "mention_envelope_ids": ",",
			"mention_btw_reply_id": "", "claim_used": "", "route_used": "",
		})
		if row["mention_error"] == "" {
			t.Errorf("the failed mention's row carries no error: %v", row)
		}
		r.expectAddressedAsRecorded(t, row)
	})

	t.Run("a sent BTW mention carries the envelope the listener minted, the mode and the side turn's reply", func(t *testing.T) {
		row := targetRow(t, rows, heardReply, agent("s-heard"))
		expect(t, row, map[string]string{
			"shape": "ask_thread", "owed_reasons": "mention", "mention_session_id": "s-heard",
			"mention_state": "sent", "mention_error": "", "mention_modes": "btw",
			"mention_envelope_ids": heardEnvelope,
		})
		_, recorded := r.query(t, `
			select envelope_id, delivery, reply_id::text as reply_id from comment_deliveries
			where comment_id = $1 and target = 'session:s-heard' order by attempt
		`, heardReply)
		if len(recorded) != 1 || recorded[0]["reply_id"] == "" || recorded[0]["reply_id"] != row["mention_btw_reply_id"] {
			t.Errorf("comment_deliveries = %v, want one attempt whose reply is the row's mention_btw_reply_id: %v", recorded, row)
		}
		asker := targetRow(t, rows, heardReply, agent("s-heard-asker"))
		expect(t, asker, map[string]string{
			"owed_reasons": "asker;follower", "mention_state": "", "mention_session_id": "",
			"mention_envelope_ids": "", "mention_btw_reply_id": "", "mention_modes": "",
		})
	})

	t.Run("a mention of a role is the role's pair and names the session it resolved to", func(t *testing.T) {
		got := rowsFor(rows, roleMention)
		if len(got) != 1 {
			t.Fatalf("rows of the role mention = %v, want one: the role", got)
		}
		row := targetRow(t, rows, roleMention, "role:lead")
		expect(t, row, map[string]string{
			"owed_reasons": "mention", "mention_session_id": "s-heard", "mention_state": "sent",
			"mention_envelope_ids": heardEnvelope, "mention_modes": "steer", "mention_btw_reply_id": "",
		})
		r.expectAddressedAsRecorded(t, row)
	})

	t.Run("a claimant the comment also mentions is one pair owed for both reasons", func(t *testing.T) {
		got := rowsFor(rows, claimantMention)
		if len(got) != 1 {
			t.Fatalf("rows of the comment that mentions its claimant = %v, want one", got)
		}
		row := targetRow(t, rows, claimantMention, agent("s-heard"))
		expect(t, row, map[string]string{
			"owed_reasons": "claimant;mention", "claim_used": "session:s-heard", "mention_session_id": "s-heard",
			"mention_state": "sent", "mention_envelope_ids": heardEnvelope, "mention_modes": "steer",
		})
		r.expectAddressedAsRecorded(t, row)
	})

	t.Run("an ask-thread reply is owed to the asker and the followers as they stood when it was published", func(t *testing.T) {
		got := rowsFor(rows, askReply)
		targets := []string{}
		for _, row := range got {
			targets = append(targets, row["target"])
		}
		sort.Strings(targets)
		if want := []string{agent("s-asker"), agent("s-stay")}; !slices.Equal(targets, want) {
			t.Fatalf("targets of the ask reply = %v, want %v: not s-gone, who left before it, nor s-late, who joined after", targets, want)
		}
		asker := targetRow(t, rows, askReply, agent("s-asker"))
		expect(t, asker, map[string]string{"shape": "ask_thread", "owed_reasons": "asker;follower", "addressed": "true"})
		r.expectAddressedAsRecorded(t, asker)
		stay := targetRow(t, rows, askReply, agent("s-stay"))
		expect(t, stay, map[string]string{"owed_reasons": "follower", "addressed": "true"})
		r.expectAddressedAsRecorded(t, stay)
	})

	t.Run("a routed issue's comment is owed to the route, and its claimant is addressed without being owed", func(t *testing.T) {
		got := rowsFor(rows, routed)
		if len(got) != 2 {
			t.Fatalf("rows of the routed comment = %v, want two: the route, and the claimant #2225's claimant route reaches", got)
		}
		row := targetRow(t, rows, routed, "role:reviewer")
		expect(t, row, map[string]string{
			"owed_reasons": "route", "addressed": "true",
			"route_used": "role:reviewer", "claim_used": "session:s-worker",
			"route_source": fmt.Sprint(r.eventSeq(t, routedIssue, "issue.updated")),
		})
		r.expectAddressedAsRecorded(t, row)
		claimant := targetRow(t, rows, routed, agent("s-worker"))
		expect(t, claimant, map[string]string{"owed_reasons": "addressed-only", "addressed": "true"})
		r.expectAddressedAsRecorded(t, claimant)
	})

	t.Run("a comment on an unrouted issue with its claim released has one row and no target", func(t *testing.T) {
		got := rowsFor(rows, released)
		if len(got) != 1 {
			t.Fatalf("rows of the comment on the released issue = %v, want one", got)
		}
		expect(t, got[0], map[string]string{
			"target": "", "owed_reasons": "", "addressed": "false",
			"route_used": "", "claim_used": "",
			"route_source": fmt.Sprintf("%d;claim=%d", r.eventSeq(t, releasedIssue, "issue.created"), r.eventSeq(t, releasedIssue, "issue.released")),
		})
	})

	t.Run("a comment on a project document is addressed to the session that wrote it, owed to nobody", func(t *testing.T) {
		var slug string
		if err := r.database.Pool.QueryRow(context.Background(), `select slug from artifacts where id = $1`, document).Scan(&slug); err != nil {
			t.Fatalf("read the document's slug: %v", err)
		}
		row := targetRow(t, rows, documentComment, agent("s-writer"))
		expect(t, row, map[string]string{
			"owner": "ACME/" + slug, "shape": "anchored", "owed_reasons": "addressed-only", "addressed": "true",
			"route_used": "", "claim_used": "", "route_source": "",
		})
		r.expectAddressedAsRecorded(t, row)
	})

	t.Run("an unpublished comment has no published_at and is read as at its event's creation", func(t *testing.T) {
		row := targetRow(t, rows, unpublished, agent("s-claimant"))
		expect(t, row, map[string]string{
			"published_at": "", "owed_reasons": "claimant", "addressed": "false", "route_source": threadClaim,
		})
		if row["event_id"] == "" {
			t.Errorf("the unpublished comment's row names no event: %v", row)
		}
	})

	t.Run("a window that ends before the comments lists none of them", func(t *testing.T) {
		if early := r.audit(t, from.Add(-time.Hour), from); len(early) != 0 {
			t.Errorf("rows before any comment = %v", early)
		}
	})

	t.Run("trace.sql shows the reply's transaction, mentions, issue state and thread", func(t *testing.T) {
		script, err := bind(deliveryaudit.TraceSQL, "comment")
		if err != nil {
			t.Fatalf("bind trace.sql: %v", err)
		}
		sections := map[string][]map[string]string{}
		statements := splitStatements(script)
		if len(statements) != 5 {
			t.Fatalf("trace.sql has %d statements, want 5", len(statements))
		}
		for _, statement := range statements {
			columns, result := r.query(t, statement, personReply)
			if len(columns) == 0 || columns[0] != "section" {
				t.Fatalf("a trace.sql result does not begin with its section: %v", columns)
			}
			for _, row := range result {
				sections[row["section"]] = append(sections[row["section"]], row)
			}
		}
		transaction := []string{}
		for _, row := range sections["transaction_events"] {
			transaction = append(transaction, row["type"])
		}
		if want := []string{"comment.reopened", "comment.created"}; !slices.Equal(transaction, want) {
			t.Errorf("the reply's transaction = %v, want %v", transaction, want)
		}
		if state := sections["issue_state"]; len(state) != 1 || state[0]["claim_used"] != "session:s-claimant" || state[0]["route_used"] != "" {
			t.Errorf("issue_state = %v, want the claimant and no route", state)
		}
		thread := []string{}
		for _, row := range sections["thread"] {
			thread = append(thread, row["kind"]+" "+row["author"])
		}
		if want := []string{"root user:alice", "reply session:s-claimant", "reply user:alice"}; !slices.Equal(thread, want) {
			t.Errorf("thread = %v, want %v", thread, want)
		}
		if mentions := sections["comment_mentions"]; len(mentions) != 0 {
			t.Errorf("the reply mentioned nobody, but comment_mentions = %v", mentions)
		}
	})
}

// psqlVariable matches psql's quoted interpolation of a variable, :'name'.
var psqlVariable = regexp.MustCompile(`:'([A-Za-z_][A-Za-z0-9_]*)'`)

// bind rewrites script's psql variables (:'name') as positional parameters, the first of names as
// $1 and so on, so the statement psql runs is the statement a driver runs. A variable script uses
// that names lacks, or a name script never uses, is an error.
func bind(script string, names ...string) (string, error) {
	used := map[string]bool{}
	var missing []string
	bound := psqlVariable.ReplaceAllStringFunc(script, func(match string) string {
		name := psqlVariable.FindStringSubmatch(match)[1]
		index := slices.Index(names, name)
		if index < 0 {
			if !slices.Contains(missing, name) {
				missing = append(missing, name)
			}
			return match
		}
		used[name] = true
		return "$" + strconv.Itoa(index+1)
	})
	if len(missing) > 0 {
		return "", fmt.Errorf("script uses psql variables %v that are not bound", missing)
	}
	for _, name := range names {
		if !used[name] {
			return "", fmt.Errorf("script never uses psql variable %q", name)
		}
	}
	return bound, nil
}

// splitStatements splits script into its statements: each ends with a semicolon that ends its
// line, which is how both scripts are written. A piece holding only comments and blank lines is
// dropped.
func splitStatements(script string) []string {
	var statements []string
	var current strings.Builder
	code := false
	for line := range strings.Lines(script) {
		current.WriteString(line)
		trimmed := strings.TrimSpace(line)
		if trimmed != "" && !strings.HasPrefix(trimmed, "--") {
			code = true
		}
		if strings.HasSuffix(trimmed, ";") && !strings.HasPrefix(trimmed, "--") {
			if code {
				statements = append(statements, current.String())
			}
			current.Reset()
			code = false
		}
	}
	if code {
		statements = append(statements, current.String())
	}
	return statements
}
