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
func TestTheIDRuleReplacesOnlyAPrivateRowsOwnWords(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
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
}
