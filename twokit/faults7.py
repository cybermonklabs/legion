import os
import subprocess
import sys

root = sys.argv[1]
only = sys.argv[2:]
base = root + "/packages/envoy/"
F = "cmd/envoy-follow/follow/"
faults = [
    ("own-message-though-a-newer-one-runs", F + "newer.go", "		return !isNewer\n	}\n	return n.isAbsent(ctx)", "		return !isNewer || true\n	}\n	return n.isAbsent(ctx)", F),
    ("foreign-message-without-a-word", F + "newer.go", "return isFresh && !isNewer", "return (isFresh || true) && !isNewer", F),
    ("own-message-asks-anew", F + "newer.go", "n.runs(ctx, wordCountsFor)\n		return !isNewer", "n.runs(ctx, 0)\n		return !isNewer", F),
    ("each-message-waits-for-its-own-question", F + "newer.go", "if !n.unheardAt.IsZero() && ", "if false && !n.unheardAt.IsZero() && ", F),
    ("never-ends", F + "newer.go", "		n.fails(errNewerCopy)\n", "", F),
    ("ends-though-the-newer-one-has-ended", F + "newer.go", "		n.since = time.Time{}\n		n.say", "		n.say", F),
    ("no-word-is-not-said", F + "newer.go", "	case !now.Before(n.lackAt):", "	case false && !now.Before(n.lackAt):", F),
    ("every-topic-is-an-own-one", F + "topics.go", "&& contracts.FilterCovers(form, subject)\n", "&& contracts.FilterCovers(form, subject) || subject != \"\"\n", F),
    ("a-topic-above-an-own-one-is-its-own", F + "topics.go", "return strings.Count(form, \".\") <= strings.Count(subject, \".\") && ", "return ", F),
    ("an-own-topics-newer-form-is-not-its-own", F + "topics.go", "slices.ContainsFunc(contracts.TopicForms(topic), ", "slices.ContainsFunc([]string{topic}, ", F),
    ("a-newer-copys-change-beside-the-answer-bars-a-topic", F + "topics.go", "		case slices.Contains(elsewhere, ", "		case false && slices.Contains(elsewhere, ", F),
    ("only-what-was-taken-off-counts-beside-the-answer", F + "topics.go", "slices.Concat(n.TakenOff, n.TakenOn)", "slices.Concat(n.TakenOff)", F),
    ("the-copys-id-is-made-after-its-sign-in", F + "follow.go", "	instance := uuid.Must(uuid.NewV7()).String()\n	f := &follower{Settings: s}\n	first, err := f.firstSignIn(ctx)\n", "	f := &follower{Settings: s}\n	first, err := f.firstSignIn(ctx)\n	instance := uuid.Must(uuid.NewV7()).String()\n", "cmd/envoy-follow:TestFollow/a_copy_that_signs_in_late"),
    ("changes-the-list-without-asking", F + "host.go", "} else if h.newer.isAbsent(ctx) {", "} else {", F),
    ("no-watch-while-no-message-comes", F + "host.go", "			h.newer.watches(ctx)\n", "			_ = ctx\n", F),
    ("a-newer-copys-change-bars-a-topic", F + "topics.go", "if off.Reason != nativeclient.ChangedElsewhere {", "if off.Reason != \"\" {", F),
    ("an-end-is-asked-for-again-and-again", F + "topics.go", "			l.stays[c.Topic] = true\n", "", F),
    ("a-later-change-is-not-waited-for", F + "topics.go", "		l.open[c.ID] = c\n	}\n	var answered", "		_ = c\n	}\n	var answered", F),
    ("a-gap-of-a-list-is-handed-on", F + "handover.go", "!h.mayPost(ctx, i.isOwn) ||", "!h.mayPost(ctx, i.isOwn || i.isAlone) ||", F),
    ("asked-once-for-a-message-and-not-for-each-try", F + "handover.go", "!h.mayPost(ctx, i.isOwn) ||", "tries == 1 && !h.mayPost(ctx, i.isOwn) ||", F),
    ("another-build-to-envoy", F + "follow.go", "cmp.Or(buildversion.ConnectionBuild(), buildversion.String())", "cmp.Or(buildversion.String())", F),
    ("an-expired-record-is-an-outage", "presence/read.go", "if slices.Contains(subjects, subject) {", "if subject != \"\" {", "presence:NewerProcess"),
    ("an-unread-record-is-passed-over", "presence/newer.go", "				return \"\", some[i : i+1], nil\n", "				_ = i\n				continue\n", "presence:NewerProcess"),
    ("the-token-to-a-server-that-another-one-names", F + "follow.go", "[]nats.Option{nats.IgnoreDiscoveredServers()}", "[]nats.Option{}", F),
    ("the-token-of-another-account", F + "follow.go", "if in.Program != f.program {", "if false && in.Program != f.program {", F),
    ("another-machines-ip-address", F + "follow.go", "(ip == nil || !ip.IsLoopback())", "ip == nil", "cmd/envoy-follow"),
    ("a-stop-counts-as-the-end-of-the-newer-one", F + "newer.go", "n.ask(question, maxAge); ctx.Err() == nil {", "n.ask(question, maxAge); true {", F),
    ("an-older-copy-without-mail-asks-no-second-time", F + "newer.go", "	if isNewer, _ := n.runs(ctx, beatsWithin); isNewer {\n		n.runs(ctx, wordCountsFor)\n	}", "	n.runs(ctx, beatsWithin)", F),
    ("a-due-change-waits-for-the-timer", F + "host.go", "		case <-h.isDue:\n", "", F),
    ("news-that-makes-a-change-due-wakes-nobody", F + "host.go", "	if isDue {\n		h.wakes()\n	}", "	_ = isDue", F),
    ("a-change-before-the-whole-list-is-waited-for", F + "topics.go", "	clear(l.open)\n", "", F),
    ("the-end-of-a-sign-in-is-a-failure", "nativeclient/session.go", "if errors.Is(err, nats.ErrAuthExpired) {", "if false {", "nativeclient:TestTheEndOfASignIn"),
    ("the-same-trouble-each-time", F + "follow.go", "now.Sub(f.troubleAt) >= saidAgainAt", "now.Sub(f.troubleAt) >= 0", F),
    ("one-of-two-gaps-counts-for-both", F + "host.go", "left.Add(-1) == 0", "left.Add(-1) >= 0", F),
    ("a-message-for-the-record-is-handled", F + "host.go", "answer(nativeclient.Never)", "answer(nativeclient.Handled)", F),
    ("a-message-given-again-is-put-off", F + "host.go", "m.Message.GivenAt != 0", "false", F),
    ("two-minutes-for-an-answer", F + "handover.go", "answerWithin     = 5 * time.Minute", "answerWithin     = 2 * time.Minute", F),
    ("a-gap-of-an-empty-topic", F + "handover.go", "if i.topic == \"\" {", "if false {", F),
    ("a-topic-stays-refused-though-it-is-followed", F + "topics.go", "			delete(l.not, topic)\n", "			_ = topic\n", F),
    ("the-end-overtakes-the-last-lines", "cmd/envoy-follow/lines.go", "for len(l.queue) > 0 {", "for false {", "cmd/envoy-follow"),
    ("no-gap-for-a-topic-that-comes-onto-the-list", F + "host.go", "if owesGap && n.Gap == nil {", "if false && owesGap {", F),
    ("two-gaps-at-the-first-start", F + "host.go", "if owesGap && n.Gap == nil {", "if owesGap {", F),
    ("a-gap-at-each-restart", F + "topics.go", "return wasKnown && slices.ContainsFunc(l.followed, ", "return (wasKnown || !l.isWhole) && slices.ContainsFunc(l.followed, ", F),
    ("a-gap-for-a-topic-of-another-copy", F + "topics.go", "return slices.Contains(l.wants, topic) && !slices.Contains(before, topic)", "return !slices.Contains(before, topic)", F),
    ("a-gap-with-each-list", F + "topics.go", "return slices.Contains(l.wants, topic) && !slices.Contains(before, topic)", "return slices.Contains(l.wants, topic) && (before != nil || true)", F),
    ("another-topics-message-while-the-list-holds-it", F + "handover.go", "!h.mayPost(ctx, i.isOwn) || i.waitsForTheList() {", "!h.mayPost(ctx, i.isOwn) {", F),
    ("another-topics-message-before-the-list-is-known", F + "topics.go", "return l.isKnown && !isOfNewerList &&", "return !isOfNewerList &&", F),
    ("a-kept-topic-stops-the-program", F + "topics.go", "return !slices.Contains(l.wants, topic) && !l.stays[topic]\n", "return !slices.Contains(l.wants, topic)\n", F),
    ("a-kept-topic-is-not-named", F + "topics.go", "		if l.stays[topic] {\n", "		if false {\n", F),
    ("a-gap-waits-behind-a-message-that-waits-for-the-list", F + "handover.go", "if h.endTry != nil && h.queue[0].waitsForTheList() {", "if false && h.endTry != nil {", F),
    ("a-gap-passes-a-message-on-its-way", F + "handover.go", "if h.endTry != nil && h.queue[0].waitsForTheList() {", "if h.endTry != nil {", F),
    ("a-second-gap-at-the-first-start", F + "topics.go", "l.isKnown && !l.isWhole, l.followed", "l.isKnown, l.followed", F),
    ("no-gap-once-the-whole-list-was-asked-for", F + "topics.go", "		l.isKnown, l.isWhole = true, false\n", "		l.isKnown = true\n", F),
    ("another-topics-message-of-a-newer-list", F + "topics.go", "mail.ListSeq > l.at.ListSeq", "false", F),
    ("waits-for-the-newer-list-without-asking", F + "handover.go", "!h.mayPost(ctx, i.isOwn) || i.waitsForTheList()", "i.waitsForTheList() || !h.mayPost(ctx, i.isOwn)", F),
    ("the-number-of-the-list-is-not-kept", F + "topics.go", "		l.at = n.List.At\n", "", F),
    ("a-start-never-brings-the-gap-again", F + "topics.go", "|| handled.LogSeq < l.at.ListSeq", "", F),
    ("a-start-without-a-handled-message-brings-none", F + "topics.go", "return handled.LogID != l.at.LogID || ", "return handled.LogID == l.at.LogID && ", F),
    ("a-gap-again-at-each-start", F + "topics.go", "return handled.LogID != l.at.LogID || handled.LogSeq < l.at.ListSeq", "return handled.LogID != \"\" || true", F),
    ("envoys-own-gap-does-not-stand-for-ours", F + "host.go", "		h.list.isJudged = true\n", "", F),
    ("ours-beside-the-gap-of-a-whole-list", F + "topics.go", "l.isKnown, l.isWhole, l.isJudged = true, true, true", "l.isKnown, l.isWhole = true, true", F),
    ("the-word-before-the-list-is-forgotten", F + "host.go", "if h.handled != nil && h.list.owesAGapSince(*h.handled) {", "if false && h.handled != nil {", F),
    ("the-library-keeps-the-number-to-itself", "nativeclient/mailloop.go", ", LogID: h.LogID, LogSeq: h.LogSeq}", "}", "nativeclient:TestSessionMail_RC9"),
]
env = dict(os.environ, GOWORK="off")
missed = 0
for name, path, old, new, package in faults:
    if only and name not in only:
        continue
    with open(base + path) as f:
        was = f.read()
    assert was.count(old) == 1, (name, was.count(old))
    with open(base + path, "w") as f:
        f.write(was.replace(old, new))
    try:
        package, _, live = package.partition(":")
        more = ["-tags", "natslive", "-run", live] if live else []
        done = subprocess.run(["go", "test", *more, "-count=1", "-timeout", "180s", "./" + package.rstrip("/")], cwd=base, env=env, capture_output=True, text=True)
        out = done.stdout + done.stderr
        fails = sorted({line.split()[2] for line in out.splitlines() if line.lstrip().startswith("--- FAIL")})
        word = "caught" if done.returncode and (fails or "test timed out" in out) else "DOES NOT BUILD" if "build failed" in out else "TIMEOUT" if "test timed out" in out else "NOT CAUGHT"
        missed += word != "caught"
        print("FAULT", name, word, fails[:3], flush=True)
        if word not in ("caught", "NOT CAUGHT"):
            print(out[:1500])
    finally:
        with open(base + path, "w") as f:
            f.write(was)
print("FAULTS missed:", missed)
sys.exit(missed != 0)
