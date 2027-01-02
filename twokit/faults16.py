import os
import signal
import subprocess
import sys

root = sys.argv[1]
only = sys.argv[2:]
base = root + "/packages/envoy/"
F = "cmd/envoy-follow/follow/"
faults = [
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
    ("no-watch-while-no-message-comes", F + "host.go", "			h.newer.watches(ctx)\n", "			_ = ctx\n", F),
    ("a-newer-copys-change-bars-a-topic", F + "topics.go", "if off.Reason != nativeclient.ChangedElsewhere {", "if off.Reason != \"\" {", F),
    ("an-end-is-asked-for-again-and-again", F + "topics.go", "			l.stays[c.Topic] = true\n", "", F),
    ("a-later-change-is-not-waited-for", F + "topics.go", "		l.open[c.ID] = c\n	}\n	var answered", "		_ = c\n	}\n	var answered", F),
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
    ("a-kept-topic-stops-the-program", F + "topics.go", "return !slices.Contains(l.wants, topic) && !l.stays[topic]\n", "return !slices.Contains(l.wants, topic)\n", F),
    ("a-kept-topic-is-not-named", F + "topics.go", "		if l.stays[topic] {\n", "		if false {\n", F),
    ("a-second-gap-at-the-first-start", F + "topics.go", "l.isKnown && !l.isWhole, l.followed", "l.isKnown, l.followed", F),
    ("no-gap-once-the-whole-list-was-asked-for", F + "topics.go", "		l.isKnown, l.isWhole = true, false\n", "		l.isKnown = true\n", F),
    ("the-library-keeps-the-number-to-itself", "nativeclient/mailloop.go", ", LogID: h.LogID, LogSeq: h.LogSeq}", "}", "nativeclient:TestSessionMail_RC9"),
    ("a-gap-of-a-list-is-handed-on", F + "handover.go", "h.mayPost(ctx, i.isOwn), \"\"", "h.mayPost(ctx, i.isOwn || i.isAlone), \"\"", F),
    ("asked-once-for-a-message-and-not-for-each-try", F + "handover.go", "		if !h.isFree(ctx, i, tries == 1) {", "		if tries == 1 && !h.isFree(ctx, i, true) {", F),
    ("no-gap-for-a-topic-that-comes-onto-the-list", F + "host.go", "	if bringsAGap {\n", "	if false {\n", F),
    ("two-gaps-beside-envoys-own", F + "topics.go", "return hasBegun && n.Gap == nil", "return hasBegun", F),
    ("a-gap-at-each-restart", F + "topics.go", "hasBegun := wasKnown && ", "hasBegun := (wasKnown || true) && ", F),
    ("a-gap-for-a-topic-of-another-copy", F + "topics.go", "return slices.Contains(l.wants, topic) && !slices.Contains(before, topic)", "return !slices.Contains(before, topic)", F),
    ("a-gap-with-each-list", F + "topics.go", "return slices.Contains(l.wants, topic) && !slices.Contains(before, topic)", "return slices.Contains(l.wants, topic) && (before != nil || true)", F),
    ("a-message-while-the-list-holds-another-copys-topic", F + "topics.go", "case slices.ContainsFunc(l.followed, l.isOfAnotherCopy):", "case false:", F),
    ("a-message-before-the-list-is-known", F + "topics.go", "case !l.isKnown:", "case false:", F),
    ("a-message-of-a-newer-list", F + "topics.go", "mail.ListSeq > l.at.ListSeq:", "false:", F),
    ("a-message-before-the-gap-that-is-owed", F + "host.go", "if h.list.owesGap || h.list.gaps > 0 {", "if h.list.gaps > 0 {", F),
    ("a-message-before-the-gap-that-is-on-its-way", F + "host.go", "if h.list.owesGap || h.list.gaps > 0 {", "if h.list.owesGap {", F),
    ("the-line-names-the-commands-own-topics-too", F + "topics.go", "return !l.isOfAnotherCopy(topic) })\n		return", "return false })\n		return", F),
    ("a-message-goes-before-the-gap-is-queued", F + "host.go", "		h.handsOnGaps(nativeclient.SessionNews{Missing: []nativeclient.MissingMail{{}}}, func(error) {})\n		h.gapIsQueued()\n", "		h.gapIsQueued()\n		h.handsOnGaps(nativeclient.SessionNews{Missing: []nativeclient.MissingMail{{}}}, func(error) {})\n", F),
    ("a-message-goes-before-its-topics-gap-is-queued", F + "topics.go", "	if hasBegun || n.Gap != nil {\n		l.gapComes()\n	}\n", "	if hasBegun || n.Gap != nil {\n		l.gapComes()\n		l.gaps--\n	}\n", F),
    ("a-topics-gap-and-the-run-befores", F + "host.go", "	if bringsAGap || n.Gap != nil {\n		h.gapIsQueued()\n	} else {", "	if false {\n	} else {", F),
    ("a-gap-waits-behind-a-new-message", F + "handover.go", "(isNew || why != \"\") && h.letsAGapPass()", "why != \"\" && h.letsAGapPass()", F),
    ("a-gap-waits-behind-a-tried-message-that-waits", F + "handover.go", "(isNew || why != \"\") && h.letsAGapPass()", "isNew && h.letsAGapPass()", F),
    ("a-gap-passes-a-message-between-two-tries", F + "handover.go", "(isNew || why != \"\") && h.letsAGapPass()", "h.letsAGapPass()", F),
    ("a-gap-passes-a-gap", F + "handover.go", "|| h.queue[0].isNext || ", "|| ", F),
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
    ("own-message-though-a-newer-one-runs", F + "newer.go", "		return !isNewer\n	}\n", "		return !isNewer || true\n	}\n", F),
    ("without-a-word-envoys-gap-and-other-topics-stand-still", F + "newer.go", "!isNewer && (isFresh || n.isWithout.Load())", "!isNewer && isFresh", F),
    ("envoys-gap-and-other-topics-need-no-word", F + "newer.go", "!isNewer && (isFresh || n.isWithout.Load())", "!isNewer && (isFresh || true)", F),
    ("envoys-gap-and-other-topics-go-beside-a-newer-copy", F + "newer.go", "!isNewer && (isFresh || n.isWithout.Load())", "(isFresh || n.isWithout.Load()) && (isNewer || true)", F),
    ("without-a-word-the-command-never-goes-on", F + "newer.go", "		n.isWithout.Store(true)\n", "", F),
    ("a-word-that-nothing-needs-is-missed", F + "newer.go", "	case !isNeeded:\n", "", F),
    ("the-word-on-the-last-message-does-not-put-the-gap-off", F + "host.go", "		h.waitsWithTheGap(didOwe)\n		h.mu.Unlock()\n	case nativeclient.WordRightsWanted", "		_ = didOwe\n		h.mu.Unlock()\n	case nativeclient.WordRightsWanted", F),
    ("with-a-word-again-the-command-goes-without", F + "newer.go", "		n.isWithout.Store(false)\n", "", F),
    ("the-command-goes-on-at-once-without-a-word", F + "newer.go", "goesOnAfter   = 30 * time.Second", "goesOnAfter   = 5 * time.Second", F),
    ("the-commands-own-gap-needs-a-fresh-word", F + "host.go", "missing == nativeclient.MissingMail{}})", "false})", F),
    ("envoys-gap-goes-out-without-a-word", F + "host.go", "gaps = append(gaps, told{gap: n.Gap})", "gaps = append(gaps, told{gap: n.Gap, isOwn: true})", F),
    ("each-save-puts-the-gap-off", F + "host.go", "	if !didOwe && h.list.owesGap {", "	if h.list.owesGap {", F),
    ("the-library-never-names-another-sign-in", "nativeclient/mailhost.go", "		news.SignedInElsewhere = n.signedInElsewhere\n", "", "nativeclient:^TestSessionMail_.*/and_another_program"),
    ("a-renewal-counts-as-another-sign-in", "nativeclient/follows.go", "f.listID != \"\" && f.listID != id", "f.listID != \"\"", "nativeclient:^TestSessionMail_.*/and_the_service"),
    ("another-sign-in-is-lost-with-the-next-list", "nativeclient/follows.go", "			old.signedInElsewhere = old.signedInElsewhere || n.signedInElsewhere\n", "", "nativeclient:^TestMailCore_FO26_ASignInElsewhere"),
    ("another-sign-in-is-told-with-each-later-list", "nativeclient/follows_recovery.go", "n.signedInElsewhere, f.signedInElsewhere = f.signedInElsewhere, false", "n.signedInElsewhere = f.signedInElsewhere", "nativeclient:^TestMailCore_FO26_ASignInElsewhere"),
    ("waits-for-the-list-without-an-end", F + "host.go", "\tcase min(now.Sub(h.heldSince), now.Sub(h.newer.ranAt())) < goesOnAfter:\n", "\tcase true:\n", F),
    ("waits-for-no-list-at-all", F + "host.go", "\tcase min(now.Sub(h.heldSince), now.Sub(h.newer.ranAt())) < goesOnAfter:\n", "\tcase false:\n", F),
    ("the-time-of-a-newer-copy-is-a-wait-for-the-list", F + "host.go", "\tcase min(now.Sub(h.heldSince), now.Sub(h.newer.ranAt())) < goesOnAfter:\n", "\tcase now.Sub(h.heldSince) < goesOnAfter:\n", F),
    ("the-wait-counts-from-the-last-word-before-the-newer-ones-end", F + "newer.go", "\tif isNewer || !n.since.IsZero() {\n", "\tif isNewer {\n", F),
    ("each-message-waits-for-the-list-anew", F + "host.go", "\t\th.goesOn = true\n", "\t\th.goesOn, h.heldSince = true, time.Time{}\n", F),
    ("says-at-each-message-that-it-goes-on-without-the-list", F + "host.go", "\t\th.goesOn = true\n", "", F),
    ("says-only-once-for-good-that-it-goes-on", F + "host.go", "\t\th.goesOn = false\n", "", F),
    ("goes-on-without-the-list-and-says-nothing", F + "host.go", "\t\th.say(fmt.Sprintf(\"the list of topics has not come right", "\t\t_ = (fmt.Sprintf(\"the list of topics has not come right", F),
    ("the-gap-does-not-wait-for-the-commands-changes", F + "host.go", "\t\th.gapAt = h.clock.Now().Add(askedEvery)\n\t\tif h.gapBy", "\t\tif h.gapBy", F),
    ("each-change-puts-the-gap-off", F + "host.go", "(!now.Before(h.gapAt) || !h.gapBy.IsZero() && !now.Before(h.gapBy))", "!now.Before(h.gapAt)", F),
    ("the-first-changes-limit-counts-for-a-later-gap", F + "host.go", "\t\th.gapAt, h.gapBy = h.clock.Now().Add(askedEvery), time.Time{}\n", "\t\th.gapAt = h.clock.Now().Add(askedEvery)\n", F),
    ("waits-for-the-newer-list-without-asking", F + "handover.go", "\t\tmayPost, why := h.mayPost(ctx, i.isOwn), \"\"\n\t\tif i.held != nil {\n\t\t\twhy = i.held()\n\t\t}\n", "\t\tmayPost, why := true, \"\"\n\t\tif i.held != nil {\n\t\t\twhy = i.held()\n\t\t}\n\t\tif why == \"\" {\n\t\t\tmayPost = h.mayPost(ctx, i.isOwn)\n\t\t}\n", F),
    ("a-right-list-ends-no-wait", F + "host.go", "\tif h.list.lacksFor(h.heldFor) == \"\" {\n", "\tif false {\n", F),
    ("a-wrong-list-begins-the-wait-anew", F + "host.go", "\tif h.list.lacksFor(h.heldFor) == \"\" {\n", "\tif true {\n", F),
    ("any-known-list-ends-the-wait", F + "host.go", "\tif h.list.lacksFor(h.heldFor) == \"\" {\n", "\tif h.list.lacksFor(native.SessionMailCopy{}) == \"\" {\n", F),
    ("forgets-which-message-it-holds", F + "host.go", "\t\th.heldFor = mail\n", "", F),
    ("holds-each-time-from-now", F + "host.go", "\t\tif h.heldSince.IsZero() {\n", "\t\tif true {\n", F),
    ("a-message-of-an-older-list-ends-the-wait", F + "host.go", "\tswitch {\n\tcase why == \"\":\n\tcase min(", "\tswitch {\n\tcase why == \"\":\n\t\th.heldSince = time.Time{}\n\tcase min(", F),
    ("saved-lists-end-no-wait", F + "host.go", "\th.endsTheWaitWithTheList()\n\th.waitsWithTheGap(didOwe)\n", "\th.waitsWithTheGap(didOwe)\n", F),
    ("the-whole-list-ends-no-wait", F + "host.go", "\t\th.endsTheWaitWithTheList()\n\t} else {\n", "\t} else {\n", F),
    ("only-a-new-list-ends-the-wait", F + "host.go", "\th.endsTheWaitWithTheList()\n\th.waitsWithTheGap(didOwe)\n", "\tif n.List != nil {\n\t\th.endsTheWaitWithTheList()\n\t}\n\th.waitsWithTheGap(didOwe)\n", F),
    ("keeps-the-first-message-that-it-holds", F + "host.go", "\t\th.heldFor = mail\n\t\tif h.heldSince.IsZero() {\n\t\t\th.heldSince = now\n", "\t\tif h.heldSince.IsZero() {\n\t\t\th.heldFor, h.heldSince = mail, now\n", F),
]
env = dict(os.environ, GOWORK="off")
missed = 0
signal.signal(signal.SIGTERM, lambda *_: sys.exit(1))
def tests(package):
    package, _, live = package.partition(":")
    more = ["-tags", "natslive", "-run", live] if live else []
    return subprocess.run(["go", "test", *more, "-count=1", "-timeout", "180s", "./" + package.rstrip("/")], cwd=base, env=env, capture_output=True, text=True)
for package in sorted({fault[4] for fault in faults if not only or fault[0] in only}):
    done = tests(package)
    print("BASELINE", package, "passes" if done.returncode == 0 else "FAILS", flush=True)
    if done.returncode:
        sys.exit("without a fault the tests are red, so no fault says anything: " + (done.stdout + done.stderr)[:1500])
for name, path, old, new, package in faults:
    if only and name not in only:
        continue
    with open(base + path) as f:
        was = f.read()
    assert was.count(old) == 1, (name, was.count(old))
    with open(base + path, "w") as f:
        f.write(was.replace(old, new))
    try:
        done = tests(package)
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
