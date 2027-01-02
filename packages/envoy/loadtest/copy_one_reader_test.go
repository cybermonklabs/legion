package main

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestEachTableOfOneReaderKeepsAPersonsRowUnderAMadeUpLogin gives each table whose row only the person it
// names may read three people's rows on a public issue. The first person of each table stands nowhere
// else. The second has a row in all five tables and a private event, and the third has a row in all five
// and a public event. The copy holds the first two nowhere and keeps the third. The second has one
// made-up login in the private event and in all five tables. Each person has the source's row and a
// replica's, and each row names the items of its own issue.
func TestEachTableOfOneReaderKeepsAPersonsRowUnderAMadeUpLogin(t *testing.T) {
	t.Parallel()
	c := loginCaseCopy{t, storetest.Open(t)}
	for _, project := range []string{"OPEN", "SHUT"} {
		writeSmallCopySource(t, c.database, project, 1)
	}
	c.exec(`insert into asks (issue_key, author, question) values ('OPEN-1', '{"kind":"user","id":"alice"}', 'Which door is open?')`)
	const (
		author, private, public = "alice", "wickenholme", "strathmore"
		privateSeq, publicSeq   = 1000, 2000
	)
	address := func(name string) string { return name + "@example.com" }
	event := func(issue string, seq int, name string) {
		c.exec(`insert into events (issue_key, seq, type, actor, payload, notify) values ($1, $2, 'comment.created', jsonb_build_object('kind', 'user', 'id', $3::text), '{}', false)`, issue, seq, address(name))
	}
	event("SHUT-1", privateSeq, private)
	event("OPEN-1", publicSeq, public)
	marks := []struct{ table, alone, seed, row, want string }{
		{
			"user_threads", "thornaby",
			`insert into user_threads (login, thread_id, kind, project_key, issue_key, read_through) select $1::text, id, 'comment', 'OPEN', 'OPEN-1', now() from comments where issue_key = 'OPEN-1'`,
			`t.issue_key, (select issue_key from comments where id = t.thread_id), t.project_key, t.kind`, "{issue} {issue} OPEN comment",
		},
		{
			"user_issue_state", "larkfield",
			`insert into user_issue_state (login, issue_key, pinned) values ($1, 'OPEN-1', true)`,
			`t.issue_key, t.pinned`, "{issue} t",
		},
		{
			"user_ask_snooze", "penhallow",
			`insert into user_ask_snooze (login, ask_id, snoozed_until) select $1::text, id, now() from asks where issue_key = 'OPEN-1'`,
			`(select issue_key from asks where id = t.ask_id)`, "{issue}",
		},
		{
			"user_document_reads", "quennell",
			`insert into user_document_reads (login, artifact_id, version) select $1::text, id, 1 from artifacts where issue_key = 'OPEN-1' and is_primary`,
			`(select issue_key from artifacts where id = t.artifact_id), t.version`, "{issue} 1",
		},
		{
			"answer_agreements", "ravensby",
			`insert into answer_agreements (login, ask_id, answer_event_id, answer_at) select $1::text, id, (select min(id) from events where issue_key = 'OPEN-1'), now() from asks where issue_key = 'OPEN-1'`,
			`(select issue_key from asks where id = t.ask_id), (select issue_key from events where id = t.answer_event_id)`, "{issue} {issue}",
		},
	}
	hidden := []string{private}
	for _, mark := range marks {
		hidden = append(hidden, mark.alone)
		for _, name := range []string{mark.alone, private, public} {
			c.exec(mark.seed, address(name))
		}
	}
	c.copy(2, "SHUT")

	holders := c.holders(hidden)
	madeUp := c.read(`select string_agg(distinct actor->>'id', ',') from events where seq = $1`, privateSeq)
	for _, mark := range marks {
		t.Run(mark.table, func(t *testing.T) {
			c := loginCaseCopy{t, c.database}
			for _, name := range []string{mark.alone, private} {
				if held := holders[name]; len(held) > 0 {
					t.Errorf("a row of %s on a public issue keeps %s readable, in %v", mark.table, name, held)
				}
			}
			want := strings.ReplaceAll(mark.want, "{issue}", "OPEN-1") + ", " + strings.ReplaceAll(mark.want, "{issue}", replicaKey(t, "OPEN-1", 1, 1))
			alone := c.read(`select coalesce(string_agg(distinct login, ','), '') from `+quoteIdent(mark.table)+` where login <> all($1::text[])`, []string{author, madeUp, address(public)})
			for _, person := range []struct{ name, login string }{{mark.alone, alone}, {private, madeUp}, {public, address(public)}} {
				got := c.read(`select coalesce(string_agg(r.items, ', ' order by r.items), '') from (select concat_ws(' ', `+mark.row+`) as items from `+quoteIdent(mark.table)+` t where t.login = $1) r`, person.login)
				if got != want {
					t.Errorf("the rows of %s for %s, whom the copy names %q, read %q, want %q", mark.table, person.name, person.login, got, want)
				}
			}
		})
	}
}
