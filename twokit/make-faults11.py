import re
import sys

s = open(sys.argv[1]).read()
start = s.index("faults = [\n") + len("faults = [\n")
end = s.index("\n]\n", start)
lines = s[start:end].split("\n")
name_of = lambda line: re.match(r'\s*\("([^"]+)"', line).group(1)
gone = {
    "a-gap-of-a-list-is-handed-on",
    "asked-once-for-a-message-and-not-for-each-try",
    "no-gap-for-a-topic-that-comes-onto-the-list",
    "two-gaps-at-the-first-start",
    "a-gap-at-each-restart",
    "a-gap-for-a-topic-of-another-copy",
    "a-gap-with-each-list",
    "another-topics-message-while-the-list-holds-it",
    "another-topics-message-before-the-list-is-known",
    "a-gap-waits-behind-a-message-that-waits-for-the-list",
    "a-gap-passes-a-message-on-its-way",
    "another-topics-message-of-a-newer-list",
    "waits-for-the-newer-list-without-asking",
    "the-number-of-the-list-is-not-kept",
    "a-start-never-brings-the-gap-again",
    "a-start-without-a-handled-message-brings-none",
    "a-gap-again-at-each-start",
    "envoys-own-gap-does-not-stand-for-ours",
    "ours-beside-the-gap-of-a-whole-list",
    "the-word-before-the-list-is-forgotten",
    "changes-the-list-without-asking",
    "own-message-though-a-newer-one-runs",
}
names = {name_of(line) for line in lines}
assert gone <= names, gone - names
kept = [line for line in lines if name_of(line) not in gone]
new = r'''
    ("a-gap-of-a-list-is-handed-on", F + "handover.go", "h.mayPost(ctx, i.isOwn), \"\"", "h.mayPost(ctx, i.isOwn || i.isAlone), \"\"", F),
    ("asked-once-for-a-message-and-not-for-each-try", F + "handover.go", "		if !h.isFree(ctx, i, tries == 1) {", "		if tries == 1 && !h.isFree(ctx, i, true) {", F),
    ("no-gap-for-a-topic-that-comes-onto-the-list", F + "host.go", "	if bringsAGap {\n", "	if false {\n", F),
    ("two-gaps-beside-envoys-own", F + "topics.go", "return hasBegun && n.Gap == nil", "return hasBegun", F),
    ("a-gap-at-each-restart", F + "topics.go", "hasBegun := wasKnown && ", "hasBegun := (wasKnown || true) && ", F),
    ("a-gap-for-a-topic-of-another-copy", F + "topics.go", "return slices.Contains(l.wants, topic) && !slices.Contains(before, topic)", "return !slices.Contains(before, topic)", F),
    ("a-gap-with-each-list", F + "topics.go", "return slices.Contains(l.wants, topic) && !slices.Contains(before, topic)", "return slices.Contains(l.wants, topic) && (before != nil || true)", F),
    ("a-message-while-the-list-holds-another-copys-topic", F + "topics.go", "case !goesWithoutWord && slices.ContainsFunc(l.followed, l.isOfAnotherCopy):", "case false:", F),
    ("a-message-before-the-list-is-known", F + "topics.go", "case !l.isKnown:", "case false:", F),
    ("a-message-of-a-newer-list", F + "topics.go", "mail.ListSeq > l.at.ListSeq:", "false:", F),
    ("a-message-before-the-gap-that-is-owed", F + "topics.go", "case l.owesGap || l.gaps > 0:", "case l.gaps > 0:", F),
    ("a-message-before-the-gap-that-is-on-its-way", F + "topics.go", "case l.owesGap || l.gaps > 0:", "case l.owesGap:", F),
    ("the-line-names-the-commands-own-topics-too", F + "topics.go", "return !l.isOfAnotherCopy(topic) })\n		return", "return false })\n		return", F),
    ("a-message-goes-before-the-gap-is-queued", F + "host.go", "		h.handsOnGaps(nativeclient.SessionNews{Missing: []nativeclient.MissingMail{{}}}, func(error) {})\n		h.gapIsQueued()\n", "		h.gapIsQueued()\n		h.handsOnGaps(nativeclient.SessionNews{Missing: []nativeclient.MissingMail{{}}}, func(error) {})\n", F),
    ("a-message-goes-before-its-topics-gap-is-queued", F + "topics.go", "	if hasBegun || n.Gap != nil {\n		l.gapComes()\n	}\n", "	if hasBegun || n.Gap != nil {\n		l.gapComes()\n		l.gaps--\n	}\n", F),
    ("a-topics-gap-and-the-run-befores", F + "host.go", "	if bringsAGap || n.Gap != nil {\n		h.gapIsQueued()\n	} else {", "	if false {\n	} else {", F),
    ("a-gap-waits-behind-a-new-message", F + "handover.go", "(isNew || why != \"\") && h.letsAGapPass()", "why != \"\" && h.letsAGapPass()", F),
    ("a-gap-waits-behind-a-tried-message-that-waits", F + "handover.go", "(isNew || why != \"\") && h.letsAGapPass()", "isNew && h.letsAGapPass()", F),
    ("a-gap-passes-a-message-between-two-tries", F + "handover.go", "(isNew || why != \"\") && h.letsAGapPass()", "h.letsAGapPass()", F),
    ("a-gap-passes-a-gap", F + "handover.go", "|| h.queue[0].isNext || ", "|| ", F),
    ("waits-for-the-newer-list-without-asking", F + "handover.go", "		mayPost, why := h.mayPost(ctx, i.isOwn), \"\"\n		if i.held != nil {\n			why = i.held()\n		}\n", "		mayPost, why := true, \"\"\n		if i.held != nil {\n			why = i.held()\n		}\n		if why == \"\" {\n			mayPost = h.mayPost(ctx, i.isOwn)\n		}\n", F),
    ("a-right-list-waits-for-the-timer", F + "handover.go", "		case <-again.C():\n		case <-h.listIs:\n", "		case <-again.C():\n", F),
    ("an-old-signal-asks-envoy-twice", F + "handover.go", "		select {\n		case <-h.listIs:\n		default:\n		}\n", "", F),
    ("a-saved-list-wakes-no-message", F + "host.go", "	} else {\n		h.out.looksAgain()\n	}\n", "	}\n", F),
    ("a-copy-waits-and-says-nothing", F + "handover.go", "		h.say(\"no message is handed on: \" + why)\n", "", F),
    ("a-short-wait-is-said", F + "handover.go", "waitSaidAfter    = 15 * time.Second", "waitSaidAfter    = 0", F),
    ("the-reason-again-and-again", F + "handover.go", "		w.said = why\n", "", F),
    ("the-number-of-the-list-is-not-kept", F + "topics.go", "if l.at = n.List.At; l.found == nil {", "if l.found == nil {", F),
    ("the-newest-list-and-not-the-one-it-found", F + "topics.go", "if l.at = n.List.At; l.found == nil {", "if l.at = n.List.At; true {", F),
    ("a-start-never-brings-the-gap-again", F + "topics.go", "|| l.handled.LogSeq < l.found.ListSeq", "", F),
    ("a-start-without-a-handled-message-brings-none", F + "topics.go", "l.owesGap = l.handled.LogID != l.found.LogID || ", "l.owesGap = l.handled.LogSeq != 0 && ", F),
    ("a-gap-again-at-each-start", F + "topics.go", "l.handled.LogSeq < l.found.ListSeq", "true", F),
    ("envoys-own-gap-does-not-stand-for-ours", F + "host.go", "		h.mu.Lock()\n		h.list.gapComes()\n		h.mu.Unlock()\n		defer h.gapIsQueued()\n", "", F),
    ("envoys-gap-on-its-way-and-ours", F + "host.go", "		h.list.gapComes()\n		h.mu.Unlock()\n		defer", "		h.list.gaps++\n		h.mu.Unlock()\n		defer", F),
    ("a-topics-gap-on-its-way-and-once-more", F + "topics.go", "	l.owesNone()\n	l.gaps++\n", "	l.gaps++\n", F),
    ("ours-beside-the-gap-of-a-whole-list", F + "topics.go", "	l.isKnown, l.isWhole = true, true\n	l.owesNone()\n", "	l.isKnown, l.isWhole = true, true\n", F),
    ("any-open-change-stops-the-others", F + "topics.go", "	if !l.isKnown || l.isWhole {\n		return nil, nil\n", "	if !l.isKnown || l.isWhole || len(l.open) > 0 {\n		return nil, nil\n", F),
    ("a-follow-that-is-open-is-sent-again", F + "topics.go", "l.not[topic] == \"\" && !isOpen[topic] {", "l.not[topic] == \"\" {", F),
    ("an-end-that-is-open-is-sent-again", F + "topics.go", "l.isOfAnotherCopy(topic) && !isOpen[topic] {", "l.isOfAnotherCopy(topic) {", F),
    ("the-gap-of-the-run-before-is-brought-again-and-again", F + "host.go", "	if isDue {\n		h.list.gapComes()\n	}\n", "	if isDue {\n		h.list.gaps++\n	}\n", F),
    ("a-queued-gap-settles-one-that-is-still-on-its-way", F + "host.go", "	h.list.gaps--\n", "	h.list.gaps = 0\n", F),
    ("the-word-before-the-list-is-forgotten", F + "topics.go", "	l.judgesTheRunBefore()\n	return hasBegun", "	return hasBegun", F),
    ("the-word-after-the-list-is-forgotten", F + "host.go", "		h.list.judgesTheRunBefore()\n", "", F),
    ("the-library-says-nothing-where-nothing-was-handled", "nativeclient/mailcore.go", "cmp.Or(a.Result.HostHandled, &native.SessionHandled{LogID: a.Result.LogID})", "cmp.Or(a.Result.HostHandled)", "nativeclient:TestSessionMail_RC8"),
    ("a-whole-list-on-its-way-brings-other-changes", F + "topics.go", "	if !l.isKnown || l.isWhole {\n		return nil, nil\n", "	if !l.isKnown {\n		return nil, nil\n", F),
    ("no-gap-after-another-copys-sign-in", F + "topics.go", "	if wasKnown && n.SignedInElsewhere {", "	if false {", F),
    ("a-copy-goes-on-while-it-hears-that-a-newer-one-runs", F + "host.go", "isAbsent := h.newer.isAbsent(ctx); isAbsent || h.newer.isWithout.Load() {", "isAbsent := h.newer.isAbsent(ctx); isAbsent || true {", F),
    ("without-a-word-no-gap-comes", F + "host.go", "isAbsent := h.newer.isAbsent(ctx); isAbsent || h.newer.isWithout.Load() {", "isAbsent := h.newer.isAbsent(ctx); isAbsent {", F),
    ("without-a-word-the-list-is-changed", F + "host.go", "			if isAbsent {\n				h.changesTheList()\n			}\n", "			h.changesTheList()\n", F),
    ("changes-the-list-without-asking", F + "host.go", "			if isAbsent {\n				h.changesTheList()\n			}\n", "			h.changesTheList()\n", F),
    ("without-a-word-another-copys-topic-holds-all", F + "topics.go", "case !goesWithoutWord && slices", "case slices", F),
    ("own-message-though-a-newer-one-runs", F + "newer.go", "		return !isNewer\n	}\n", "		return !isNewer || true\n	}\n", F),
    ("without-a-word-envoys-gap-and-other-topics-stand-still", F + "newer.go", "!isNewer && (isFresh || n.isWithout.Load())", "!isNewer && isFresh", F),
    ("envoys-gap-and-other-topics-need-no-word", F + "newer.go", "!isNewer && (isFresh || n.isWithout.Load())", "!isNewer", F),
    ("envoys-gap-and-other-topics-go-beside-a-newer-copy", F + "newer.go", "!isNewer && (isFresh || n.isWithout.Load())", "isFresh || n.isWithout.Load()", F),
    ("without-a-word-the-command-never-goes-on", F + "newer.go", "		n.isWithout.Store(true)\n", "", F),
    ("a-word-that-nothing-needs-is-missed", F + "newer.go", "	case !isNeeded:\n", "", F),
    ("the-word-on-the-last-message-does-not-put-the-gap-off", F + "host.go", "		h.waitsWithTheGap(didOwe)\n		h.mu.Unlock()\n	case nativeclient.WordRightsWanted", "		_ = didOwe\n		h.mu.Unlock()\n	case nativeclient.WordRightsWanted", F),
    ("with-a-word-again-the-command-goes-without", F + "newer.go", "		n.isWithout.Store(false)\n", "", F),
    ("the-command-goes-on-at-once-without-a-word", F + "newer.go", "goesOnAfter   = 30 * time.Second", "goesOnAfter   = 5 * time.Second", F),
    ("the-commands-own-gap-needs-a-fresh-word", F + "host.go", "missing == nativeclient.MissingMail{}})", "false})", F),
    ("envoys-gap-goes-out-without-a-word", F + "host.go", "gaps = append(gaps, told{gap: n.Gap})", "gaps = append(gaps, told{gap: n.Gap, isOwn: true})", F),
    ("each-save-puts-the-gap-off", F + "host.go", "	if !didOwe && h.list.owesGap {", "	if h.list.owesGap {", F),
    ("the-gap-does-not-wait-for-the-commands-changes", F + "host.go", "	if len(changes) > 0 {\n		h.gapAt = h.clock.Now().Add(askedEvery)\n	}\n", "", F),
    ("the-library-never-names-another-sign-in", "nativeclient/mailhost.go", "		news.SignedInElsewhere = n.signedInElsewhere\n", "", "nativeclient:^TestSessionMail_.*/and_another_program"),
    ("a-renewal-counts-as-another-sign-in", "nativeclient/follows.go", "f.listID != \"\" && f.listID != id", "f.listID != \"\"", "nativeclient:^TestSessionMail_.*/and_the_service"),
    ("another-sign-in-is-lost-with-the-next-list", "nativeclient/follows.go", "			old.signedInElsewhere = old.signedInElsewhere || n.signedInElsewhere\n", "", "nativeclient:^TestMailCore_FO26_ASignInElsewhere"),
'''.strip("\n").split("\n")
faults = kept + new
assert len({name_of(line) for line in faults}) == len(faults)
loop = "for name, path, old, new, package in faults:\n"
rest = s[end:]
assert rest.count(loop) == 1
rest = rest.replace(loop, """signal.signal(signal.SIGTERM, lambda *_: sys.exit(1))
def tests(package):
    package, _, live = package.partition(":")
    more = ["-tags", "natslive", "-run", live] if live else []
    return subprocess.run(["go", "test", *more, "-count=1", "-timeout", "180s", "./" + package.rstrip("/")], cwd=base, env=env, capture_output=True, text=True)
for package in sorted({fault[4] for fault in faults if not only or fault[0] in only}):
    done = tests(package)
    print("BASELINE", package, "passes" if done.returncode == 0 else "FAILS", flush=True)
    if done.returncode:
        sys.exit("without a fault the tests are red, so no fault says anything: " + (done.stdout + done.stderr)[:1500])
""" + loop)
own = rest[rest.index("        package, _, live = package.partition"):rest.index("        out = done.stdout")] if "        package, _, live = package.partition" in rest else None
assert own
rest = rest.replace(own, "        done = tests(package)\n")
head = s[:start]
head = head.replace("import os\n", "import os\nimport signal\n", 1)
assert "import signal" in head
open(sys.argv[2], "w").write(head + "\n".join(faults) + rest)
root = sys.argv[3] + "/packages/envoy/"
space = {"sys": None, "os": None, "subprocess": None}
F = "cmd/envoy-follow/follow/"
bad = 0
for fault in eval("[\n" + "\n".join(faults) + "\n]", {"F": F}):
    n = open(root + fault[1]).read().count(fault[2])
    if n != 1:
        bad += 1
        print(fault[0], n)
print(len(faults), "faults,", bad, "do not fit")
