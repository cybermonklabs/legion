package main

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// unreadDocuments are a document of each unreadable form, and one whose delta reads as its text. A
// document's name is a word of its texts, and of no other's.
var unreadDocuments = []pinnedReview{
	{name: "range1", project: "PIN", version: 1, form: "range"},
	{name: "half1", project: "PIN", version: 1, form: "half"},
	{name: "sentinel1", project: "PIN", version: 1, form: "sentinel"},
	{name: "delta1", project: "PIN", version: 1, form: "delta"},
}

// unreadNewest is the document whose newest version, and not its first, is the one no read takes.
const unreadNewest = "newest1"

// unreadCase says what the source holds beside unreadDocuments, a keyword row that names the first
// version of each or unreadNewest, and whether its copy is stopped in the multiply and resumed.
type unreadCase struct {
	name                      string
	keywords, newest, resumed bool
}

// unreadSource is the source with what it held before the copy, by document name: the first
// version's search vector, delta and digest (state), the SQLSTATE that refuses it, and its keyword
// row's vector.
type unreadSource struct {
	pinnedSource
	state, refused, keyword map[string]string
}

func readOne(t *testing.T, pool *store.Pool, query string, args ...any) string {
	t.Helper()
	var out string
	if err := pool.QueryRow(t.Context(), query, args...).Scan(&out); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return out
}

func writeRows(t *testing.T, pool *store.Pool, statement string, args ...any) {
	t.Helper()
	if tag, err := pool.Exec(t.Context(), statement, args...); err != nil || tag.RowsAffected() == 0 {
		t.Fatalf("%s: %d rows, %v", statement, tag.RowsAffected(), err)
	}
}

const (
	unreadStateSQL   = `select v.search::text || ' ' || f.delta::text || ' ' || encode(f.text_sha256, 'hex') from artifact_versions v join artifact_version_forms f on f.version_id = v.id where v.artifact_id = $1::uuid and v.number = 1`
	unreadKeywordSQL = `select search::text from search_text_versions where spec_artifact_id = $1::uuid and spec_version = 1`
)

// readVersion is the text of a version of document, or the SQLSTATE with which the server refuses it
// as corrupt.
func readVersion(t *testing.T, pool *store.Pool, document string, number int) (string, string) {
	t.Helper()
	stored, err := versions.Text(t.Context(), pool, document, number)
	if err == nil {
		return stored.Text, ""
	}
	for _, state := range []string{"XX001", "22021"} {
		if store.ReadSQLState(err).Is(state) {
			return "", state
		}
	}
	t.Fatalf("version %d of document %s: %v", number, document, err)
	return "", ""
}

func writeUnreadSource(t *testing.T, database *store.Store, c unreadCase) unreadSource {
	t.Helper()
	pool := database.Pool
	source := unreadSource{state: map[string]string{}, refused: map[string]string{}, keyword: map[string]string{}}
	written := unreadDocuments
	if c.newest {
		written = append(slices.Clone(written), pinnedReview{name: unreadNewest, project: "PIN", version: 1})
	}
	source.pinnedSource = writePinnedReviews(t, database, written)
	writeRows(t, pool, `update projects set visibility = 'public' where visibility = 'private'`)
	if c.newest {
		breakNewestVersion(t, pool, source.document[unreadNewest])
		writeRows(t, pool, `update refs_one_source_seed_cursor set done_at = now()`)
	}
	for i, p := range unreadDocuments {
		id := source.document[p.name]
		if c.keywords {
			writeRows(t, pool, `insert into search_text_versions
				(kind, id, issue_key, project_key, event_id, event_seq, started_at, body, body_from, spec_artifact_id, spec_version, search)
				select 'issue', i.key, i.key, i.project_key, (select max(e.id) from events e where e.issue_key = i.key), $2::integer, now(), i.title, 'row', $1::uuid, 1,
					issue_search_vector(i.key, i.title, $3) from issues i where i.key = 'PIN-1'`, id, 1000001+i, source.text[p.name])
			source.keyword[p.name] = readOne(t, pool, unreadKeywordSQL, id)
		}
		source.state[p.name] = readOne(t, pool, unreadStateSQL, id)
		if !strings.Contains(source.state[p.name], "'"+p.name+"'") {
			t.Fatalf("%s: the source's search vector lacks the document's word: %s", p.name, source.state[p.name])
		}
		if _, source.refused[p.name] = readVersion(t, pool, id, 1); (source.refused[p.name] != "") != p.unreadable() {
			t.Fatalf("%s: the source's version is refused with %q, want a refusal %t", p.name, source.refused[p.name], p.unreadable())
		}
	}
	return source
}

// breakNewestVersion stores the second and newest version of document as a delta, whose base would be
// a third.
func breakNewestVersion(t *testing.T, pool *store.Pool, document string) {
	t.Helper()
	writeRows(t, pool, `insert into artifact_version_forms as f (version_id, text_form, delta_base, delta, text_sha256, text_length)
		select id, 2, 3, '[[0, 1]]', sha256('x'), 1 from artifact_versions where artifact_id = $1::uuid and number = 2
		on conflict (version_id) do update set text_form = excluded.text_form, delta_base = excluded.delta_base, delta = excluded.delta,
			text_sha256 = excluded.text_sha256, text_length = excluded.text_length`, document)
	writeRows(t, pool, `update artifact_versions set markdown = null where artifact_id = $1::uuid and number = 2`, document)
}

func unreadCopyOptions(multiple int) copyOptions {
	return copyOptions{CopyID: "unreadable-versions", Multiple: multiple, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: time.Now().UTC()}
}

// TestACopyGoesOnPastAnUnreadableVersion copies a source of unreadable versions to its end. Each of
// them stands in every replica as in the source, refused for the source's reason, and each text that
// reads has its display tree.
func TestACopyGoesOnPastAnUnreadableVersion(t *testing.T) {
	t.Parallel()
	for _, c := range []unreadCase{
		{name: "alone"},
		{name: "with its keyword row", keywords: true},
		{name: "as the newest", newest: true},
		{name: "with all of them, resumed", keywords: true, newest: true, resumed: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			ctx, pool := t.Context(), database.Pool
			source := writeUnreadSource(t, database, c)
			opts := unreadCopyOptions(2)
			if c.resumed {
				opts.Multiple, opts.StopAfterSteps = 3, 1
				if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts); !errors.Is(err, errCopyStopped) {
					t.Fatalf("the copy to stop in its multiply ended with %v", err)
				}
				opts.StopAfterSteps = 0
			}
			if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts); err != nil {
				t.Fatalf("copy the source: %v", err)
			}
			for name, document := range source.document {
				for r := range opts.Multiple {
					id, at := document, fmt.Sprintf("%s/%d", name, r)
					if r > 0 {
						id = copyReplicaUUID(document, r)
					}
					first, refused := readVersion(t, pool, id, 1)
					newest, newestRefused := readVersion(t, pool, id, 2)
					if refused != source.refused[name] || (newestRefused != "") != (name == unreadNewest) {
						t.Errorf("%s: the versions are refused with %q and %q, want %q as in the source, and the second refused %t", at, refused, newestRefused, source.refused[name], name == unreadNewest)
					}
					for number, text := range map[int]string{1: first, 2: newest} {
						if text == "" {
							continue
						}
						if pmdoc.DisplayTreeToStore(text, pmdoc.DisplayLatest) == nil {
							t.Fatalf("%s: version %d has no display tree to store, so the case shows nothing", at, number)
						}
						sum := pmdoc.TextSum(text)
						if held := readOne(t, pool, `select count(*)::text from text_trees where sum = $1 and mode = $2 and version = $3`,
							sum[:], int16(pmdoc.DisplayLatest), pmdoc.DisplayTreeVersionNow()); held != "1" {
							t.Errorf("%s: the copy holds %s display trees of version %d, which reads, want 1", at, held, number)
						}
					}
					if held := readOne(t, pool, `select count(*)::text from search_items where kind = 'document' and id = $1`, id); held != "1" {
						t.Errorf("%s: search_items holds %s rows of the document, want 1", at, held)
					}
					if name == unreadNewest {
						continue
					}
					if state := readOne(t, pool, unreadStateSQL, id); state != source.state[name] {
						t.Errorf("%s: the version holds %s, want %s as in the source", at, state, source.state[name])
					}
					if !c.keywords {
						continue
					}
					want := source.keyword[name]
					if r > 0 {
						var spec *string
						if refused == "" {
							spec = &first
						}
						want = readOne(t, pool, `select issue_search_vector(id, body, $2)::text from search_text_versions where spec_artifact_id = $1::uuid and spec_version = 1`, id, spec)
					}
					if got := readOne(t, pool, unreadKeywordSQL, id); got != want {
						t.Errorf("%s: the keyword row that names the version holds %s, want %s", at, got, want)
					}
				}
			}
			if done := readOne(t, pool, `select coalesce(bool_and(done), false)::text from text_tree_rebuild`); done != "true" {
				t.Errorf("the copy says its display trees are stored: %s, want true", done)
			}
		})
	}
}

// TestACopyStopsAtAnotherFailureToReadAVersion makes every read of a delta version fail as a disk
// does, within the multiply. The copy stops, and goes on to its end once the disk answers.
func TestACopyStopsAtAnotherFailureToReadAVersion(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx, pool := t.Context(), database.Pool
	writeUnreadSource(t, database, unreadCase{keywords: true})
	whole := readOne(t, pool, `select pg_get_functiondef('artifact_version_text(uuid, integer)'::regprocedure)`)
	define := func(function string) {
		t.Helper()
		if _, err := pool.Exec(ctx, function); err != nil {
			t.Fatal(err)
		}
	}
	opts := unreadCopyOptions(2)
	opts.StopAfterSteps = 1
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts); !errors.Is(err, errCopyStopped) {
		t.Fatalf("the copy to stop in its multiply ended with %v", err)
	}
	opts.StopAfterSteps = 0
	define(`create or replace function artifact_version_text(p_artifact uuid, p_number integer) returns text
		language plpgsql stable strict parallel safe as $$ begin raise exception 'the disk does not answer' using errcode = '58030'; end $$`)
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts); !store.ReadSQLState(err).Is("58030") {
		t.Fatalf("the multiply of versions whose disk does not answer ended with %v, want SQLSTATE 58030", err)
	}
	define(whole)
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts); err != nil {
		t.Errorf("the copy did not go on once the disk answered: %v", err)
	}
}
