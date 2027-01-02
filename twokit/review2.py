import re, sys, pathlib
root = pathlib.Path(sys.argv[1]) / "packages/envoy"
def swap(path, pairs):
    p = root / path; s = p.read_text()
    for old, new in pairs:
        assert s.count(old) == 1, (path, s.count(old), old)
        s = s.replace(old, new)
    p.write_text(s)

# the word of nativeclient, exported
for p in sorted((root / "nativeclient").glob("*.go")):
    s = p.read_text(); n = re.sub(r"\bchangedElsewhere\b", "ChangedElsewhere", s)
    if n != s: p.write_text(n)
swap("nativeclient/follows.go", [('const (\n\tChangedElsewhere = "changed_elsewhere"\n\ttakenOnByMove    = "move"\n)\n', 'const takenOnByMove = "move"\n')])
swap("nativeclient/sessionmail.go", [('''// TopicNotice is a topic that changed without the host. Reason is the service's word, "changed_elsewhere" where the
// change shows only in a list that this session did not make, or in TakenOn "move".
''', '''// ChangedElsewhere is the Reason of a TopicNotice whose change shows only in a list that this session did not make.
const ChangedElsewhere = "changed_elsewhere"

// TopicNotice is a topic that changed without the host. Reason is the service's word, ChangedElsewhere, or in TakenOn
// "move".
''')])
swap("internal/fanout/fanouttest/driver/host.go", [('n.Reason != "changed_elsewhere"', "n.Reason != nativeclient.ChangedElsewhere")])

swap("cmd/envoy-follow/follow/topics.go", [
('const changedElsewhere = "changed_elsewhere"\n\n', ''),
('		if off.Reason != changedElsewhere {\n', '		if off.Reason != nativeclient.ChangedElsewhere {\n'),
('''	return slices.ContainsFunc(l.wants, func(topic string) bool { return contracts.FilterCovers(topic, subject) })
''', '''	return slices.ContainsFunc(l.wants, func(topic string) bool {
		return slices.ContainsFunc(contracts.TopicForms(topic), func(form string) bool { return contracts.FilterCovers(form, subject) })
	})
'''),
('''	for _, c := range answered {
		switch isFollowed := slices.Contains(l.followed, c.Topic); {
		case c.Ends && isFollowed:
''', '''	elsewhere := slices.Concat(n.TakenOff, n.TakenOn)
	for _, c := range answered {
		switch isFollowed := slices.Contains(l.followed, c.Topic); {
		case slices.Contains(elsewhere, nativeclient.TopicNotice{Topic: c.Topic, Reason: nativeclient.ChangedElsewhere}):
		case c.Ends && isFollowed:
'''),
])

swap("cmd/envoy-follow/follow/follow.go", [
('''// One copy of a program does the work at a time: the one that started last. An older one hears of it from Envoy, asks
// before each POST and before each change of the list, and stands back while the newer one runs. What the older one
// confirmed would never reach the newer one. So without a fresh word of Envoy a copy hands on only messages of its own
// topics, and leaves the list as it is.
''', '''// One copy of a program does the work at a time: the one that started last. Each asks Envoy for a newer one before each
// POST and before each change of the list, since what an older copy confirmed would never reach the newer one. A copy
// that has heard of a newer one hands on nothing until it hears that the newer one has ended, and ends itself after ten
// minutes, also while Envoy is silent. A copy that has heard of none hands on messages of its own topics without a fresh
// word of Envoy. A gap, a message of another topic and a change of the list wait for that word, and so does each message
// that stands behind such a gap or message.
'''),
('''	f := &follower{Settings: s}
	first, err := f.firstSignIn(ctx)
''', '''	instance := uuid.Must(uuid.NewV7()).String()
	f := &follower{Settings: s}
	first, err := f.firstSignIn(ctx)
'''),
('''	instance := uuid.Must(uuid.NewV7()).String()
	session, err = nativeclient.Start(''', '''	session, err = nativeclient.Start('''),
('''// returns.
//
// It tells Envoy that''', '''// returns.
//
// The copy's id is made before the first sign-in, which can wait for long: the id says which of two copies started last.
//
// It tells Envoy that'''),
])
swap("ARCHITECTURE.md", [('''  The older one confirms nothing and leaves the list of topics alone, since both share one place and one list: what it confirms never reaches the newer one.
  Without an answer a copy hands on only messages of its own topics, so a read service that is away holds up no message that the program asked for.
''', '''  The older one confirms nothing and leaves the list of topics alone, since both share one place and one list: what it confirms never reaches the newer one.
  It goes on once it hears that the newer one has ended, and ends after ten minutes, also while the read service is away.
  A copy that has heard of no newer one hands on messages of its own topics without an answer.
  A gap or a message of another topic waits for an answer, and holds up what stands behind it.
  An end of a topic that the older copy sent just before the newer one started can reach the list after the newer one's: the newer one follows the topic again by itself, and no gap names the messages in between.
''')])
swap("internal/testnats/ownmail/ownmail.go", [("which it says of no message that it was handled. Fan-out runs before.\n", "which it says of no message that it was handled. Fan-out's record of the log's loss is in the store before.\n")])
