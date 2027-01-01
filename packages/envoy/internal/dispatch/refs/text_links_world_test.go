package refs

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

var oldLinkTables = []string{"refs", "block_refs", "comment_block_refs", "ask_block_refs", "message_block_refs"}

type linkWorld struct {
	database *store.Store
	links    *TextLinks
	texts    []linkedText
	refKeys  map[string]string
	events   []int64
}

var linkTargets = [][2]string{{"issue", "LNK-1"}, {"artifact", "LNK/a-md"}, {"block", "LNK/a-md#b1"}, {"person", "alice"}, {"ask", "9c2a1e40-0a1b-4c3d-8e9f-a0b1c2d3e4f5"}}

func newLinkWorld(t *testing.T) *linkWorld {
	t.Helper()
	w := &linkWorld{database: storetest.Open(t), links: &TextLinks{}, refKeys: map[string]string{}}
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

func (w *linkWorld) withoutTriggers(t *testing.T, write func()) {
	t.Helper()
	for _, mode := range []string{"disable", "enable always"} {
		for _, table := range oldLinkTables {
			w.save(t, `alter table `+table+` `+mode+` trigger text_links_follow, `+mode+` trigger text_links_changed`)
		}
		if mode == "disable" {
			write()
		}
	}
}

func (w *linkWorld) hold(ctx context.Context, tx pgx.Tx, text linkedText) error {
	source, err := textLinkSourceOf(text.Kind)
	if err != nil {
		return err
	}
	owner, err := source.ownerOf(ctx, tx, text.ID)
	if err != nil || owner == nil {
		return err
	}
	_, err = store.HoldOwner(ctx, tx, *owner)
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
		if random.IntN(3) > 0 {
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
		if _, err := tx.Exec(ctx, `update block_refs set node_kind = 'block', node_address = $3`+one, text.ID, pick, node); err != nil {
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

func (w *linkWorld) fillStep(ctx context.Context, place json.RawMessage) (json.RawMessage, bool, error) {
	tx, err := w.database.Pool.Begin(ctx)
	if err != nil {
		return nil, false, err
	}
	defer tx.Rollback(context.Background())
	next, _, done, err := w.links.Fill(ctx, tx, place)
	if err != nil {
		return nil, false, err
	}
	return next, done, tx.Commit(ctx)
}

func (w *linkWorld) fill(t *testing.T) {
	t.Helper()
	var place json.RawMessage
	for done := false; !done; {
		var err error
		if place, done, err = w.fillStep(t.Context(), place); err != nil {
			t.Fatalf("fill text_links: %v", err)
		}
	}
	w.again(t)
}

func (w *linkWorld) again(t *testing.T) {
	t.Helper()
	tx := w.begin(t)
	open, err := store.ReadTableCopyOpen(t.Context(), tx, TextLinksCopy, []string{store.TableCopyFailed, store.TableCopyToBuild}, store.OpenTableCopyItem{}, 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range open {
		if err := w.links.Again(t.Context(), tx, item); err != nil {
			t.Fatalf("copy %s %s again: %v", item.Kind, item.ID, err)
		}
	}
	w.commit(t, tx)
}

func (w *linkWorld) compare(t *testing.T) ([]string, map[string]int64) {
	t.Helper()
	var place json.RawMessage
	differs, counts := []string{}, map[string]int64{}
	for done := false; !done; {
		tx := w.begin(t)
		compared, err := w.links.Compare(t.Context(), tx, place)
		if err != nil {
			t.Fatalf("compare text_links: %v", err)
		}
		if err := store.MarkTableCopyOpen(t.Context(), tx, TextLinksCopy, compared.Differs); err != nil {
			t.Fatal(err)
		}
		for _, item := range compared.Equal {
			if err := store.CloseTableCopyOpen(t.Context(), tx, TextLinksCopy, item); err != nil {
				t.Fatal(err)
			}
		}
		w.commit(t, tx)
		for _, item := range compared.Differs {
			differs = append(differs, item.Kind+" "+item.ID+": "+item.Detail)
		}
		if compared.Waits {
			differs = append(differs, "a text waits")
		}
		for name, count := range compared.Counts {
			counts[name] += count
		}
		place, done = compared.Next, compared.Done
	}
	return differs, counts
}

func (w *linkWorld) requireEqual(t *testing.T, when string) map[string]int64 {
	t.Helper()
	differs, counts := w.compare(t)
	if len(differs) > 0 {
		t.Errorf("%s, the comparison found:\n%s", when, strings.Join(differs, "\n"))
	}
	if open := w.open(t); len(open) > 0 {
		t.Errorf("%s, table_copy_open holds %q", when, open)
	}
	return counts
}

func (w *linkWorld) requireDiffers(t *testing.T, when string, want ...string) {
	t.Helper()
	differs, _ := w.compare(t)
	slices.Sort(differs)
	slices.Sort(want)
	if !slices.Equal(differs, want) {
		t.Errorf("%s, the comparison found %q, want %q", when, differs, want)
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
