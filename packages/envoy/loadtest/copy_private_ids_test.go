package main

import (
	"context"
	"encoding/json"
	"testing"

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
	_, ids, err := scrubPrivateData(ctx, database, nil, 7)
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
