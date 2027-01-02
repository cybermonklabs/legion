package textversions

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/textversions/textversionstest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/logtest"
)

// A change that kept no history leaves one body fewer than the comment has changes, so no kept body can be told apart by
// its place. The words of the first edition still can.
func TestACutCommentBodyIsRebuiltFromItsFirstRevision(t *testing.T) {
	t.Parallel()
	first := strings.Replace(longCommentBody(), "\n\n", "\n\n\n", 1)
	cut, truncated := model.EventBody(first)
	if !truncated {
		t.Fatalf("the event carries the comment's %d bytes whole, so the test shows nothing", len(first))
	}
	for _, indexed := range []bool{true, false} {
		t.Run(fmt.Sprintf("indexed with its insert %v", indexed), func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			textversionstest.SeedIssue(t, database)
			broker := events.NewBroker()
			comment := writeComment(t, database, broker, first, indexed)
			if !indexed {
				indexComment(t, database, comment.id, first)
			}
			kept := reviseComment(t, database, broker, comment.id, "The plan moved to the issue's spec.")
			present := "A new opening paragraph, written once the rotation was planned.\n\n" + first
			unkept := editComment(t, database, broker, comment.id, present)
			refstest.EmptyOldPartTables(t, database.Pool)

			var logs logtest.Buffer
			got := decideAndWrite(t, database, &logs, readLoggedEvents(t, database, comment.event, kept, unkept))
			if created := startedBy(t, got, comment.event); !created.BodyTruncated || created.BodyFrom != bodyFromBlocks || created.Body != first {
				t.Fatalf("the comment.created version holds %d bytes from %q (body_truncated %v), starting %q; want the %d bytes the comment was written with, from %q, and not its event's %d",
					len(created.Body), created.BodyFrom, created.BodyTruncated, abridged(created.Body, 80), len(first), bodyFromBlocks, len(cut))
			}
			if after := startedBy(t, got, unkept); after.BodyFrom != bodyFromRow || after.Body != present {
				t.Fatalf("the last version holds %d bytes from %q, want the edited body's %d from %q", len(after.Body), after.BodyFrom, len(present), bodyFromRow)
			}
			if got.Cut != 0 || logs.Len() != 0 {
				t.Fatalf("the batch kept %d cut bodies and logged %q, want none", got.Cut, logs.String())
			}

			var body, bodyFrom string
			var equal bool
			if err := database.Pool.QueryRow(t.Context(), `
				select body, body_from, search = search_vector('', search_text($3))
				  from search_text_versions where kind = 'comment' and id = $1 and event_id = $2
			`, comment.id, comment.event, first).Scan(&body, &bodyFrom, &equal); err != nil {
				t.Fatalf("read the comment.created row: %v", err)
			}
			if body != first || bodyFrom != bodyFromBlocks || !equal {
				t.Fatalf("the comment.created row holds %d bytes from %q, its vector of the comment's words %v; want %d bytes from %q and their vector",
					len(body), bodyFrom, equal, len(first), bodyFromBlocks)
			}
		})
	}
}

func TestACutBodyNoSourceHoldsKeepsItsEventsText(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	textversionstest.SeedIssue(t, database)
	broker := events.NewBroker()
	long := longCommentBody()

	t.Run("the comment was edited before its first index", func(t *testing.T) {
		comment := writeComment(t, database, broker, long, false)
		const second = "The plan moved to the issue's spec."
		kept := correctPost(t, database, broker, kindComment, comment.id, second, false)
		indexComment(t, database, comment.id, second)
		unkept := editComment(t, database, broker, comment.id, "The plan is in the spec now.")

		var logs logtest.Buffer
		got := decideAndWrite(t, database, &logs, readLoggedEvents(t, database, comment.event, kept, unkept))
		requireKeptEventText(t, database, got, &logs, comment.id, comment.event, long)
	})

	t.Run("the comment was deleted", func(t *testing.T) {
		comment := writeComment(t, database, broker, long, true)
		unkept := editComment(t, database, broker, comment.id, "The plan moved to the issue's spec.")
		deleted := correctPost(t, database, broker, kindComment, comment.id, "", true)

		var logs logtest.Buffer
		got := decideAndWrite(t, database, &logs, readLoggedEvents(t, database, comment.event, unkept, deleted))
		requireKeptEventText(t, database, got, &logs, comment.id, comment.event, long)
	})

	t.Run("a cut comment.edited version followed by a second edit", func(t *testing.T) {
		comment := writeComment(t, database, broker, "Rotate the staging key first.", true)
		firstEdit := editComment(t, database, broker, comment.id, long)
		secondEdit := editComment(t, database, broker, comment.id, "Rotated; the long plan is in the spec now.")

		batch := readLoggedEvents(t, database, comment.event, firstEdit, secondEdit)
		var logs logtest.Buffer
		if bounded, err := decideBoundTo1Byte(t, database, &logs, batch); err != nil || bounded != 1 {
			t.Fatalf("the batch bound to 1 byte decided %d of the comment's events (%v), want its comment.created alone", bounded, err)
		}
		got := decideAndWrite(t, database, &logs, batch)
		if len(got.Versions) != 3 {
			t.Fatalf("the comment's three events start %d versions, want 3", len(got.Versions))
		}
		requireKeptEventText(t, database, got, &logs, comment.id, firstEdit, long)
	})
}

func TestACutEditThatKeepsTheBodyStartsNoVersion(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	textversionstest.SeedIssue(t, database)
	broker := events.NewBroker()
	long := longCommentBody()
	comment := writeComment(t, database, broker, long, true)
	var logs logtest.Buffer
	first := decideAndWrite(t, database, &logs, readLoggedEvents(t, database, comment.event))
	if created := startedBy(t, first, comment.event); created.BodyFrom != bodyFromRow || created.Body != long {
		t.Fatalf("the comment.created version holds %d bytes from %q, want the comment's %d from %q",
			len(created.Body), created.BodyFrom, len(long), bodyFromRow)
	}

	edit := reviseComment(t, database, broker, comment.id, long)
	edited := readLoggedEvents(t, database, edit)
	if _, truncated := model.EventBody(long); !truncated {
		t.Fatal("the body is one an event carries whole, which tests no cut")
	}
	got := decideAndWrite(t, database, &logs, edited)
	if len(got.Versions) != 0 {
		t.Fatalf("the cut comment.edited that keeps the body starts %d versions (the first from %q), want none",
			len(got.Versions), got.Versions[0].BodyFrom)
	}
	var rows int
	if err := database.Pool.QueryRow(t.Context(),
		`select count(*) from search_text_versions where kind = 'comment' and id = $1`, comment.id).Scan(&rows); err != nil {
		t.Fatalf("count the comment's rows: %v", err)
	}
	if rows != 1 {
		t.Fatalf("the comment has %d rows, want the one of its comment.created", rows)
	}
}

func TestAReversedPairOfCutEditsKeepsEachEditsText(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	textversionstest.SeedIssue(t, database)
	broker := events.NewBroker()
	document := insertProjectDocument(t, database)
	for _, test := range []struct {
		name  string
		owner commentOwner
	}{
		{"a comment on an issue", commentOwner{issue: new(textversionstest.Issue)}},
		{"a comment on a project's document", commentOwner{document: &document}},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := t.Context()
			long := longCommentBody()
			aBody := "Edit A moves the rotation to the spring.\n\n" + long
			bBody := "Edit B moves the rotation to the autumn.\n\n" + long
			comment := writeOwnedComment(t, database, broker, test.owner, "Rotate the staging key first.", true)

			a, _ := textversionstest.BeginTransaction(t, database)
			defer func() { _ = a.Rollback(context.Background()) }()
			b, _ := textversionstest.BeginTransaction(t, database)
			defer func() { _ = b.Rollback(context.Background()) }()
			bEvent := writeEdit(t, b, broker, comment.id, bBody)
			if err := b.Commit(ctx); err != nil {
				t.Fatalf("commit transaction B: %v", err)
			}
			aEvent := writeEdit(t, a, broker, comment.id, aBody)
			if err := a.Commit(ctx); err != nil {
				t.Fatalf("commit transaction A: %v", err)
			}
			var aAt, bAt, editedAt time.Time
			if err := database.Pool.QueryRow(ctx, `
				select (select created_at from events where id = $1), (select created_at from events where id = $2),
				       (select edited_at from comments where id = $3::uuid)
			`, aEvent, bEvent, comment.id).Scan(&aAt, &bAt, &editedAt); err != nil {
				t.Fatalf("read the times of the pair: %v", err)
			}
			if bEvent > aEvent || !bAt.After(aAt) || !editedAt.Equal(aAt) {
				t.Fatalf("the pair is not reversed: B's event %d at %v, A's event %d at %v, the row edited at %v; want B's id lower, B's time later and the row edited at A's",
					bEvent, bAt, aEvent, aAt, editedAt)
			}

			batch := readBatch(t, database, comment.event-1, aEvent)
			for _, e := range batch {
				if read := (commentOwner{issue: e.IssueKey, document: e.ArtifactID}); read.String() != test.owner.String() {
					t.Fatalf("event %d (%s) is read as owned by %s, want the comment's owner, %s", e.ID, e.Type, read, test.owner)
				}
			}
			var logs logtest.Buffer
			got := decideAndWrite(t, database, &logs, batch)
			aCut, _ := model.EventBody(aBody)
			bCut, _ := model.EventBody(bBody)
			holds := func(v version) string {
				switch v.Body {
				case aBody:
					return "A's whole body"
				case bBody:
					return "B's whole body"
				case aCut:
					return "A's cut text"
				case bCut:
					return "B's cut text"
				}
				return fmt.Sprintf("%d other bytes", len(v.Body))
			}
			versions := make([]string, 0, len(got.Versions))
			for _, v := range got.Versions {
				versions = append(versions, fmt.Sprintf("event %d: %s from %q", v.EventID, holds(v), v.BodyFrom))
			}
			if len(got.Versions) != 3 {
				t.Fatalf("the comment's comment.created (event %d), B's edit (event %d) and A's edit (event %d) start %d versions, want 3: %v",
					comment.event, bEvent, aEvent, len(got.Versions), versions)
			}
			requireKeptEventText(t, database, got, &logs, comment.id, bEvent, bBody)
			if v := startedBy(t, got, aEvent); v.BodyFrom != bodyFromRow || v.Body != aBody {
				t.Fatalf("A's version holds %s from %q, want A's whole body from %q", holds(v), v.BodyFrom, bodyFromRow)
			}
			var stored, bodyFrom string
			if err := database.Pool.QueryRow(ctx, `
				select body, body_from from search_text_versions where kind = 'comment' and id = $1 and event_id = $2
			`, comment.id, aEvent).Scan(&stored, &bodyFrom); err != nil {
				t.Fatalf("read the row of A's edit: %v", err)
			}
			if stored != aBody || bodyFrom != bodyFromRow {
				t.Fatalf("the row of A's edit holds %d bytes from %q, want A's whole %d bytes from %q", len(stored), bodyFrom, len(aBody), bodyFromRow)
			}
		})
	}
}

func TestEachKindsWholeBodyStatementsReadNoPayloadTheyNeedNotRead(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	textversionstest.SeedIssue(t, database)
	broker := events.NewBroker()
	connection, err := database.Pool.Acquire(t.Context())
	if err != nil {
		t.Fatalf("acquire a connection for the plans: %v", err)
	}
	defer connection.Release()
	posts := map[string]struct {
		write     func(t *testing.T) writtenComment
		otherType string
	}{
		kindComment: {func(t *testing.T) writtenComment {
			return writeComment(t, database, broker, "Rotate the staging key first.", false)
		}, "comment.resolved"},
		kindMessage: {func(t *testing.T) writtenComment {
			return writeIssueMessage(t, database, broker, "Rotate the staging key first.")
		}, "message.accepted"},
	}
	for _, kind := range slices.Sorted(maps.Keys(postBodyReads)) {
		read := postBodyReads[kind]
		post, ok := posts[kind]
		t.Run(kind, func(t *testing.T) {
			ctx := t.Context()
			if !ok {
				t.Fatalf("the test writes no %s, whose whole body postBodyReads reads: write one", kind)
			}
			const later = 3000
			if slices.Contains(read.laterTypes, post.otherType) {
				t.Fatalf("%s changes a %s's text, so its payload is read: pick another type", post.otherType, kind)
			}
			written := post.write(t)
			edit := correctPost(t, database, broker, kind, written.id, "Rotate the staging key, then production.", false)
			e := readLoggedEvents(t, database, edit)[0]
			var before int64
			if err := database.Pool.QueryRow(ctx, `select pg_relation_size(reltoastrelid) from pg_class where oid = 'public.events'::regclass`).Scan(&before); err != nil {
				t.Fatalf("measure the events' out-of-line values: %v", err)
			}
			if _, err := database.Pool.Exec(ctx, `
				with later as (
				       insert into events (issue_key, seq, type, actor, payload, notify)
				       select $1, $2 + g, $3, '{"kind":"user","id":"alice"}',
				              jsonb_build_object('id', $4::text, 'note',
				                (select string_agg(md5(g::text || ':' || part::text), '') from generate_series(1, 96) part)),
				              false
				         from generate_series(1, $5::integer) g
				       returning seq)
				update issues set last_seq = (select max(seq) from later) where key = $1
			`, e.IssueKey, e.Seq, post.otherType, written.id, later); err != nil {
				t.Fatalf("write the %s's later events: %v", kind, err)
			}
			var outOfLine int64
			if err := database.Pool.QueryRow(ctx,
				`select pg_relation_size(reltoastrelid) from pg_class where oid = 'public.events'::regclass`).Scan(&outOfLine); err != nil {
				t.Fatalf("measure the events' out-of-line values: %v", err)
			}
			if outOfLine-before < later*2048 {
				t.Fatalf("the events' out-of-line values grew by %d bytes, under 2 KB for each of the %d later events, so their payloads are not stored out of line as the test needs",
					outOfLine-before, later)
			}

			created := readLoggedEvents(t, database, written.event)[0]
			var literals []string
			if err := database.Pool.QueryRow(ctx,
				`select array[format('%L', $1::text), format('%L', $2::text), format('%L', $3::text), format('%s', $4::integer), format('%L', $5::text[]),
				              format('%L', $6::text), format('%s', $7::integer)]`,
				read.historyArguments(e, kind, written.id, created.Seq)...).Scan(&literals); err != nil {
				t.Fatalf("write the statements' arguments: %v", err)
			}
			for _, statement := range []struct {
				name, sql  string
				parameters []string
				rows       float64
			}{
				{"present_body", read.present, []string{"text", "text", "uuid", "integer", "text[]"}, 1},
				{"history_body", read.history, []string{"text", "text", "uuid", "integer", "text[]", "text", "integer"}, 0},
			} {
				plan := explaintest.AnalyzedGenericPlan(t, ctx, connection, statement.name, statement.sql,
					statement.parameters, literals[:len(statement.parameters)])
				root := explaintest.Nodes(t, plan)[0]
				if root.Rows != statement.rows {
					t.Fatalf("the %s statement of a %s answered %v rows; want %v, since no later event changes it", statement.name, kind, root.Rows, statement.rows)
				}
				buffers := root.SharedHitBlocks + root.SharedReadBlocks
				t.Logf("the %s statement of a %s read %.0f buffers past %d later events of another type", statement.name, kind, buffers, later)
				if buffers >= later/2 {
					t.Fatalf("the %s statement of a %s read %.0f buffers past %d later events of another type; want fewer than %d, one for each 2 of them, as reading their types alone reads",
						statement.name, kind, buffers, later, later/2)
				}
			}
		})
	}
}

func TestAnIssueCreatedAfterItsFirstDocumentVersionIsWarnedOfOnce(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	textversionstest.SeedProject(t, database)
	broker := events.NewBroker()

	var early textversionstest.WrittenIssue
	textversionstest.Commit(t, database, func(tx pgx.Tx) {
		early = textversionstest.InsertIssue(t, tx, 1, "Rotate the signing keys", "# Rotation\n\nMove each signing key to its successor.")
	})
	routedEvent := createIssue(t, database, broker, 2, "Audit the verifiers", "# Audit\n\nRead each verifier's key.")
	lateEvent := textversionstest.CommitEvents(t, database, broker, early.Event("issue.created", early.Title))[0]
	batch := readLoggedEvents(t, database, routedEvent, lateEvent)
	var made time.Time
	if err := database.Pool.QueryRow(ctx, `select created_at from artifact_versions where artifact_id = $1::uuid and number = 1`,
		early.Artifact).Scan(&made); err != nil {
		t.Fatalf("read ACME-1's first document version: %v", err)
	}
	if made.Equal(batch[1].CreatedAt) {
		t.Fatal("ACME-1's first document version was made at its issue.created's created_at, which tests no warning")
	}

	got, warned := requireWarnedOnceByItsBatch(t, database, batch, "did not write version 1 of its primary document", early.Key, lateEvent)
	if len(got.Versions) != 2 {
		t.Fatalf("the two issue.created events start %d versions, want 2", len(got.Versions))
	}
	if at, err := time.Parse(time.RFC3339Nano, warned["version_created_at"]); err != nil || !at.Equal(made) {
		t.Fatalf("the warning names version 1 of %s's primary document made at %q, want %s",
			early.Key, warned["version_created_at"], made.Format(time.RFC3339Nano))
	}
}

func TestAnIssueEventBeforeAnyVersionOfItsIssueIsWarnedOfOnce(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	textversionstest.SeedProject(t, database)
	broker := events.NewBroker()

	t.Run("an issue whose rows a reset of the log kept", func(t *testing.T) {
		var issue textversionstest.WrittenIssue
		textversionstest.Commit(t, database, func(tx pgx.Tx) {
			issue = textversionstest.InsertIssue(t, tx, 1, "Rotate the signing keys", "# Rotation\n\nMove each signing key to its successor.")
		})
		created := createIssue(t, database, broker, 2, "Audit the verifiers", "# Audit\n\nRead each verifier's key.")
		title := issue.Title + ", then audit the verifiers"
		var retitled int64
		textversionstest.Commit(t, database, func(tx pgx.Tx) {
			if _, err := tx.Exec(ctx, `update issues set title = $2 where key = $1`, issue.Key, title); err != nil {
				t.Fatalf("retitle %s: %v", issue.Key, err)
			}
			retitled = textversionstest.AppendEvents(t, tx, broker, issue.Event("issue.updated", title))[0]
		})
		textversionstest.Commit(t, database, func(tx pgx.Tx) {
			textversionstest.AppendEvents(t, tx, broker, issue.InsertVersion(t, tx, 2, "# Rotation\n\nMove each signing key, then audit each verifier."))
		})

		got, warned := requireWarnedOnceByItsBatch(t, database, readLoggedEvents(t, database, created, retitled),
			"found no earlier version of the issue in the log", issue.Key, retitled)
		if len(got.Versions) != 2 {
			t.Fatalf("the batch's two events start %d versions, want 2", len(got.Versions))
		}
		want := specVersion{artifact: issue.Artifact, number: 1}
		v := startedBy(t, got, retitled)
		if spec, _ := v.spec(); v.Body != title || v.BodyFrom != bodyFromEvent || spec != want {
			t.Fatalf("the retitle's version holds %q from %q and names version %d of document %q; want %q from %q and version %d of %q, the primary document's at the event's time",
				v.Body, v.BodyFrom, spec.number, spec.artifact, title, bodyFromEvent, want.number, want.artifact)
		}
		if warned["body_from"] != bodyFromEvent {
			t.Fatalf("the warning names body_from %q, want the version's %q", warned["body_from"], bodyFromEvent)
		}
	})

	t.Run("an issue the database does not hold", func(t *testing.T) {
		created := createIssue(t, database, broker, 3, "Retire the old keys", "# Retirement\n\nRetire each key the rotation replaced.")
		project, missing := textversionstest.Project, textversionstest.Project+"-4"
		retitled := textversionstest.CommitEvents(t, database, broker, model.IssueUpdated.New(model.Event{ProjectKey: &project},
			model.Actor{Kind: "user", ID: "alice"}, model.IssueEventPayload{Issue: model.Issue{Key: missing, Title: "Audit the verifiers again"}}))[0]

		got, _ := requireWarnedOnceByItsBatch(t, database, readLoggedEvents(t, database, created, retitled),
			"names an issue the log never created and the database does not hold", missing, retitled)
		if len(got.Versions) != 1 {
			t.Fatalf("the batch's two events start %d versions, want the issue.created's alone", len(got.Versions))
		}
		startedBy(t, got, created)
	})
}

func requireKeptEventText(t *testing.T, database *store.Store, got decided, logs *logtest.Buffer, id string, event int64, body string) {
	t.Helper()
	cut, truncated := model.EventBody(body)
	if !truncated {
		t.Fatal("the body is one an event carries whole, which tests no cut")
	}
	v := startedBy(t, got, event)
	if !v.BodyTruncated || v.BodyFrom != bodyFromCut || v.Body != cut {
		t.Fatalf("the version of event %d holds %d bytes from %q (body_truncated %v), want its event's cut %d bytes from %q",
			event, len(v.Body), v.BodyFrom, v.BodyTruncated, len(cut), bodyFromCut)
	}
	if got.Cut != 1 {
		t.Fatalf("the batch counts %d cut bodies, want 1", got.Cut)
	}
	var stored, bodyFrom string
	if err := database.Pool.QueryRow(t.Context(), `
		select body, body_from from search_text_versions where kind = 'comment' and id = $1 and event_id = $2
	`, id, event).Scan(&stored, &bodyFrom); err != nil {
		t.Fatalf("read the row of event %d: %v", event, err)
	}
	if stored != cut || bodyFrom != bodyFromCut {
		t.Fatalf("the row of event %d holds %d bytes from %q, want its event's cut %d bytes from %q",
			event, len(stored), bodyFrom, len(cut), bodyFromCut)
	}
	warnings := loggedWarnings(t, logs)
	if len(warnings) != 1 {
		t.Fatalf("the batch logged %d warnings, want the one of the cut body: %q", len(warnings), logs.String())
	}
	if warnings[0]["kind"] != "comment" || warnings[0]["id"] != id || warnings[0]["event_id"] != fmt.Sprint(event) {
		t.Fatalf("the warning names %v %v at event %v, want comment %s at event %d: %q",
			warnings[0]["kind"], warnings[0]["id"], warnings[0]["event_id"], id, event, logs.String())
	}
}

func requireWarnedOnceByItsBatch(t *testing.T, database *store.Store, batch []event, message, issue string, event int64) (decided, map[string]string) {
	t.Helper()
	var logs logtest.Buffer
	decidedEvents, err := decideBoundTo1Byte(t, database, &logs, batch)
	if err != nil || decidedEvents != 1 {
		t.Fatalf("the batch bound to 1 byte decided %d of its %d events (%v), want the first alone", decidedEvents, len(batch), err)
	}
	if warnings := loggedWarnings(t, &logs); len(warnings) != 0 {
		t.Fatalf("the batch bound to 1 byte, which leaves event %d to the next batch, logged %d warnings, want none: %q",
			event, len(warnings), logs.String())
	}
	got := decideAndWrite(t, database, &logs, batch)
	warnings := loggedWarnings(t, &logs)
	if len(warnings) != 1 {
		t.Fatalf("the batches logged %d warnings, want the one of event %d: %q", len(warnings), event, logs.String())
	}
	warned := warnings[0]
	if !strings.Contains(warned["msg"], message) || warned["issue"] != issue || warned["event_id"] != fmt.Sprint(event) {
		t.Fatalf("the warning says %q of issue %s at event %s; want one that says %q of issue %s at event %d",
			warned["msg"], warned["issue"], warned["event_id"], message, issue, event)
	}
	return got, warned
}

func decideBoundTo1Byte(t *testing.T, database *store.Store, logs *logtest.Buffer, batch []event) (int, error) {
	t.Helper()
	tx, _ := textversionstest.BeginTransaction(t, database)
	defer func() { _ = tx.Rollback(context.Background()) }()
	_, decidedEvents, err := decideVersions(t.Context(), tx, slog.New(slog.NewJSONHandler(logs, nil)), &currentRules, versionReadsOf(versions.HeadForm), batch, batchBound{bytes: 1, entries: batchEntries})
	return decidedEvents, err
}

func createIssue(t *testing.T, database *store.Store, broker *events.Broker, n int, title, markdown string) int64 {
	t.Helper()
	var event int64
	textversionstest.Commit(t, database, func(tx pgx.Tx) {
		issue := textversionstest.InsertIssue(t, tx, n, title, markdown)
		event = textversionstest.AppendEvents(t, tx, broker, issue.Event("issue.created", title))[0]
	})
	return event
}

func longCommentBody() string {
	paragraph := func(topic string) string {
		var b strings.Builder
		for number := 1; b.Len() < 10_500; number++ {
			fmt.Fprintf(&b, "The %s rotation step %d moves one signing key to its successor. ", topic, number)
		}
		return strings.TrimSpace(b.String())
	}
	var list strings.Builder
	for number := 1; number <= 60; number++ {
		if number > 1 {
			list.WriteString("\n")
		}
		fmt.Fprintf(&list, "- delta check %d confirms the verifier reads the new key", number)
	}
	return strings.Join([]string{paragraph("alpha"), paragraph("bravo"), paragraph("charlie"), list.String()}, "\n\n")
}

type writtenComment struct {
	id    string
	event int64
}

type commentOwner struct {
	issue, document *string
}

func (o commentOwner) String() string {
	switch {
	case o.issue != nil:
		return "issue " + *o.issue
	case o.document != nil:
		return "document " + *o.document
	}
	return "no owner"
}

func writeComment(t *testing.T, database *store.Store, broker *events.Broker, body string, indexed bool) writtenComment {
	t.Helper()
	return writeOwnedComment(t, database, broker, commentOwner{issue: new(textversionstest.Issue)}, body, indexed)
}

var noOrigins text.Origins

func writeOwnedComment(t *testing.T, database *store.Store, broker *events.Broker, owner commentOwner, body string, indexed bool) writtenComment {
	t.Helper()
	ctx := t.Context()
	var comment writtenComment
	textversionstest.Commit(t, database, func(tx pgx.Tx) {
		var createdAt time.Time
		if err := tx.QueryRow(ctx, `
			insert into comments (issue_key, artifact_id, author, body) values ($1, $2::uuid, '{"kind":"user","id":"alice"}', $3)
			returning id::text, created_at
		`, owner.issue, owner.document, body).Scan(&comment.id, &createdAt); err != nil {
			t.Fatalf("insert the comment: %v", err)
		}
		if indexed {
			if _, err := refs.IndexItem(ctx, tx, refs.ItemComment, comment.id, body, noOrigins, createdAt, nil, nil); err != nil {
				t.Fatalf("index the comment's blocks: %v", err)
			}
		}
		comment.event = appendOwnedCommentEvent(t, tx, broker, owner, "comment.created", comment.id, body, createdAt)
	})
	return comment
}

func insertProjectDocument(t *testing.T, database *store.Store) string {
	t.Helper()
	var id string
	if err := database.Pool.QueryRow(t.Context(), `
		insert into artifacts (project_key, slug, name, kind, created_by)
		values ($1, 'runbook', 'runbook.md', 'doc', '{"kind":"user","id":"alice"}')
		returning id::text
	`, textversionstest.Project).Scan(&id); err != nil {
		t.Fatalf("insert the project's document: %v", err)
	}
	return id
}

func indexComment(t *testing.T, database *store.Store, id, body string) {
	t.Helper()
	ctx := t.Context()
	textversionstest.Commit(t, database, func(tx pgx.Tx) {
		var writtenAt time.Time
		if err := tx.QueryRow(ctx, `select coalesce(edited_at, created_at) from comments where id = $1::uuid`, id).Scan(&writtenAt); err != nil {
			t.Fatalf("read the comment: %v", err)
		}
		if _, err := refs.IndexItem(ctx, tx, refs.ItemComment, id, body, noOrigins, writtenAt, nil, nil); err != nil {
			t.Fatalf("index the comment's blocks: %v", err)
		}
	})
}

// reviseComment is the edit of a build that keeps the body it replaces, and editComment that of an older build, which keeps
// none.
func reviseComment(t *testing.T, database *store.Store, broker *events.Broker, id, body string) int64 {
	t.Helper()
	var event int64
	textversionstest.Commit(t, database, func(tx pgx.Tx) {
		if _, err := tx.Exec(t.Context(), `
			insert into post_body_history (comment_id, body, edited_by)
			select id, body, '{"kind":"user","id":"alice"}' from comments where id = $1::uuid
		`, id); err != nil {
			t.Fatalf("keep the body the comment had: %v", err)
		}
		event = writeEdit(t, tx, broker, id, body)
	})
	return event
}

func editComment(t *testing.T, database *store.Store, broker *events.Broker, id, body string) int64 {
	t.Helper()
	var event int64
	textversionstest.Commit(t, database, func(tx pgx.Tx) { event = writeEdit(t, tx, broker, id, body) })
	return event
}

func writeEdit(t *testing.T, tx pgx.Tx, broker *events.Broker, id, body string) int64 {
	t.Helper()
	ctx := t.Context()
	var editedAt time.Time
	var owner commentOwner
	if err := tx.QueryRow(ctx, `
		update comments set body = $2, edited_at = now() where id = $1::uuid returning edited_at, issue_key, artifact_id::text
	`, id, body).Scan(&editedAt, &owner.issue, &owner.document); err != nil {
		t.Fatalf("edit the comment: %v", err)
	}
	if _, err := refs.IndexItem(ctx, tx, refs.ItemComment, id, body, noOrigins, editedAt, nil, nil); err != nil {
		t.Fatalf("index the edited comment's blocks: %v", err)
	}
	return appendOwnedCommentEvent(t, tx, broker, owner, "comment.edited", id, body, editedAt)
}

func appendCommentEvent(t *testing.T, tx pgx.Tx, broker *events.Broker, eventType, id, body string, createdAt time.Time) int64 {
	t.Helper()
	return appendOwnedCommentEvent(t, tx, broker, commentOwner{issue: new(textversionstest.Issue)}, eventType, id, body, createdAt)
}

func appendOwnedCommentEvent(t *testing.T, tx pgx.Tx, broker *events.Broker, owner commentOwner, eventType, id, body string, createdAt time.Time) int64 {
	t.Helper()
	actor := model.Actor{Kind: "user", ID: "alice"}
	payload := model.CommentEventPayload{Comment: model.Comment{
		ID: id, IssueKey: owner.issue, ArtifactID: owner.document, Author: actor, CreatedAt: createdAt,
		Mentions: []model.Mention{}, Deliveries: []model.CommentDelivery{},
	}}
	payload.Body, payload.BodyTruncated = model.EventBody(body)
	appended, err := broker.Append(t.Context(), tx, model.Event{
		IssueKey: owner.issue, ArtifactID: owner.document, Type: eventType, Actor: actor, Payload: payload,
	})
	if err != nil {
		t.Fatalf("append %s: %v", eventType, err)
	}
	return appended.ID
}

func readLoggedEvents(t *testing.T, database *store.Store, ids ...int64) []event {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select e.id, e.type, e.issue_key, e.artifact_id::text, coalesce(e.project_key, i.project_key, ar.project_key, ''), e.seq,
		       e.created_at, e.payload,
		       case when e.type = any($2::text[]) then `+AskBodySQL+` end
		  from events e
		  left join issues i on i.key = e.issue_key
		  left join artifacts ar on ar.id = e.artifact_id
		 where e.id = any($1) order by e.id
	`, ids, askTypes)
	if err != nil {
		t.Fatalf("read the events: %v", err)
	}
	defer rows.Close()
	var read []event
	for rows.Next() {
		var e event
		var payload []byte
		if err := rows.Scan(&e.ID, &e.Type, &e.IssueKey, &e.ArtifactID, &e.Project, &e.Seq, &e.CreatedAt, &payload, &e.AskBody); err != nil {
			t.Fatalf("read an event: %v", err)
		}
		e.Payload = payload
		read = append(read, e)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the events: %v", err)
	}
	if len(read) != len(ids) {
		t.Fatalf("read %d of the %d events", len(read), len(ids))
	}
	return read
}

func readBatch(t *testing.T, database *store.Store, after, through int64) []event {
	t.Helper()
	ctx := t.Context()
	tx, _ := textversionstest.BeginTransaction(t, database)
	defer func() { _ = tx.Rollback(context.Background()) }()
	read, _, err := NewFiller(database.Pool, nil, clock.Real(), clock.Real().Sleep, 0, versions.HeadForm).readEvents(ctx, tx, after, through)
	if err != nil {
		t.Fatalf("read the events after event %d: %v", after, err)
	}
	if len(read) == 0 || read[len(read)-1].ID != through {
		t.Fatalf("the fill's read took %d events after event %d, which end before event %d", len(read), after, through)
	}
	return read
}

func decideAndWrite(t *testing.T, database *store.Store, logs *logtest.Buffer, batch []event) decided {
	t.Helper()
	ctx := t.Context()
	var got decided
	textversionstest.Commit(t, database, func(tx pgx.Tx) {
		decidedVersions, _, err := decideVersions(ctx, tx, slog.New(slog.NewJSONHandler(logs, nil)), &currentRules, versionReadsOf(versions.HeadForm), batch, batchBound{bytes: batchBytes, entries: batchEntries})
		if err != nil {
			t.Fatalf("decide the versions: %v", err)
		}
		if err := insertVersions(ctx, tx, versionReadsOf(versions.HeadForm), decidedVersions.Versions, false); err != nil {
			t.Fatalf("write the versions: %v", err)
		}
		got = decidedVersions
	})
	return got
}

func startedBy(t *testing.T, got decided, event int64) version {
	t.Helper()
	for _, v := range got.Versions {
		if v.EventID == event {
			return v
		}
	}
	t.Fatalf("event %d starts no version; the batch decided %d", event, len(got.Versions))
	return version{}
}

func loggedWarnings(t *testing.T, logs *logtest.Buffer) []map[string]string {
	t.Helper()
	var warnings []map[string]string
	for _, record := range logtest.JSONLines(t, logs.String()) {
		if record["level"] != "WARN" {
			continue
		}
		attributes := make(map[string]string, len(record))
		for key, value := range record {
			if number, ok := value.(float64); ok {
				attributes[key] = strconv.FormatFloat(number, 'f', -1, 64)
			} else {
				attributes[key] = fmt.Sprint(value)
			}
		}
		warnings = append(warnings, attributes)
	}
	return warnings
}
