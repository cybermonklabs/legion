package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestAShortPrivateWordGetsALongerOneWhereRowsHoldEachWordOfItsLength stores questions of many
// lengths that their author alone reads, one of them under the two-letter id zq, and program code
// that holds each word of two and of three letters. The scrub fills each question with made-up text
// of the same length, whose last word it cuts, so private words of two and three letters stand in
// the rows. zq also stands in an access group's name, a deploy's program and a failed read's cause,
// which each have a length limit. A scrub that starts again after its id step failed writes what a
// scrub that was not stopped writes.
//
// The databases allow no parallel workers: the scrub lets each count have them, and to start them for
// hundreds of empty tables in each round takes far longer than the counts.
func TestAShortPrivateWordGetsALongerOneWhereRowsHoldEachWordOfItsLength(t *testing.T) {
	t.Parallel()
	const marker, short = "ShortSentinelQuokka", "zq"
	lengths := map[string]int{}
	for i := range 48 {
		lengths[fmt.Sprintf("question%04d", i)] = 24 + i
	}
	lengths[short] = 40
	var code strings.Builder
	for a := 'a'; a <= 'z'; a++ {
		for b := 'a'; b <= 'z'; b++ {
			fmt.Fprintf(&code, "%c%c ", a, b)
			for c := 'a'; c <= 'z'; c++ {
				fmt.Fprintf(&code, "%c%c%c ", a, b, c)
			}
		}
	}
	hash := sha256.Sum256([]byte(code.String()))

	scrubbed := func(t *testing.T, stopped bool) (values, words map[string]string) {
		t.Helper()
		ctx, database := context.Background(), storetest.Open(t)
		exec := func(sql string, args ...any) {
			t.Helper()
			if _, err := database.Pool.Exec(ctx, sql, args...); err != nil {
				t.Fatalf("%s: %v", sql, err)
			}
		}
		exec(`do $$ begin execute format('alter database %I set max_parallel_workers = 0', current_database()); end $$`)
		database.Pool.Reset()
		exec(`insert into dashboard_assets (path, content, size, sha256) values ('assets/code.js', $1, $2, $3)`, []byte(code.String()), code.Len(), hash[:])
		for _, id := range slices.Sorted(maps.Keys(lengths)) {
			question := marker + strings.Repeat(" "+marker, 5)
			question = question[:lengths[id]]
			exec(`insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
				values ('interaction', $1, 'interaction', 'author', 'live', jsonb_build_object('words', $2::text), now(), '{"kind":"user","id":"alice"}', 0)`, id, question)
			exec(`insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
				values ('interaction', $1, 'words', 'value', $2, now(), '{"kind":"user","id":"alice"}', 0, true)`, id, question)
		}
		exec(`insert into access_groups (name, owner) values ($1 || '-team', 'alice')`, short)
		exec(`insert into deploys (repo, program, commit_sha, deployed_at, source, recorded_by)
			values ('example/server', $1 || '-server', repeat('a', 40), now(), 'route', '{"kind":"user","id":"alice"}')`, short)
		exec(`insert into github_read_attempts (read, at, succeeded, cause) values ('delivery_reconcile', now(), false, $1 || ' refused')`, short)

		if stopped {
			exec(`create function loadtest_stop_id_step() returns trigger language plpgsql as $$ begin raise exception 'stop in the id step'; end $$`)
			exec(`create trigger loadtest_stop_id_step before update on access_groups for each row execute function loadtest_stop_id_step()`)
			if _, _, err := scrubPrivateData(ctx, database, nil, 17, nil); err == nil || !strings.Contains(err.Error(), "stop in the id step") {
				t.Fatalf("the stopped scrub answered %v, want the error of its id step", err)
			}
			exec(`drop trigger loadtest_stop_id_step on access_groups`)
			exec(`drop function loadtest_stop_id_step()`)
		}
		_, ids, err := scrubPrivateData(ctx, database, nil, 17, nil)
		if err != nil {
			t.Fatalf("scrubPrivateData: %v", err)
		}
		return shortWordValues(t, database), ids.words
	}

	var plain, words, resumed, resumedWords map[string]string
	t.Run("scrub", func(t *testing.T) {
		t.Run("not stopped", func(t *testing.T) {
			t.Parallel()
			plain, words = scrubbed(t, false)
		})
		t.Run("stopped in the id step", func(t *testing.T) {
			t.Parallel()
			resumed, resumedWords = scrubbed(t, true)
		})
	})
	if t.Failed() {
		return
	}
	if !maps.Equal(plain, resumed) || !maps.Equal(words, resumedWords) {
		t.Errorf("a scrub that was stopped draws %v and writes %v, want %v and %v", resumedWords, resumed, words, plain)
	}

	image := words[short]
	if plain["access group"] != image+"-team" || plain["deploy"] != image+"-server" || plain["cause"] != image+" refused" || plain["question "+image] == "" {
		t.Errorf("%s is drawn as %q, want that word in every place: %v", short, image, plain)
	}
	redrawn := 0
	for word, image := range words {
		switch {
		case len(word) > 3 && len(image) != len(word):
			t.Errorf("%s, which no code holds, is drawn as %s, want its length", word, image)
		case len(word) < 4 && len(image) < copyRedrawnLetters:
			t.Errorf("%s is drawn as %s, want at least %d letters", word, image, copyRedrawnLetters)
		case len(word) < 4:
			redrawn++
		}
	}
	if redrawn < 6 {
		t.Errorf("%d private words of two or three letters stand in the rows, so the questions leave too few: %v", redrawn, words)
	}
	for id := range lengths {
		if id == short {
			continue
		}
		for _, place := range []string{"question ", "node of "} {
			if question := plain[place+words[id]]; question == "" || strings.Contains(strings.ToLower(question), "sentinel") {
				t.Errorf("the %s%s holds %q after the scrub, want made-up text", place, id, question)
			}
		}
	}
}

// TestAMadeUpWordStandsInNoColumnThatTheIDRuleKeeps writes the first word that the id rule draws for a private
// login into a column of which the rule replaces no word: the path of a file in a public pull request, the stored
// document of a public issue's checks and the server's web build. Each time the login gets another word, so the
// copy joins the login with nothing that stood there before.
func TestAMadeUpWordStandsInNoColumnThatTheIDRuleKeeps(t *testing.T) {
	t.Parallel()
	const login, seed = "zorblatt", 17
	first := (&copyPrivateIDs{seed: seed}).imageCandidate(login, 0)
	for _, c := range []struct{ name, write, read string }{
		{"a file's path", `insert into pull_request_window_files (repo, number, head_sha, base_ref, files, unread, read_at) values ('octo/app', 2, 'head-two', 'main', array[$1 || '/main.go'], '', now())`,
			`select files::text from pull_request_window_files`},
		{"a stored document", `insert into check_state_sets (issue_key, repo, head_sha, event_seq, pull_checks) values ('OPEN-1', 'octo/app', repeat('a', 40), 1,
			jsonb_build_object('event_seq', 1, 'verification_version', 1, 'pulls', jsonb_build_array(
				jsonb_build_object('repository', 'octo/app', 'number', 2, 'branch', 'main', 'checks', jsonb_build_array('OPEN-1#' || $1)))))`,
			`select pull_checks::text from check_state_sets`},
		{"the web build", `insert into dashboard_assets (path, content, size, sha256) values ('assets/code.js', convert_to($1, 'UTF8'), length($1), sha256(convert_to($1, 'UTF8')))`,
			`select convert_from(content, 'UTF8') from dashboard_assets where path = 'assets/code.js'`},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			ctx, database := context.Background(), storetest.Open(t)
			exec := func(sql string, args ...any) {
				t.Helper()
				if _, err := database.Pool.Exec(ctx, sql, args...); err != nil {
					t.Fatalf("%s: %v", sql, err)
				}
			}
			exec(`insert into projects (key, name, default_assignee, visibility) values ('OPEN', 'Open', 'alice', 'public'), ('SHUT', 'Shut', 'alice', 'private')`)
			exec(`insert into issues (key, project_key, number, title, created_by, rank)
				select p.key || '-1', p.key, 1, 'Issue', '{"kind":"user","id":"alice"}', p.key from projects p where p.key in ('OPEN', 'SHUT')`)
			exec(`insert into user_issue_state (login, issue_key) values ($1, 'SHUT-1')`, login)
			exec(c.write, first)
			_, ids, err := scrubPrivateData(ctx, database, nil, seed, nil)
			if err != nil {
				t.Fatalf("scrubPrivateData: %v", err)
			}
			var kept string
			if err := database.Pool.QueryRow(ctx, c.read).Scan(&kept); err != nil {
				t.Fatal(err)
			}
			if image := ids.words[login]; image == "" || image == first || !strings.Contains(kept, first) {
				t.Errorf("the login is drawn as %q, and the kept column holds %q; want a word other than %q, which the column still holds", image, kept, first)
			}
		})
	}
}

func shortWordValues(t *testing.T, database *store.Store) map[string]string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select 'question ' || from_id, to_id from graph_tuples where from_kind = 'interaction' and kind = 'words'
		union all select 'node of ' || id, attributes->>'words' from graph_nodes where kind = 'interaction'
		union all select 'access group', name from access_groups
		union all select 'deploy', program from deploys
		union all select 'cause', cause from github_read_attempts where read = 'delivery_reconcile'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	values := map[string]string{}
	for rows.Next() {
		var place, value string
		if err := rows.Scan(&place, &value); err != nil {
			t.Fatal(err)
		}
		values[place] = value
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return values
}
