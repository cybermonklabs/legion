package refs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/tablecopytest"
)

var oldLinkTables = []string{"refs", "block_refs", "comment_block_refs", "ask_block_refs", "message_block_refs"}

type linkWorld struct {
	database *store.Store
	links    *TextLinks
	steps    *tablecopytest.Steps
	texts    []linkedText
	refKeys  map[string]string
	events   []int64
	// likeServers has the writer of the build before give each save an event of its own and each link the node of its own
	// block, as a server does.
	likeServers bool
}

var linkTargets = [][2]string{{"issue", "LNK-1"}, {"artifact", "LNK/a-md"}, {"block", "LNK/a-md#b1"}, {"person", "alice"}, {"ask", "9c2a1e40-0a1b-4c3d-8e9f-a0b1c2d3e4f5"},
	{"ask_block", "ask/9c2a1e40-0a1b-4c3d-8e9f-a0b1c2d3e4f5#question"}, {"lens_block", "lens/9c2a1e40-0a1b-4c3d-8e9f-a0b1c2d3e4f5#first"}}

func linkWorldOn(t *testing.T, database *store.Store) *linkWorld {
	t.Helper()
	w := &linkWorld{database: database, links: NewTextLinks(slog.New(slog.DiscardHandler)), refKeys: map[string]string{}}
	w.steps = tablecopytest.Of(t, database.Pool, TextLinksCopy, func() tablecopytest.Job { return w.newJob() })
	return w
}

func newLinkWorld(t *testing.T) *linkWorld {
	t.Helper()
	w := linkWorldOn(t, storetest.Open(t))
	tx := w.begin(t)
	createReferenceProject(t, tx, "LNK")
	createReferenceIssue(t, tx, "LNK-1", "LNK")
	ofIssue, issueRef := createReferenceArtifact(t, tx, "LNK-1", "LNK", "spec-md")
	alone, aloneRef := createReferenceArtifact(t, tx, "", "LNK", "alone-md")
	w.refKeys[ofIssue], w.refKeys[alone] = issueRef, aloneRef
	w.texts = []linkedText{{"artifact", ofIssue}, {"artifact", alone}}
	for _, insert := range []struct{ kind, statement string }{
		{"ask", `insert into asks (issue_key, author, question) values ('LNK-1', $1, 'cites') returning id::text`},
		{"ask", `insert into asks (artifact_id, author, question) values ('` + alone + `', $1, 'cites') returning id::text`},
		{"comment", `insert into comments (issue_key, author, body) values ('LNK-1', $1, 'cites') returning id::text`},
		{"comment", `insert into comments (artifact_id, author, body) values ('` + alone + `', $1, 'cites') returning id::text`},
		{"message", `insert into messages (issue_key, author, body) values ('LNK-1', $1, 'cites') returning id::text`},
		{"message", `insert into messages (target, author, body) values ('session:s1', $1, 'cites') returning id::text`},
	} {
		var id string
		if err := tx.QueryRow(t.Context(), insert.statement, `{"kind":"user","id":"alice"}`).Scan(&id); err != nil {
			t.Fatalf("insert a %s: %v", insert.kind, err)
		}
		w.texts = append(w.texts, linkedText{insert.kind, id})
	}
	for id, refKey := range w.refKeys {
		for _, block := range []string{"b1", "b2", "b3"} {
			w.exec(t, tx, `insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
				values ($1, $2, $3, 'paragraph', '', '', 1, now())`, id, block, refKey+"#"+block)
			w.exec(t, tx, `insert into graph_nodes (kind, id, supertag, visibility, state, project_key, made_by, made_at, source_event)
				values ('block', $1, 'paragraph', 'project', 'live', 'LNK', '{"kind":"user","id":"alice"}', now(), 0)`, refKey+"#"+block)
		}
	}
	for seq, event := range []struct{ kind, payload string }{
		{"comment.created", `{}`}, {"artifact.version", `{}`}, {"references.published", `{"version_event_id": 77}`}, {"references.published", `{}`},
	} {
		var id int64
		if err := tx.QueryRow(t.Context(), `insert into events (issue_key, seq, type, actor, payload, notify)
			values ('LNK-1', $1, $2, '{"kind":"user","id":"alice"}', $3, false) returning id`, 100+seq, event.kind, event.payload).Scan(&id); err != nil {
			t.Fatalf("record an event %s: %v", event.kind, err)
		}
		w.events = append(w.events, id)
	}
	w.events = append(w.events, 1_000_000_007)
	w.commit(t, tx)
	return w
}

func (w *linkWorld) begin(t *testing.T) pgx.Tx {
	t.Helper()
	tx, err := w.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	return tx
}

func (w *linkWorld) commit(t *testing.T, tx pgx.Tx) {
	t.Helper()
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatalf("commit: %v", err)
	}
}

func (w *linkWorld) exec(t *testing.T, q interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}, statement string, args ...any) {
	t.Helper()
	if _, err := q.Exec(t.Context(), statement, args...); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
}

func (w *linkWorld) save(t *testing.T, statement string, args ...any) {
	t.Helper()
	w.exec(t, w.database.Pool, statement, args...)
}

const writesAsACopy = `select set_config('dispatch.copy_mirrors', 'on', true)`

func storeLinksAsACopy(t *testing.T, database *store.Store, statement string, args ...any) {
	t.Helper()
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), writesAsACopy); err != nil {
			return err
		}
		_, err := tx.Exec(t.Context(), statement, args...)
		return err
	}); err != nil {
		t.Fatalf("store links as a copy does: %v\n%s", err, statement)
	}
}

func (w *linkWorld) spoil(t *testing.T, statement string, args ...any) {
	t.Helper()
	tx := w.begin(t)
	w.exec(t, tx, writesAsACopy)
	w.exec(t, tx, statement, args...)
	w.commit(t, tx)
}

func requireBothAlike(t *testing.T, tx pgx.Tx, when, kind, id string) {
	t.Helper()
	differs, err := differencesOf(t.Context(), tx, store.OpenTableCopyItem{Kind: kind, ID: id})
	if err != nil {
		t.Fatalf("%s, compare the %s %s: %v", when, kind, id, err)
	}
	if len(differs) > 0 {
		t.Errorf("%s, text_links and the old tables hold different links of the %s: %+v", when, kind, differs)
	}
}

func (w *linkWorld) withoutTriggers(t *testing.T, write func()) {
	t.Helper()
	for _, mode := range []string{"disable", "enable always"} {
		for _, table := range oldLinkTables {
			w.save(t, `alter table `+table+` `+mode+` trigger text_links_follow_insert, `+mode+` trigger text_links_follow_update, `+mode+` trigger text_links_follow_delete`)
		}
		if mode == "disable" {
			write()
		}
	}
}

type raceOfWrites struct{ writes, deadlocks atomic.Int64 }

func (r *raceOfWrites) goesOn(err error) error {
	r.writes.Add(1)
	if store.ReadSQLState(err).Is(pgerrcode.DeadlockDetected) {
		r.deadlocks.Add(1)
		return nil
	}
	return err
}

func againAfterDeadlocks(run func() error) (err error) {
	for range 5 {
		if err = run(); !store.ReadSQLState(err).Is(pgerrcode.DeadlockDetected) {
			return err
		}
	}
	return err
}

func (r *raceOfWrites) requireFewDeadlocks(t *testing.T, what string) {
	t.Helper()
	writes, deadlocks := r.writes.Load(), r.deadlocks.Load()
	t.Logf("%s: %d of %d writes ended with a deadlock", what, deadlocks, writes)
	if deadlocks > 2+writes/100 {
		t.Errorf("%s: %d of %d writes ended with a deadlock, want at most two and one in a hundred", what, deadlocks, writes)
	}
}

var errOwnerChanged = errors.New("the text got another owner while its save waited")

func (w *linkWorld) hold(ctx context.Context, tx pgx.Tx, text linkedText) error {
	owner, _, err := sourceOwner(ctx, tx, text.Kind, text.ID)
	if err != nil || owner == nil {
		return err
	}
	if _, err := store.HoldOwner(ctx, tx, *owner); err != nil {
		return err
	}
	now, _, err := sourceOwner(ctx, tx, text.Kind, text.ID)
	if err == nil && (now == nil || *now != *owner) {
		err = errOwnerChanged
	}
	return err
}

func (w *linkWorld) writeRandomly(ctx context.Context, random *rand.Rand) error {
	tx, err := w.database.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(context.Background())
	text := w.texts[random.IntN(len(w.texts))]
	if err := w.hold(ctx, tx, text); err != nil {
		return err
	}
	source, err := textLinkSourceOf(text.Kind)
	if err != nil {
		return err
	}
	for range 1 + random.IntN(4) {
		if err := w.writeLink(ctx, tx, random, text, source); err != nil {
			return err
		}
	}
	if random.IntN(4) == 0 {
		if _, err := tx.Exec(ctx, `set constraints all immediate`); err != nil {
			return err
		}
		if random.IntN(2) == 0 {
			if _, err := tx.Exec(ctx, `set constraints all deferred`); err != nil {
				return err
			}
			if err := w.writeLink(ctx, tx, random, text, source); err != nil {
				return err
			}
		}
	}
	return tx.Commit(ctx)
}

func (w *linkWorld) writeLink(ctx context.Context, tx pgx.Tx, random *rand.Rand, text linkedText, source textLinkSource) error {
	target := linkTargets[random.IntN(len(linkTargets))]
	block := fmt.Sprintf("b%d", 1+random.IntN(4))
	kind := []string{"mentions", "mentions", "needs", "decided_by"}[random.IntN(4)]
	event := w.events[random.IntN(len(w.events))]
	if w.likeServers {
		var err error
		if event, err = newEvent(ctx, tx, "comment.created"); err != nil {
			return err
		}
	}
	at := fmt.Sprintf("2026-11-%02dT10:00:00.%06dZ", 1+random.IntN(28), random.IntN(1_000_000))
	document := text.Kind == "artifact"
	node := w.refKeys[text.ID] + "#" + []string{"b1", "b2", "b3"}[random.IntN(3)]
	one := ` where ` + source.item + ` = $1 and (block_id, kind, to_kind, to_id) in (select block_id, kind, to_kind, to_id from ` + source.links + ` where ` + source.item + ` = $1 order by md5(block_id || kind || to_id || $2::text) limit 1)`
	pick := strconv.Itoa(random.IntN(1 << 30))
	state := func(legacy any, cause int64, asserted bool) error {
		_, err := tx.Exec(ctx, `
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
			select r.node_kind, r.node_address, r.kind, r.to_kind, r.to_id, $2, '{"kind":"user","id":"alice"}', $3, $4, $5
			from block_refs r where r.artifact_id = $1 and r.node_kind is not null on conflict do nothing`, text.ID, at, cause, legacy, asserted)
		return err
	}
	switch random.IntN(9) {
	case 0, 1:
		if !document {
			_, err := tx.Exec(ctx, `insert into `+source.links+` (`+source.item+`, block_id, from_node, kind, to_kind, to_id, created_at) values ($1, $2, '', $3, $4, $5, $6) on conflict do nothing`,
				text.ID, block, kind, target[0], target[1], at)
			return err
		}
		var nodeKind, nodeAddress any
		if w.likeServers {
			node = w.refKeys[text.ID] + "#" + block
		}
		if (block != "b4" || !w.likeServers) && random.IntN(3) > 0 {
			nodeKind, nodeAddress = "block", node
		}
		inserted, err := tx.Exec(ctx, `insert into block_refs (artifact_id, block_id, from_node, kind, to_kind, to_id, created_at, created_version, node_kind, node_address) values ($1, $2, '', $3, $4, $5, $6, $7, $8, $9) on conflict do nothing`,
			text.ID, block, kind, target[0], target[1], at, 1+random.IntN(5), nodeKind, nodeAddress)
		if err != nil || inserted.RowsAffected() == 0 {
			return err
		}
		return state(nil, []int64{0, event}[random.IntN(2)], true)
	case 2, 3:
		_, err := tx.Exec(ctx, `insert into refs (from_kind, from_id, to_kind, to_id, created_at) values ($1, $2, $3, $4, $5) on conflict do nothing`, text.Kind, text.ID, target[0], target[1], at)
		return err
	case 4:
		_, err := tx.Exec(ctx, `delete from `+source.links+one, text.ID, pick)
		return err
	case 5:
		_, err := tx.Exec(ctx, `delete from refs where from_kind = $1 and from_id = $2 and to_id = $3`, text.Kind, text.ID, target[1])
		return err
	case 6:
		if _, err := tx.Exec(ctx, `update refs set source_seq = $3 where from_kind = $1 and from_id = $2 and source_seq is null`, text.Kind, text.ID, event); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `update `+source.links+` set source_seq = $2 where `+source.item+` = $1 and source_seq is null`, text.ID, event)
		return err
	case 7:
		if !document {
			_, err := tx.Exec(ctx, `update `+source.links+` set created_at = $3`+one, text.ID, pick, at)
			return err
		}
		if w.likeServers {
			one += ` and block_id <> 'b4'`
		}
		if _, err := tx.Exec(ctx, `update block_refs set node_kind = 'block', node_address = case when $4 then $5 || '#' || block_id else $3 end`+one,
			text.ID, pick, node, w.likeServers, w.refKeys[text.ID]); err != nil {
			return err
		}
		if err := state(event, event, random.IntN(3) > 0); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `update block_refs set node_address = node_address where artifact_id = $1`, text.ID)
		return err
	}
	if _, err := tx.Exec(ctx, `delete from `+source.links+` where `+source.item+` = $1`, text.ID); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `delete from refs where from_kind = $1 and from_id = $2`, text.Kind, text.ID)
	return err
}

func newEvent(ctx context.Context, tx pgx.Tx, kind string) (event int64, err error) {
	err = tx.QueryRow(ctx, `insert into events (issue_key, seq, type, actor, payload, notify)
		values ('LNK-1', 1000 + nextval(pg_get_serial_sequence('events', 'id')), $1, '{"kind":"user","id":"alice"}', '{}', false) returning id`, kind).Scan(&event)
	return event, err
}

func (w *linkWorld) newJob() *store.TableCopyJob {
	return w.database.NewTableCopyJob(TextLinksCopy, w.links, slog.New(slog.DiscardHandler), clock.Real(), 0)
}

func (w *linkWorld) mustRun(t *testing.T) {
	t.Helper()
	if err := w.steps.Run(t.Context()); err != nil {
		t.Fatalf("run the job of text_links: %v", err)
	}
}

func (w *linkWorld) beginFill(t *testing.T) {
	t.Helper()
	w.save(t, `update table_copies set copied_at = null, place = '{}' where copy = $1`, TextLinksCopy)
}

func (w *linkWorld) compare(t *testing.T) (equal bool, counts map[string]int64) {
	t.Helper()
	w.save(t, `update table_copies set copied_at = coalesce(copied_at, now()), place = place - 'compare_ended_at' where copy = $1`, TextLinksCopy)
	w.mustRun(t)
	if err := w.database.Pool.QueryRow(t.Context(), `select compared_at is not null, counts from table_copies where copy = $1`, TextLinksCopy).Scan(&equal, &counts); err != nil {
		t.Fatalf("read the comparison of text_links: %v", err)
	}
	return equal, counts
}

func (w *linkWorld) requireEqual(t *testing.T, when string) map[string]int64 {
	t.Helper()
	if waiting := w.lines(t, `select concat_ws(' ', kind, id, why, detail) from table_copy_open where copy = $1 and why <> 'differs' and detail <> 'commit'`, TextLinksCopy); len(waiting) > 0 {
		t.Errorf("%s, the job still has to copy %q", when, waiting)
	}
	equal, counts := w.compare(t)
	if open := w.open(t); !equal || len(open) > 0 {
		t.Errorf("%s, the comparison found equal: %t, and table_copy_open holds:\n%s", when, equal, strings.Join(open, "\n"))
	}
	return counts
}

func (w *linkWorld) requireDiffers(t *testing.T, when string, want ...string) {
	t.Helper()
	equal, _ := w.compare(t)
	slices.Sort(want)
	if open := w.open(t); equal || !slices.Equal(open, want) {
		t.Errorf("%s, the comparison found equal: %t, and table_copy_open holds %q, want %q", when, equal, open, want)
	}
}

func (w *linkWorld) lines(t *testing.T, query string, args ...any) []string {
	t.Helper()
	rows, err := w.database.Pool.Query(t.Context(), query, args...)
	if err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return lines
}

func (w *linkWorld) open(t *testing.T) []string {
	t.Helper()
	return w.lines(t, `select concat_ws(' ', kind, id, why, detail) from table_copy_open where copy = $1 order by kind, id`, TextLinksCopy)
}

func linesIn(t *testing.T, q store.Queryer, query string, args ...any) []string {
	t.Helper()
	rows, err := q.Query(t.Context(), query, args...)
	if err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return lines
}
