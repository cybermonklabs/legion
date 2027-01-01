//go:build testhooks

package routes_test

import (
	"cmp"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	askroutes "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks/routes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func TestTheV2InboxReadsTheThreadsOfItsPageAlone(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seed := seedV2InboxPage(t, database)
	rig := testserver.NewReadWireRig(t, database, 2, testserver.TestServerOptions{})
	names, _ := testserver.RoundTripStatementNames(t, asof.Cut{})

	const pageSize = 20
	const target = apitest.V2AsksRoute + "?state=open&include=thread"
	for _, filter := range []struct{ name, query, person string }{
		{name: "all"},
		{name: "me", query: "&waiting_on=me", person: "alice"},
	} {
		var ids []string
		human := 0
		for _, ask := range seed {
			if filter.person != "" && ask.person != filter.person {
				continue
			}
			ids = append(ids, ask.id)
			if !ask.agentTurn {
				human++
			}
		}
		for _, form := range []struct {
			name, query string
			offset      int
		}{
			{name: "default"},
			{name: "explicit", query: "&limit=20"},
			{name: "next", query: "&offset=20", offset: pageSize},
		} {
			t.Run(filter.name+"/"+form.name, func(t *testing.T) {
				response, read := rig.Request(t, target+filter.query+form.query, false)
				if response.Code != http.StatusOK {
					t.Fatalf("status = %d, want 200: %s", response.Code, response.Body.String())
				}
				page := apitest.DecodeBody[askroutes.AskListV2](t, response)
				if len(page.Items) != pageSize || page.Limit != pageSize || page.Offset != form.offset {
					t.Errorf("page has %d items, limit %d, offset %d; want %d items, limit %d, offset %d",
						len(page.Items), page.Limit, page.Offset, pageSize, pageSize, form.offset)
				}
				if page.Total != len(ids) || page.Count != len(ids) || page.WaitingOnHuman != human || page.WaitingOnAgent != len(ids)-human {
					t.Errorf("total/count/waiting_on_human/waiting_on_agent = %d/%d/%d/%d, want %d/%d/%d/%d",
						page.Total, page.Count, page.WaitingOnHuman, page.WaitingOnAgent, len(ids), len(ids), human, len(ids)-human)
				}
				gotIDs := make([]string, 0, len(page.Items))
				for _, item := range page.Items {
					gotIDs = append(gotIDs, item.ID)
					if item.Thread == nil {
						t.Errorf("ask %s has no thread", item.ID)
					}
				}
				wantIDs := ids[form.offset : form.offset+pageSize]
				if !slices.Equal(gotIDs, wantIDs) {
					t.Errorf("page IDs = %v, want %v in order", gotIDs, wantIDs)
				}
				requireV2InboxPageReads(t, read.Trips, names, filter.name, wantIDs)
			})
		}
	}

	response, _ := rig.Request(t, target+"&limit=21", false)
	if code := apitest.DecodeBody[apitest.RefusalAnswer](t, response).Code; response.Code != http.StatusBadRequest || code != "INVALID_LIMIT" {
		t.Errorf("limit=21 answered %d %s, want 400 INVALID_LIMIT", response.Code, response.Body.String())
	}
}

func requireV2InboxPageReads(t *testing.T, trips []storetest.RoundTrip, names map[string]string, filter string, pageIDs []string) {
	t.Helper()
	wantStages := slices.Concat(apitest.SightGateStages, apitest.V2InboxStages(filter))
	counts := "asks.Across(" + filter + ") count"
	reads := map[string]int{
		counts:                    0,
		"inboxsql.AskReplyChains": 0,
		"asks.Edits":              0,
		"asks.Answers":            0,
		"asks.Rewordings":         0,
		"asks.Followers":          0,
		"asks.Reaches":            0,
	}
	sortedPage := slices.Clone(pageIDs)
	slices.Sort(sortedPage)
	var stages []apitest.ReadStage
	var snapshotConnection int
	for _, trip := range trips {
		if len(trip.Statements) > 0 && len(stages) < len(wantStages) {
			if len(stages) == len(apitest.SightGateStages) {
				snapshotConnection = trip.Connection
			}
			if len(stages) > len(apitest.SightGateStages) && trip.Connection != snapshotConnection {
				t.Errorf("snapshot exchange on connection %d, want %d", trip.Connection, snapshotConnection)
			}
			var stage apitest.ReadStage
			for _, statement := range trip.Statements {
				stage = append(stage, names[statement.SQL])
			}
			stages = append(stages, stage)
		}
		for _, statement := range trip.Statements {
			name := names[statement.SQL]
			if _, required := reads[name]; !required {
				continue
			}
			reads[name]++
			if name == counts {
				continue
			}
			ids, ok := statement.Strings(0)
			if !ok || len(ids) != len(sortedPage) {
				t.Errorf("%s bound %d ask IDs (decoded %t), want the page's %d", name, len(ids), ok, len(sortedPage))
				continue
			}
			slices.Sort(ids)
			if !slices.Equal(ids, sortedPage) {
				t.Errorf("%s bound ask IDs %v, want only the page's %v", name, ids, sortedPage)
			}
		}
	}
	if !slices.EqualFunc(stages, wantStages, apitest.SameReadStage) {
		t.Errorf("exchanges = %v, want %v", stages, wantStages)
	}
	for name, n := range reads {
		if n != 1 {
			t.Errorf("sent %d %s statements, want 1", n, name)
		}
	}
}

type v2InboxPageAsk struct {
	id, person string
	priority   int
	activity   time.Time
	agentTurn  bool
}

func seedV2InboxPage(t *testing.T, database *store.Store) []v2InboxPageAsk {
	t.Helper()
	apitest.SeedExec(t, database, "two Inbox projects", `
		insert into projects (key, name, default_assignee)
		values ('IPGA', 'Inbox A', 'bob'), ('IPGB', 'Inbox B', 'bob')`)

	const unprioritized = 4
	var seed []v2InboxPageAsk
	origin := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	for _, issue := range []struct {
		project, parent, assignee string
		number, priority, size    int
	}{
		{"IPGA", "", "bob", 1, 0, 8},
		{"IPGB", "", "bob", 1, 1, 12},
		{"IPGA", "IPGA-1", "alice", 2, 2, 32},
		{"IPGB", "", "alice", 2, unprioritized, 500},
		{"IPGA", "", "bob", 3, unprioritized, 500},
	} {
		key := fmt.Sprintf("%s-%d", issue.project, issue.number)
		var priority any
		if issue.priority != unprioritized {
			priority = issue.priority
		}
		apitest.SeedExec(t, database, "Inbox issue "+key, `
			insert into issues (key, project_key, number, title, priority, parent_key, assignee, created_by, rank, last_seq)
			values ($1, $2, $3, $1, $4::smallint, nullif($5, ''), $6, '{"kind":"user","id":"alice"}', $7, $8)`,
			key, issue.project, issue.number, priority, issue.parent, issue.assignee, fmt.Sprintf("V%d", issue.number), issue.size)

		ids, askedOf := make([]string, issue.size), make([]string, issue.size)
		createdAt := make([]time.Time, issue.size)
		var repliedIDs, turns []string
		var repliedAt []time.Time
		for i := range issue.size {
			id := fmt.Sprintf("00000000-0000-0000-0000-%012d", len(seed)+1)
			ids[i] = id
			person := issue.assignee
			switch i % 4 {
			case 0:
				person, askedOf[i] = "alice", "alice"
			case 1:
				person, askedOf[i] = "bob", "bob"
			}
			createdAt[i] = origin.Add(time.Duration(i) * time.Minute)
			activity := createdAt[i]
			agentTurn := i%3 == 0
			if i%3 != 2 {
				turn := "human"
				if agentTurn {
					turn = "agent"
				}
				activity = origin.Add(24*time.Hour + time.Duration((issue.size-1-i)/6)*time.Minute)
				repliedIDs, turns, repliedAt = append(repliedIDs, id), append(turns, turn), append(repliedAt, activity)
			}
			seed = append(seed, v2InboxPageAsk{id, person, issue.priority, activity, agentTurn})
		}
		apitest.SeedExec(t, database, "open asks and their opened events on "+key, `
			with opened as (
				insert into asks (id, issue_key, author, question, asked_of, created_at)
				select id::uuid, $1, '{"kind":"session","id":"inbox-agent"}', 'Which way?', nullif(person, ''), created_at
				from unnest($2::text[], $3::text[], $4::timestamptz[]) as seed(id, person, created_at)
				returning id, issue_key, author, created_at
			)
			insert into events (issue_key, seq, type, actor, payload, notify, created_at)
			select issue_key, row_number() over (order by id), 'ask.opened', author, jsonb_build_object('id', id), false, created_at
			from opened`, key, ids, askedOf, createdAt)
		apitest.SeedExec(t, database, "replies on "+key, `
			insert into comments (ask_id, issue_key, author, body, turn, created_at)
			select id::uuid, $1, (case when turn = 'agent' then '{"kind":"user","id":"alice"}'
			                         else '{"kind":"session","id":"inbox-agent"}' end)::jsonb,
			       'A reply', turn, created_at
			from unnest($2::text[], $3::text[], $4::timestamptz[]) as seed(id, turn, created_at)`,
			key, repliedIDs, turns, repliedAt)
	}
	slices.SortFunc(seed, func(a, b v2InboxPageAsk) int {
		if byPriority := cmp.Compare(a.priority, b.priority); byPriority != 0 {
			return byPriority
		}
		if a.agentTurn != b.agentTurn {
			if a.agentTurn {
				return 1
			}
			return -1
		}
		if byActivity := b.activity.Compare(a.activity); byActivity != 0 {
			return byActivity
		}
		return cmp.Compare(b.id, a.id)
	})
	return seed
}
