//go:build twobuild

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphseedtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// rbCountsOwedQuery and rbCountsKeptQuery are wordCountsOwedQuery and wordCountsKeptQuery of
// internal/dispatch/store/search_word_counts_test.go at the head, word for word: the kept-counts
// test compares the counts so, and a test constant of package store is not visible here.
const rbCountsOwedQuery = `
	with held as (
	  select s.project_key, s.search
	    from search_items s
	    left join search_word_projects p on p.project_key = s.project_key
	   where s.project_key = any($1)
	     and (p.listed is not true or (p.cursor_kind is not null and (s.kind, s.id) <= (p.cursor_kind, p.cursor_id)))
	)
	select h.project_key, '', count(*) from held h where length(h.search) > 0 group by h.project_key
	union all
	select h.project_key, w.word, count(*) from held h cross join lateral unnest(tsvector_to_array(h.search)) as w (word)
	 group by h.project_key, w.word`

const rbCountsKeptQuery = `
	select project_key, '', items from search_word_projects where project_key = any($1) and items <> 0
	union all
	select project_key, word, items from search_word_counts where project_key = any($1) and items <> 0`

const (
	rbProject   = "RBHIDDEN"
	rbReader    = "bob"
	rbQuery     = "aurora tidewater"
	rbCheckName = "Aurora tidewater survey"
	rbCheckText = "Notes on the aurora over the tidewater for the survey."
)

// TestMeasureTheReleaseBeforeOnTheHeadSchema prints, as RELEASE_BEFORE_MEASUREMENT JSON lines, the
// release before during a roll and after a rollback. On a database the head's migrations made, the
// head writes a fixture: readable rows that hold the query's words and two rows of the writer's that
// are reserved for their author, which the reader may not read. Then, with no server running, four
// edits wait in search_items_queue, one of which takes the word "ledger" from an issue's title and
// so changes a count. The server built at the base boots on that schema, its worker takes the
// queued rows in one batch, and it serves present search and the related-item check; then the head
// boots and reads the same. Each line gives the kept word counts beside a count of the same
// search_items rows, as the kept-counts test reads them, in one snapshot. It fails only where a
// phase cannot be reached; whether the counts are equal and the answers carry no error is read
// from the lines.
//
//nolint:paralleltest // it starts one process at a time with no slots reserved (dispatchSlots.reserve), which processSlots.poolSlot allows only a test that runs alone.
func TestMeasureTheReleaseBeforeOnTheHeadSchema(t *testing.T) {
	base := openMeasureBase(t)
	builds := newTwoBuildsOf(t, base)
	m := &rbMeasure{t: t, builds: builds, projects: []string{seedProject, rbProject}, hidden: map[string]bool{}}
	m.emit("lane-migrated", nil)

	head := builds.startCurrent(t, map[string]string{"PGAPPNAME": "release before measure head"})
	m.output = head.Output
	m.drained("the head's worker to empty the queue the lane left")
	head.createProject(t, rbProject, "Rows a reader may and may not read")
	issue, spec := head.createIssueIn(t, rbProject, "Aurora tidewater survey ledger", "- The aurora tidewater survey spec.\n")
	m.issue = issue
	post := func(path, what string, body any) string {
		t.Helper()
		return seededID(t, what, head.call(t, http.MethodPost, path, jsonBody(t, body), http.StatusCreated))
	}
	issuePath := "/api/v1/issues/" + issue
	m.comment = post(issuePath+"/comments", "the readable comment", map[string]string{"body": "Aurora tidewater almanac."})
	m.ask = post(issuePath+"/asks", "the readable ask", map[string]any{
		"question": "Is the aurora lantern lit?", "options": []map[string]string{{"label": "Yes"}, {"label": "No"}},
	})
	m.message = post(issuePath+"/messages", "the readable message", map[string]string{"body": "The tidewater gauge reads high."})
	hiddenComment := post(issuePath+"/comments", "the comment reserved for its author", map[string]string{"body": "Concealed aurora tidewater reserved comment."})
	hiddenMessage := post(issuePath+"/messages", "the message reserved for its author", map[string]string{"body": "Concealed tidewater aurora reserved message."})
	document := rbProjectDocument(t, head, "tidewater-handbook.md", "# Tidewater handbook\n\nThe aurora tidewater handbook, beacon edition.\n")
	m.drained("the head's worker to write the fixture",
		rbWant{kind: "issue", id: issue, words: []string{"tidewater"}},
		rbWant{kind: "document", id: spec, words: []string{"tidewater"}},
		rbWant{kind: "document", id: document, words: []string{"handbook"}},
		rbWant{kind: "comment", id: m.comment, words: []string{"almanac"}},
		rbWant{kind: "ask", id: m.ask, words: []string{"lantern"}},
		rbWant{kind: "message", id: m.message, words: []string{"gauge"}},
		rbWant{kind: "comment", id: hiddenComment, words: []string{"Concealed"}},
		rbWant{kind: "message", id: hiddenMessage, words: []string{"Concealed"}},
	)
	m.reserveForItsAuthor(graphstore.KindComment, hiddenComment)
	m.reserveForItsAuthor(graphstore.KindMessage, hiddenMessage)
	m.drained("the head's worker to take the reservations")
	m.emit("head-fixture-written", map[string]any{"head_healthz_commit": defectsServerCommit(t, head), "hidden_from_reader": m.hiddenItems()})
	stop(t, head)

	edits := m.queueEdits()
	m.emit("edits-queued", map[string]any{"edits": edits, "queued": m.queued()})

	previous := builds.startPrevious(t, map[string]string{"PGAPPNAME": "release before measure base"})
	m.output = previous.Output
	m.drained("the base's worker to take the queued edits",
		rbWant{kind: "issue", id: issue, words: []string{"register"}, without: []string{"ledger"}},
		rbWant{kind: "comment", id: m.comment, words: []string{"estuary"}},
		rbWant{kind: "ask", id: m.ask, words: []string{"beacon"}},
		rbWant{kind: "message", id: m.message, words: []string{"brackish"}},
	)
	m.emit("base-batch-taken", map[string]any{"base_healthz_commit": defectsServerCommit(t, previous), "edited_rows": m.editedRows()})
	m.emit("base-answers", map[string]any{"answers": m.answers(previous)})
	stop(t, previous)
	m.emit("base-stopped", nil)

	current := builds.startCurrent(t, map[string]string{"PGAPPNAME": "release before measure head again"})
	m.output = current.Output
	m.drained("the head's worker to empty the queue after the base")
	m.emit("head-reads", map[string]any{"head_healthz_commit": defectsServerCommit(t, current), "edited_rows": m.editedRows(), "answers": m.answers(current)})
	stop(t, current)
}

type rbMeasure struct {
	t              *testing.T
	builds         *twoBuilds
	projects       []string
	output         fmt.Stringer
	issue, comment string
	ask, message   string
	hidden         map[string]bool
}

// rbWant is the state of one search_items row a phase waits for: its text holds each of words and
// none of without.
type rbWant struct {
	kind, id       string
	words, without []string
}

func rbProjectDocument(t *testing.T, p *dispatchProcess, name, markdown string) string {
	t.Helper()
	answer := p.call(t, http.MethodPost, "/api/v1/projects/"+rbProject+"/artifacts",
		jsonBody(t, map[string]string{"name": name, "content": markdown}), http.StatusCreated)
	var uploaded struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	if err := json.Unmarshal(answer, &uploaded); err != nil || uploaded.Artifact.ID == "" {
		t.Fatalf("could not reach the phase: read the upload of %s back: %v: %s", name, err, answer)
	}
	return uploaded.Artifact.ID
}

// reserveForItsAuthor gives the node of kind and id the author-only visibility through the store's
// own seed of it, as the hidden-rows tests reserve a row, since no route reserves a searchable row.
func (m *rbMeasure) reserveForItsAuthor(kind, id string) {
	t := m.t
	t.Helper()
	ctx := testwait.Context(t)
	if err := pgx.BeginFunc(ctx, m.builds.database.Pool, func(tx pgx.Tx) error {
		node, found, err := graphstore.ReadAnyNode(ctx, tx, kind, id)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("graph_nodes holds no node for %s %s", kind, id)
		}
		return graphseedtest.SeedAuthorOnly(ctx, tx, node)
	}); err != nil {
		t.Fatalf("could not reach the phase: reserve %s %s for its author: %v", kind, id, err)
	}
	m.hidden[kind+" "+id] = true
}

func (m *rbMeasure) hiddenItems() []string {
	items := make([]string, 0, len(m.hidden))
	for item := range m.hidden {
		items = append(items, item)
	}
	slices.Sort(items)
	return items
}

// queueEdits changes the text of four readable rows while no server runs, so each change waits in
// search_items_queue for the next worker to take it: the issue's title trades "ledger" for
// "register", which changes the project's count of each, and the comment, the ask and the message
// each gain a word.
func (m *rbMeasure) queueEdits() []string {
	t := m.t
	t.Helper()
	edits := []struct{ statement, id, text string }{
		{`update issues set title = $2 where key = $1`, m.issue, "Aurora tidewater survey register"},
		{`update comments set body = $2 where id = $1::uuid`, m.comment, "Aurora tidewater almanac, estuary edition."},
		{`update asks set question = $2 where id = $1::uuid`, m.ask, "Is the aurora beacon lantern lit?"},
		{`update messages set body = $2 where id = $1::uuid`, m.message, "The tidewater gauge reads brackish and high."},
	}
	done := make([]string, len(edits))
	for at, edit := range edits {
		tag, err := m.builds.database.Pool.Exec(testwait.Context(t), edit.statement, edit.id, edit.text)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("could not reach the phase: %s for %s: %v (%d rows)", edit.statement, edit.id, err, tag.RowsAffected())
		}
		done[at] = fmt.Sprintf("%s [%s, %q]", strings.Join(strings.Fields(edit.statement), " "), edit.id, edit.text)
	}
	return done
}

// editedRows is, for each edited row, its table's own search column beside the search column of
// its search_items row, so a line shows whether the worker that wrote the row copied the column.
func (m *rbMeasure) editedRows() []map[string]any {
	t := m.t
	t.Helper()
	rows, err := m.builds.database.Pool.Query(testwait.Context(t), `
		with source (kind, id, search) as (
		  select 'issue', i.key, i.search from issues i where i.key = $1
		  union all
		  select 'comment', c.id::text, c.search from comments c where c.id = $2::uuid
		  union all
		  select 'ask', k.id::text, k.search from asks k where k.id = $3::uuid
		  union all
		  select 'message', g.id::text, g.search from messages g where g.id = $4::uuid
		)
		select source.kind, source.id, coalesce(source.search::text, ''), coalesce(s.search::text, ''),
		       s.search is not distinct from source.search
		  from source left join search_items s on s.kind = source.kind and s.id = source.id
		 order by 1`, m.issue, m.comment, m.ask, m.message)
	if err != nil {
		t.Fatalf("could not reach the phase: read the edited rows' search columns: %v", err)
	}
	edited, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (map[string]any, error) {
		var kind, id, source, held string
		var same bool
		err := row.Scan(&kind, &id, &source, &held, &same)
		return map[string]any{"kind": kind, "id": id, "table_search": source, "search_items_search": held, "same": same}, err
	})
	if err != nil {
		t.Fatalf("could not reach the phase: read the edited rows' search columns: %v", err)
	}
	return edited
}

func (m *rbMeasure) queued() []string {
	t := m.t
	t.Helper()
	rows, err := m.builds.database.Pool.Query(testwait.Context(t), `select to_jsonb(q)::text from search_items_queue q order by 1`)
	if err != nil {
		t.Fatalf("could not reach the phase: read search_items_queue: %v", err)
	}
	queued, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("could not reach the phase: read search_items_queue: %v", err)
	}
	return queued
}

// drained waits for search_items_queue to be empty and for each of wants.
func (m *rbMeasure) drained(what string, wants ...rbWant) {
	t := m.t
	t.Helper()
	testwait.Until(t, what, func() (withOutput[[]string], bool) {
		ctx := testwait.Context(t)
		pool := m.builds.database.Pool
		var left []string
		var queued int64
		if err := pool.QueryRow(ctx, `select count(*) from search_items_queue`).Scan(&queued); err != nil {
			t.Fatalf("could not reach the phase: read the queue: %v", err)
		}
		if queued > 0 {
			left = append(left, fmt.Sprintf("search_items_queue holds %d rows", queued))
		}
		for _, want := range wants {
			var text string
			var held bool
			if err := pool.QueryRow(ctx, `select count(*) > 0, coalesce(max(text), '') from search_items where kind = $1 and id = $2`,
				want.kind, want.id).Scan(&held, &text); err != nil {
				t.Fatalf("could not reach the phase: read the search item %s %s: %v", want.kind, want.id, err)
			}
			if !held {
				left = append(left, want.kind+" "+want.id+" is not in search_items")
				continue
			}
			for _, word := range want.words {
				if !strings.Contains(text, word) {
					left = append(left, want.kind+" "+want.id+" has no "+word)
				}
			}
			for _, word := range want.without {
				if strings.Contains(text, word) {
					left = append(left, want.kind+" "+want.id+" still has "+word)
				}
			}
		}
		return readWith(left, m.output), len(left) == 0
	})
}

func (m *rbMeasure) counts(tx pgx.Tx, query string) map[string]int64 {
	t := m.t
	t.Helper()
	rows, err := tx.Query(testwait.Context(t), query, m.projects)
	if err != nil {
		t.Fatalf("could not reach the phase: read the word counts of %v: %v", m.projects, err)
	}
	defer rows.Close()
	counts := map[string]int64{}
	for rows.Next() {
		var project, word string
		var count int64
		if err := rows.Scan(&project, &word, &count); err != nil {
			t.Fatalf("could not reach the phase: read a word count: %v", err)
		}
		key := project + " " + word
		if word == "" {
			key = project + " (items)"
		}
		counts[key] = count
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("could not reach the phase: read the word counts of %v: %v", m.projects, err)
	}
	return counts
}

func rbCountDifferences(owed, kept map[string]int64) []string {
	differ := []string{}
	for key, count := range owed {
		if kept[key] != count {
			differ = append(differ, fmt.Sprintf("%s: kept %d, the rows hold %d", key, kept[key], count))
		}
	}
	for key, count := range kept {
		if _, held := owed[key]; !held {
			differ = append(differ, fmt.Sprintf("%s: kept %d, the rows hold 0", key, count))
		}
	}
	slices.Sort(differ)
	return differ
}

func (m *rbMeasure) emit(phase string, extra map[string]any) {
	t := m.t
	t.Helper()
	ctx := testwait.Context(t)
	// One snapshot for every read of the line, so a batch that commits between two of them cannot
	// show as a difference between the kept counts and the rows.
	tx, err := m.builds.database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatalf("could not reach the phase %s: open its snapshot: %v", phase, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	owed := m.counts(tx, rbCountsOwedQuery)
	kept := m.counts(tx, rbCountsKeptQuery)
	var processes, items, triggers json.RawMessage
	var queued int64
	if err := tx.QueryRow(ctx, `
		select (select coalesce(jsonb_agg(jsonb_build_object('commit', commit, 'instance', instance) order by started_at), '[]'::jsonb)
		          from server_processes),
		       (select count(*) from search_items_queue),
		       (select coalesce(jsonb_agg(jsonb_build_object('kind', s.kind, 'id', s.id, 'project', s.project_key, 'text', s.text,
		                                                     'words', tsvector_to_array(s.search)) order by s.kind, s.id), '[]'::jsonb)
		          from search_items s where s.project_key = any($1)),
		       (select coalesce(jsonb_agg(t.tgname order by t.tgname), '[]'::jsonb)
		          from pg_trigger t where t.tgrelid = 'search_items'::regclass and not t.tgisinternal)`,
		m.projects).Scan(&processes, &queued, &items, &triggers); err != nil {
		t.Fatalf("could not reach the phase %s: read the state: %v", phase, err)
	}
	differences := rbCountDifferences(owed, kept)
	line := map[string]any{
		"phase": phase, "base_build": m.builds.build.commit, "projects": m.projects, "processes": processes,
		"queue_rows": queued, "search_items_triggers": triggers, "owed": owed, "kept": kept,
		"differences": differences, "items": items,
	}
	for key, value := range extra {
		line[key] = value
	}
	emitMeasurement(t, "RELEASE_BEFORE_MEASUREMENT", line)
}

// rbAnswer is one answer of a server to the reader: its status, its error where it gives one, the
// items it names as "<kind> <id>", and those of them the reader may not read.
type rbAnswer struct {
	Request     string   `json:"request"`
	As          string   `json:"as"`
	Status      int      `json:"status"`
	Code        string   `json:"code,omitempty"`
	Error       string   `json:"error,omitempty"`
	Degraded    string   `json:"degraded,omitempty"`
	Outcome     string   `json:"outcome,omitempty"`
	Total       *int     `json:"total,omitempty"`
	Named       []string `json:"named"`
	HiddenNamed []string `json:"hidden_named"`
	Body        string   `json:"body,omitempty"`
}

func (m *rbMeasure) answers(p *dispatchProcess) []rbAnswer {
	t := m.t
	t.Helper()
	query := url.QueryEscape(rbQuery)
	check := jsonBody(t, map[string]string{"title": rbCheckName, "text": rbCheckText})
	checkQuery := url.Values{"title": {rbCheckName}, "text": {rbCheckText}}.Encode()
	requests := []struct{ method, path, body string }{
		{http.MethodGet, "/api/v1/search?q=" + query + "&keywords_only=true", ""},
		{http.MethodGet, "/api/v1/search?q=" + query, ""},
		{http.MethodGet, "/api/v1/search/results?q=" + query + "&keywords_only=true", ""},
		{http.MethodGet, "/api/v1/search/results?q=" + query + "&project=" + rbProject + "&keywords_only=true", ""},
		{http.MethodGet, "/api/v2/search-results?q=" + query + "&keywords_only=true", ""},
		{http.MethodPost, "/api/v1/projects/" + rbProject + "/related", check},
		{http.MethodGet, "/api/v1/projects/" + rbProject + "/related?" + checkQuery, ""},
		{http.MethodPost, "/api/v2/projects/" + rbProject + "/related-searches?include=other_projects", check},
	}
	answers := make([]rbAnswer, 0, len(requests))
	for _, request := range requests {
		answer := p.send(t, request.method, request.path, request.body, asUser(rbReader))
		answers = append(answers, m.readAnswer(request.method+" "+request.path, answer))
	}
	return answers
}

func (m *rbMeasure) readAnswer(request string, answer httpAnswer) rbAnswer {
	read := rbAnswer{Request: request, As: rbReader, Status: answer.status, Named: []string{}, HiddenNamed: []string{}}
	var body map[string]json.RawMessage
	if err := json.Unmarshal(answer.body, &body); err != nil {
		read.Body = rbCut(string(answer.body))
		return read
	}
	text := func(key string) string {
		var value string
		_ = json.Unmarshal(body[key], &value)
		return value
	}
	read.Code, read.Error, read.Degraded, read.Outcome = text("code"), text("error"), text("degraded"), text("outcome")
	var total int
	if err := json.Unmarshal(body["total"], &total); err == nil {
		read.Total = &total
	}
	for _, key := range []string{"results", "items", "related", "other_projects"} {
		var listed []struct {
			Kind string `json:"kind"`
			ID   string `json:"id"`
			Key  string `json:"key"`
		}
		if err := json.Unmarshal(body[key], &listed); err != nil {
			continue
		}
		for _, item := range listed {
			id := item.ID
			if id == "" {
				id = item.Key
			}
			named := item.Kind + " " + id
			read.Named = append(read.Named, named)
			if m.hidden[named] {
				read.HiddenNamed = append(read.HiddenNamed, named)
			}
		}
	}
	if answer.status != http.StatusOK || read.Error != "" {
		read.Body = rbCut(string(answer.body))
	}
	return read
}

func rbCut(body string) string {
	if len(body) > 2000 {
		return body[:2000] + "…"
	}
	return body
}
