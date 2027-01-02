//go:build testhooks

package inbox_test

import (
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	apiinbox "github.com/sjawhar/envoy/internal/dispatch/api/inbox"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// foldCase is a conversation as the release before the one that folds the list left it. replies names its replies in their
// order: A of the conversation's own agent, B of a second one, and H of one that the person may not read. An l behind a letter
// puts the reply in the list, and | is the time up to which the person read the agent.
type foldCase struct {
	replies string
	// covered is how many replies the row of the conversation covers, and -1 for no row.
	covered int
	// unread and again are the places of the replies that are unread before the pass, and of those that turn unread by it.
	unread, again []int
	moves         bool
}

const (
	foldSecondFirst = "a second agent's reply before one of the list"
	foldHiddenRead  = "a hidden reply of the list"
	foldAgentNewer  = "a time on the agent that is newer"
)

var foldCases = map[string]foldCase{
	"no reply in the list":               {"A A", -1, []int{0, 1}, nil, false},
	"the first of three":                 {"Al A A", -1, []int{1, 2}, nil, true},
	"all three":                          {"Al Al Al", 0, nil, nil, true},
	"a gap":                              {"Al A Al", 0, []int{1}, []int{2}, true},
	"a gap before the list":              {"A Al", -1, []int{0}, []int{1}, false},
	"a gap that the person may not read": {"Al H Al", 0, nil, nil, true},
	foldSecondFirst:                      {"B Al", 0, []int{0}, []int{1}, false},
	"a second agent's reply after one of the list": {"Al B", -1, []int{1}, nil, true},
	foldHiddenRead:                      {"Al Hl", -1, nil, nil, true},
	"a later time in the row":           {"Al A Al", 2, nil, nil, true},
	"a time in the row past the list":   {"Al A A", 2, []int{2}, nil, false},
	"a time on the agent that is older": {"A | Al A", -1, []int{2}, nil, true},
	foldAgentNewer:                      {"A Al | A", 0, []int{2}, nil, true},
}

type foldSeed struct {
	root, agent string
	replies     []string
}

func (seed foldSeed) at(places ...int) []string {
	var found []string
	for _, place := range places {
		found = append(found, seed.replies[place])
	}
	return found
}

// foldConversation stores c, which person begins with an agent of its own, and answers the statement that stores its row of
// user_threads. The reader's marks stand as the older release left them, with the list beside the times.
func (rig seenRig) foldConversation(t *testing.T, agent, person string, c foldCase) (seed foldSeed, row string) {
	t.Helper()
	seed.agent = agent
	second := agent + "-second"
	apitest.SeedExec(t, rig.database, "two agents", `insert into session_projects (session_id, project_key) values ($1, $3), ($2, $3)`, agent, second, countsPublicProject)
	begun := testserver.DatabaseNow(t, rig.database.Pool).Add(-time.Hour).Truncate(time.Second)
	if err := rig.database.Pool.QueryRow(t.Context(), `insert into comments (direct_session_id, author, body, created_at)
		values ($1, jsonb_build_object('kind', 'user', 'id', $2::text), 'Is it lit?', $3) returning id::text`, agent, person, begun).Scan(&seed.root); err != nil {
		t.Fatalf("begin a conversation: %v", err)
	}
	at := begun
	for _, word := range strings.Fields(c.replies) {
		if word == "|" {
			apitest.SeedExec(t, rig.database, "the time on the agent", `insert into user_agents (login, session_id, read_through) values ($1, $2, $3)`, seenReader, agent, at)
			continue
		}
		at = at.Add(time.Minute)
		writer := map[byte]string{'A': agent, 'B': second, 'H': seenSessions[countsPrivateProject]}[word[0]]
		reply := testserver.WriteAgentReply(t, rig.database.Pool, seed.root, "session", writer, at)
		seed.replies = append(seed.replies, reply)
		if strings.HasSuffix(word, "l") {
			apitest.SeedExec(t, rig.database, "a reply of the list", `insert into user_agent_reply_read (login, session_id, reply_id) values ($1, $2, $3)`, seenReader, agent, reply)
		}
	}
	if c.covered >= 0 {
		row = fmt.Sprintf(`insert into user_threads (login, thread_id, kind, agent_session_id, read_through) values ('%s', '%s', 'comment', '%s', '%s')`,
			seenReader, seed.root, agent, begun.Add(time.Duration(c.covered)*time.Minute).Format(time.RFC3339Nano))
	}
	return seed, row
}

// foldUnread reads the replies that are unread for the reader by their times, and where withList is true by the list too. It
// leaves out the agent that they may not read.
func (rig seenRig) foldUnread(t *testing.T, withList bool) map[string][]string {
	t.Helper()
	rows, err := rig.database.Pool.Query(t.Context(), `
		select reply.reply_to::text, reply.id::text
		from comments reply
		join comments root on root.id = reply.reply_to
		left join user_threads held on held.login = $1 and held.thread_id = root.id
		left join user_agents agent on agent.login = $1 and agent.session_id = root.direct_session_id
		where reply.author->>'kind' = 'session' and reply.author->>'id' <> $3
		  and reply.created_at > coalesce(greatest(held.read_through, agent.read_through, agent.cleared_before), '-infinity')
		  and not ($2 and exists (select from user_agent_reply_read listed where listed.login = $1 and listed.reply_id = reply.id))
		order by reply.created_at`, seenReader, withList, seenSessions[countsPrivateProject])
	if err != nil {
		t.Fatal(err)
	}
	unread := map[string][]string{}
	var root, reply string
	if _, err := pgx.ForEachRow(rows, []any{&root, &reply}, func() error {
		unread[root] = append(unread[root], reply)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return unread
}

// TestTheFoldKeepsWhatWasRead: the pass moves the time of each conversation as far as the list of read replies reaches, so that
// the times alone say what the list and the times said. Only a reply that the person read after one that they missed turns
// unread.
func TestTheFoldKeepsWhatWasRead(t *testing.T) {
	t.Parallel()
	rig := newSeenRig(t)
	rig.makePrivate(t)
	names := slices.Sorted(maps.Keys(foldCases))
	seeds := map[string]foldSeed{}
	var rows []string
	for index, name := range names {
		seed, row := rig.foldConversation(t, fmt.Sprintf("fold-%d", index), seenReader, foldCases[name])
		seeds[name] = seed
		if row != "" {
			rows = append(rows, row)
		}
	}
	others, _ := rig.foldConversation(t, "fold-of-another", "alice", foldCase{replies: "Al", covered: -1})
	storetest.PastTheTriggers(t, rig.database, "the rows of the conversations", rows...)
	rig.revoke(t)

	unread := rig.foldUnread(t, true)
	want := apiinbox.FoldedReplies{People: 1, SecondAgent: 1}
	for _, name := range names {
		c, seed := foldCases[name], seeds[name]
		if !slices.Equal(unread[seed.root], seed.at(c.unread...)) {
			t.Errorf("%s: before the pass the replies %q are unread, want %q", name, unread[seed.root], seed.at(c.unread...))
		}
		want.UnreadAgain += len(c.again)
		if c.moves {
			want.Conversations++
		}
	}
	folded, err := apiinbox.FoldReadReplies(t.Context(), rig.database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	if folded != want {
		t.Errorf("the pass counts %+v, want %+v", folded, want)
	}

	unreadOf := func(name string) []string {
		t.Helper()
		return rig.unreadIn(t, seeds[name].root)
	}
	unread = rig.foldUnread(t, false)
	for _, name := range names {
		seed := seeds[name]
		after := seed.at(slices.Sorted(slices.Values(slices.Concat(foldCases[name].unread, foldCases[name].again)))...)
		if !slices.Equal(unread[seed.root], after) {
			t.Errorf("%s: after the pass the times leave the replies %q unread, want %q", name, unread[seed.root], after)
		}
		if listed := unreadOf(name); !slices.Equal(listed, after) {
			t.Errorf("%s: after the pass the Inbox lists the replies %q as unread, want %q", name, listed, after)
		}
	}
	stored := rig.storedMarks(t)
	again, err := apiinbox.FoldReadReplies(t.Context(), rig.database.Pool)
	if want.Conversations = 0; err != nil || again != want {
		t.Errorf("a second run counts %+v, %v, want %+v", again, err, want)
	}
	if now := rig.storedMarks(t); !maps.Equal(now, stored) {
		t.Errorf("a second run changed the marks from\n%v\nto\n%v", stored, now)
	}
	var made int
	if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from user_threads where thread_id = $1`, others.root).Scan(&made); err != nil || made != 0 {
		t.Errorf("the conversation that another person began has %d rows, %v, want none", made, err)
	}

	testserver.SeedMember(t, rig.database, rig.deps, seenReader, "full", countsPrivateProject)
	if unread := unreadOf(foldHiddenRead); len(unread) != 0 {
		t.Errorf("after the person may read the hidden reply again, the replies %q are unread, want none", unread)
	}
	newer := seeds[foldAgentNewer]
	apitest.SeedExec(t, rig.database, "the time on the agent moves back", `delete from user_agents where login = $1 and session_id = $2`, seenReader, newer.agent)
	if unread := unreadOf(foldAgentNewer); !slices.Equal(unread, newer.at(2)) {
		t.Errorf("after the time on the agent moved back, the replies %q are unread, want %q", unread, newer.at(2))
	}
	second := seeds[foldSecondFirst]
	rig.writeMark(t, http.MethodPatch, "/api/v2/me/marks/agent/"+second.agent, map[string]any{"read_replies": second.at(1)})
	if unread := unreadOf(foldSecondFirst); len(unread) != 0 {
		t.Errorf("after the person read the first agent's reply again, the replies %q are unread, want none", unread)
	}
}
