package refs

import (
	"context"
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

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
		_, err := tx.Exec(ctx, settleWholeTextLinksStatement, text.Kind, text.ID, kinds, ids, at)
		return err
	}
	event, err := newEvent(ctx, tx, []string{"comment.created", "references.published"}[random.IntN(2)])
	if err != nil {
		return err
	}
	return Stamp(ctx, tx, text.Kind, text.ID, event)
}

// One server of this build and one of the build before save the same texts in turn, and the job runs beside them. Some
// commits of the build before have no time left to copy their text, so the next save of this build has to build it first.
//
// Controls: without the triggers on text_links, or with triggers on the old tables that also follow what those wrote,
// the comparison finds texts that differ. Without the build of an open text, the job undoes saves of this build.
func TestBothBuildsSaveTheSameTextsInTurn(t *testing.T) {
	t.Parallel()
	w := newLinkWorld(t)
	w.likeServers = true
	w.mustRun(t)
	var race raceOfWrites
	saved := make(chan error, 2)
	for seed, save := range []func(context.Context, *rand.Rand) error{w.writeRandomly, w.saveRandomly} {
		go func() {
			random := rand.New(rand.NewPCG(10504, uint64(seed)))
			for range 300 {
				if err := race.goesOn(save(t.Context(), random)); err != nil {
					saved <- fmt.Errorf("a save of the build %d: %w", seed, err)
					return
				}
			}
			saved <- nil
		}()
	}
	for range cap(saved) {
		for ended := false; !ended; {
			select {
			case err := <-saved:
				if err != nil {
					t.Fatal(err)
				}
				ended = true
			default:
				if _, err := w.newJob().Step(t.Context()); err != nil {
					t.Fatalf("a step of the job beside the saves: %v", err)
				}
			}
		}
	}
	race.requireFewDeadlocks(t, "the saves of both builds")
	w.requireEqualAfterTheJob(t, "after the saves of both builds")
	if t.Failed() {
		for _, statement := range []string{
			`select 'new ' || from_id || ' ' || block_id || ' ' || kind || ' ' || to_id || ' ' || created_at || ' ' || coalesce(source_seq::text, '-') || ' ' || coalesce(source_event::text, '-') from text_links where from_kind = 'artifact' order by 1`,
			`select 'old ' || artifact_id || ' ' || block_id || ' ' || kind || ' ' || to_id || ' ' || created_at || ' ' || coalesce(source_seq::text, '-') || ' ' || coalesce(node_address, '-') from block_refs order by 1`,
			`select 'fact ' || seq || ' ' || from_id || ' ' || kind || ' ' || to_id || ' ' || at || ' ' || coalesce(legacy_source_seq::text, '-') || ' ' || source_event || ' ' || asserted from graph_tuples where from_kind = 'block' order by seq`,
		} {
			for _, line := range linesIn(t, w.database.Pool, statement) {
				t.Log("DEBUG", line)
			}
		}
	}
}

// The fill of the access keys updates every link of a text, and no other table may have a written row from it: neither
// the old tables and the facts through text_links_back, nor the marks of the kept counts.
//
// Control: a trigger that looks at no column writes each row of block_refs again.
func TestAnUpdateOfTheKeysOfLinksWritesNoOtherTable(t *testing.T) {
	t.Parallel()
	w := newLinkWorld(t)
	w.mustRun(t)
	const links = 1000
	document := w.texts[0]
	w.save(t, `insert into text_links (from_kind, from_id, block_id, kind, to_kind, to_id, created_at, created_version)
		select 'artifact', $1, 'b' || n, 'mentions', 'issue', 'KEY-' || n, now(), 1 from generate_series(1, $2::int) n`, document.ID, links)
	tx := w.begin(t)
	for _, set := range []string{`project_key = project_key`, `project_key = null, copied_parties = array['person:alice']`} {
		if tag, err := tx.Exec(t.Context(), `update text_links set `+set+` where from_id = $1 and to_id like 'KEY-%'`, document.ID); err != nil || tag.RowsAffected() != links {
			t.Fatalf("set %s: %d rows, %v", set, tag.RowsAffected(), err)
		}
	}
	if written := linesIn(t, tx, `select relname || ' ' || n_tup_ins || ' ' || n_tup_upd || ' ' || n_tup_del from pg_stat_xact_user_tables
		where n_tup_ins + n_tup_upd + n_tup_del > 0 and relname <> 'text_links'`); len(written) > 0 {
		t.Errorf("an update of the keys of %d links wrote other tables: %q", links, written)
	}
}

// A message on an issue becomes a comment of the same id. The copy writes its links into the old tables of the comment,
// beside servers of this build and of the build before, and then each of them saves the comment.
func TestTheLinksOfAMessageThatBecomesAComment(t *testing.T) {
	t.Parallel()
	w := newLinkWorld(t)
	w.mustRun(t)
	message := w.texts[6]
	comment := linkedText{"comment", message.ID}
	w.save(t, `insert into text_links (from_kind, from_id, block_id, kind, to_kind, to_id, created_at, source_seq, source_event) values
		('message', $1, 'b1', 'mentions', 'issue', 'LNK-1', now(), $2, $2), ('message', $1, 'b2', 'mentions', 'artifact', 'LNK/a-md', now(), $2, $2),
		('message', $1, '', 'mentions', 'person', 'alice', now(), $2, $2)`, message.ID, w.events[0])
	tx := w.begin(t)
	w.exec(t, tx, `insert into comments (id, issue_key, author, body) select id, issue_key, author, body from messages where id = $1`, message.ID)
	w.exec(t, tx, `insert into comment_block_refs (comment_id, block_id, from_node, to_kind, to_id, kind, created_at, source_seq)
		select r.message_id, r.block_id, regexp_replace(r.from_node, '^message/', 'comment/'), r.to_kind, r.to_id, r.kind, r.created_at, r.source_seq
		from message_block_refs r where r.message_id = $1`, message.ID)
	w.exec(t, tx, `insert into refs (from_kind, from_id, to_kind, to_id, created_at, source_seq)
		select 'comment', r.from_id, r.to_kind, r.to_id, r.created_at, r.source_seq from refs r where r.from_kind = 'message' and r.from_id = $1::text`, message.ID)
	w.commit(t, tx)

	const held = `select block_id || ' ' || to_id || ' ' || coalesce(source_seq::text, '-') || ' ' || coalesce(source_event::text, '-') from text_links where from_kind = $1 and from_id = $2 order by 1`
	ofMessage, ofComment := linesIn(t, w.database.Pool, held, "message", message.ID), linesIn(t, w.database.Pool, held, "comment", comment.ID)
	if len(ofMessage) != 3 || !slices.Equal(ofMessage, ofComment) {
		t.Errorf("the comment holds the links %q, want those of its message %q", ofComment, ofMessage)
	}
	for _, save := range []struct{ name, statement string }{
		{"this build drops a link", `delete from text_links where from_kind = 'comment' and from_id = $1 and block_id = 'b2'`},
		{"this build adds a link", `insert into text_links (from_kind, from_id, block_id, kind, to_kind, to_id, created_at) values ('comment', $1, 'b3', 'mentions', 'issue', 'LNK-1', now())`},
		{"the build before drops a link", `delete from comment_block_refs where comment_id = $1 and block_id = 'b1'`},
		{"the build before deletes the text", `delete from refs where from_kind = 'comment' and from_id = $1::text`},
	} {
		w.save(t, save.statement, comment.ID)
		for _, text := range []linkedText{message, comment} {
			requireBothAlike(t, w.begin(t), save.name, text.Kind, text.ID)
		}
	}
	w.requireEqualAfterTheJob(t, "after the message became a comment")
}
