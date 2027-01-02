
const narrowReader = "a token that sees the public project alone"

// conversation begins one of the reader with the agent of the public project, which the sessions writers then reply to, and
// answers its first post and the replies, each a minute after the one before.
func (rig seenRig) conversation(t *testing.T, writers ...string) (root string, replies []string) {
	t.Helper()
	begun := testserver.DatabaseNow(t, rig.database.Pool).Add(-time.Hour)
	if err := rig.database.Pool.QueryRow(t.Context(), `insert into comments (direct_session_id, author, body, created_at)
		values ($1, jsonb_build_object('kind', 'user', 'id', $2::text), 'Is it lit?', $3) returning id::text`,
		seenSessions[countsPublicProject], seenReader, begun).Scan(&root); err != nil {
		t.Fatalf("begin a conversation: %v", err)
	}
	for index, writer := range writers {
		replies = append(replies, testserver.WriteAgentReply(t, rig.database.Pool, root, "session", writer, begun.Add(time.Duration(index+1)*time.Minute)))
	}
	return root, replies
}

// narrowToken is the reader through a token that reads the public project alone.
func (rig seenRig) narrowToken(t *testing.T) seenRig {
	t.Helper()
	token := rig.personalToken(t)
	apitest.SeedExec(t, rig.database, narrowReader, `update agent_tokens set projects = $1 where owner = $2`, []string{countsPublicProject}, seenReader)
	return token
}

func (rig seenRig) writeMark(t *testing.T, method, path string, body map[string]any) {
	t.Helper()
	apitest.WantStatus(t, method+" "+path, rig.send(t, method, path, body), http.StatusOK)
}

func (rig seenRig) readReplies(t *testing.T, replies ...string) {
	t.Helper()
	rig.writeMark(t, http.MethodPatch, "/api/v2/me/marks/agent/"+seenSessions[countsPublicProject], map[string]any{"read_replies": replies})
}

func (rig seenRig) unreadIn(t *testing.T, root string) []string {
	t.Helper()
	for _, row := range readList[apitest.MyThreadsV2](t, rig, "/api/v2/me/threads?kind=agent&state=inbox").Items {
		if row.ThreadID == root {
			return row.UnreadReplyIDs
		}
	}
	t.Fatalf("the Inbox holds no conversation %s", root)
	return nil
}

func (rig seenRig) wantUnread(t *testing.T, when, root string, want ...string) {
	t.Helper()
	if unread := rig.unreadIn(t, root); !slices.Equal(unread, want) {
		t.Errorf("%s, the replies %q are unread, want %q", when, unread, want)
	}
	if apart := storetest.ConversationsApart(t, rig.database); len(apart) != 0 {
		t.Errorf("%s, the older tables differ from user_threads for %q", when, apart)
	}
}

// TestAReadStopsBeforeTheFirstReplyThatWasNotShown: a person reads a conversation up to the first reply that no page showed
// them, whatever they read after it.
func TestAReadStopsBeforeTheFirstReplyThatWasNotShown(t *testing.T) {
	t.Parallel()
	rig := newSeenRig(t)
	agent := seenSessions[countsPublicProject]
	root, replies := rig.conversation(t, agent, agent, agent)
	rig.readReplies(t, replies[2])
	rig.wantUnread(t, "after a read of the third reply alone", root, replies...)
	rig.readReplies(t, replies[0])
	rig.wantUnread(t, "after a read of the first reply too", root, replies[1:]...)
	rig.readReplies(t, replies[1], replies[2])
	rig.wantUnread(t, "after a read of each", root)

	cleared, replies := rig.conversation(t, agent, agent, agent)
	clearUpTo := func(reply string) {
		t.Helper()
		var at time.Time
		if err := rig.database.Pool.QueryRow(t.Context(), `select created_at from comments where id = $1`, reply).Scan(&at); err != nil {
			t.Fatal(err)
		}
		rig.writeMark(t, http.MethodPut, "/api/v1/me/agents/"+agent+"/state", map[string]any{"cleared_before": at.UTC().Format(time.RFC3339Nano)})
	}
	clearUpTo(replies[1])
	rig.wantUnread(t, "after a Clear of the first two", cleared, replies[2])
	rig.readReplies(t, replies[2])
	clearUpTo(cleared)
	rig.wantUnread(t, "after a read of the third and a Clear that moved back", cleared)
}

// TestAReplyThePersonMayNotReadIsNoGap: a reply that the person may not read holds back no later one, and is read with it.
func TestAReplyThePersonMayNotReadIsNoGap(t *testing.T) {
	t.Parallel()
	rig := newSeenRig(t)
	agent := seenSessions[countsPublicProject]
	root, replies := rig.conversation(t, agent, seenSessions[countsPrivateProject], agent)
	rig.makePrivate(t)
	rig.wantUnread(t, "while the person reads each project", root, replies...)
	rig.revoke(t)
	rig.wantUnread(t, "while the second reply is hidden", root, replies[0], replies[2])
	rig.readReplies(t, replies[0], replies[2])
	rig.wantUnread(t, "after a read of what the person may read", root)
	testserver.SeedMember(t, rig.database, rig.deps, seenReader, "full", countsPrivateProject)
	rig.wantUnread(t, "after the person may read the second reply", root)
}

// TestAReplyOfASecondAgentHoldsNothingUp: the page shows the replies of every agent, and a write by id names only those of the
// conversation's own. An older reply of a second agent is read with them, and a later one is not.
func TestAReplyOfASecondAgentHoldsNothingUp(t *testing.T) {
	t.Parallel()
	rig := newSeenRig(t)
	agent, second := seenSessions[countsPublicProject], seenSessions[countsPrivateProject]
	root, replies := rig.conversation(t, second, agent)
	rig.wantUnread(t, "before a read", root, replies...)
	rig.readReplies(t, replies[1])
	rig.wantUnread(t, "after a read of the agent's reply", root)
	var listed []string
	if err := rig.database.Pool.QueryRow(t.Context(), `select array_agg(reply_id::text) from user_agent_reply_read where login = $1`, seenReader).Scan(&listed); err != nil {
		t.Fatal(err)
	}
	slices.Sort(listed)
	if want := slices.Sorted(slices.Values(replies)); !slices.Equal(listed, want) {
		t.Errorf("the list for an older build holds %q, want %q", listed, want)
	}

	root, replies = rig.conversation(t, agent, second)
	rig.readReplies(t, replies[0])
	rig.wantUnread(t, "after a read of the agent's reply before the one of a second agent", root, replies[1])
}

// TestAReadThroughANarrowCredentialLeavesWhatItHid: a reply that the person may read and their token may not stays unread,
// whatever the token marks, and so does each later one.
func TestAReadThroughANarrowCredentialLeavesWhatItHid(t *testing.T) {
	t.Parallel()
	rig := newSeenRig(t)
	agent, hidden := seenSessions[countsPublicProject], seenSessions[countsPrivateProject]
	rig.makePrivate(t)
	narrow := rig.narrowToken(t)
	for name, mark := range map[string]func(t *testing.T, root string, replies []string){
		"a mark-all": func(t *testing.T, _ string, _ []string) {
			narrow.writeMark(t, http.MethodPost, "/api/v1/me/inbox/read", map[string]any{
				"read_through": testserver.DatabaseNow(t, rig.database.Pool).UTC().Format(time.RFC3339Nano), "kind": []string{"agent"}})
		},
		"an own reply": func(t *testing.T, root string, _ []string) {
			apitest.WantStatus(t, "the person's own reply", narrow.send(t, http.MethodPost, "/api/v1/agents/"+agent+"/messages",
				map[string]any{"body": "Thank you.", "delivery": "btw", "in_reply_to": root}), http.StatusCreated)
		},
		"a read by id": func(t *testing.T, _ string, replies []string) { narrow.readReplies(t, replies[0], replies[2]) },
	} {
		t.Run(name, func(t *testing.T) {
			root, replies := rig.conversation(t, agent, hidden, agent)
			if unread := narrow.unreadIn(t, root); !slices.Equal(unread, []string{replies[0], replies[2]}) {
				t.Fatalf("the token finds the replies %q unread, want %q", unread, []string{replies[0], replies[2]})
			}
			mark(t, root, replies)
			rig.wantUnread(t, "after "+name+" through the token", root, replies[1:]...)
		})
	}
}

// TestALateReplyIsUnread: a reply that is stored with a time up to which the person read the conversation is unread, and what
// they read after it stays read.
func TestALateReplyIsUnread(t *testing.T) {
	t.Parallel()
	rig := newSeenRig(t)
	agent := seenSessions[countsPublicProject]
	root, _ := rig.conversation(t)
	slow := apitest.BeginGateHold(t, rig.database, "the reply that is stored last")
	at := testserver.DatabaseNow(t, slow.Tx)
	second := testserver.WriteAgentReply(t, rig.database.Pool, root, "session", agent, at.Add(time.Microsecond))
	rig.readReplies(t, second)
	rig.wantUnread(t, "after a read of the reply that was stored first", root)
	first := testserver.WriteAgentReply(t, slow.Tx, root, "session", agent, at)
	slow.Commit(t)
	rig.wantUnread(t, "after an earlier reply was stored", root, first)
}

// TestAMarkWaitsForAReplyThatIsBeingStored: a mark reads the replies of a conversation after it holds the first post, so a
// reply that is stored at the same time is unread.
func TestAMarkWaitsForAReplyThatIsBeingStored(t *testing.T) {
	t.Parallel()
	for name, mark := range map[string]struct {
		dismissed    bool
		method, path string
		body         func(seed apitest.InboxReadSeed) map[string]any
	}{
		"a restore": {true, http.MethodPost, "/api/v1/me/inbox/dismiss", func(seed apitest.InboxReadSeed) map[string]any {
			return map[string]any{"threads": []string{apiinbox.InboxDismissAgentPrefixForTest + seed.Agent}, "restore": true}
		}},
		"a read by id": {false, http.MethodPatch, "/api/v2/me/marks/agent/s1", func(seed apitest.InboxReadSeed) map[string]any {
			return map[string]any{"read_replies": []string{seed.AgentReply}}
		}},
		"a mark-all": {false, http.MethodPost, "/api/v1/me/inbox/read", func(seed apitest.InboxReadSeed) map[string]any {
			return map[string]any{"read_through": seed.Cutoff.UTC().Format(time.RFC3339Nano), "kind": []string{"agent"}}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			seed := testserver.SeedHeldInboxRead(t)
			if mark.dismissed {
				testserver.DismissRows(t, seed.Handler, seed.Database, "alice", apiinbox.InboxDismissAgentPrefixForTest+seed.Agent)
			}
			storing := apitest.BeginGateHold(t, seed.Database, "the reply that is being stored")
			reply := testserver.WriteAgentReply(t, storing.Tx, seed.AgentReply, "session", "s1", seed.Cutoff.Add(-time.Microsecond))
			answered := apitest.ServeRequest(t, seed.Handler, mark.method, mark.path, mark.body(seed), "alice")
			apitest.AwaitInboxRowAttempt(t, seed.Trace, apiinbox.InboxDismissLockAgentRootsForTest)
			storing.Commit(t)
			apitest.WantStatus(t, name, apitest.AwaitResponse(t, answered), http.StatusOK)

			alice := seenRig{handler: seed.Handler, database: seed.Database, asAgent: func(method, path string, body any) *httptest.ResponseRecorder {
				return apitest.DispatchRequest(t, seed.Handler, method, path, body, "alice")
			}}
			alice.wantUnread(t, "after "+name+" that waited for the reply", seed.Agent, reply)
		})
	}
}
