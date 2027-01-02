import sys, pathlib
root = pathlib.Path(sys.argv[1]) / "packages/envoy"
def swap(path, pairs):
    p = root / path; s = p.read_text()
    for old, new, *n in pairs:
        want = n[0] if n else 1
        assert s.count(old) == want, (path, s.count(old), old)
        s = s.replace(old, new)
    p.write_text(s)

swap("cmd/envoy-follow/follow/newer_test.go", [
("Reason: changedElsewhere", "Reason: nativeclient.ChangedElsewhere", 2),
('const ownPush, other = "notifications.github.acme.app.push", "notifications.team.old"', '''const (
		ownPush, other  = "notifications.github.acme.app.push", "notifications.team.old"
		issue, newsOfIt = "notifications.dispatch.issue.ACME-1.>", "notifications.dispatch.issue.ACME.ACME-1.comment.created"
	)'''),
('''				"a message of a topic below the own one": {mailOn(ownPush+".main.extra", "e-1"), 10 * time.Second, run.own},
''', '''				"a message of a topic below the own one": {mailOn(ownPush+".main.extra", "e-1"), 10 * time.Second, run.own},
				"a message of an own topic's newer form": {mailOn(newsOfIt, "e-1"), 10 * time.Second, run.own},
'''),
('''					l := newLibrary(t, pushes)
					synctest.Wait()
					var asked''', '''					l := newLibrary(t, pushes, issue)
					synctest.Wait()
					var asked'''),
])
swap("cmd/envoy-follow/follow/topics_test.go", [
("Reason: changedElsewhere", "Reason: nativeclient.ChangedElsewhere"),
('''func TestTopicList_ARefusedTopicThatIsFollowedLater''', '''func TestTopicList_ATopicThatAnotherCopyChangedBeforeTheAnswerIsChangedAgain(t *testing.T) {
	t.Parallel()
	elsewhere := func(topic string) []nativeclient.TopicNotice {
		return []nativeclient.TopicNotice{{Topic: topic, Reason: nativeclient.ChangedElsewhere}}
	}
	l := newTopicList([]string{pushes, team})
	_, ids := saysOf(l.whole())
	ids = wantsChanges(t, "once another copy has ended a topic that Envoy had taken", takes(l, nativeclient.SessionNews{
		List: listOf(pushes, dropped), Answered: ids, TakenOff: elsewhere(team), TakenOn: elsewhere(dropped),
	}), "follow "+team, "end "+dropped)
	ids = wantsChanges(t, "once another copy has followed a topic that Envoy had ended", takes(l, nativeclient.SessionNews{
		List: listOf(pushes, team, dropped), Answered: ids, TakenOn: elsewhere(dropped),
	}), "end "+dropped)
	wantsChanges(t, "once the list is its own", takes(l, nativeclient.SessionNews{List: listOf(pushes, team), Answered: ids}))
	wantsReport(t, "once the list is its own", l, []string{pushes, team}, nil)
}

func TestTopicList_ARefusedTopicThatIsFollowedLater'''),
])

swap("cmd/envoy-follow/token_test.go", [
('''	t.Helper()
	now := time.Now()''', '''	t.Helper()
	file := filepath.Join(t.TempDir(), "token")
	writesToken(t, file, account)
	return file
}

func writesToken(t *testing.T, file, account string) {
	t.Helper()
	now := time.Now()'''),
('''	file := filepath.Join(t.TempDir(), "token")
	if err''', '''	if err'''),
('''		t.Fatal(err)
	}
	return file
}
''', '''		t.Fatal(err)
	}
}
'''),
])
swap("cmd/envoy-follow/follow_live_test.go", [
('''	t.Helper()
	out := &logtest.Buffer{}
	logsWhenFailed(t, "envoy-follow of "+p.account, out)
	return e.startsInto(t, out, p, topics...)
}

func (e *envoy) startsInto(t *testing.T, out io.Writer, p *receiver, topics ...string) *process {''', '''	t.Helper()
	return e.startsWith(t, tokenFile(t, p.account), p, topics...)
}

func (e *envoy) startsWith(t *testing.T, token string, p *receiver, topics ...string) *process {
	t.Helper()
	out := &logtest.Buffer{}
	logsWhenFailed(t, "envoy-follow of "+p.account, out)
	c := e.startsInto(t, out, token, p, topics...)
	c.out = out
	return c
}

func (e *envoy) startsInto(t *testing.T, out io.Writer, token string, p *receiver, topics ...string) *process {'''),
('''	c.out, _ = out.(*logtest.Buffer)
''', ''),
('natscred.ServiceTokenFileEnvVar + "=" + tokenFile(t, p.account),', 'natscred.ServiceTokenFileEnvVar + "=" + token,'),
('e.startsInto(t, writer, p, ', 'e.startsInto(t, writer, tokenFile(t, p.account), p, '),
('''		"a program gets its messages also where nobody reads what the command says":             unread,
''', '''		"a program gets its messages also where nobody reads what the command says":             unread,
		"a copy that signs in late is still older than one that started after it":              signsInLate,
'''),
('''func TestFollow_AnOlderCopyStandsBackWhileANewerOneRuns(t *testing.T) {
	t.Parallel()
	const ownTopic, oneMore = "notifications.dispatch.issue.ACME.>", "notifications.dispatch.issue.BETA.>"
''', '''func signsInLate(t *testing.T, e *envoy) {
	const topic, newerRuns = "notifications.dispatch.issue.ZETA.>", "a newer copy of this program runs"
	first, second := newReceiver(t, "waiting"), newReceiver(t, "waiting")
	token := filepath.Join(t.TempDir(), "token")
	older := e.startsWith(t, token, first, topic)
	older.says(t, "this program cannot sign in, and tries again")
	newer := e.startsFollowing(t, second, topic)
	writesToken(t, token, first.account)
	older.says(t, newerRuns)
	e.comments(t, "ZETA", "late")
	second.awaits(t, "late", func() bool { return len(second.of("e-late")) == 1 })
	if said := newer.out.String(); strings.Contains(said, newerRuns) {
		t.Errorf("the copy that started last says %q", said)
	}
	if got := first.of("e-late"); len(got) != 0 {
		t.Errorf("the older copy hands on %v too", got)
	}
}

func TestFollow_AnOlderCopyStandsBackWhileANewerOneRuns(t *testing.T) {
	t.Parallel()
	const ownTopic, oneMore, oneLess = "notifications.dispatch.issue.ACME.>", "notifications.dispatch.issue.BETA.>", "notifications.dispatch.issue.GAMMA.>"
'''),
('''	older := e.startsFollowing(t, first, ownTopic)
	e.comments(t, "ACME", "roll-1")
''', '''	older := e.startsFollowing(t, first, ownTopic, oneLess)
	e.comments(t, "ACME", "roll-1")
'''),
('''	e.comments(t, "BETA", "more-1")
	gets(second, "more-1")
''', '''	e.comments(t, "GAMMA", "less-1")
	e.comments(t, "BETA", "more-1")
	gets(second, "more-1")
'''),
('''	testwait.Eventually(t, "the older copy to take its own list back", func() bool { return e.changesOfTheList(t, program) > changes })
	e.comments(t, "BETA", "more-2")
	e.comments(t, "ACME", "roll-5")
	gets(first, "roll-5")
''', '''	testwait.Eventually(t, "the older copy to take its own list back", func() bool { return slices.Equal(e.listOf(t, program), []string{ownTopic, oneLess}) })
	e.comments(t, "BETA", "more-2")
	e.comments(t, "GAMMA", "less-2")
	e.comments(t, "ACME", "roll-5")
	gets(first, "roll-5")
	gets(first, "less-2")
'''),
('	"os/exec"\n', '	"os/exec"\n	"path/filepath"\n'),
])

swap("presence/newer.go", [
('''	op := "read the newer processes of " + sid
	ctx, cancel := withinDefault(bus.ShareLeaderAsks(ctx), js)
	defer cancel()
	conn := js.Conn()
	before := conn.LastError()
	prefix := apiPrefix(js.Options())
	info := prefix + "STREAM.INFO." + presenceStream
	legacy, err := bus.JetStreamOn(conn, nats.APIPrefix(prefix))
	if err != nil {
		return "", failure(op, err, nil, nil)
	}
	for unread := ""; ; {
		subjects, _, err := processSubjects(ctx, conn, info, keyPrefix+sid+".*")
		if err != nil {
			return "", failure(op, err, conn, before, info)
		}
		if slices.Contains(subjects, unread) {
			return "", listedUnread(op, unread)
		}
		id, missing, err := newestOf(ctx, legacy, subjects, own, since)
		if err != nil {
			return "", failure(op, err, conn, before, prefix+"STREAM.MSG.GET."+presenceStream)
		}
		if missing == "" {
			return id, nil
		}
		unread = missing
	}
}

func newestOf(ctx context.Context, legacy nats.JetStreamContext, subjects []string, own string, since time.Time) (id, missing string, err error) {
''', '''	newest := ""
	err := eachListing(ctx, js, sid, "read the newer processes of "+sid, func(ctx context.Context, legacy nats.JetStreamContext, subjects []string, _ uint64) (unread []string, again bool, err error) {
		newest, unread, err = newestOf(ctx, legacy, subjects, own, since)
		return unread, false, err
	})
	return newest, err
}

func newestOf(ctx context.Context, legacy nats.JetStreamContext, subjects []string, own string, since time.Time) (id string, unread []string, err error) {
'''),
('			return "", "", err\n', '			return "", nil, err\n'),
('				return "", some[i], nil\n', '				return "", some[i : i+1], nil\n'),
('				return entry.ClientInstanceID, "", nil\n', '				return entry.ClientInstanceID, nil, nil\n'),
('	return "", "", nil\n', '	return "", nil, nil\n'),
('	"github.com/sjawhar/envoy/internal/bus"\n', ''),
])
swap("presence/read.go", [
('''	ctx, cancel := withinDefault(bus.ShareLeaderAsks(ctx), js)
	defer cancel()
	conn := js.Conn()
	before := conn.LastError()
	prefix := apiPrefix(js.Options())
	info := prefix + "STREAM.INFO." + presenceStream
	legacy, err := bus.JetStreamOn(conn, nats.APIPrefix(prefix))
	if err != nil {
		return nil, last, failure(op, err, nil, nil)
	}
	entries = []PresenceEntry{}
	var unread []string
	for {
		subjects, listedTo, err := processSubjects(ctx, conn, info, keyPrefix+sid+".*")
		if err != nil {
			return entries, last, failure(op+": read the session's keys from the stream's leader", err, conn, before, info)
		}
		for _, subject := range unread {
			if slices.Contains(subjects, subject) {
				return entries, last, listedUnread(op, subject)
			}
		}
		messages, err := leaderMessages(ctx, legacy, subjects)
		if err != nil {
			return entries, last, failure(op, err, conn, before, prefix+"STREAM.MSG.GET."+presenceStream)
		}
		entries, last, unread = []PresenceEntry{}, time.Time{}, nil
		stoppedSince := false
		for i, message := range messages {
''', '''	entries = []PresenceEntry{}
	err = eachListing(ctx, js, sid, op, func(ctx context.Context, legacy nats.JetStreamContext, subjects []string, listedTo uint64) (unread []string, stoppedSince bool, err error) {
		messages, err := leaderMessages(ctx, legacy, subjects)
		if err != nil {
			return nil, false, err
		}
		entries, last = []PresenceEntry{}, time.Time{}
		for i, message := range messages {
'''),
('''				stoppedSince = true
			}
		}
		if !stoppedSince && len(unread) == 0 {
			return entries, last, nil
		}
	}
}

func listedUnread(op, subject string) error {
	return &Outage{Op: op, Err: fmt.Errorf("the stream's leader lists %s and reads no message of it: %w", strings.TrimPrefix(subject, keyPrefix), nats.ErrMsgNotFound)}
}
''', '''				stoppedSince = true
			}
		}
		return unread, stoppedSince, nil
	})
	return entries, last, err
}

func eachListing(ctx context.Context, js jetstream.JetStream, sid, op string, reads func(ctx context.Context, legacy nats.JetStreamContext, subjects []string, listedTo uint64) (unread []string, again bool, err error)) error {
	ctx, cancel := withinDefault(bus.ShareLeaderAsks(ctx), js)
	defer cancel()
	conn := js.Conn()
	before := conn.LastError()
	prefix := apiPrefix(js.Options())
	info := prefix + "STREAM.INFO." + presenceStream
	legacy, err := bus.JetStreamOn(conn, nats.APIPrefix(prefix))
	if err != nil {
		return failure(op, err, nil, nil)
	}
	var unread []string
	for {
		subjects, listedTo, err := processSubjects(ctx, conn, info, keyPrefix+sid+".*")
		if err != nil {
			return failure(op+": read the session's keys from the stream's leader", err, conn, before, info)
		}
		for _, subject := range unread {
			if slices.Contains(subjects, subject) {
				return &Outage{Op: op, Err: fmt.Errorf("the stream's leader lists %s and reads no message of it: %w", strings.TrimPrefix(subject, keyPrefix), nats.ErrMsgNotFound)}
			}
		}
		again := false
		if unread, again, err = reads(ctx, legacy, subjects, listedTo); err != nil {
			return failure(op, err, conn, before, prefix+"STREAM.MSG.GET."+presenceStream)
		}
		if !again && len(unread) == 0 {
			return nil
		}
	}
}
'''),
])
