package refs

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type linkedText struct{ Kind, ID string }

type linkWorld struct {
	database *store.Store
	texts    []linkedText
	events   []int64
}

var linkTargets = [][2]string{{"issue", "LNK-1"}, {"artifact", "LNK/a-md"}, {"block", "LNK/a-md#b1"}, {"person", "alice"}, {"ask", "9c2a1e40-0a1b-4c3d-8e9f-a0b1c2d3e4f5"},
	{"ask_block", "ask/9c2a1e40-0a1b-4c3d-8e9f-a0b1c2d3e4f5#question"}, {"lens_block", "lens/9c2a1e40-0a1b-4c3d-8e9f-a0b1c2d3e4f5#first"}}

func newLinkWorld(t *testing.T) *linkWorld {
	t.Helper()
	w := &linkWorld{database: storetest.Open(t)}
	tx := w.begin(t)
	createReferenceProject(t, tx, "LNK")
	createReferenceIssue(t, tx, "LNK-1", "LNK")
	ofIssue, issueRef := createReferenceArtifact(t, tx, "LNK-1", "LNK", "spec-md")
	alone, aloneRef := createReferenceArtifact(t, tx, "", "LNK", "alone-md")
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
	for id, refKey := range map[string]string{ofIssue: issueRef, alone: aloneRef} {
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

func newEvent(ctx context.Context, tx pgx.Tx, kind string) (event int64, err error) {
	err = tx.QueryRow(ctx, `insert into events (issue_key, seq, type, actor, payload, notify)
		values ('LNK-1', 1000 + nextval(pg_get_serial_sequence('events', 'id')), $1, '{"kind":"user","id":"alice"}', '{}', false) returning id`, kind).Scan(&event)
	return event, err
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

func (w *linkWorld) waitBlockedOr(t *testing.T, what string, count int, ended chan error) {
	t.Helper()
	testwait.Eventually(t, what, func() bool {
		if len(ended) > 0 {
			return true
		}
		var blocked int
		if err := w.database.Pool.QueryRow(t.Context(), `
			select count(*) from pg_stat_activity where datname = current_database() and cardinality(pg_blocking_pids(pid)) > 0`).Scan(&blocked); err != nil {
			t.Fatalf("read who waits: %v", err)
		}
		return blocked >= count
	})
}

func (w *linkWorld) saveRandomly(ctx context.Context, random *rand.Rand) error {
	tx, err := w.database.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(context.Background())
	text := w.texts[random.IntN(len(w.texts))]
	if err := w.hold(ctx, tx, text); err != nil {
		return err
	}
	for range 1 + random.IntN(3) {
		if err := w.saveLinks(ctx, tx, random, text); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

func (w *linkWorld) saveLinks(ctx context.Context, tx pgx.Tx, random *rand.Rand, text linkedText) error {
	rows, err := tx.Query(ctx, `select block_id, kind, to_kind, to_id from text_links_held($1, $2) where block_id <> '' order by md5(block_id || kind || to_id || $3::text)`,
		text.Kind, text.ID, fmt.Sprint(random.Int()))
	if err != nil {
		return err
	}
	held, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (pair blockPair, err error) {
		var kind string
		if err = row.Scan(&pair.blockID, &kind, &pair.target.Kind, &pair.target.ID); err == nil {
			var declared bool
			if pair.kind, declared = graphstore.DeclaredLink(kind); !declared {
				err = fmt.Errorf("text_links holds a link of the kind %q", kind)
			}
		}
		return pair, err
	})
	if err != nil {
		return err
	}
	at := time.Date(2026, 12, 1, 0, 0, random.IntN(1_000_000), 0, time.UTC)
	targets := slices.Clone(linkTargets)
	random.Shuffle(len(targets), func(a, b int) { targets[a], targets[b] = targets[b], targets[a] })
	targets = targets[:random.IntN(len(targets))]
	switch random.IntN(5) {
	case 0, 1:
		links := make([]indexedLink, 0, len(targets))
		for _, target := range targets {
			pair := blockPair{blockID: fmt.Sprintf("b%d", 1+random.IntN(4)), kind: []graphstore.LinkKind{graphstore.LinkMentions, graphstore.LinkNeeds}[random.IntN(2)], target: Target{Kind: target[0], ID: target[1]}}
			if !slices.Contains(held, pair) {
				links = append(links, indexedLink{blockPair: pair, createdAt: at})
			}
		}
		var version *int
		if text.Kind == graphstore.KindArtifact {
			version = new(int)
			*version = 1 + random.IntN(5)
		}
		return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
			queueTextLinks(b, text.Kind, text.ID, version, links, random.IntN(2) == 0)
			return nil
		})
	case 2:
		return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
			queueDroppedTextLinks(b, text.Kind, text.ID, held[:min(len(held), 1+random.IntN(3))])
			return nil
		})
	case 3:
		kinds, ids := make([]string, len(targets)), make([]string, len(targets))
		for index, target := range targets {
			kinds[index], ids[index] = target[0], target[1]
		}
		_, err := tx.Exec(ctx, settleWholeTextLinksStatement, text.Kind, text.ID, kinds, ids, at, nodeKinds)
		return err
	}
	event, err := newEvent(ctx, tx, []string{"comment.created", "references.published"}[random.IntN(2)])
	if err != nil {
		return err
	}
	return Stamp(ctx, tx, text.Kind, text.ID, event)
}
