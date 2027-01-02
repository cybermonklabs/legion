package refs

import (
	"context"
	"fmt"
	"math/rand/v2"
	"slices"
	"strconv"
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
			pair := blockPair{blockID: fmt.Sprintf("b%d", 1+random.IntN(4)), kind: []graphstore.LinkKind{graphstore.LinkMentions, graphstore.LinkNeeds}[random.IntN(2)], target: Target{Kind: graphstore.StoredLinkKind(target[0]), ID: target[1]}}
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
			kinds[index], ids[index] = graphstore.StoredLinkKind(target[0]), target[1]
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

// One server of this build and one of the build before save the same texts in turn, and beside them run the job and the
// end of the copy, as migrate does it. Some commits of the build before have no time left to copy their text, so the next
// save of this build has to build it first.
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
				if _, err := w.newJob().End(t.Context()); err != nil {
					t.Fatalf("the end of the copy beside the saves: %v", err)
				}
			}
		}
	}
	race.requireFewDeadlocks(t, "the saves of both builds")
	w.requireEqualAfterTheJob(t, "after the saves of both builds")
}

// A document that a session owns records no event, so its links keep no position. The build before reads a row of
// block_refs that names a node from its fact alone, and there is no fact before the stamp. So the row names its node
// with the stamp. A node that the build before gave the row stays, or the delete of the link could not end its fact.
//
// Controls: a row that names its node at once is missing in the first read; a row that loses its node leaves the
// fact after the last delete.
func TestTheBuildBeforeReadsALinkThatHasNoPosition(t *testing.T) {
	t.Parallel()
	w := newLinkWorld(t)
	w.mustRun(t)
	document := w.texts[1]
	address := w.refKeys[document.ID] + "#b1"
	w.save(t, `insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, 1, '', '[{"kind":"user","id":"alice"}]')`, document.ID)
	requireRead := func(after string, edges, facts []string) {
		t.Helper()
		if got := w.lines(t, `select concat_ws(' ', kind, to_id, coalesce(source_seq::text, '-')) from graph_edges where from_kind = 'block' and from_id = $1 and kind <> 'part_of' order by 1`, address); !slices.Equal(got, edges) {
			t.Errorf("%s: the build before reads %q, want %q", after, got, edges)
		}
		if got := w.lines(t, `select concat_ws(' ', kind, to_id, source_event, asserted::text) from graph_tuples where from_kind = 'block' and from_id = $1 order by seq`, address); !slices.Equal(got, facts) {
			t.Errorf("%s: the facts are %q, want %q", after, got, facts)
		}
	}
	const add = `insert into text_links (from_kind, from_id, block_id, kind, to_kind, to_id, created_at, created_version) values ('artifact', $1, 'b1', 'mentions', 'issue', 'LNK-1', now(), 1)`
	const drop = `delete from text_links where from_id = $1 and block_id = 'b1'`

	w.save(t, add, document.ID)
	requireRead("a link without a position", []string{"mentions LNK-1 -"}, nil)
	w.save(t, drop, document.ID)
	requireRead("its delete", nil, nil)

	w.save(t, add, document.ID)
	tx := w.begin(t)
	if err := Stamp(t.Context(), tx, document.Kind, document.ID, w.events[0]); err != nil {
		t.Fatal(err)
	}
	w.commit(t, tx)
	event := strconv.FormatInt(w.events[0], 10)
	stamped := []string{"mentions LNK-1 " + event + " true"}
	requireRead("the stamp", []string{"mentions LNK-1 " + event}, stamped)
	w.save(t, drop, document.ID)
	ended := append(stamped, "mentions LNK-1 0 false")
	requireRead("the delete of a link with a position", nil, ended)

	tx = w.begin(t)
	w.exec(t, tx, `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event) values ('block', $1, 'mentions', 'issue', 'LNK-1', now(), '{"kind":"user","id":"alice"}', 0)`, address)
	w.exec(t, tx, `insert into block_refs (artifact_id, block_id, from_node, node_kind, node_address, to_kind, to_id, kind, created_version) values ($1, 'b1', $2, 'block', $2, 'issue', 'LNK-1', 'mentions', 1)`, document.ID, address)
	w.commit(t, tx)
	stated := append(ended, "mentions LNK-1 0 true")
	requireRead("a save of the build before", []string{"mentions LNK-1 -"}, stated)
	w.save(t, `update text_links set created_at = created_at + interval '1 second' where from_id = $1 and block_id = 'b1'`, document.ID)
	requireRead("a change of that link by this build", []string{"mentions LNK-1 -"}, stated)
	w.save(t, drop, document.ID)
	requireRead("its delete by this build", nil, append(stated, "mentions LNK-1 0 false"))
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
	const writes = `select relname || ' ' || n_tup_ins || ' ' || n_tup_upd || ' ' || n_tup_del from pg_stat_xact_user_tables
		where n_tup_ins + n_tup_upd + n_tup_del > 0 and relname <> 'text_links' order by 1`
	before := linesIn(t, tx, writes)
	for _, set := range []string{`project_key = project_key`, `project_key = null, copied_parties = array['person:alice']`} {
		if tag, err := tx.Exec(t.Context(), `update text_links set `+set+` where from_id = $1 and to_id like 'KEY-%'`, document.ID); err != nil || tag.RowsAffected() != links {
			t.Fatalf("set %s: %d rows, %v", set, tag.RowsAffected(), err)
		}
	}
	if after := linesIn(t, tx, writes); !slices.Equal(before, after) {
		t.Errorf("an update of the keys of %d links wrote other tables: %q before it, %q after it", links, before, after)
	}
}

// A session keeps the plan that text_links_back got in its first call. After a save of a question with many links, one that
// reads every block of every question would stand for each later save.
//
// Control: an exists without offset 0 behind the or of the statement that adds the rows of refs, for which PostgreSQL reads
// all of ask_blocks into a hash. The statement that deletes them reads one key at a time without it too.
func TestASaveOfLinksReadsNoBlockOfAnotherQuestion(t *testing.T) {
	t.Parallel()
	w := newLinkWorld(t)
	w.mustRun(t)
	const links, others = 2000, 20000
	at := slices.IndexFunc(w.texts, func(text linkedText) bool { return text.Kind == graphstore.KindAsk })
	if at < 0 {
		t.Fatal("no text is a question, so nothing was checked")
	}
	ask := w.texts[at].ID
	seed := w.begin(t)
	w.exec(t, seed, `set local session_replication_role = replica`)
	w.exec(t, seed, `insert into ask_blocks (ask_id, block_id, node_id, position, type, text_sha256, excerpt, made_at, changed_revision, changed_at)
		select id, 'b' || n, 'ask/' || id || '#b' || n, n, 'question', '', repeat('x', 200), now(), 0, now()
		from (select md5('question ' || d)::uuid as id from generate_series(1, $1::int / 2) d) q, generate_series(1, 2) n
		union all
		select $2::uuid, 'b' || n, 'ask/' || $2::uuid || '#b' || n, n, 'question', '', 'x', now(), 0, now() from generate_series(0, $3::int) n
		on conflict do nothing`, others, ask, links)
	w.commit(t, seed)
	if _, err := w.database.Pool.Exec(t.Context(), `analyze ask_blocks`); err != nil {
		t.Fatalf("analyze the blocks of the questions: %v", err)
	}

	tx := w.begin(t)
	const reads = `select seq_tup_read + coalesce(idx_tup_fetch, 0) from pg_stat_xact_user_tables where relname = 'ask_blocks'`
	read := func() (rows int64) {
		if err := tx.QueryRow(t.Context(), reads).Scan(&rows); err != nil {
			t.Fatalf("count the rows that were read from ask_blocks: %v", err)
		}
		return rows
	}
	before := read()
	for _, save := range []struct {
		name, statement string
		most            int64
	}{
		{"a save that adds many links", `insert into text_links (from_kind, from_id, block_id, kind, to_kind, to_id, created_at)
			select 'ask', $1, 'b' || n, 'mentions', 'issue', 'BIG-' || n % 1000, now() from generate_series(1, ` + strconv.Itoa(links) + `) n`, 2 * links},
		{"a save that adds one link", `insert into text_links (from_kind, from_id, block_id, kind, to_kind, to_id, created_at)
			values ('ask', $1, 'b0', 'mentions', 'issue', 'BIG-0', now())`, 10},
		{"a save that drops many links", `delete from text_links where from_kind = 'ask' and from_id = $1 and to_id like 'BIG-%' and block_id > 'b1' and block_id < 'b5'`, 2 * links},
		{"a save that drops one link", `delete from text_links where from_kind = 'ask' and from_id = $1 and block_id = 'b0'`, 10},
	} {
		started := time.Now()
		tag, err := tx.Exec(t.Context(), save.statement, ask)
		if err != nil || tag.RowsAffected() == 0 {
			t.Fatalf("%s: %d rows, %v", save.name, tag.RowsAffected(), err)
		}
		after := read()
		t.Logf("%s: %d links, %d rows of ask_blocks, %s", save.name, tag.RowsAffected(), after-before, time.Since(started))
		if after-before > save.most {
			t.Errorf("%s reads %d rows of ask_blocks, want at most %d", save.name, after-before, save.most)
		}
		before = after
	}
}

// A build from before #11493 keeps a post on an issue as a message, with its links in the tables of messages. The copy
// of the messages makes its comment with those links, and then servers of this build and of the build before save the
// comment.
//
// Control: a text_links_follow that takes the rows of refs of a message, or that follows no row that the copy writes,
// gives text_links other links than these three.
func TestTheLinksOfAMessageThatBecomesAComment(t *testing.T) {
	t.Parallel()
	w := newLinkWorld(t)
	w.mustRun(t)
	comment := w.texts[6]
	w.save(t, `insert into message_block_refs (message_id, block_id, from_node, to_kind, to_id, source_seq) values
		($1::uuid, 'b1', 'message/' || $1::uuid || '#b1', 'issue', 'LNK-1', $2), ($1::uuid, 'b2', 'message/' || $1::uuid || '#b2', 'artifact', 'LNK/a-md', $2)`, comment.ID, w.events[0])
	w.save(t, `insert into refs (from_kind, from_id, to_kind, to_id, source_seq) values
		('message', $1, 'issue', 'LNK-1', $2), ('message', $1, 'artifact', 'LNK/a-md', $2), ('message', $1, 'person', 'alice', $2)`, comment.ID, w.events[0])
	tx := w.begin(t)
	w.exec(t, tx, `delete from comments where id = $1`, comment.ID)
	w.exec(t, tx, `select message_comments_make(array[$1::uuid])`, comment.ID)
	w.commit(t, tx)

	held := w.lines(t, `select concat_ws(' ', from_kind, block_id, to_id, coalesce(source_seq::text, '-')) from text_links where from_id = $1 order by 1`, comment.ID)
	event := strconv.FormatInt(w.events[0], 10)
	if want := []string{"comment  alice " + event, "comment b1 LNK-1 " + event, "comment b2 LNK/a-md " + event}; !slices.Equal(held, want) {
		t.Errorf("text_links holds %q after the copy, want %q", held, want)
	}
	for _, save := range []struct{ name, statement string }{
		{"this build drops a link", `delete from text_links where from_kind = 'comment' and from_id = $1 and block_id = 'b2'`},
		{"this build adds a link", `insert into text_links (from_kind, from_id, block_id, kind, to_kind, to_id, created_at) values ('comment', $1, 'b3', 'mentions', 'issue', 'LNK-1', now())`},
		{"the build before drops a link", `delete from comment_block_refs where comment_id = $1 and block_id = 'b1'`},
		{"the build before deletes the text", `delete from refs where from_kind = 'comment' and from_id = $1::text`},
	} {
		w.save(t, save.statement, comment.ID)
		requireBothAlike(t, w.begin(t), save.name, comment.Kind, comment.ID)
	}
	w.requireEqualAfterTheJob(t, "after the message became a comment")
}
