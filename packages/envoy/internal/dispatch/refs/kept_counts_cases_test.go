package refs

import (
	"errors"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func (w *keptWorld) pointer() {
	w.t.Helper()
	w.replica(`insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event) values
			('attribute', 'kept-owner', 'attribute', 'project', 'live', '{"name": "invented_owner", "targets": ["ask-tag"]}', now(), '{}', 0),
			('block', 'KEPT/doc#b3', 'invented_pointer-tag', 'project', 'live', '{}', now(), '{}', 0);
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted) values
<<<<<<< 8070ef8d88344ac37717fec3ff8ef5c2ddf6e889
			('attribute', 'kept-owner', 'attribute_of', 'supertag', 'invented_pointer-tag', now(), '{}', 0, true),
			('block', 'KEPT/doc#b3', 'invented_owner', 'ask', $2, now(), '{}', 0, true);
		insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version, node_kind, node_address)
			values ($1::uuid, 'b3', 'KEPT/doc#b3', 'ask', $2, 'invented_owner', 1, 'block', 'KEPT/doc#b3');
||||||| f9254d1281db75fc7a68718569b4eb9b6cb87b37
			('attribute', 'kept-owner', 'attribute_of', 'supertag', 'pointer-tag', now(), '{}', 0, true),
			('block', 'KEPT/doc#b3', 'owner', 'ask', $2, now(), '{}', 0, true);
		insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version, node_kind, node_address)
			values ($1::uuid, 'b3', 'KEPT/doc#b3', 'ask', $2, 'owner', 1, 'block', 'KEPT/doc#b3');
=======
			('attribute', 'kept-owner', 'attribute_of', 'supertag', 'pointer-tag', now(), '{}', 0, true);
		`+keptLinks(`('artifact', $1, 'b3', 'owner', 'ask', $2)`)+`;
>>>>>>> abac30f31911fe080cf79f8e00c72be0b2c83342
		insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at) values
			($1::uuid, 'b3', 'KEPT/doc#b3', 'invented_pointer-tag', 's', 'e', 1, now()),
			($1::uuid, 'b4', $2, 'ask-tag', 's', 'e', 1, now())`, w.ids.artifact, w.ids.ask)
	w.settle()
	w.requireAsLive("after the pointer's rows")
}

func (w *keptWorld) carried(block, blockType, kind, toKind, toID string) {
	w.t.Helper()
	w.replica(`insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
			values ('block', 'KEPT/doc#' || $2, case $3 when 'paragraph' then 'block' else $3 end, 'project', 'live', '{}', now(), '{}', 0);
		insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
			values ($1::uuid, $2, 'KEPT/doc#' || $2, $3, 's', 'e', 1, now());
		`+keptLinks(`('artifact', $1, $2, $4, $5, $6)`), w.ids.artifact, block, blockType, kind, toKind, toID)
	w.settle()
}

func (w *keptWorld) linkMoved(block, toID, away string) {
	w.t.Helper()
	marks := keptChecks{noMarkCheck: true}
	for _, target := range []string{away, toID} {
		w.change(marks, func() {
			w.write(`update text_links set to_id = $2 where from_id = $3::uuid and block_id = $1`, block, target, w.ids.artifact)
		})
	}
	w.change(marks, func() {
		w.write(`delete from text_links where from_id = $2::uuid and block_id = $1`, block, w.ids.artifact)
	})
}

func TestTheKeptCountsOwnTablesChangeOnlyThroughTheWorker(t *testing.T) {
	t.Parallel()
	w := newKeptWorld(t)
	w.write(keptCitation("guarded", "ask", w.ids.ask))
	w.write(`update graph_nodes set made_by = '{"kind":"user","id":"bob"}' where kind = 'comment' and id = $1`, w.ids.private)
	w.refused(
		`delete from backlink_marks`,
		`delete from backlink_pending`,
		`update backlink_count_epochs set epoch = epoch - 1`,
		`delete from backlink_counts`,
		`update backlink_counts set count = 0`,
		`truncate backlink_marks`,
		`truncate backlink_pending`,
		`truncate backlink_counts`,
		`truncate backlink_count_epochs`,
	)
	tx, err := w.workers[0].begin(w.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(w.ctx, `update backlink_count_epochs set epoch = epoch - 1`); err == nil || !strings.Contains(err.Error(), "only rises") {
		t.Fatalf("the worker lowered the epoch: %v", err)
	}
	_ = tx.Rollback(w.ctx)
	w.requireAsLive("after the refused writes")

	w.exec(`alter table backlink_marks disable trigger backlink_marks_guard`)
	w.exec(`alter table backlink_pending disable trigger backlink_pending_guard`)
	w.exec(`delete from backlink_marks`)
	w.exec(`delete from backlink_pending`)
	w.requireAsLive("after marks deleted with the guard disabled")
	w.requireControlDiffers(keptChecks{noStorageCheck: true}, "after marks deleted with the guard disabled")
}

func TestATruncateOfTheMarksPastTheGuardLeavesAnOlderUnitNothingToStore(t *testing.T) {
	t.Parallel()
	w := newKeptWorld(t)
	tx, err := w.workers[0].begin(w.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(w.ctx) }()
	if _, err := tx.Exec(w.ctx, `select 1`); err != nil {
		t.Fatal(err)
	}
	w.write(keptCitation("before-the-truncate", "ask", w.ids.ask))
	w.asWorker(`truncate backlink_marks`)
	if err := w.workers[0].count(w.ctx, tx, []string{w.ids.ask}); !errors.Is(err, errUnstored) {
		t.Fatalf("a count whose snapshot is older than a TRUNCATE of the marks answered %v, want %v", err, errUnstored)
	}
	_ = tx.Rollback(w.ctx)
	w.requireAsLive("after a TRUNCATE of the marks past the guard, beside an older snapshot")
}

func TestADataOnlyRestoreOfTheKeptCountsOwnTablesEmptiesTheStorageIdentity(t *testing.T) {
	t.Parallel()
	w := newKeptWorld(t)
	path := w.dump("--data-only", "--table=public.backlink_counts")
	w.write(keptCitation("after-the-dump", "ask", w.ids.ask))
	w.settle()
	w.asWorker(`delete from backlink_counts`)
	w.restore(path, "--data-only", "--disable-triggers")
	var storage string
	if err := w.pools[0].QueryRow(w.ctx, `select `+keptCountStorage).Scan(&storage); err != nil {
		t.Fatal(err)
	}
	if storage != "" {
		t.Fatalf("the storage identity after a data-only restore with --disable-triggers is %q, want empty", storage)
	}
	w.requireAsLive("after the restore of the counts")
	w.requireControlDiffers(keptChecks{noStorageCheck: true}, "after the restore of the counts")
	w.settle()
	w.exec(`alter table backlink_counts enable always trigger backlink_counts_guard`)
	w.settle()
	w.requireAsLive("after the guard is in mode A again")
	w.requireStored(w.ids.ask, "after the guard is in mode A again")
}

func TestAChangedOrMissingTriggerOrFunctionChangesTheStorageIdentity(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		change func(w *keptWorld)
		empty  bool
	}{
		{"the triggers of one relation missing", func(w *keptWorld) {
			for _, event := range keptCountEvents {
				w.exec(`drop trigger backlink_mark_text_links_` + event + ` on text_links`)
			}
			w.write(`delete from text_links where from_kind = 'artifact' and block_id = 'b1'`)
		}, true},
		{"a trigger renamed", func(w *keptWorld) {
			w.exec(`alter trigger backlink_mark_text_links_delete on text_links rename to kept_renamed`)
			w.write(`delete from text_links where from_kind = 'artifact' and block_id = 'b1'`)
		}, true},
		{"block_ref_listed replaced", func(w *keptWorld) {
			w.pointer()
			w.exec(`create or replace function public.block_ref_listed(to_types text[], to_id text) returns boolean language sql stable as $$ select $1 is null $$`)
		}, false},
		{"block_pointer_targets replaced", func(w *keptWorld) {
			w.pointer()
			w.exec(`create or replace function public.block_pointer_targets(from_node text, attribute_name text) returns text[] language sql stable as $$ select array['nothing'] $$`)
		}, false},
		{"block_pointer_targets given a setting", func(w *keptWorld) {
			w.pointer()
			w.asWorker(`update backlink_counts set count = count + 1 where target_id = $1`, w.ids.ask)
			w.exec(`alter function public.block_pointer_targets(text, text) set search_path = public`)
		}, false},
		{"backlink_mark_ask_blocks replaced by one that lets a misnamed part through", func(w *keptWorld) {
			misnamed := `insert into ask_blocks (ask_id, block_id, node_id, position, type, text_sha256, excerpt, changed_revision, changed_at)
				values ($1::uuid, 'bz', 'ask/' || $2 || '#bz', 9, 'paragraph', 's', 'e', 1, now())`
			if _, err := w.pools[0].Exec(w.ctx, misnamed, w.ids.other, w.ids.ask); !store.ReadSQLState(err).Is(pgerrcode.CheckViolation) {
				w.t.Fatalf("a part row whose node id names another ask was not refused by backlink_mark_ask_blocks: %v", err)
			}
			definition := w.functionDefinition("backlink_mark_ask_blocks()")
			lenient := strings.Replace(definition, "raise exception", "raise notice", 1)
			if lenient == definition {
				w.t.Fatalf("backlink_mark_ask_blocks raises no exception: %s", definition)
			}
			w.exec(lenient)
			w.write(misnamed, w.ids.other, w.ids.ask)
			w.settle()
			w.write(keptCitation("cites-a-misnamed-part", "ask_block", "ask/"+w.ids.ask+"#bz"))
		}, false},
		{"text_links made unlogged", func(w *keptWorld) {
			w.exec(`alter table text_links set unlogged`)
			w.write(keptCitation("after-unlogged", "ask", w.ids.ask))
		}, true},
		{"backlink_marks made unlogged", func(w *keptWorld) {
			w.exec(`alter table backlink_marks set unlogged`)
			w.write(keptCitation("after-unlogged", "ask", w.ids.ask))
		}, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			w := newKeptWorld(t)
			c.change(w)
			w.requireAsLive("after the change")
			w.requireControlDiffers(keptChecks{noStorageCheck: true, noMarkCheck: true}, "after the change")
			var storage string
			if err := w.pools[0].QueryRow(w.ctx, `select `+keptCountStorage).Scan(&storage); err != nil {
				t.Fatal(err)
			}
			if (storage == "") != c.empty {
				t.Fatalf("the storage identity after the change is %q; want it empty: %v", storage, c.empty)
			}
			w.asWorker(`delete from backlink_counts`)
			w.settle()
			var stored int
			if err := w.pools[0].QueryRow(w.ctx, `select count(*) from backlink_counts`).Scan(&stored); err != nil {
				t.Fatal(err)
			}
			if stored != 0 {
				t.Fatalf("the workers stored %d counts after the change: %s", stored, w.state())
			}
			w.requireAsLive("after the workers ran")
		})
	}
}

func TestACountFromAnOlderSnapshotNeverReplacesANewerOne(t *testing.T) {
	t.Parallel()
	w := newKeptWorld(t)
	ask := w.ids.ask
	older := func() pgx.Tx {
		t.Helper()
		tx, err := w.workers[0].begin(w.ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(w.ctx, `select 1`); err != nil {
			t.Fatal(err)
		}
		return tx
	}
	w.write(keptCitation("first-writer", "ask", ask))
	tx := older()
	w.write(keptCitation("second-writer", "ask", ask))
	if worked, err := w.workers[1].Pass(w.ctx); err != nil || !worked {
		t.Fatalf("the second worker's unit: worked %v, %v", worked, err)
	}
	if err := w.workers[0].count(w.ctx, tx, []string{ask}); !keptRetryable(err) {
		t.Fatalf("the older snapshot's count of the ask answered %v, want a refusal of its commit (%s)", err, pgerrcode.SerializationFailure)
	}
	_ = tx.Rollback(w.ctx)
	w.requireAsLive("after the older snapshot's count was refused")
	w.requireStored(ask, "after the older snapshot's count was refused")

	tx = older()
	w.write(keptCitation("third-writer", "ask", ask))
	statement, _ := backlinkCountSQL("ask", AskBacklinkExclusions, true)
	count, keys, deltas, err := keptAskParts(w.ctx, tx, statement, ask)
	if err != nil {
		t.Fatal(err)
	}
	_ = tx.Rollback(w.ctx)
	if err := storetest.RunScript(w.ctx, w.pools[0], `begin; set local dispatch.backlink_counts_worker = 'on';
		update backlink_counts set count = `+strconv.FormatInt(count, 10)+`, keys = `+keptTextArray(keys)+`, deltas = `+keptBigintArray(deltas)+` where target_id = `+store.QuoteLiteral(ask)+`;
		delete from backlink_marks where target_id = `+store.QuoteLiteral(ask)+`; commit`); err != nil {
		t.Fatal(err)
	}
	w.requireControlDiffers(keptChecks{}, "after the older snapshot's parts were written apart from it")
}

func TestARewriteAfterAUnitsSnapshotLeavesTheUnitNothingToStore(t *testing.T) {
	t.Parallel()
	w := newKeptWorld(t)
	ask := w.ids.ask
	w.settle()
	w.write(keptCitation("before-the-rewrite", "ask", ask))
	tx, err := w.workers[0].begin(w.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(w.ctx) }()
	if _, err := tx.Exec(w.ctx, `select 1`); err != nil {
		t.Fatal(err)
	}
	w.exec(`alter table text_links set unlogged`)
	if err := w.workers[0].count(w.ctx, tx, []string{ask}); !errors.Is(err, errUnstored) {
		t.Fatalf("a count whose snapshot is older than the rewrite of text_links answered %v, want %v", err, errUnstored)
	}
	_ = tx.Rollback(w.ctx)
	w.exec(`alter table text_links set logged`)
	w.settle()
	w.requireAsLive("after the rewrite of text_links")
	w.requireStored(ask, "after the rewrite of text_links")
}

func TestAFunctionReplacedAndRestoredAroundAUnitsCountLeavesItsCountUntrusted(t *testing.T) {
	t.Parallel()
	w := newKeptWorld(t)
	w.pointer()
	w.settle()
	ask := w.ids.ask
	var restore string
	if err := w.pools[0].QueryRow(w.ctx, `select pg_get_functiondef('public.block_ref_listed(text[], text)'::regprocedure)`).Scan(&restore); err != nil {
		t.Fatal(err)
	}
	tx, err := w.workers[0].begin(w.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(w.ctx) }()
	storage, err := w.workers[0].trustedStorage(w.ctx, tx)
	if err != nil {
		t.Fatal(err)
	}
	w.exec(`create or replace function public.block_ref_listed(to_types text[], to_id text) returns boolean language sql stable as $$ select $1 is null $$`)
	statement, _ := backlinkCountSQL("ask", AskBacklinkExclusions, true)
	count, keys, deltas, err := keptAskParts(w.ctx, tx, statement, ask)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(w.ctx, `update backlink_counts set storage = $2, count = $3, keys = $4, deltas = $5, counted_at = now()
		where target_kind = 'ask' and target_id = $1`, ask, storage, count, keys, deltas); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(w.ctx); err != nil {
		t.Fatal(err)
	}
	w.exec(restore)
	live, err := BacklinkCounts(w.ctx, w.pools[0], model.Actor{}, "ask", []string{ask}, AskBacklinkExclusions)
	if err != nil {
		t.Fatal(err)
	}
	if int64(live[ask]) == count {
		t.Fatalf("the replaced body counts the ask %d, as the restored one does", count)
	}
	w.requireAsLive("after the function was replaced and restored around a unit's count")
}

func keptTextArray(values []string) string {
	quoted := make([]string, len(values))
	for i, value := range values {
		quoted[i] = store.QuoteLiteral(value)
	}
	return `array[` + strings.Join(quoted, ", ") + `]::text[]`
}

func keptBigintArray(values []int64) string {
	text := make([]string, len(values))
	for i, value := range values {
		text[i] = strconv.FormatInt(value, 10)
	}
	return `array[` + strings.Join(text, ", ") + `]::bigint[]`
}

func TestTheKeptCountsPartsServeEachReaderKey(t *testing.T) {
	t.Parallel()
	w := newKeptWorld(t)
	named := func(name string) *string { return &name }
	shapes := []struct {
		name, madeBy string
		reader       model.Actor
		counts       bool
	}{
		{"a person at a browser", `{"kind":"user","id":"Dana"}`, model.Actor{Kind: "user", ID: "dana"}, true},
		{"a person by her token's owner", `{"kind":"session","id":"ses-typed","owner":" ERIN "}`, model.Actor{Kind: "session", Owner: named("erin")}, true},
		{"a session the broker proved", `{"kind":"session","id":"kept-session","proven":true}`, model.Actor{Kind: "session", ID: "kept-session", Proven: true}, true},
		{"an actor of another kind, by its id", `{"kind":"system","id":"kept-convert"}`, model.Actor{Kind: "system", ID: "kept-convert"}, true},
		{"a workload by its own token", `{"kind":"","id":"","service":"kept-pod"}`, model.Actor{Service: named("kept-pod")}, true},
		{"a session its pod's body named, by the pod's workload", `{"kind":"session","id":"ses-named","service":"kept-workload"}`,
			model.Actor{Kind: "session", ID: "ses-other", Service: named("kept-workload")}, true},
		{"a record with no kind", `{"id":"kept-kindless"}`, model.Actor{ID: "kept-kindless"}, true},
		{"a person whose record names an empty owner and workload", `{"kind":"user","id":"fay","owner":"","service":""}`, model.Actor{Kind: "user", ID: "fay"}, true},
		{"a session recorded before the proven mark, with no owner and no workload", `{"kind":"session","id":"ses-legacy"}`,
			model.Actor{Kind: "session", ID: "ses-legacy", Proven: true}, false},
		{"a record naming an empty owner and nothing else", `{"kind":"session","owner":""}`, model.Actor{Kind: "session", Owner: named("")}, false},
	}
	nodes := []string{
		`('comment', '` + keptCiter("by-owner") + `', 'comment', 'author', 'live', '{}', now(), '{"kind":"session","id":"another","owner":" Alice "}', 0)`,
	}
	links := []string{keptSQL(`('comment', $1, '', 'mentions', 'ask', $2)`, keptCiter("by-owner"), w.ids.ask)}
	keys := 1
	for i, shape := range shapes {
		citer := keptCiter("by-shape-" + strconv.Itoa(i))
		nodes = append(nodes, keptSQL(`('comment', $1, 'comment', 'author', 'live', '{}', now(), $2, 0)`, citer, shape.madeBy))
		links = append(links, keptSQL(`('comment', $1, '', 'mentions', 'ask', $2)`, citer, w.ids.ask))
		w.readers = append(w.readers, shape.reader)
		if shape.counts {
			keys++
		}
	}
	w.change(keptChecks{noPendingCheck: true, noMarkCheck: true}, func() {
		w.write(`insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event) values ` +
			strings.Join(nodes, ", ") + `; ` + keptLinks(links...))
	})
	ask := []string{w.ids.ask}
	nobody := w.live(w.pools[0], model.Actor{}, ask)[w.ids.ask]
	for _, shape := range shapes {
		want := nobody
		if shape.counts {
			want++
		}
		if got := w.live(w.pools[0], shape.reader, ask)[w.ids.ask]; got != want {
			t.Errorf("with a link from a node whose author is %s, its author %+v counts %d, want %d", shape.name, shape.reader, got, want)
		}
	}
	var stored []string
	if err := w.pools[0].QueryRow(w.ctx, `select keys from backlink_counts where target_id = $1`, w.ids.ask).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if len(stored) != keys {
		t.Fatalf("the ask's parts hold the keys %v, want %d: one for each author whose link counts", stored, keys)
	}

	var missed []string
	for _, who := range w.readers {
		if !maps.Equal(w.keptGoKeyed(who, ask), w.live(w.pools[0], who, ask)) {
			missed = append(missed, who.Kind+"/"+who.ID)
		}
	}
	if len(missed) == 0 {
		t.Fatal("with the reader's keys built in Go from its own fields, every reader reads as the live statement: the case shows nothing graphstore's bound keys catch")
	}
	t.Logf("with the reader's keys built in Go from its own fields, these readers read another count than the live statement: %v", missed)
	w.asWorker(`update backlink_counts set keys = '{}', deltas = '{}' where target_id = $1`, w.ids.ask)
	w.requireControlDiffers(keptChecks{}, "with the first part stored alone")
}

func (w *keptWorld) keptGoKeyed(who model.Actor, ids []string) map[string]int {
	w.t.Helper()
	statement, args, err := keptAskCountStatementWith(w.ctx, who, ids, keptChecks{})
	if err != nil {
		w.t.Fatalf("build the kept read: %v", err)
	}
	name := func(value *string) string {
		if value == nil {
			return `null::jsonb`
		}
		return `to_jsonb(` + store.QuoteLiteral(*value) + `::text)`
	}
	part := func(key string) string { return `coalesce(c.deltas[array_position(c.keys, ` + key + `)], 0)` }
	kind, id := store.QuoteLiteral(who.Kind)+`::text`, store.QuoteLiteral(who.ID)+`::text`
	author := `'a' || jsonb_build_object('kind', ` + kind + `, 'id', ` + id + `)::text`
	credential := `'c' || jsonb_build_object('kind', ` + kind + `, 'id', ` + id + `, 'owner', ` + name(who.Owner) + `, 'service', ` + name(who.Service) + `)::text`
	keyed := strings.Replace(statement, keptReaderCount("c"), `c.count + `+part(author)+` + `+part(credential), 1)
	if keyed == statement {
		w.t.Fatal("the kept read holds no reader count (keptReaderCount) to build in Go")
	}
	rows, err := w.pools[0].Query(w.ctx, keyed, args...)
	if err != nil {
		w.t.Fatalf("the kept read with the keys built in Go: %v", err)
	}
	defer rows.Close()
	counts := map[string]int{}
	if err := scanBacklinkCounts(rows, "ask", counts); err != nil {
		w.t.Fatalf("the kept read with the keys built in Go: %v", err)
	}
	return counts
}

func TestAKeptCountListMixesStoredMarkedUnfilledAndOtherDefinitionAsks(t *testing.T) {
	t.Parallel()
	w := newKeptWorld(t)
	unfilled := "00000000-0000-4000-8000-0000000000aa"
	w.replica(`insert into asks (id, issue_key, author, question) values ($1::uuid, 'KEPT-1', '{"kind":"user","id":"alice"}', 'Unfilled?');
		`+keptCitation("unfilled-citer", "ask", unfilled), unfilled)
	w.asWorker(`delete from backlink_marks where target_id = $1;
		update backlink_counts set definition = 'another build', count = count + 3 where target_id = $2`, unfilled, w.ids.other)
	w.write(keptCitation("marks-the-ask", "ask", w.ids.ask))
	list := []string{w.ids.ask, w.ids.other, unfilled, w.ids.source}
	for _, pool := range w.pools {
		for _, who := range w.readers {
			kept, live := w.kept(pool, who, list, keptChecks{}), w.live(pool, who, list)
			for _, id := range list {
				if kept[id] != live[id] {
					t.Fatalf("the list read as %+v counts %s as %d, want the live statement's %d", who, id, kept[id], live[id])
				}
			}
		}
	}
	if kept, live := w.kept(w.pools[0], model.Actor{}, list, keptChecks{noMarkCheck: true}), w.live(w.pools[0], model.Actor{}, list); kept[w.ids.ask] == live[w.ids.ask] {
		t.Fatalf("the list read without the mark check counts the marked ask as the live statement does (%d): the case shows nothing", live[w.ids.ask])
	}
}

func TestAReadCountsLivePastThePendingRowsItExpands(t *testing.T) {
	t.Parallel()
	unreached := func(n int) string {
		return `select 'graph_node', 'comment:no-such-node-' || g from generate_series(1, ` + strconv.Itoa(n) + `) g`
	}
	for _, c := range []struct {
		name, rows string
		live       bool
	}{
		{"one past the limit, reaching no ask", unreached(keptPendingReadLimit + 1), true},
		{"everything", `values ('everything', '')`, true},
		{"the limit, reaching no ask", unreached(keptPendingReadLimit), false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			w := newKeptWorld(t)
			w.exec(`insert into backlink_pending (kind, key) ` + c.rows)
			w.asWorker(`update backlink_counts set count = count + 100`)
			if !c.live {
				w.requireControlDiffers(keptChecks{}, "with "+c.name+" pending")
				return
			}
			w.requireAsLive("with " + c.name + " pending")
			w.requireControlDiffers(keptChecks{noPendingCheck: true}, "with "+c.name+" pending")
		})
	}
}

func TestTheKeptAskCountMarksEveryRelationItReads(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	statement, _ := backlinkCountSQL("ask", AskBacklinkExclusions, true)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	view := strings.NewReplacer("$1", "'x'::text", "$2", "'{}'::text[]", "$3", "null::jsonb", "$4", "'{}'::text[]").Replace(statement)
	relations, called := keptViewReads(t, tx, "kept_count_reads", view)
	for i := 0; i < len(called); i++ {
		read, calls := keptViewReads(t, tx, "kept_count_reads_"+strconv.Itoa(i), keptFunctionBody(t, tx, called[i]))
		relations = append(relations, read...)
		for _, call := range calls {
			if !slices.Contains(called, call) {
				called = append(called, call)
			}
		}
	}
	markedAlone := []string{"comment_blocks"}
	marked := slices.DeleteFunc(slices.Clone(keptCountedRelations), func(relation string) bool {
		return slices.Contains(markedAlone, relation)
	})
	slices.Sort(relations)
	if relations = slices.Compact(relations); !slices.Equal(relations, marked) {
		t.Fatalf("the count reads %v, and the kept count marks %v beside %v", relations, marked, markedAlone)
	}
	if slices.Sort(called); !slices.Equal(called, keptCountCalled) {
		t.Fatalf("the count calls %v, and the storage identity hashes %v", called, keptCountCalled)
	}
	rows, err := tx.Query(ctx, `
		select t.tgrelid::regclass::text || ' ' || t.tgname from pg_trigger t
		where t.tgname like 'backlink\_mark\_%' and t.tgenabled = 'A' order by 1`)
	if err != nil {
		t.Fatal(err)
	}
	marking, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	var want []string
	for _, relation := range slices.Concat(keptCountedRelations, oldLinkTables, []string{"message_blocks", "message_block_refs"}) {
		for _, event := range keptCountEvents {
			want = append(want, relation+" backlink_mark_"+relation+"_"+event)
		}
	}
	slices.Sort(want)
	if !slices.Equal(marking, want) {
		t.Fatalf("the marking triggers in mode A are %v, want %v", marking, want)
	}
}

func keptViewReads(t *testing.T, tx pgx.Tx, name, body string) (relations, functions []string) {
	t.Helper()
	ctx := t.Context()
	if _, err := tx.Exec(ctx, `create temporary view `+name+` as `+body); err != nil {
		t.Fatalf("make a view of %s: %v", body, err)
	}
	rows, err := tx.Query(ctx, `
		select distinct d.refobjid::regclass::text from pg_depend d join pg_rewrite r on r.oid = d.objid
		where r.ev_class = to_regclass($1) and d.classid = 'pg_rewrite'::regclass
			and d.refclassid = 'pg_class'::regclass and d.refobjid <> r.ev_class`, name)
	if err != nil {
		t.Fatal(err)
	}
	if relations, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
		t.Fatal(err)
	}
	rows, err = tx.Query(ctx, `
		select distinct replace(d.refobjid::regprocedure::text, ',', ', ') from pg_depend d join pg_rewrite r on r.oid = d.objid
		join pg_proc p on p.oid = d.refobjid
		where r.ev_class = to_regclass($1) and d.refclassid = 'pg_proc'::regclass
			and p.pronamespace <> 'pg_catalog'::regnamespace`, name)
	if err != nil {
		t.Fatal(err)
	}
	if functions, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
		t.Fatal(err)
	}
	return relations, functions
}

func keptFunctionBody(t *testing.T, tx pgx.Tx, signature string) string {
	t.Helper()
	var body, language string
	var names, types []string
	if err := tx.QueryRow(t.Context(), `
		select p.prosrc, l.lanname, coalesce(p.proargnames, '{}'),
			array(select format_type(a.type, null) from unnest(p.proargtypes::oid[]) with ordinality a (type, n) order by a.n)
		from pg_proc p join pg_language l on l.oid = p.prolang where p.oid = to_regprocedure($1)`, signature).Scan(&body, &language, &names, &types); err != nil {
		t.Fatalf("read the function %s: %v", signature, err)
	}
	if language != "sql" {
		t.Fatalf("the count calls %s, a function in %s, and no view can hold its body to show what it reads", signature, language)
	}
	for n := len(types); n >= 1; n-- {
		body = strings.ReplaceAll(body, "$"+strconv.Itoa(n), "null::"+types[n-1])
	}
	for i, name := range names {
		if name != "" && i < len(types) {
			body = regexp.MustCompile(`(^|[^.\w])`+regexp.QuoteMeta(name)+`\b`).ReplaceAllString(body, "${1}null::"+types[i])
		}
	}
	return strings.TrimSuffix(strings.TrimSpace(body), ";")
}

func TestTheKeptCountsManifestIsTheMigrations(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	var manifest string
	if err := database.Pool.QueryRow(t.Context(), keptCountManifestSQL).Scan(&manifest); err != nil {
		t.Fatal(err)
	}
	if manifest != keptCountManifest {
		t.Fatalf("a database this build migrated holds the kept count's triggers and functions as manifest %q, and keptCountManifest is %q: "+
			"a migration changed one, so set keptCountManifest to the database's once its marks are reviewed", manifest, keptCountManifest)
	}
}

func TestTheGraphTriggersMarkEachColumnAndKindTheCountReads(t *testing.T) {
	t.Parallel()
	pending := keptChecks{noPendingCheck: true}
	cases := []struct {
		name string
		run  func(w *keptWorld)
	}{
		{"each column of graph_nodes the count reads, changed alone", func(w *keptWorld) {
			w.pointer()
			pod := "kept-pod"
			w.readers = append(w.readers, model.Actor{Kind: "session", ID: "kept-s", Proven: true}, model.Actor{Kind: "user", ID: "carol"},
				model.Actor{Service: &pod})
			p := w.ids.private
			node := func(kind, id, set string) func() {
				return func() { w.write(`update graph_nodes set `+set+` where kind = $1 and id = $2`, kind, id) }
			}
			w.change(pending, node("comment", p, `visibility = 'project'`))
			w.change(pending, node("comment", p, `visibility = 'author'`))
			for _, author := range []string{
				`{"kind":"user","id":"bob"}`, `{"kind":"session","id":"kept-s","proven":true}`, `{"kind":"session","id":"kept-s"}`,
				`{"kind":"session","id":"kept-s","owner":"Carol"}`, `{"kind":"session","id":"kept-s","service":"kept-pod"}`,
			} {
				w.change(pending, node("comment", p, `made_by = `+store.QuoteLiteral(author)))
			}
<<<<<<< 8070ef8d88344ac37717fec3ff8ef5c2ddf6e889
			w.change(pending, node("block", "KEPT/doc#b2", `state = 'gone'`))
			w.change(pending, node("block", "KEPT/doc#b2", `state = 'live'`))
			w.change(pending, node("attribute", "kept-owner", `attributes = '{"name": "invented_owner", "targets": ["nothing"]}'`))
||||||| f9254d1281db75fc7a68718569b4eb9b6cb87b37
			w.change(pending, node("block", "KEPT/doc#b2", `state = 'gone'`))
			w.change(pending, node("block", "KEPT/doc#b2", `state = 'live'`))
			w.change(pending, node("attribute", "kept-owner", `attributes = '{"name": "owner", "targets": ["nothing"]}'`))
=======
			w.change(pending, node("attribute", "kept-owner", `attributes = '{"name": "owner", "targets": ["nothing"]}'`))
>>>>>>> abac30f31911fe080cf79f8e00c72be0b2c83342
			w.change(pending, node("attribute", "kept-owner", `state = 'gone'`))
			w.change(pending, node("attribute", "kept-owner", `state = 'live'`))
		}},
		{"a mention of the ask", func(w *keptWorld) {
			w.carried("t1", "paragraph", "mentions", "ask", w.ids.ask)
			w.linkMoved("t1", w.ids.ask, w.ids.other)
		}},
		{"a mention of a part of the ask", func(w *keptWorld) {
			part := "ask/" + w.ids.ask + "#p1"
			w.carried("t1", "paragraph", "mentions", "ask_block", part)
			w.linkMoved("t1", part, "ask/"+w.ids.other+"#p1")
		}},
<<<<<<< 8070ef8d88344ac37717fec3ff8ef5c2ddf6e889
		{"a tuple of a kind no attribute names", func(w *keptWorld) {
			w.carried("t1", "paragraph", "invented_cites", "ask", w.ids.ask)
			w.tupleWritten("t1", "invented_cites", "ask", w.ids.ask, w.ids.other)
||||||| f9254d1281db75fc7a68718569b4eb9b6cb87b37
		{"a tuple of a kind no attribute names", func(w *keptWorld) {
			w.carried("t1", "paragraph", "cites", "ask", w.ids.ask)
			w.tupleWritten("t1", "cites", "ask", w.ids.ask, w.ids.other)
=======
		{"a link of a kind no attribute names", func(w *keptWorld) {
			w.carried("t1", "paragraph", "cites", "ask", w.ids.ask)
			w.linkMoved("t1", w.ids.ask, w.ids.other)
>>>>>>> abac30f31911fe080cf79f8e00c72be0b2c83342
		}},
		{"an attribute_of tuple to a supertag", func(w *keptWorld) {
			w.pointer()
			w.replica(`insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
				values ('attribute', 'kept-narrow', 'attribute', 'project', 'live', '{"name": "invented_owner", "targets": ["nothing"]}', now(), '{}', 0)`)
			w.settle()
			w.change(pending, func() {
				w.write(`insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
					values ('attribute', 'kept-narrow', 'attribute_of', 'supertag', 'invented_pointer-tag', now(), '{}', 0, true)`)
			})
			w.change(pending, func() { w.write(`update graph_tuples set to_id = 'other-tag' where from_id = 'kept-narrow'`) })
			w.change(pending, func() {
				w.write(`update graph_tuples set to_id = 'invented_pointer-tag' where from_id = 'kept-narrow'`)
			})
			w.change(pending, func() { w.write(`delete from graph_tuples where from_id = 'kept-narrow'`) })
		}},
		{"a column or a kind the count does not read", func(w *keptWorld) {
			w.pointer()
			p := w.ids.private
			for _, set := range []string{
				`supertag = 'invented_note'`, `made_at = made_at - interval '1 day'`, `source_event = source_event + 1`, `project_key = 'KEPT'`,
				`parties = array['alice']`, `attributes = '{"title": "kept"}'`,
			} {
				w.unchanged("the citing comment's "+set, func() { w.write(`update graph_nodes set `+set+` where kind = 'comment' and id = $1`, p) })
			}
			for _, set := range []string{`supertag = 'invented_heading'`, `attributes = '{"level": 2}'`, `made_by = '{"kind":"user","id":"bob"}'`, `state = 'proposed'`} {
				w.unchanged("the pointing block's "+set, func() { w.write(`update graph_nodes set ` + set + ` where kind = 'block' and id = 'KEPT/doc#b2'`) })
			}
			w.unchanged("a person's node written", func() {
				w.write(`insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
					values ('person', 'kept-person', 'person', 'project', 'live', '{}', now(), '{}', 0)`)
			})
			w.unchanged("a person's node gone and given an author", func() {
				w.write(`update graph_nodes set state = 'gone', made_by = '{"kind":"user","id":"bob"}' where kind = 'person' and id = 'kept-person'`)
			})
			w.unchanged("a person's node deleted", func() { w.write(`delete from graph_nodes where kind = 'person' and id = 'kept-person'`) })
			for _, set := range []string{`at = at - interval '1 day'`, `who = '{"kind":"user","id":"bob"}'`, `source_event = source_event + 1`, `legacy_source_seq = 7`} {
				w.unchanged("the attribute's tuple's "+set, func() {
					w.write(`update graph_tuples set ` + set + ` where from_id = 'kept-owner'`)
				})
			}
			w.unchanged("a tuple to an issue written", func() {
				w.write(`insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
					values ('block', 'KEPT/doc#b2', 'mentions', 'issue', 'KEPT-1', now(), '{}', 0, true)`)
			})
			w.unchanged("a tuple to an issue moved", func() { w.write(`update graph_tuples set to_id = 'KEPT-2' where to_kind = 'issue'`) })
			w.unchanged("a tuple to an issue deleted", func() { w.write(`delete from graph_tuples where to_kind = 'issue'`) })
			w.requireAsLive("after the changes the count does not read")
		}},
		{"the control: graph_nodes' filter narrowed by made_by", func(w *keptWorld) {
			w.narrowTrigger("graph_nodes", "backlink_mark_graph_nodes_update", func(definition string) string {
				return strings.Replace(definition, "(old.made_by IS DISTINCT FROM new.made_by)", "false", 1)
			})
			w.settle()
			w.requireStored(w.ids.ask, "after the workers filled under the narrowed filter")
			w.write(`update graph_nodes set made_by = '{"kind":"user","id":"bob"}' where kind = 'comment' and id = $1`, w.ids.private)
			w.requireControlDiffers(keptChecks{}, "after an author change the narrowed filter misses")
		}},
		{"the control: graph_tuples' filter narrowed by attribute_of", func(w *keptWorld) {
			w.pointer()
			w.replica(`delete from graph_tuples where kind = 'attribute_of';
				update graph_nodes set attributes = '{"name": "owner", "targets": ["nothing"]}' where kind = 'attribute' and id = 'kept-owner'`)
			w.narrowTrigger("graph_tuples", "backlink_mark_graph_tuples_insert", func(definition string) string {
				narrowed := strings.Replace(definition, " WHEN (", " WHEN (new.kind <> 'attribute_of' AND (", 1)
				return strings.Replace(narrowed, ") EXECUTE FUNCTION", ")) EXECUTE FUNCTION", 1)
			})
			w.settle()
			w.requireStored(w.ids.ask, "after the workers filled under the narrowed filter")
			w.write(`insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
				values ('attribute', 'kept-owner', 'attribute_of', 'supertag', 'pointer-tag', now(), '{}', 0, true)`)
			w.requireControlDiffers(keptChecks{}, "after a tuple of an attribute the narrowed filter misses")
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			c.run(newKeptWorld(t))
		})
	}
}

func TestAWriteMarksTheAskWhereverItChangesItsCount(t *testing.T) {
	t.Parallel()
	marks := keptChecks{noMarkCheck: true}
	pending := keptChecks{noPendingCheck: true}
<<<<<<< 8070ef8d88344ac37717fec3ff8ef5c2ddf6e889
	counted := []string{"mentions", "invented_cites"}
||||||| f9254d1281db75fc7a68718569b4eb9b6cb87b37
	counted := []string{"mentions", "cites"}
=======
>>>>>>> abac30f31911fe080cf79f8e00c72be0b2c83342
	cases := []struct {
		name string
		run  func(w *keptWorld)
	}{
		{"a link of each kind, written and deleted", func(w *keptWorld) {
			a := w.ids.ask
<<<<<<< 8070ef8d88344ac37717fec3ff8ef5c2ddf6e889
			tupleKinds := slices.Concat(counted, AskBacklinkExclusions, []string{graphstore.TupleInDocument})
			for _, kind := range tupleKinds {
				w.carried("k-"+kind, "paragraph", kind, "ask", a)
			}
			type row struct{ name, insert, remove, kind string }
			var rows []row
			for _, kind := range slices.Concat(counted, AskBacklinkExclusions) {
				rows = append(rows, row{"a refs row of kind " + kind,
					keptSQL(`insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('comment', 'by-kind-' || $1, 'ask', $2, $1)`, kind, a),
					keptSQL(`delete from refs where from_id = 'by-kind-' || $1`, kind), kind})
			}
			for _, kind := range tupleKinds {
				rows = append(rows, row{"a graph_tuples row of kind " + kind,
					keptSQL(`insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
						values ('block', 'KEPT/doc#k-' || $1, $1, 'ask', $2, now(), '{}', 0, true)`, kind, a),
					keptSQL(`delete from graph_tuples where from_id = 'KEPT/doc#k-' || $1`, kind), kind})
			}
			for _, r := range rows {
				for _, write := range []struct{ name, statement string }{{r.name + " written", r.insert}, {r.name + " deleted", r.remove}} {
					if slices.Contains(counted, r.kind) {
						w.change(marks, func() {
							w.write(write.statement)
							w.requireReached(a, "after "+write.name)
						})
						continue
					}
					before := w.liveOfEach(a)
					w.unchanged(write.name, func() { w.write(write.statement) })
					if after := w.liveOfEach(a); !slices.Equal(before, after) {
						t.Fatalf("%s changes the ask's live count from %v to %v", write.name, before, after)
					}
				}
			}
		}},
		{"a row's kind updated into a kind the count leaves out and back", func(w *keptWorld) {
			a, c := w.ids.ask, w.ids.comment
			w.carried("k-moved", "paragraph", "mentions", "ask", a)
			w.write(`insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('comment', 'kind-moved', 'ask', $1, 'invented_cites');
				insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
					values ('block', 'KEPT/doc#k-moved', 'mentions', 'ask', $1, now(), '{}', 0, true);
				insert into comment_block_refs (comment_id, block_id, from_node, to_kind, to_id, kind)
					values ($2::uuid, 'b1', 'comment/' || $2 || '#b1', 'ask', $1, 'invented_cites')`, a, c)
			w.settle()
			for _, moved := range []struct{ table, where, kind, out string }{
				{"refs", `from_id = 'kind-moved'`, "invented_cites", "replies_to"},
				{"graph_tuples", `from_id = 'KEPT/doc#k-moved'`, "mentions", "part_of"},
				{"comment_block_refs", `comment_id = ` + store.QuoteLiteral(c) + `::uuid and kind <> 'mentions'`, "invented_cites", "replies_to"},
			} {
				for _, kind := range []string{moved.out, moved.kind} {
||||||| f9254d1281db75fc7a68718569b4eb9b6cb87b37
			tupleKinds := slices.Concat(counted, AskBacklinkExclusions, []string{graphstore.TupleInDocument})
			for _, kind := range tupleKinds {
				w.carried("k-"+kind, "paragraph", kind, "ask", a)
			}
			type row struct{ name, insert, remove, kind string }
			var rows []row
			for _, kind := range slices.Concat(counted, AskBacklinkExclusions) {
				rows = append(rows, row{"a refs row of kind " + kind,
					keptSQL(`insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('comment', 'by-kind-' || $1, 'ask', $2, $1)`, kind, a),
					keptSQL(`delete from refs where from_id = 'by-kind-' || $1`, kind), kind})
			}
			for _, kind := range tupleKinds {
				rows = append(rows, row{"a graph_tuples row of kind " + kind,
					keptSQL(`insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
						values ('block', 'KEPT/doc#k-' || $1, $1, 'ask', $2, now(), '{}', 0, true)`, kind, a),
					keptSQL(`delete from graph_tuples where from_id = 'KEPT/doc#k-' || $1`, kind), kind})
			}
			for _, r := range rows {
				for _, write := range []struct{ name, statement string }{{r.name + " written", r.insert}, {r.name + " deleted", r.remove}} {
					if slices.Contains(counted, r.kind) {
						w.change(marks, func() {
							w.write(write.statement)
							w.requireReached(a, "after "+write.name)
						})
						continue
					}
					before := w.liveOfEach(a)
					w.unchanged(write.name, func() { w.write(write.statement) })
					if after := w.liveOfEach(a); !slices.Equal(before, after) {
						t.Fatalf("%s changes the ask's live count from %v to %v", write.name, before, after)
					}
				}
			}
		}},
		{"a row's kind updated into a kind the count leaves out and back", func(w *keptWorld) {
			a, c := w.ids.ask, w.ids.comment
			w.carried("k-moved", "paragraph", "mentions", "ask", a)
			w.write(`insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('comment', 'kind-moved', 'ask', $1, 'cites');
				insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
					values ('block', 'KEPT/doc#k-moved', 'mentions', 'ask', $1, now(), '{}', 0, true);
				insert into comment_block_refs (comment_id, block_id, from_node, to_kind, to_id, kind)
					values ($2::uuid, 'b1', 'comment/' || $2 || '#b1', 'ask', $1, 'cites')`, a, c)
			w.settle()
			for _, moved := range []struct{ table, where, kind, out string }{
				{"refs", `from_id = 'kind-moved'`, "cites", "replies_to"},
				{"graph_tuples", `from_id = 'KEPT/doc#k-moved'`, "mentions", "part_of"},
				{"comment_block_refs", `comment_id = ` + store.QuoteLiteral(c) + `::uuid and kind <> 'mentions'`, "cites", "replies_to"},
			} {
				for _, kind := range []string{moved.out, moved.kind} {
=======
			for _, kind := range pmdoc.LinkKinds() {
				for _, write := range []struct{ name, statement string }{
					{"written", keptSQL(keptLinks(`('comment', $1, 'by-kind', $2, 'ask', $3)`), w.ids.comment, kind, a)},
					{"deleted", keptSQL(`delete from text_links where from_id = $1::uuid and kind = $2 and block_id = 'by-kind'`, w.ids.comment, kind)},
				} {
>>>>>>> abac30f31911fe080cf79f8e00c72be0b2c83342
					w.change(marks, func() {
						w.write(write.statement)
						w.requireReached(a, "after a link of kind "+kind+" was "+write.name)
					})
				}
			}
		}},
		{"a citing node's kind or id changed under links that name its old key", func(w *keptWorld) {
			p := w.ids.private
			w.replica(`insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
<<<<<<< 8070ef8d88344ac37717fec3ff8ef5c2ddf6e889
				values ('block', 'KEPT/doc#b1', 'block', 'author', 'live', '{}', now(), '{"kind":"user","id":"alice"}', 0)`)
||||||| f9254d1281db75fc7a68718569b4eb9b6cb87b37
				values ('block', 'KEPT/doc#b1', 'paragraph', 'author', 'live', '{}', now(), '{"kind":"user","id":"alice"}', 0)`)
=======
				values ('block', 'KEPT/doc#b1', 'paragraph', 'author', 'live', '{}', now(), '{"kind":"user","id":"alice"}', 0);
				update graph_nodes set visibility = 'author', made_by = '{"kind":"user","id":"alice"}' where kind = 'block' and id = 'KEPT/doc#b2'`)
>>>>>>> abac30f31911fe080cf79f8e00c72be0b2c83342
			w.settle()
			type key struct{ kind, id string }
			for _, move := range []struct{ from, to key }{
				{key{"comment", p}, key{"comment", p + "-moved"}},
				{key{"comment", p}, key{"message", p}},
				{key{"block", "KEPT/doc#b2"}, key{"block", "KEPT/doc#b2-moved"}},
				{key{"block", "KEPT/doc#b2"}, key{"page", "KEPT/doc#b2"}},
				{key{"block", "KEPT/doc#b1"}, key{"block", "KEPT/doc#b1-moved"}},
			} {
				for _, step := range [][2]key{{move.from, move.to}, {move.to, move.from}} {
					w.change(pending, func() {
						w.replica(`update graph_nodes set kind = $3, id = $4 where kind = $1 and id = $2`, step[0].kind, step[0].id, step[1].kind, step[1].id)
						w.requireReached(w.ids.ask, "after the node "+step[0].kind+":"+step[0].id+" became "+step[1].kind+":"+step[1].id)
					})
				}
			}
		}},
		{"a change found only through other rows, expanded in the snapshot after it", func(w *keptWorld) {
			private := "00000000-0000-4000-8000-0000000000a1"
<<<<<<< 8070ef8d88344ac37717fec3ff8ef5c2ddf6e889
			w.replica(`insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('artifact', $1, 'ask', $2, 'invented_cites');
||||||| f9254d1281db75fc7a68718569b4eb9b6cb87b37
			w.replica(`insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('artifact', $1, 'ask', $2, 'cites');
=======
			w.replica(keptLinks(`('artifact', $1, '', 'mentions', 'ask', $2)`)+`;
>>>>>>> abac30f31911fe080cf79f8e00c72be0b2c83342
				insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
					values ('artifact', 'KEPT/private', 'document', 'author', 'live', '{}', now(), '{"kind":"user","id":"alice"}', 0);
				insert into artifacts (id, slug, name, kind, created_by, ref_key, project_key)
					values ($1::uuid, 'private', 'Private', 'doc', '{}', 'KEPT/private', 'KEPT')`, private, w.ids.ask)
			w.settle()
			for _, found := range []struct{ name, statement string }{
				{"a pointing block for its author alone", `update graph_nodes set visibility = 'author', made_by = '{"kind":"user","id":"alice"}' where kind = 'block' and id = 'KEPT/doc#b2'`},
				{"an author-only node's author changed", keptSQL(`update graph_nodes set made_by = '{"kind":"user","id":"bob"}' where kind = 'comment' and id = $1`, w.ids.private)},
				{"an artifact's ref_key changed by a new slug", keptSQL(`update artifacts set slug = 'moved' where id = $1::uuid`, private)},
			} {
				w.change(pending, func() {
					w.write(found.statement)
					w.requireReached(w.ids.ask, "after "+found.name)
				})
			}
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			c.run(newKeptWorld(t))
		})
	}
}
