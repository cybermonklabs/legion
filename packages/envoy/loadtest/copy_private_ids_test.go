package main

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/legionfacts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestTheIDRuleReplacesOnlyAPrivateRowsOwnWords runs the private scrub over a public project PUBX
// and a private one PRIVX. carol writes a comment on an issue of each and dave on PRIVX's alone,
// under the actor kind legion, a word of the server's code no public row holds, and dave's login
// also stands in PRIVX's user_issue_state. After the scrub carol, whom a public row names, stays in
// both comments; the kinds user and legion stay; dave, whom only private rows name, is replaced,
// and by one made-up login of his form in both of PRIVX's tables, so the rows that named him still
// name one person; PRIVX's key is replaced in its issue's key and PUBX's stays.
// PRIVX's pull request head and its group, which only private rows of the tables a project owns
// name, stand also in tables no project owns, a merge-window check of the head and the group's
// row: each is replaced there by the same made-up word, so each still joins. An author-only
// interaction of PRIVX ends at a time of nanoseconds, which stays the time it was, in its value
// tuple and in its row, as the census reads it (timestamptz).
func TestTheIDRuleReplacesOnlyAPrivateRowsOwnWords(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	const (
		head   = "c0ffee00c0ffee00c0ffee00c0ffee00c0ffee00"
		group  = "quokkacrew"
		endsAt = "2026-12-01T10:20:30.123456789Z"
	)
	for _, stmt := range []string{
		`insert into projects (key, name, default_assignee, visibility) values ('PUBX', 'Public', 'alice', 'public'), ('PRIVX', 'Private', 'alice', 'private')`,
		`insert into issues (key, project_key, number, title, status, created_by, rank) values
			('PUBX-1', 'PUBX', 1, 'Public', 'todo', '{"kind":"user","id":"alice"}'::jsonb, 'a'),
			('PRIVX-1', 'PRIVX', 1, 'Private', 'todo', '{"kind":"user","id":"alice"}'::jsonb, 'a')`,
		`insert into comments (issue_key, author, body) values
			('PUBX-1', '{"kind":"user","id":"carol"}'::jsonb, 'public'),
			('PRIVX-1', '{"kind":"user","id":"carol"}'::jsonb, 'private by carol'),
			('PRIVX-1', '{"kind":"legion","id":"dave"}'::jsonb, 'private by dave')`,
		`insert into user_issue_state (login, issue_key) values ('dave', 'PRIVX-1')`,
		`insert into pull_request_heads (repo, number, head_sha, state, issue_key) values ('octo/app', 7, '` + head + `', 'open', 'PRIVX-1')`,
		`insert into pull_request_window_checks (repo, number, head_sha, settlement, failed_checks) values ('octo/app', 7, '` + head + `', '{}', '{}')`,
		`insert into access_groups (name, owner) values ('` + group + `', 'alice')`,
		`insert into project_access (project_key, principal_kind, principal, added_by) values ('PRIVX', 'group', '` + group + `', '{"kind":"user","id":"alice"}')`,
		`insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event, project_key)
			values ('interaction', '5a0c3e9b-1d2f-4e6a-8b7c-9d0e1f2a3b4c', 'interaction', 'author', 'live',
				'{"words": "why", "ends_at": "` + endsAt + `", "source": "going_requests"}', now(), '{"kind":"user","id":"carol"}', 0, 'PRIVX')`,
		`insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			values ('interaction', '5a0c3e9b-1d2f-4e6a-8b7c-9d0e1f2a3b4c', 'ends_at', 'value', '` + endsAt + `', now(), '{"kind":"user","id":"carol"}', 0, true)`,
	} {
		if _, err := database.Pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	_, ids, err := scrubPrivateData(ctx, database, nil, 7, nil)
	if err != nil {
		t.Fatalf("scrubPrivateData: %v", err)
	}
	privx := ids.key("PRIVX")
	if privx == "PRIVX" || ids.key("PUBX") != "PUBX" {
		t.Errorf("the scrub names PRIVX %s and PUBX %s, want PRIVX renamed and PUBX kept", privx, ids.key("PUBX"))
	}
	authors := map[string]string{}
	rows, err := database.Pool.Query(ctx, `select issue_key, author::text from comments where issue_key in ('PUBX-1', $1) order by issue_key, author->>'id'`, privx+"-1")
	if err != nil {
		t.Fatal(err)
	}
	var people []struct{ Kind, ID string }
	for rows.Next() {
		var issue, author string
		if err := rows.Scan(&issue, &author); err != nil {
			t.Fatal(err)
		}
		var actor struct{ Kind, ID string }
		if err := json.Unmarshal([]byte(author), &actor); err != nil {
			t.Fatal(err)
		}
		people = append(people, actor)
		authors[issue+" "+actor.ID] = actor.Kind
	}
	rows.Close()
	if len(people) != 3 {
		t.Fatalf("the comments of PUBX-1 and %s-1 hold %d authors after the scrub, want 3: %v", privx, len(people), people)
	}
	kinds := map[string]int{}
	for _, p := range people {
		kinds[p.Kind]++
	}
	if kinds["user"] != 2 || kinds["legion"] != 1 {
		t.Errorf("the comments' authors have the kinds %v after the scrub, want user twice and legion once, the server's values kept", kinds)
	}
	if _, ok := authors["PUBX-1 carol"]; !ok {
		t.Errorf("PUBX-1's comment lost its author carol: %v", authors)
	}
	if _, ok := authors[privx+"-1 carol"]; !ok {
		t.Errorf("%s-1's comment lost carol, whom a public row names: %v", privx, authors)
	}
	if _, ok := authors[privx+"-1 dave"]; ok {
		t.Errorf("%s-1's comment still names dave, whom only private rows name: %v", privx, authors)
	}
	var login string
	if err := database.Pool.QueryRow(ctx, `select login from user_issue_state where issue_key = $1`, privx+"-1").Scan(&login); err != nil {
		t.Fatal(err)
	}
	if _, ok := authors[privx+"-1 "+login]; !ok || login == "dave" || len(login) != len("dave") {
		t.Errorf("user_issue_state names %q and the private comments %v: want one made-up login of dave's form in both", login, authors)
	}

	var heads, sameHead int
	if err := database.Pool.QueryRow(ctx, `select count(*), count(*) filter (where h.head_sha = $1) from pull_request_heads h
		join pull_request_window_checks w on w.repo = h.repo and w.number = h.number and w.head_sha = h.head_sha`, head).Scan(&heads, &sameHead); err != nil {
		t.Fatal(err)
	}
	if heads != 1 || sameHead != 0 {
		t.Errorf("%d private pull request heads join their merge-window check after the scrub, %d of them by the source's sha: want the one head joined by a made-up sha", heads, sameHead)
	}
	var groups, sameGroup int
	if err := database.Pool.QueryRow(ctx, `select count(*), count(*) filter (where g.name = $2) from project_access a
		join access_groups g on g.name = a.principal where a.project_key = $1`, privx, group).Scan(&groups, &sameGroup); err != nil {
		t.Fatal(err)
	}
	if groups != 1 || sameGroup != 0 {
		t.Errorf("%d of %s's groups join their access group after the scrub, %d of them by the source's name: want the one group joined by a made-up name", groups, privx, sameGroup)
	}
	var tuple string
	var rowSame bool
	if err := database.Pool.QueryRow(ctx, `select t.to_id, (n.attributes->>'ends_at')::timestamptz = $1::timestamptz from graph_tuples t
		join graph_nodes n on n.kind = t.from_kind and n.id = t.from_id where t.from_kind = 'interaction' and t.kind = 'ends_at'`, endsAt).Scan(&tuple, &rowSame); err != nil {
		t.Fatalf("read the interaction's end after the scrub: %v", err)
	}
	if tuple != endsAt || !rowSame {
		t.Errorf("the private interaction ends at %q in its value tuple after the scrub (its row the same instant: %v), want %s in both", tuple, rowSame, endsAt)
	}
}

func TestTheCopyKeepsHeadCommitKeysJoinedWithoutKeepingChangedReadInputs(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	for _, stmt := range []string{
		`insert into projects (key, name, default_assignee, visibility) values
			('HPUB', 'Public', 'alice', 'public'), ('HPRIV', 'Private', 'alice', 'private')`,
		`insert into issues (key, project_key, number, title, status, created_by, rank) values
			('HPUB-1', 'HPUB', 1, 'Public', 'todo', '{"kind":"user","id":"alice"}', 'a'),
			('HPRIV-1', 'HPRIV', 1, 'Private', 'todo', '{"kind":"user","id":"alice"}', 'a')`,
		`insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, title,
			commit_keys_head, commit_keys_base, commit_keys, commit_trailer_keys, commit_keys_version, read_inputs_digest) values
			('octo/app', 1, repeat('c0ffee00', 5), 'quokkaledger', 'release/quokkabase', 'open', 'HPRIV-1', 'Private work',
				repeat('c0ffee00', 5), 'release/quokkabase', '{HPRIV-1,HPUB-1,HPRIV-1}', '{HPRIV-1}', 1, repeat('a', 64)),
			('octo/app', 2, repeat('b', 40), 'public', 'main', 'open', 'HPUB-1', 'HPUB-1: public work',
				repeat('b', 40), 'main', '{HPUB-1}', '{}', 1, repeat('a', 64)),
			('octo/app', 3, repeat('c0ffee00', 5), 'quokkaledger', 'release/quokkabase', 'open', 'HPRIV-1', 'Private work',
				null, null, null, null, null, null),
			('octo/app', 4, repeat('c0ffee00', 5), 'quokkaledger', 'release/quokkabase', 'open', 'HPRIV-1', 'Private work',
				repeat('c0ffee00', 5), 'release/quokkabase', '{}', '{}', 1, ''),
			('octo/app', 5, repeat('c0ffee00', 5), 'quokkaledger', 'release/quokkabase', 'open', 'HPRIV-1', 'Private work',
				repeat('d15ea5ed', 5), 'former/quokkabase', '{HPRIV-1}', null, 0, repeat('e', 64)),
			('octo/app', 6, repeat('b', 40), 'public', 'main', 'open', 'HPUB-1', 'HPRIV-1: linked private work',
				repeat('b', 40), 'main', '{HPRIV-1,HPUB-1}', '{}', 1, repeat('a', 64)),
			('octo/app', 7, repeat('b', 40), '', '', 'open', 'HPRIV-1', '',
				null, null, null, null, null, repeat('a', 64)),
			('octo/app', 8, repeat('b', 40), '', 'quokkaidentityonly', 'open', 'HPRIV-1', '',
				repeat('b', 40), 'quokkaidentityonly', '{}', '{}', 1, repeat('a', 64)),
			('octo/app', 9, repeat('b', 40), 'public', 'main', 'open', 'HPRIV-1', 'Private title only',
				null, null, null, null, null, repeat('a', 64)),
			('octo/app', 10, repeat('b', 40), 'public', 'main', 'open', 'HPUB-1', 'HPUB-1: public work',
				null, null, null, null, null, repeat('a', 64)),
			('octo/app', 11, repeat('b', 40), '', '', 'open', 'HPRIV-1', '',
				null, null, null, null, null, repeat('a', 64))`,
		`insert into pull_request_texts (repo, number, head_sha, head_ref, head_repo, base_ref, title, body) values
			('octo/app', 10, repeat('b', 40), 'public', 'octo/app', 'main', 'HPUB-1: public work', 'HPRIV-1'),
			('octo/app', 11, repeat('b', 40), '', 'octo/app', '', '', 'Private body only')`,
	} {
		if _, err := database.Pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	_, ids, err := scrubPrivateData(ctx, database, nil, 7, nil)
	if err != nil {
		t.Fatalf("scrubPrivateData: %v", err)
	}
	privateKey := ids.key("HPRIV") + "-1"
	rows, err := database.Pool.Query(ctx, `
		select number, to_jsonb(h) from pull_request_heads h order by number`)
	if err != nil {
		t.Fatal(err)
	}
	heads, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (map[string]any, error) {
		var number int
		var head map[string]any
		err := r.Scan(&number, &head)
		return head, err
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(heads) != 11 {
		t.Fatalf("the copy holds %d heads, want 11", len(heads))
	}
	for i, head := range heads {
		raw, err := json.Marshal(head)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), "HPRIV") || strings.Contains(string(raw), "quokkaledger") || strings.Contains(string(raw), "quokkabase") || strings.Contains(string(raw), "quokkaidentityonly") {
			t.Errorf("head #%d keeps a private input: %s", i+1, raw)
		}
	}
	for _, index := range []int{0, 3, 7} {
		head := heads[index]
		if head["head_sha"] != head["commit_keys_head"] || head["base_ref"] != head["commit_keys_base"] ||
			head["head_sha"] == strings.Repeat("c0ffee00", 5) || head["base_ref"] == "release/quokkabase" {
			t.Errorf("head #%d lost its cached head/base join or kept a private identity: %v", index+1, head)
		}
	}
	if got := heads[0]["commit_keys"]; !reflect.DeepEqual(got, []any{privateKey, "HPUB-1", privateKey}) {
		t.Errorf("the private head's commit keys are %v, want [%s HPUB-1 %s]", got, privateKey, privateKey)
	}
	if got := heads[0]["commit_trailer_keys"]; !reflect.DeepEqual(got, []any{privateKey}) {
		t.Errorf("the private head's trailer keys are %v, want [%s]", got, privateKey)
	}
	if heads[0]["commit_keys_version"] != float64(1) || !reflect.DeepEqual(heads[3]["commit_keys"], []any{}) ||
		!reflect.DeepEqual(heads[3]["commit_trailer_keys"], []any{}) || heads[4]["commit_trailer_keys"] != nil {
		t.Errorf("private commit key versions, empty arrays or NULL trailers changed: %v, %v, %v", heads[0], heads[3], heads[4])
	}
	for _, index := range []int{0, 3, 4, 5, 7, 8, 9, 10} {
		if got := heads[index]["read_inputs_digest"]; got != "" {
			t.Errorf("head #%d stores read inputs %v after its inputs changed, want the empty no-input sentinel", index+1, got)
		}
	}
	for _, column := range []string{"commit_keys_head", "commit_keys_base", "commit_keys", "commit_trailer_keys", "commit_keys_version", "read_inputs_digest"} {
		if heads[2][column] != nil {
			t.Errorf("head #3's %s is %v, want NULL kept", column, heads[2][column])
		}
	}
	if heads[4]["commit_keys_head"] == heads[4]["head_sha"] || heads[4]["commit_keys_base"] == heads[4]["base_ref"] || heads[4]["commit_keys_version"] != float64(0) {
		t.Errorf("the stale commit keys became current: %v", heads[4])
	}
	for _, index := range []int{1, 6} {
		if got := heads[index]["read_inputs_digest"]; got != strings.Repeat("a", 64) {
			t.Errorf("head #%d's unchanged inputs lost their digest: %v", index+1, got)
		}
	}
	if heads[1]["head_sha"] != strings.Repeat("b", 40) || heads[1]["commit_keys_head"] != strings.Repeat("b", 40) ||
		heads[1]["base_ref"] != "main" || heads[1]["commit_keys_base"] != "main" || heads[1]["title"] != "HPUB-1: public work" ||
		!reflect.DeepEqual(heads[1]["commit_keys"], []any{"HPUB-1"}) || !reflect.DeepEqual(heads[1]["commit_trailer_keys"], []any{}) {
		t.Errorf("the public head lost its typed commit state: %v", heads[1])
	}
}

// TestTheIDRuleReplacesAnAuthorOnlyFindingsWordsWithNoPrivateProject runs the private scrub over a
// store that holds no private project. On the issue of the public project PUBF, wrenquill holds an
// author-only lens with one author-only finding, whose text is {"status":"ProprietaryCanary"}; no
// other row names wrenquill or ProprietaryCanary. After the scrub no column of any table holds
// either word, the finding's text is prose of its length that keeps not even the key status a
// person typed, and the finding's node and each of its tuples name one made-up login of
// wrenquill's form, so the rows that named him still name one person.
func TestTheIDRuleReplacesAnAuthorOnlyFindingsWordsWithNoPrivateProject(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	const (
		lens    = "7c2e9a41-5b3d-4f8e-a1c6-0d9b2e4f7a35"
		finding = "lens/" + lens + "#b81f4c2d-9e6a-4d3b-8f05-1a7c3e9d2b64"
		text    = `{"status":"ProprietaryCanary"}`
		author  = `{"kind":"user","id":"wrenquill"}`
	)
	for _, stmt := range []string{
		`insert into projects (key, name, default_assignee, visibility) values ('PUBF', 'Public', 'alice', 'public')`,
		`insert into issues (key, project_key, number, title, status, created_by, rank) values
			('PUBF-1', 'PUBF', 1, 'Public', 'todo', '{"kind":"user","id":"alice"}'::jsonb, 'a')`,
		`insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event, project_key) values
			('lens', '` + lens + `', 'lens', 'author', 'live', '{}', now(), '` + author + `', 0, 'PUBF'),
			('block', '` + finding + `', 'block', 'author', 'live', '{}', now(), '` + author + `', 0, 'PUBF')`,
		`insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted) values
			('lens', '` + lens + `', 'part_of', 'issue', 'PUBF-1', now(), '` + author + `', 0, true),
			('block', '` + finding + `', 'part_of', 'lens', '` + lens + `', now(), '` + author + `', 0, true),
			('block', '` + finding + `', 'text', 'value', '` + text + `', now(), '` + author + `', 0, true)`,
	} {
		if _, err := database.Pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	privates, _, err := scrubPrivateData(ctx, database, nil, 11, nil)
	if err != nil {
		t.Fatalf("scrubPrivateData: %v", err)
	}
	if len(privates) != 0 {
		t.Fatalf("the scrub found the private projects %v, want none", privates)
	}

	dump := dumpDataAsCopy(t, ctx, database)
	for _, word := range []string{"ProprietaryCanary", "wrenquill"} {
		var hits []string
		table := ""
		for _, line := range strings.Split(dump, "\n") {
			if strings.HasPrefix(line, "COPY ") {
				table = line
			}
			if strings.Contains(strings.ToLower(line), strings.ToLower(word)) {
				hits = append(hits, table+" => "+line)
			}
		}
		if len(hits) > 0 {
			t.Errorf("the store still holds %s, which only the author-only finding's rows held (%d lines):\n%s", word, len(hits), strings.Join(hits, "\n"))
		}
	}

	var stored string
	if err := database.Pool.QueryRow(ctx, `select to_id from graph_tuples where from_kind = 'block' and from_id = $1 and kind = 'text'`, finding).Scan(&stored); err != nil {
		t.Fatalf("read the finding's text after the scrub: %v", err)
	}
	if strings.Contains(stored, "status") || len(stored) != len(text) {
		t.Errorf("the finding's text is %q after the scrub, want prose %d bytes long without the key status", stored, len(text))
	}

	logins := map[string]bool{}
	rows, err := database.Pool.Query(ctx, `select made_by->>'id' from graph_nodes where kind in ('lens', 'block') and id in ($1, $2)
		union all select who->>'id' from graph_tuples where from_id in ($1, $2)`, lens, finding)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var login string
		if err := rows.Scan(&login); err != nil {
			t.Fatal(err)
		}
		logins[login] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(logins) != 1 || logins["wrenquill"] {
		t.Errorf("the finding's and its lens's rows name the logins %v after the scrub, want one made-up login of wrenquill's form", logins)
	}
	for login := range logins {
		if len(login) != len("wrenquill") {
			t.Errorf("the finding's rows name %q after the scrub, want a login of wrenquill's length", login)
		}
	}
}

// TestTheIDRuleCountsWordsWithParallelWorkers: the id rule counts its words over every row of each
// table, public rows included, so at ten times production's data one backend would take hours. Each
// of those counts has a plan with parallel workers once allowScanWorkers has run, and none before it
// on these small tables. A fill's cursor table holds one row, which no plan reads in parallel.
func TestTheIDRuleCountsWordsWithParallelWorkers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	byTable, err := keptTextColumns(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	schema, err := readCopyIDSchema(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	tables := copyIDTables(schema, byTable)
	if len(tables) == 0 {
		t.Fatal("the id rule reads no table")
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	parallel := func(sql string) bool {
		rows, err := tx.Query(ctx, "explain "+sql+" group by 1", []string{"alpha", "beta"})
		if err != nil {
			t.Fatalf("explain %s: %v", sql, err)
		}
		plan, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("explain %s: %v", sql, err)
		}
		return strings.Contains(strings.Join(plan, "\n"), "Gather")
	}
	if parallel(tables[0].countWords()) {
		t.Errorf("the count over %s has a parallel plan before allowScanWorkers, so this test cannot tell what it changes", tables[0].name)
	}
	if err := allowScanWorkers(ctx, tx); err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, table := range tables {
		var rows int
		if err := tx.QueryRow(ctx, "select count(*) from "+quoteIdent(table.name)).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		if rows == 1 {
			continue
		}
		checked++
		if !parallel(table.countWords()) {
			t.Errorf("the count over %s has no parallel plan", table.name)
		}
	}
	if checked == 0 {
		t.Error("the id rule reads no table of more than one row")
	}
}

const insertTitledComment = `insert into events (issue_key, seq, type, actor, payload, notify, created_at)
	select issue_key, (select max(seq) + 1 from events where issue_key = $1), type,
		jsonb_build_object('kind', 'session', 'id', $2::text, 'origin', jsonb_build_object('session_title', $3::text)), payload, false, created_at
	from events where issue_key = $1 and type like 'comment.%' order by seq limit 1`

const fileAsSession = `update events set actor = jsonb_build_object('kind', 'session', 'id', $2::text)
	where issue_key = $1 and type = 'issue.created'`

func factsAndFilings(t *testing.T, database *store.Store, project string) (facts, filings []string) {
	t.Helper()
	rows, filed, err := legionfacts.ComputeProject(t.Context(), database.Pool, project, time.Now().UTC())
	if err != nil {
		t.Fatalf("compute the facts of %s: %v", project, err)
	}
	for _, row := range rows {
		facts = append(facts, row.Issue)
	}
	for _, one := range filed {
		filings = append(filings, one.Key+" by "+one.FilerIssue)
	}
	slices.Sort(facts)
	slices.Sort(filings)
	return facts, filings
}

// TestTheCopyKeepsTheTitlesProductionKnowsLegionsSessionsBy: a server on the copy recomputes each
// Legion project's facts and filings and deletes the stored rows it no longer computes, and it
// knows whose work an event is by its session's title alone. So the copy's own server code computes
// for the source and for the replica, in a public and in a private project, the facts and filings it
// computed before the copy. Every other title is still x's: a person's, and one of the Legion form
// that names no issue of the copy. No title names the private project or a role only it has.
func TestTheCopyKeepsTheTitlesProductionKnowsLegionsSessionsBy(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	const person, noIssue = "Harbour crane calibration rollout review", "Legion planner · ABC-1"
	for _, project := range []string{"TPUB", "TPRV"} {
		writeSmallCopySource(t, database, project, 2)
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	exec(`update projects set visibility = 'private' where key = 'TPRV'`)
	exec(insertTitledComment, "TPUB-1", "ses_planner", "Legion planner · TPUB-1")
	exec(fileAsSession, "TPUB-2", "ses_planner")
	exec(insertTitledComment, "TPRV-1", "ses_merger", "Legion acme-merger · TPRV-1")
	exec(fileAsSession, "TPRV-2", "ses_merger")
	exec(`insert into session_titles (session_id, title, titled_at) values
		('ses_controller', 'Legion controller · TPUB', now()), ('ses_person', $1, now()),
		('ses_gone', $2, now()), ('ses_stray', 'Legion zirconquill · TPRV-2', now())`, person, noIssue)
	for _, project := range []string{"TPUB", "TPRV"} {
		facts, filings := factsAndFilings(t, database, project)
		if !slices.Equal(facts, []string{project + "-1"}) || !slices.Equal(filings, []string{project + "-2 by " + project + "-1"}) {
			t.Fatalf("the source's %s has facts %v and filings %v, want one of each", project, facts, filings)
		}
	}

	rec, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		Multiple: 2, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: time.Now().UTC(), OutDir: t.TempDir(),
	})
	if err != nil {
		t.Fatalf("copyDatabase: %v", err)
	}
	if len(rec.PrivateProjects) != 1 || rec.PrivateProjects[0] == "TPRV" {
		t.Fatalf("the copy names the private projects %v, want TPRV renamed", rec.PrivateProjects)
	}
	private := rec.PrivateProjects[0]

	for _, project := range []string{"TPUB", private} {
		worked, filed := project+"-1", project+"-2"
		replica := replicaKey(t, worked, 2, 1)
		wantFacts := []string{worked, replica}
		wantFilings := []string{filed + " by " + worked, replicaKey(t, filed, 2, 1) + " by " + replica}
		facts, filings := factsAndFilings(t, database, project)
		if !slices.Equal(facts, wantFacts) {
			t.Errorf("the copy's %s has facts of %v, want %v", project, facts, wantFacts)
		}
		if !slices.Equal(filings, wantFilings) {
			t.Errorf("the copy's %s has filings %v, want %v", project, filings, wantFilings)
		}
	}

	rows, err := database.Pool.Query(ctx, `select session_id, title from session_titles`)
	if err != nil {
		t.Fatal(err)
	}
	titles := map[string]string{}
	var id, title string
	if _, err := pgx.ForEachRow(rows, []any{&id, &title}, func() error { titles[id] = title; return nil }); err != nil {
		t.Fatal(err)
	}
	masked := func(s string) string { return strings.Repeat("x", len(s)) }
	for id, want := range map[string]string{
		"ses_planner":       "Legion planner · TPUB-1",
		"ses_planner-r1":    "Legion planner · " + replicaKey(t, "TPUB-1", 2, 1),
		"ses_controller":    "Legion controller · TPUB",
		"ses_controller-r1": "Legion controller · TPUB",
		"ses_person":        masked(person),
		"ses_person-r1":     masked(person),
		"ses_gone":          masked(noIssue),
		"ses_gone-r1":       masked(noIssue),
	} {
		if titles[id] != want {
			t.Errorf("the title of %s is %q, want %q", id, titles[id], want)
		}
	}
	named := 0
	for id, title := range titles {
		for _, word := range []string{"TPRV", "acme-merger", "zirconquill"} {
			if strings.Contains(title, word) {
				t.Errorf("the title of %s is %q, which holds the private word %s", id, title, word)
			}
		}
		if strings.Contains(title, " · "+private+"-") {
			named++
		}
	}
	if len(titles) != 12 || named != 4 {
		t.Errorf("the copy holds %d titles, %d of them naming the private project's image %s, want 12 and 4: %v", len(titles), named, private, titles)
	}
}
