package api

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/keylesstest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	wordsAuthor  = `{"kind":"user","id":"alice"}`
	wordsQuoted  = "7e000000-0000-4000-8000-000000000001"
	wordsReply   = "7e000000-0000-4000-8000-000000000002"
	wordsEdited  = "7e000000-0000-4000-8000-000000000003"
	wordsDeleted = "7e000000-0000-4000-8000-000000000004"
)

const everyProjectSettings = `select set_config('dispatch.viewer_sees', coalesce((select string_agg(key, ',') from public.projects), ''), true),
	set_config('dispatch.viewer_open', 'true', true), set_config('dispatch.viewer_person', '', true),
	set_config('dispatch.viewer_session', '', true), set_config('dispatch.viewer_project', '', true)`

const mainRelatedTermsSQL = `
with body as (
  select search_document_text($2::text) as text
),
text_lexemes as (
  select u.lexeme, coalesce(array_length(u.positions, 1), 1) as tf
    from body cross join lateral unnest(search_vector('', body.text)) u
),
totals as (
  select items, refreshed_at from search_term_totals where project_key = $1
),
own_items as (
  select i.search from issues i cross join totals t
   where i.key = $3 and i.project_key = $1 and i.created_at <= t.refreshed_at
  union all
  select v.search from artifacts a cross join totals t
    join lateral (select artifact_version_search(v.search) as search from artifact_versions v
                  where v.artifact_id = a.id and v.created_at <= t.refreshed_at
                  order by v.number desc limit 1) v on true
   where a.kind = 'doc' and a.project_key = $1 and (a.issue_key = $3 or a.id = $4::uuid)
  union all
  select c.search from comments c cross join totals t
    left join issues i on i.key = c.issue_key
    left join artifacts a on a.id = c.artifact_id
   where (c.issue_key = $3 or c.artifact_id = $4::uuid) and coalesce(i.project_key, a.project_key) = $1
     and c.created_at <= t.refreshed_at
  union all
  select k.search from asks k cross join totals t
    left join issues i on i.key = k.issue_key
    left join artifacts a on a.id = coalesce(k.artifact_id, k.block_artifact_id)
   where (k.issue_key = $3 or coalesce(k.artifact_id, k.block_artifact_id) = $4::uuid)
     and coalesce(i.project_key, a.project_key) = $1 and k.created_at <= t.refreshed_at
  union all
  select m.search from messages m cross join totals t
    join issues i on i.key = m.issue_key
   where m.issue_key = $3 and i.project_key = $1 and m.created_at <= t.refreshed_at
),
own_counts as (
  select u.lexeme, count(*) as n
    from own_items o cross join lateral unnest(o.search) u
   where u.lexeme in (select lexeme from text_lexemes)
   group by u.lexeme
),
words as (
  select w.word, min(w.n) as n
    from regexp_split_to_table(search_text($5::text), '\s+') with ordinality w(word, n)
   where w.word <> ''
   group by w.word
),
surfaces as (
  select distinct on (u.lexeme) u.lexeme, regexp_replace(w.word, '^[^[:alnum:]]+|[^[:alnum:]]+$', '', 'g') as word
    from words w
    cross join lateral (select to_tsvector('english', w.word) as vector) wv
    cross join lateral unnest(wv.vector) u
   order by u.lexeme, length(wv.vector) > 1, w.n
)
select l.lexeme, l.tf, quote_literal(l.lexeme),
       case when s.ndoc is not null then greatest(s.ndoc - coalesce(o.n, 0), 0) end,
       coalesce(sf.word, ''), t.items
  from text_lexemes l
  left join totals t on true
  left join search_term_stats s on t.items is not null and s.project_key = $1 and s.lexeme = l.lexeme
  left join own_counts o on o.lexeme = l.lexeme
  left join surfaces sf on sf.lexeme = l.lexeme`

func newWordsWorld(t *testing.T, hidden bool) (*store.Store, *server) {
	t.Helper()
	_, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	seedExec(t, database, "a public project and one that becomes private", `insert into projects (key, name, default_assignee) values ('HOME', 'Home', 'alice'), ('VAULT', 'Vault', 'alice')`)
	seedExec(t, database, "their issues", `insert into issues (key, project_key, number, title, created_by, rank) values
		('HOME-1', 'HOME', 1, 'Quadrant survey', $1, 'U'), ('HOME-2', 'HOME', 2, 'Gnomon shadow', $1, 'V'),
		('VAULT-1', 'VAULT', 1, 'Kept apart', $1, 'W')`, wordsAuthor)
	seedExec(t, database, "a message of VAULT that the hidden replies quote", `insert into messages (id, issue_key, author, body) values ($1, 'VAULT-1', $2, 'The gnomon is private.')`, wordsQuoted, wordsAuthor)
	seedExec(t, database, "a message of HOME that every reader reads", `insert into messages (issue_key, author, body) values ('HOME-2', $1, 'The gnomon is ready.')`, wordsAuthor)
	moved := contracts.DispatchStatusCommentHiddenMove
	if hidden {
		moved = "- VAULT-1 moved from `numbat` to `done` (`include_children`)"
		for id, body := range map[string]string{wordsReply: "Quokka gnomon noted.", wordsEdited: "Wombat gnomon noted.", wordsDeleted: "Possum gnomon noted."} {
			seedExec(t, database, "a reply on HOME that quotes an item of VAULT", `insert into messages (id, issue_key, author, body, in_reply_to, replies_to_quote)
				values ($1, 'HOME-2', $2, $3, $4, 'gnomon')`, id, wordsAuthor, body, wordsQuoted)
		}
	}
	seedExec(t, database, "a comment that every reader of HOME reads", `insert into comments (issue_key, author, body) values ('HOME-2', $1, 'The gnomon casts a shadow.')`, wordsAuthor)
	seedStatusComment(t, database, "HOME-1", "Dispatch changed the issues below.\n\n"+moved)
	refreshTermStatsPass(t, database, "HOME")
	if hidden {
		var copies int
		if err := database.Pool.QueryRow(t.Context(), `select count(*) from messages where project_key = 'HOME' and target_project_keys = '{VAULT}'`).Scan(&copies); err != nil || copies != 3 {
			t.Fatalf("%d messages of HOME hold a quote of VAULT (%v), want the three hidden replies", copies, err)
		}
		seedExec(t, database, "an edit that the counts have not taken in", `update messages set body = 'Echidna gnomon noted.' where id = $1`, wordsEdited)
		seedExec(t, database, "a delete that the counts have not taken in", `update messages set body = '', deleted_at = now(), deleted_by = $2 where id = $1`, wordsDeleted, wordsAuthor)
	}
	seedExec(t, database, "VAULT becomes private", `update projects set visibility = 'private' where key = 'VAULT'`)
	seedExec(t, database, "the end of the key fills", `insert into key_fills (table_name, started_at, done_at)
		select name, now(), now() from unnest(array['asks', 'comments', 'document_search', 'messages']) name`)
	return database, served
}

func seedStatusComment(t *testing.T, database *store.Store, issue, body string) {
	t.Helper()
	seedExec(t, database, "a status comment", `insert into comments (issue_key, author, body) values ($1, jsonb_build_object('kind', 'system', 'id', $2::text), $3)`,
		issue, contracts.DispatchStatusCommentActor, body)
}

func serverViewerOf(project string) model.Viewer {
	viewer := everyProjectViewer
	viewer.Sees = []string{project}
	return viewer
}

func pickTermsAs(t *testing.T, served *server, viewer store.Viewer, text string, exclude relatedExclusion) relatedTerms {
	t.Helper()
	ctx := withHeldViewer(served.requestContext(t.Context()), model.Viewer{Sees: viewer.Sees, Person: viewer.Person, Open: viewer.Open})
	picked, err := served.readRelatedTerms(ctx, "HOME", text, text, exclude)
	if err != nil {
		t.Fatalf("pick the related terms as %+v: %v", viewer, err)
	}
	return picked
}

func TestTheWordsOfARelatedCheckDoNotDependOnHiddenItems(t *testing.T) {
	t.Parallel()
	const text = "Gnomon quadrant shadow survey quokka wombat echidna possum numbat VAULT-1 issue moved"
	_, bare := newWordsWorld(t, false)
	database, served := newWordsWorld(t, true)
	for name, viewer := range map[string]store.Viewer{
		"a full member":    {Sees: []string{"HOME"}, Person: "bob", Open: true},
		"a limited member": {Sees: []string{"HOME"}, Person: "bob"},
	} {
		for _, own := range []string{"", "HOME-1", "HOME-2"} {
			want := pickTermsAs(t, bare, viewer, text, relatedExclusion{issueKey: own})
			got := pickTermsAs(t, served, viewer, text, relatedExclusion{issueKey: own})
			if !slices.Equal(got.Terms, want.Terms) || got.Items != want.Items || got.TSQuery != want.TSQuery || !got.StatsPresent {
				t.Errorf("%s, own issue %q: with the hidden items %d items and %+v, without them %d and %+v", name, own, got.Items, got.Terms, want.Items, want.Terms)
			}
			if own != "" {
				continue
			}
			if gnomon, found := pickedTerm(got, "gnomon"); !found || gnomon.DF != 3 || got.Items != 5 {
				t.Errorf("%s reads 'gnomon' at df %d of %d items, want 3 of 5: an issue, a comment and a message", name, gnomon.DF, got.Items)
			}
			for _, word := range []string{"quokka", "wombat", "echidna", "possum", "numbat"} {
				if term, found := pickedTerm(got, word); found {
					t.Errorf("%s knows %q at df %d, which only a hidden item holds", name, word, term.DF)
				}
			}
		}
	}
	requireMainsCounts(t, database, store.Viewer{Sees: []string{"HOME", "VAULT"}, Person: "alice", Open: true}, text)
}

func requireMainsCounts(t *testing.T, database *store.Store, viewer store.Viewer, text string) {
	t.Helper()
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	if err := store.SetViewer(t.Context(), tx, viewer); err != nil {
		t.Fatal(err)
	}
	read := func(statement string) []string {
		rows, err := tx.Query(t.Context(), statement, "HOME", text, "HOME-2", nil, text)
		if err != nil {
			t.Fatal(err)
		}
		counts, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (string, error) {
			var lexeme, quoted, surface string
			var tf int
			var df, items *int
			err := row.Scan(&lexeme, &tf, &quoted, &df, &surface, &items)
			if df == nil {
				df = new(int)
			}
			return fmt.Sprint(lexeme, " ", tf, " ", *df, " ", surface, " ", *items), err
		})
		if err != nil {
			t.Fatal(err)
		}
		slices.Sort(counts)
		return counts
	}
	got, want := read(relatedReaderTermsSQL), read(mainRelatedTermsSQL)
	if !slices.Equal(got, want) || !slices.ContainsFunc(want, func(count string) bool { return strings.HasPrefix(count, "numbat 1 1 ") }) {
		t.Errorf("a reader of every item gets\n%s\nwant main's counts\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestALateRevokeLeavesTheWordCountsOfAReadAsTheyWereWhenItBegan(t *testing.T) {
	t.Parallel()
	const text = "Quadrant survey gnomon quokka"
	for _, row := range []struct {
		name string
		read func(ctx context.Context, served *server, bound time.Duration) (any, error)
	}{
		{"a related check's words", func(ctx context.Context, served *server, _ time.Duration) (any, error) {
			return served.readRelatedTerms(ctx, "HOME", text, text, relatedExclusion{})
		}},
		{"the near-copy gate's scores", func(ctx context.Context, served *server, bound time.Duration) (any, error) {
			return served.readDuplicateCandidates(ctx, "HOME", text, "", nil, bound, 0)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			trace := &statementTrace{}
			_, database, _, served := newRegisteredTestServer(t, testServerOptions{tracer: trace})
			seedExec(t, database, "two public projects", `insert into projects (key, name, default_assignee) values ('HOME', 'Home', 'alice'), ('VAULT', 'Vault', 'alice')`)
			seedExec(t, database, "their issues", `insert into issues (key, project_key, number, title, created_by, rank) values
				('HOME-1', 'HOME', 1, 'Quadrant survey gnomon', $1, 'U'), ('VAULT-1', 'VAULT', 1, 'Kept apart', $1, 'V')`, wordsAuthor)
			seedExec(t, database, "a message of VAULT", `insert into messages (id, issue_key, author, body) values ($1, 'VAULT-1', $2, 'The dial is private.')`, wordsQuoted, wordsAuthor)
			refreshTermStatsPass(t, database, "HOME")
			bound := sharedWaitBound(t)
			request := func() context.Context {
				return withRequestViewer(served.requestContext(t.Context()), model.BrowserActor("bob"))
			}
			want, err := row.read(request(), served, bound)
			if err != nil {
				t.Fatalf("read before the revoke: %v", err)
			}
			before := request()
			if viewer, err := served.requestViewer(before); err != nil || !slices.Contains(viewer.Sees, "VAULT") {
				t.Fatalf("bob sees %v before the revoke (%v), want VAULT among them", viewer.Sees, err)
			}

			hold := trace.holdStart(t, relatedTermsSQL)
			type answer struct {
				read any
				err  error
			}
			answered := make(chan answer, 1)
			go func() {
				read, err := row.read(request(), served, bound)
				answered <- answer{read, err}
			}()
			testwait.Receive(t, "the read to choose main's counts and reach their statement", hold.reached())
			seedExec(t, database, "VAULT becomes private", `update projects set visibility = 'private' where key = 'VAULT'`)
			seedExec(t, database, "a reply on HOME that quotes VAULT", `insert into messages (id, issue_key, author, body, in_reply_to, replies_to_quote)
				values ($1, 'HOME-1', $2, 'Quokka quadrant noted.', $3, 'dial')`, wordsReply, wordsAuthor, wordsQuoted)
			refreshTermStatsPass(t, database, "HOME")
			var kept int
			if err := database.Pool.QueryRow(t.Context(), `select ndoc from search_term_stats where project_key = 'HOME' and lexeme = 'quokka'`).Scan(&kept); err != nil || kept != 1 {
				t.Fatalf("the kept counts hold 'quokka' %d times (%v), want once, from the hidden reply", kept, err)
			}
			hold.release()
			if got := testwait.Receive(t, "the held read's answer", answered); got.err != nil || !reflect.DeepEqual(got.read, want) {
				t.Errorf("a read that began before the revoke gives %+v (%v), want %+v, as before the hidden reply", got.read, got.err, want)
			}
			if got, err := row.read(before, served, bound); err != nil || !reflect.DeepEqual(got, want) {
				t.Errorf("a read after the revoke, for a request that resolved its caller before it, gives %+v (%v), want %+v without the hidden reply", got, err, want)
			}
		})
	}
}

func TestARelatedCheckCountsItsWordsWithinItsAllowanceBehindAFullQueue(t *testing.T) {
	t.Parallel()
	database, served := newWordsWorld(t, true)
	const queued = 20000
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `set local session_replication_role = replica`); err != nil {
			return err
		}
		_, err := tx.Exec(t.Context(), `with hidden as (
				insert into messages (issue_key, author, body, project_key, target_project_keys, target_owner_required, target_parties)
				select 'HOME-2', $2::jsonb, 'A reply that quotes VAULT.', 'HOME', array['VAULT'], false, '{}' from generate_series(1, $1::integer / 10)
				returning id
			), written as (
				select 'message' as kind, id from hidden
				union all
				select 'comment', gen_random_uuid() from generate_series(1, $1::integer - $1::integer / 10)
			)
			insert into search_term_queue (kind, item_id, issue_key, old_search, project_key)
			select kind, id, 'HOME-2', (select to_tsvector('english', string_agg('filler' || (n * 7 + w * 13) % 5000, ' ')) from generate_series(1, 80) w), 'HOME'
			from (select kind, id, row_number() over () as n from written) numbered`, queued, wordsAuthor)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	reader := withRequestViewer(served.requestContext(t.Context()), model.BrowserActor("bob"))
	bounded, cancel, allowance := served.relatedBounds(reader)
	defer cancel()
	terms, err := served.readRelatedTerms(bounded, "HOME", "The gnomon casts a filler7 shadow", "Gnomon", relatedExclusion{})
	if err != nil || len(terms.Terms) == 0 {
		t.Errorf("behind %d queued writes the check picked %+v (%v), want its terms within %s", queued, terms, err, allowance)
	}
	if held := countRows(t, database, `select count(*) from search_term_queue`); held < queued {
		t.Errorf("the queue holds %d writes when the check ends, want at least the %d it was given", held, queued)
	}
}

func TestARelatedCheckKnowsAWordByWhatItsReaderCanRead(t *testing.T) {
	t.Parallel()
	database, served := newWordsWorld(t, true)
	seedStatusComment(t, database, "HOME-1", "Dispatch changed the issues below.\n\n- VAULT-1 moved from `bandicoot` to `done` (`include_children`)\n"+
		"- HOME-2 moved from `bilby` to `done` (`include_children`)")
	seedExec(t, database, "direct messages that HOME's credential wrote", `insert into messages (target, author, body)
		select 'session:words', '{"kind":"user","id":"alice","project":"HOME"}', 'marmot marmot marmot' from generate_series(1, 3)`)
	var direct int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from messages where issue_key is null and project_key = 'HOME'`).Scan(&direct); err != nil || direct != 3 {
		t.Fatalf("%d direct messages have HOME's key (%v), want 3 that rank before the issue's message", direct, err)
	}
	seedExec(t, database, "many comments of one issue", `insert into comments (issue_key, author, body)
		select 'HOME-2', $1::jsonb, 'platypus platypus platypus' from generate_series(1, 5)`, wordsAuthor)
	reader := store.Viewer{Sees: []string{"HOME"}, Person: "bob", Open: true}
	known := func(viewer store.Viewer, own string) []string {
		words := termLexemes(pickTermsAs(t, served, viewer, "bandicoot bilby marmot platypus", relatedExclusion{issueKey: own}))
		slices.Sort(words)
		return words
	}
	require := func(state string, got []string, want ...string) {
		t.Helper()
		if !slices.Equal(got, want) {
			t.Errorf("%s: knows %v, want %v", state, got, want)
		}
	}
	require("a reader outside VAULT", known(reader, ""), "bilbi", "platypus")
	require("a reader of both projects", known(store.Viewer{Sees: []string{"HOME", "VAULT"}, Person: "alice", Open: true}, ""), "bandicoot", "bilbi", "platypus")
	require("the issue whose own comments alone hold platypus", known(reader, "HOME-2"), "bilbi")
	seedExec(t, database, "one comment of another issue", `insert into comments (issue_key, author, body) values ('HOME-1', $1, 'A platypus among many other animals.')`, wordsAuthor)
	seedExec(t, database, "one message of an issue", `insert into messages (issue_key, author, body) values ('HOME-1', $1, 'A marmot among many other animals.')`, wordsAuthor)
	require("the same issue, beside one item of another", known(reader, "HOME-2"), "bilbi", "marmot", "platypus")
	require("no own issue, behind three direct messages", known(reader, ""), "bilbi", "marmot", "platypus")
}

func TestARelatedCheckFindsRowsWithNoKeysYetAndNoHiddenRow(t *testing.T) {
	t.Parallel()
	_, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	const document = "7e000000-0000-4000-8000-0000000000d1"
	seedExec(t, database, "a public and a private project", `insert into projects (key, name, default_assignee) values ('HOME', 'Home', 'alice'), ('VAULT', 'Vault', 'carol')`)
	seedExec(t, database, "their issues", `insert into issues (key, project_key, number, title, created_by, rank) values
		('HOME-1', 'HOME', 1, 'Quadrant survey', $1, 'U'), ('VAULT-1', 'VAULT', 1, 'Kept apart', $1, 'V')`, wordsAuthor)
	for _, project := range []string{"HOME", "VAULT"} {
		seedExec(t, database, "a comment, an ask and a message", `with comment as (insert into comments (issue_key, author, body) values ($1, $2, 'The astrolabium is ready.')),
			ask as (insert into asks (issue_key, author, question) values ($1, $2, 'Is the astrolabium ready?'))
			insert into messages (issue_key, author, body) values ($1, $2, 'The astrolabium is ready.')`, project+"-1", wordsAuthor)
	}
	seedExec(t, database, "a document", `insert into artifacts (id, project_key, slug, name, kind, created_by) values ($1, 'HOME', 'notes', 'Notes.md', 'doc', $2)`, document, wordsAuthor)
	seedExec(t, database, "its version", `insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, 1, 'The astrolabium is ready.', '[]')`, document)
	seedExec(t, database, "VAULT becomes private", `update projects set visibility = 'private' where key = 'VAULT'`)
	require := func(state string) {
		t.Helper()
		ctx := withRequestViewer(served.requestContext(t.Context()), model.BrowserActor("alice"))
		response, err := served.relatedKeywordSearch(ctx, "HOME", relatedTerms{TSQuery: "'astrolabium'", Terms: []relatedTerm{{Lexeme: "astrolabium", IDF: 2.5}}}, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		var kinds []string
		for _, result := range response.Results {
			kinds = append(kinds, result.Kind)
		}
		slices.Sort(kinds)
		if want := []string{"ask", "comment", "document", "message"}; !slices.Equal(kinds, want) || response.Total != len(want) {
			t.Errorf("%s: the related search finds %v of %d, want %v of HOME alone", state, kinds, response.Total, want)
		}
		if picked := pickTerms(t, served, "HOME", "astrolabium", relatedExclusion{}); !slices.Equal(termLexemes(picked), []string{"astrolabium"}) {
			t.Errorf("%s: the related words are %v, want the one that HOME's items hold", state, termLexemes(picked))
		}
	}
	require("every row has its keys")
	awaitTermStatsRefresh(t, served, "HOME")
	seedExec(t, database, "no kept counts, so that the pick looks each word up", `delete from search_term_stats where project_key = 'HOME'; delete from search_term_totals where project_key = 'HOME'`)
	keylesstest.DropConstraints(t, database.Pool)
	for _, table := range []struct{ name, others string }{
		{"asks", ""},
		{"comments", ""},
		{"document_search", ", owner = null, parties = null"},
		{"messages", ", owner = null, parties = null, target_project_keys = null, target_owner_required = null, target_parties = null"},
	} {
		seedExec(t, database, "rows of "+table.name+" with no keys yet", "alter table "+table.name+" disable trigger user; update "+table.name+
			" set project_key = null"+table.others+" where project_key = 'HOME'; alter table "+table.name+" enable trigger user")
	}
	require("no row of HOME has its keys")
	awaitTermStatsRefresh(t, served, "HOME")
}

func TestADuplicateIsFoundInTheDocumentOfTheIssueCreatedJustBefore(t *testing.T) {
	t.Parallel()
	handler, database := newDuplicateTestHandler(t)
	createDuplicateTestProject(t, handler, "NEWEST")
	first := requireAnsweredCreate(t, createIssueRequest(t, handler, map[string]any{"project": "NEWEST", "title": "Calibration of the astrolabe", "spec": duplicateSpecAstrolabe}))
	seedExec(t, database, "an issue vector that holds no word, so that only the document can match", `alter table issues disable trigger user;
		update issues set search = ''::tsvector where project_key = 'NEWEST'; alter table issues enable trigger user`)
	refusal := requireDuplicateRefusal(t, createIssueRequest(t, handler, map[string]any{"project": "NEWEST", "title": "Altitude reading", "spec": duplicateSpecAstrolabe}))
	if len(refusal.Candidates) != 1 || refusal.Candidates[0].Key != first.Key {
		t.Fatalf("the second issue is refused for %+v, want %s alone", refusal.Candidates, first.Key)
	}
}

func requireSearchedInside(t *testing.T, database *store.Store, name, statement string, arguments []any, indexes map[string]string) {
	t.Helper()
	ctx := t.Context()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, setting := range []string{everyProjectSettings, "set local enable_seqscan = off"} {
		if _, err := tx.Exec(ctx, setting); err != nil {
			t.Fatal(err)
		}
	}
	scans := func() map[string]int64 {
		read := map[string]int64{}
		for table, index := range indexes {
			for _, relation := range []string{table, index} {
				var count int64
				if err := tx.QueryRow(ctx, `select pg_stat_get_xact_numscans(('public.' || $1)::regclass)`, relation).Scan(&count); err != nil {
					t.Fatalf("read the scans of %s: %v", relation, err)
				}
				read[relation] = count
			}
		}
		return read
	}
	before := scans()
	if _, err := tx.Exec(ctx, "set local role "+store.RequestRole); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, statement, arguments...); err != nil {
		t.Fatalf("run %s as a request: %v", name, err)
	}
	if _, err := tx.Exec(ctx, "reset role"); err != nil {
		t.Fatal(err)
	}
	after := scans()
	for table, index := range indexes {
		if whole, searched := after[table]-before[table], after[index]-before[index]; whole != 0 || searched == 0 {
			t.Errorf("%s, as a request, reads %s whole %d times and scans %s %d times, want no whole read and a scan", name, table, whole, index, searched)
		}
	}
}

func TestEachTextSearchOfARequestUsesItsIndex(t *testing.T) {
	t.Parallel()
	fixture := newDocumentSearchFixture(t)
	keyword, meaning := fixture.relatedArguments()
	posts := map[string]string{"asks": "asks_search", "comments": "comments_search", "document_search": documentSearchIndex, "messages": "messages_search"}
	for _, search := range []struct {
		name, statement string
		arguments       []any
		indexes         map[string]string
	}{
		{"the related check's keyword stage", relatedKeywordQuery, slices.Concat(keyword, documentSearchSeen()), posts},
		{"the related check's meaning stage", relatedMeaningScopedQuery, slices.Concat(meaning, documentSearchSeen()), posts},
		{"the related words' probe", relatedProbeSQL, []any{fixture.project, []string{"absent"}, "", (*string)(nil)}, posts},
		{"the duplicate check", duplicateScoreQuery, []any{fixture.project, []string{documentSearchWord}, []string{"2.5"}, []string{}, "0.6", "Zebra"},
			map[string]string{"document_search": documentSearchIndex}},
	} {
		t.Run(search.name, func(t *testing.T) {
			requireSearchedInside(t, fixture.database, search.name, search.statement, search.arguments, search.indexes)
		})
	}
}

func TestAPastTextSearchOfARequestUsesItsIndexes(t *testing.T) {
	t.Parallel()
	w := newSearchAtCutWorld(t, "PASTIDX", "Survey the canal locks", "The lock keeper's log.")
	w.comment(t, "The astrolabium is ready.")
	cut := w.cut(t)
	w.fill(t, cut)
	parameters := searchParameters{text: "astrolabium", limit: searchDefaultLimit, viewer: everyProjectViewer}
	for _, ranksFirst := range []bool{true, false} {
		bound, err := asof.Bind(searchAsOfQuery(store.TextVersions{Cut: cut.Time()}, ranksFirst, searchKinds(0)), cut)
		if err != nil {
			t.Fatal(err)
		}
		requireSearchedInside(t, w.database, fmt.Sprintf("the past search, ranking first %t", ranksFirst), bound, searchQueryArguments(t.Context(), parameters),
			map[string]string{"search_text_versions": "search_text_versions_search", "document_search": documentSearchIndex})
	}
}
