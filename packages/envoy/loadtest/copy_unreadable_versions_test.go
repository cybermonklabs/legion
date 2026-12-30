package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// unreadNewest is the document whose newest version, and not its first, is the one no read takes.
const unreadNewest = "publicnewest1"

// unreadCase says what the source of unreadable versions holds beside them: a review of each that
// pins the digest it records, a keyword row of each in the projects of keywords, or unreadNewest.
type unreadCase struct {
	name     string
	reviews  bool
	keywords []string
	newest   bool
}

// unreadSource is the source with what it held before the copy, by document name: the first
// version's search vector, delta and digest (state), its digest alone, and its keyword row's vector.
type unreadSource struct {
	pinnedSource
	documents           []pinnedReview
	state, sum, keyword map[string]string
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
	unreadSumSQL     = `select artifact_version_text_sha256($1::uuid, 1)`
)

// writeUnreadSource writes in a public and in a private project a document of each unreadable form,
// and one whose delta reads as its text. A document's name is a word of its texts, and of no other's.
func writeUnreadSource(t *testing.T, database *store.Store, c unreadCase) unreadSource {
	t.Helper()
	pool := database.Pool
	source := unreadSource{state: map[string]string{}, sum: map[string]string{}, keyword: map[string]string{}}
	for _, document := range []struct{ name, project, form string }{
		{"publicrange1", "PIN", "range"},
		{"publichalf1", "PIN", "half"},
		{"publicdelta1", "PIN", "delta"},
		{"privaterange1", "PRV", "range"},
		{"privatehalf1", "PRV", "half"},
		{"privatesentinel1", "PRV", "sentinel"},
		{"privatedelta1", "PRV", "delta"},
	} {
		p := pinnedReview{name: document.name, project: document.project, version: 1, form: document.form}
		if c.reviews && p.form != "sentinel" {
			p.pin, p.source = "own", "insert"
		}
		source.documents = append(source.documents, p)
	}
	written := source.documents
	if c.newest {
		written = append(slices.Clone(written), pinnedReview{name: unreadNewest, project: "PIN", version: 1})
	}
	source.pinnedSource = writePinnedReviews(t, database, written)
	if c.newest {
		breakNewestVersion(t, pool, source.document[unreadNewest])
		writeRows(t, pool, `update refs_one_source_seed_cursor set done_at = now()`)
	}
	for i, p := range source.documents {
		id := source.document[p.name]
		if slices.Contains(c.keywords, p.project) {
			writeRows(t, pool, `insert into search_text_versions
				(kind, id, issue_key, project_key, event_id, event_seq, started_at, body, body_from, spec_artifact_id, spec_version, search)
				select 'issue', i.key, i.key, i.project_key, (select max(e.id) from events e where e.issue_key = i.key), $2::integer, now(), i.title, 'row', $1::uuid, 1,
					issue_search_vector(i.key, i.title, $3) from issues i where i.key = $4`, id, 1000001+i, source.text[p.name], p.project+"-1")
			source.keyword[p.name] = readOne(t, pool, unreadKeywordSQL, id)
		}
		source.state[p.name], source.sum[p.name] = readOne(t, pool, unreadStateSQL, id), readOne(t, pool, unreadSumSQL, id)
		if !strings.Contains(source.state[p.name], "'"+p.name+"'") {
			t.Fatalf("%s: the source's search vector lacks the document's word: %s", p.name, source.state[p.name])
		}
	}
	for needle, tables := range tablesHolding(t, pool, source.privateNeedles()) {
		if len(tables) == 0 {
			t.Fatalf("no table of the source holds %s, so a search of the copy for it shows nothing", needle)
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

// privateNeedles are the words and the recorded digests that only the private first versions hold.
// Every version of the half form records one digest, which the public one keeps.
func (s unreadSource) privateNeedles() []string {
	var needles []string
	for _, p := range s.documents {
		if p.project != "PRV" {
			continue
		}
		needles = append(needles, p.name)
		if p.form != "half" {
			needles = append(needles, s.sum[p.name])
		}
	}
	return needles
}

// tablesHolding is, for each needle, every table with a row whose text holds it. A bytea shows as
// its hexadecimal digits there, so a digest is found in either form.
func tablesHolding(t *testing.T, pool *store.Pool, needles []string) map[string][]string {
	t.Helper()
	held := map[string][]string{}
	for _, needle := range needles {
		held[needle] = nil
	}
	tables := strings.Split(readOne(t, pool, `select string_agg(c.oid::regclass::text, ' ' order by c.oid::regclass::text) from pg_class c
		where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p') and not c.relispartition`), " ")
	for _, table := range tables {
		found := readOne(t, pool, `select coalesce(string_agg(needle.word, ' '), '') from unnest($1::text[]) as needle(word)
			where exists (select from `+table+` as held_row where strpos(held_row::text, needle.word) > 0)`, needles)
		for _, needle := range strings.Fields(found) {
			held[needle] = append(held[needle], table)
		}
	}
	return held
}

// checkUnreadVersions reads each document of source and its replicas below multiple. A public
// version stands as it stood. A private one that no read takes holds no old word and no old digest,
// in no table, and is still refused as corrupt. A private one that reads has the words of its new
// text. A review's pin is the digest its version records, as before.
func checkUnreadVersions(t *testing.T, database *store.Store, c unreadCase, source unreadSource, multiple int) {
	t.Helper()
	ctx, pool := t.Context(), database.Pool
	made := map[string]string{}
	for _, p := range source.documents {
		for r := range multiple {
			id, at := source.document[p.name], fmt.Sprintf("%s/%d", p.name, r)
			if r > 0 {
				id = copyReplicaUUID(id, r)
			}
			private := p.project == "PRV"
			stored, err := versions.Text(ctx, pool, id, 1)
			if (err != nil) != p.unreadable() {
				t.Fatalf("%s: the version reads with error %v, want an error %t as before the copy", at, err, p.unreadable())
			}
			search := readOne(t, pool, `select search::text from artifact_versions where artifact_id = $1::uuid and number = 1`, id)
			sum := readOne(t, pool, unreadSumSQL, id)
			switch {
			case !private:
				if state := readOne(t, pool, unreadStateSQL, id); state != source.state[p.name] {
					t.Errorf("%s: the public version holds %s, want %s as before the copy", at, state, source.state[p.name])
				}
				if want := map[string]string{"range": "XX001", "half": "22021"}[p.form]; err != nil && !store.ReadSQLState(err).Is(want) {
					t.Errorf("%s: the public version is refused with %v, want SQLSTATE %s as before the copy", at, err, want)
				}
			case p.unreadable():
				if search != "" {
					t.Errorf("%s: the search vector of the private version holds %s, want no word", at, search)
				}
				if sum == source.sum[p.name] {
					t.Errorf("%s: the private version records the digest %s of its old text", at, sum)
				}
				if other := made[sum]; r == 0 && other != "" {
					t.Errorf("%s: the private version records the digest %s, as %s does", at, sum, other)
				}
				if r == 0 {
					made[sum] = at
				}
				if !errors.Is(err, versions.ErrCorruptVersion) {
					t.Errorf("%s: the private version is refused with %v, want it refused as corrupt", at, err)
				}
				if matched, _, err := versions.Match(ctx, pool, id, source.text[p.name]); err != nil || matched != nil {
					t.Errorf("%s: the server finds the old text of the private version: %t (%v)", at, matched != nil, err)
				}
			default:
				want := readOne(t, pool, `select search_vector('', search_document_text($1))::text`, stored.Text)
				if stored.Text == source.text[p.name] || search != want || sum != textSum(stored.Text) {
					t.Errorf("%s: the private version that reads as %q holds the words %s and the digest %s, want those of a new text", at, stored.Text, search, sum)
				}
			}
			if p.pin != "" {
				review, err := docs.NewestReview(ctx, pool, id)
				if err != nil || review == nil {
					t.Fatalf("%s: the copy holds the review %s (%v)", at, inJSON(t, review), err)
				}
				if got := pinWord(review.ContentSHA256); got != sum || pinWord(review.ContentSHA256Source) != p.source {
					t.Errorf("%s: the review pins %s by %q, want %s by %q, which its version records", at, got, pinWord(review.ContentSHA256Source), sum, p.source)
				}
			}
			if !slices.Contains(c.keywords, p.project) {
				continue
			}
			var spec *string
			if err == nil {
				spec = &stored.Text
			}
			want := readOne(t, pool, `select issue_search_vector(id, body, $2)::text from search_text_versions where spec_artifact_id = $1::uuid and spec_version = 1`, id, spec)
			if !private && r == 0 {
				want = source.keyword[p.name]
			}
			if got := readOne(t, pool, unreadKeywordSQL, id); got != want {
				t.Errorf("%s: the keyword row that names the version holds %s, want %s", at, got, want)
			}
		}
	}
	for needle, tables := range tablesHolding(t, pool, source.privateNeedles()) {
		if len(tables) > 0 {
			t.Errorf("the copy holds %s of a private version in %v", needle, tables)
		}
	}
}

// TestTheScrubLeavesNothingOfAnUnreadablePrivateVersion scrubs a source of unreadable versions, with
// a digest of a text no version gives in each column that keeps a block's. The digests planted
// beside the private documents are gone, and those beside the public ones stand, as do the public
// versions' whole rows.
func TestTheScrubLeavesNothingOfAnUnreadablePrivateVersion(t *testing.T) {
	t.Parallel()
	for _, c := range []unreadCase{
		{name: "alone"},
		{name: "with its review", reviews: true},
		{name: "with its keyword row", keywords: []string{"PIN", "PRV"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			pool := database.Pool
			source := writeUnreadSource(t, database, c)
			const rows = `select string_agg(v::text || coalesce(f::text, ''), ' ' order by v.artifact_id, v.number) from artifact_versions v
				left join artifact_version_forms f on f.version_id = v.id join artifacts a on a.id = v.artifact_id where a.issue_key = 'PIN-1'`
			before := readOne(t, pool, rows)
			planted := map[string][]string{}
			for _, p := range source.documents {
				id, key := source.document[p.name], p.project+"-1"
				for column, statement := range map[string]string{
					"document_blocks": `insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
						values ($1::uuid, 'gone', $3, 'paragraph', $2, '', 1, now())`,
					"decision_keeps": `insert into decision_keeps (artifact_id, block_id, text_sha256, changed_version, kept_by)
						select id, 'gone', $2, 1, 'alice' from artifacts where id = $1::uuid and issue_key = $3`,
					"check_results": `insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256, role, commit_sha, verdict, actor)
						values ($3, $3, $1::uuid, 'gone', 1, $2, 'tester', '0000000000000000000000000000000000000001', 'pass', '{"kind":"user","id":"alice"}')`,
				} {
					digest := textSum("The block of " + p.name + " in " + column)
					writeRows(t, pool, statement, id, digest, key)
					planted[p.project] = append(planted[p.project], digest)
				}
			}
			if _, _, err := scrubPrivateData(t.Context(), database, nil, 7, nil); err != nil {
				t.Fatalf("scrub the source: %v", err)
			}
			checkUnreadVersions(t, database, c, source, 1)
			if after := readOne(t, pool, rows); after != before {
				t.Errorf("the scrub changes the versions of the public documents from %s to %s", before, after)
			}
			for project, digests := range planted {
				for digest, tables := range tablesHolding(t, pool, digests) {
					if held := len(tables) > 0; held != (project == "PIN") {
						t.Errorf("the scrub leaves the block digest %s of a document of %s in %v", digest, project, tables)
					}
				}
			}
		})
	}
}

// TestTheScrubLeavesNoWordOfAnUnreadableNewestVersion scrubs a private document whose newest version
// no read takes. document_search keeps that version's words beside the version. The scrub may stop at
// the document's room, which it makes from the newest text, and has replaced the words by then.
func TestTheScrubLeavesNoWordOfAnUnreadableNewestVersion(t *testing.T) {
	t.Parallel()
	const name = "privatenewest1"
	database := storetest.Open(t)
	ctx, pool := t.Context(), database.Pool
	document := writePinnedReviews(t, database, []pinnedReview{{name: name, project: "PRV", version: 1}}).document[name]
	breakNewestVersion(t, pool, document)
	if tables := tablesHolding(t, pool, []string{name})[name]; !slices.Contains(tables, "document_search") {
		t.Fatalf("the source holds the document's word in %v and not in document_search, so the case shows nothing", tables)
	}
	if _, _, err := scrubPrivateData(ctx, database, nil, 7, nil); err != nil && !strings.Contains(err.Error(), "read the newest version of document "+document) {
		t.Fatalf("scrub the source: %v", err)
	}
	if tables := tablesHolding(t, pool, []string{name})[name]; len(tables) > 0 {
		t.Errorf("the scrub leaves the word %s of the private document in %v", name, tables)
	}
	if _, err := versions.Text(ctx, pool, document, 2); !errors.Is(err, versions.ErrCorruptVersion) {
		t.Errorf("the newest version reads with %v after the scrub, want it refused as corrupt", err)
	}
}

func unreadCopyOptions(multiple int) copyOptions {
	return copyOptions{CopyID: "unreadable-versions", Multiple: multiple, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: time.Now().UTC()}
}

// TestACopyGoesOnPastAnUnreadableVersion copies a source of unreadable versions to its end, the last
// case stopped in its multiply and resumed. Each text that reads has its display tree, and the saved
// census counts the source's unreadable versions by reason, though the scrub has changed that of a
// private one.
func TestACopyGoesOnPastAnUnreadableVersion(t *testing.T) {
	t.Parallel()
	for _, c := range []unreadCase{
		{name: "alone"},
		{name: "with its keyword row", keywords: []string{"PIN"}},
		{name: "as the newest", newest: true},
		{name: "with all of them", reviews: true, keywords: []string{"PIN", "PRV"}, newest: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			ctx, pool := t.Context(), database.Pool
			source := writeUnreadSource(t, database, c)
			counts := `{"private":{"22021":1,"XX001":2},"public":{"22021":1,"XX001":1}}`
			if c.newest {
				counts = `{"private":{"22021":1,"XX001":2},"public":{"22021":1,"XX001":2}}`
			}
			opts := unreadCopyOptions(2)
			checkCounts := func() {
				t.Helper()
				record, err := (copyProgress{pool: pool, copyID: opts.CopyID}).savedRecord(ctx)
				if err != nil || record == nil {
					t.Fatalf("the saved record is %v (%v)", record, err)
				}
				var saved struct {
					Census struct {
						Unreadable json.RawMessage `json:"unreadable_versions"`
					} `json:"census"`
				}
				if err := json.Unmarshal([]byte(inJSON(t, record)), &saved); err != nil {
					t.Fatal(err)
				}
				if got := string(saved.Census.Unreadable); got != counts {
					t.Errorf("the saved census counts the unreadable versions %s, want %s", got, counts)
				}
			}
			if c.reviews {
				opts.Multiple, opts.StopAfterSteps = 3, 1
				if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts); !errors.Is(err, errCopyStopped) {
					t.Fatalf("the copy to stop in its multiply ended with %v", err)
				}
				checkCounts()
				opts.StopAfterSteps = 0
			}
			if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts); err != nil {
				t.Fatalf("copy the source: %v", err)
			}
			checkCounts()
			checkUnreadVersions(t, database, c, source, opts.Multiple)
			for name, id := range source.document {
				for r := range opts.Multiple {
					if r > 0 {
						id = copyReplicaUUID(source.document[name], r)
					}
					for number := 1; number <= 2; number++ {
						stored, err := versions.Text(ctx, pool, id, number)
						if err != nil {
							continue
						}
						if pmdoc.DisplayTreeToStore(stored.Text, pmdoc.DisplayLatest) == nil {
							t.Fatalf("%s/%d: version %d has no display tree to store, so the case shows nothing", name, r, number)
						}
						sum := pmdoc.TextSum(stored.Text)
						if held := readOne(t, pool, `select count(*)::text from text_trees where sum = $1 and mode = $2 and version = $3`,
							sum[:], int16(pmdoc.DisplayLatest), pmdoc.DisplayTreeVersionNow()); held != "1" {
							t.Errorf("%s/%d: the copy holds %s display trees of version %d, which reads, want 1", name, r, held, number)
						}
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
// does, before the census and again within the multiply. The copy stops both times, the first before
// it saves a record.
func TestACopyStopsAtAnotherFailureToReadAVersion(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx, pool := t.Context(), database.Pool
	writeUnreadSource(t, database, unreadCase{keywords: []string{"PIN"}})
	whole := readOne(t, pool, `select pg_get_functiondef('artifact_version_text(uuid, integer)'::regprocedure)`)
	define := func(function string) {
		t.Helper()
		if _, err := pool.Exec(ctx, function); err != nil {
			t.Fatal(err)
		}
	}
	const broken = `create or replace function artifact_version_text(p_artifact uuid, p_number integer) returns text
		language plpgsql stable strict parallel safe as $$ begin raise exception 'the disk does not answer' using errcode = '58030'; end $$`
	opts := unreadCopyOptions(2)
	define(broken)
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts); !store.ReadSQLState(err).Is("58030") {
		t.Fatalf("the copy of versions whose disk does not answer ended with %v, want SQLSTATE 58030", err)
	}
	if record, err := (copyProgress{pool: pool, copyID: opts.CopyID}).savedRecord(ctx); err != nil || record != nil {
		t.Errorf("the copy that could not count its unreadable versions saved the record %s (%v)", inJSON(t, record), err)
	}
	define(whole)
	opts.StopAfterSteps = 1
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts); !errors.Is(err, errCopyStopped) {
		t.Fatalf("the copy to stop in its multiply ended with %v", err)
	}
	define(broken)
	opts.StopAfterSteps = 0
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts); !store.ReadSQLState(err).Is("58030") {
		t.Errorf("the multiply of versions whose disk does not answer ended with %v, want SQLSTATE 58030", err)
	}
}
