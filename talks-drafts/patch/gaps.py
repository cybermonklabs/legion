import re
D='/legion/scratch/tmp/talks/m/'
def edit(f,pairs):
    s=open(D+f).read()
    for a,b in pairs:
        assert s.count(a)==1,(f,s.count(a),a); s=s.replace(a,b)
    open(D+f,'w').write(s)

edit('conversation_reads_test.go',[
('''// TestAReadStopsBeforeTheFirstReplyThatWasNotShown: a person reads a conversation up to the first reply that no page showed
// them, whatever they read after it.
''','''// TestAReadStopsBeforeTheFirstReplyThatWasNotShown: a person reads a conversation up to the first reply that no page showed
// them, whatever they read after it or at the same time.
'''),
('''	cleared, replies := rig.conversation(t, agent, agent, agent)
	clearUpTo := func(reply string) {
		t.Helper()
		var at time.Time
		if err := rig.database.Pool.QueryRow(t.Context(), `select created_at from comments where id = $1`, reply).Scan(&at); err != nil {
			t.Fatal(err)
		}
		rig.writeMark(t, http.MethodPut, "/api/v1/me/agents/"+agent+"/state", map[string]any{"cleared_before": at.UTC().Format(time.RFC3339Nano)})
	}
''','''	storedAt := func(post string) (at time.Time) {
		t.Helper()
		if err := rig.database.Pool.QueryRow(t.Context(), `select created_at from comments where id = $1`, post).Scan(&at); err != nil {
			t.Fatal(err)
		}
		return at
	}
	together, replies := rig.conversation(t, agent)
	replies = append(replies, testserver.WriteAgentReply(t, rig.database.Pool, together, "session", agent, storedAt(replies[0])))
	slices.Sort(replies)
	for _, reply := range replies {
		rig.readReplies(t, reply)
		rig.wantUnread(t, "after a read of one of two replies of the same time", together, replies...)
	}
	rig.readReplies(t, replies...)
	rig.wantUnread(t, "after a read of both replies of the same time", together)

	clearUpTo := func(post string) {
		t.Helper()
		rig.writeMark(t, http.MethodPut, "/api/v1/me/agents/"+agent+"/state", map[string]any{"cleared_before": storedAt(post).UTC().Format(time.RFC3339Nano)})
	}
	cleared, replies := rig.conversation(t, agent, agent, agent)
'''),
('''	rig.wantUnread(t, "after a read of the third and a Clear that moved back", cleared)
}
''','''	rig.wantUnread(t, "after a read of the third and a Clear that moved back", cleared)

	alone, replies := rig.conversation(t, agent, agent, agent)
	clearUpTo(replies[1])
	rig.readReplies(t, replies[0])
	rig.wantUnread(t, "after a Clear of the first two and a read of the first", alone, replies[2])
	clearUpTo(alone)
	rig.wantUnread(t, "after a read of a cleared reply and a Clear that moved back", alone, replies...)
}
'''),
('''		"a mark-all": {false, http.MethodPost, "/api/v1/me/inbox/read", func(seed''','''		"a read by id on the state of the agent": {false, http.MethodPut, "/api/v1/me/agents/s1/state", func(seed apitest.InboxReadSeed) map[string]any {
			return map[string]any{"read_replies": []string{seed.AgentReply}}
		}},
		"a mark-all": {false, http.MethodPost, "/api/v1/me/inbox/read", func(seed'''),
])

edit('direct_messages_test.go',[
('''// Two writes naming the same new replies in opposite orders both land: each takes its row locks in
// the ids' own order, so neither waits on the other in a cycle, which Postgres ends by killing one
// of them (40P01) and the route answers that valid write 500. Every round reads a fresh batch,
// since only rows not yet written take the locks two inserters contend for.
''','''// Two writes naming the same new replies in opposite orders both land, and neither leaves a reply unread. Every round reads
// a fresh batch, since a write of replies that were read before changes no row.
'''),
('''				failures = append(failures, fmt.Sprintf("round %d: %d %s", round, response.Code, response.Body.String()))
			}
		}
	}
	if len(failures) > 0 {
		t.Fatalf("%d of %d writes failed, first: %s", len(failures), 2*rounds, failures[0])
''','''				failures = append(failures, fmt.Sprintf("round %d: %d %s", round, response.Code, response.Body.String()))
			}
		}
		states := apitest.DecodeBody[map[string]struct {
			Unread int `json:"unread_replies"`
		}](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/me/agents/state", nil, "alice"))
		if unread := states["s1"].Unread; unread != 0 {
			failures = append(failures, fmt.Sprintf("round %d: %d replies are unread", round, unread))
		}
	}
	if len(failures) > 0 {
		t.Fatalf("%d failures in %d rounds of two writes, first: %s", len(failures), rounds, failures[0])
'''),
])

s=open(D+'access_log_test.go').read()
i=s.index('func TestADismissThatWaitedForAnotherDismissOfItsRowNamesNoDismissal')
a='''			t.Fatalf("%s answered it changed %d threads, want %d", answer.what, changed, answer.changed)
		}
	}
'''
j=s.index(a,i)+len(a)
assert s.index('\n}\n',i)>j
s=s[:j]+'''	if apitest.ThreadDismissal(t, seed.Database, "alice", seed.Document) == nil || apitest.AgentThreadDismissal(t, seed.Database, "alice", seed.Agent) == nil {
		t.Errorf("after both Dismisses, a thread of %s and %s is not dismissed", seed.Document, seed.Agent)
	}
'''+s[j:]
open(D+'access_log_test.go','w').write(s)
