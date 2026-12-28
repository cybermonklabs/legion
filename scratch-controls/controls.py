#!/usr/bin/env python3
"""Each control takes one part of the rule out and expects the named test to fail with the named message."""
import os, subprocess, sys

A = 'internal/dispatch/api/'
T = 'internal/dispatch/outbox/threadreach/threadreach.go'
CONTROLS = [
    ('approvals-alone', [(A + 'ask_followers.go',
        '\t\t\tcase len(shows) == 0 && follower.SessionID != viewer.Session:\n',
        '\t\t\tcase len(shows) == 0 && follower.SessionID != viewer.Session && approvalAlone(ctx, q, list.ask):\n'),
        (A + 'ask_followers.go', '// findsAskFollower is whether',
         'func approvalAlone(ctx context.Context, q store.Queryer, ask string) bool {\n\tvar kind string\n\t_ = q.QueryRow(ctx, `select kind from asks where id = $1::text::uuid`, ask).Scan(&kind)\n\treturn kind == "approval"\n}\n\n// findsAskFollower is whether')],
     'TestAFollowerThatOnlyItsHiddenEntryMadeIsFoundNowhere/question', 'names the agent to the outsider: true, want false'),
    ('earliest-entry-alone', [(A + 'agent_reasons.go',
        '\t\tfor _, reason := range naming.Reasons {\n\t\t\tif !agentsOwn(reason.By, naming.Agent) || !hides(reason.By) {',
        '\t\tfor _, reason := range naming.Reasons[:min(1, len(naming.Reasons))] {\n\t\t\tif !agentsOwn(reason.By, naming.Agent) || !hides(reason.By) {')],
     'TestAVisibleEntryShowsAFollowerFromItsTimeOn/question', 'names the agent to the outsider: false, want true'),
    ('since-of-the-hidden-entry', [(A + 'ask_followers.go', 'follower.Since, moved = shows[0].At, true', 'moved = true')],
     'TestAVisibleEntryShowsAFollowerFromItsTimeOn/question', 'the visible reply, and earlier'),
    ('remove-without-condition', [(A + 'ask_followers.go', '\tif !follow && !found {', '\tif false && !found {')],
     'TestAFollowerThatOnlyItsHiddenEntryMadeIsFoundNowhere/question', 'changed the follow that its caller does not find'),
    ('add-without-condition', [(A + 'ask_followers.go', 'followed.Added || !found', 'followed.Added')],
     'TestAFollowerThatOnlyItsHiddenEntryMadeIsFoundNowhere/question', 'added by the outsider'),
    ('thread-list-by-id-alone', [(A + 'thread_followers.go', '\tshown, err := shownReasons(ctx, q, namings)\n',
        '\tshown := make([][]agentReason, len(namings))\n\tfor index := range namings {\n\t\tshown[index] = append(namings[index].Reasons, agentReason{How: followers[index].How})\n\t}\n')],
     'TestAFollowerThatOnlyItsHiddenEntryMadeIsFoundNowhere/thread', 'names the agent to the outsider: true, want false'),
    ('thread-event-by-id-alone', [('internal/contracts/dispatch_issue_event.go',
        '"ask.follower_added", "ask.follower_removed", "thread.follower_added", "thread.follower_removed":', '"ask.follower_added", "ask.follower_removed":')],
     'TestFollowerEventsProjectRecordedAttributionWithoutAskLookup/thread.follower_added', 'attribution, identity or readable content changed'),
    ('any-reply-counts', [(A + 'thread_followers.go', '\t\tif !hides(comment.by) && (', '\t\tif true && (')],
     'TestAThreadWriteTellsNothingOfAHiddenReply', "the outsider's writes make the events"),
    ('no-second-step', [(T, 'where near.id is null and f.follows', 'where false')],
     'TestAThreadsFollowIsFoundByWhoMadeIt', 'names the agent as "", want "explicit"'),
    ('copies-by-id-alone', [(A + 'event_visibility.go', '\treturn reader.seesEveryWriter ||', '\treturn true ||')],
     'TestAnEventsFollowerIsFoundByAnyEntryButItsOwnHiddenOnes', 'found=true, want false'),
    ('gate-by-projects-alone', [(A + 'agent_reasons.go', 'viewerHidesRows(ctx) && !viewerFrom(ctx).Open {', 'viewerHidesRows(ctx) && viewerFrom(ctx).All {')],
     'TestOnlyAFullMemberOfEveryProjectSeesEveryWriter', 'a limited member of every project sees every writer: true'),
    ('no-gate', [(A + 'agent_reasons.go', 'return err == nil && !misses, err', 'return err == nil && !misses && !viewerHidesRows(ctx), err')],
     'TestAThreadsFollowIsFoundByWhoMadeIt', "the owner's list names the agent as"),
]

bad = 0
only = set(filter(None, os.environ.get('ONLY', '').split(',')))
for name, edits, test, message in CONTROLS:
    if only and name not in only:
        continue
    kept = {}
    for path, old, new in edits:
        text = open(path).read()
        kept.setdefault(path, text)
        if text.count(old) != 1:
            print('CONTROL', name, 'NOT APPLIED:', text.count(old), 'matches in', path); bad += 1; break
        open(path, 'w').write(text.replace(old, new))
    else:
        pattern = '/'.join('^' + part.replace('.', r'\.') + '$' for part in test.split('/'))
        run = subprocess.run(['go', 'test', '-count=1', '-v', '-timeout', '20m', '-run', pattern, './' + A], capture_output=True, text=True)
        out = run.stdout + run.stderr
        noticed = run.returncode != 0 and message in out and '--- FAIL' in out
        print('CONTROL', name, 'NOTICED' if noticed else 'NOT NOTICED', 'exit', run.returncode)
        if not noticed:
            bad += 1; print('\n'.join(line[:400] for line in out.splitlines() if 'cloned from' not in line)[-3000:])
        else:
            print('   ', next(line.strip()[:300] for line in out.splitlines() if message in line))
        sys.stdout.flush()
    for path, text in kept.items():
        open(path, 'w').write(text)
sys.exit(bad != 0)
