#!/usr/bin/env python3
"""mk-mutants.py <dest>: writes each mutant below as mutated copies of the head's files in
$T/fullclone, with <dest>/<name>/overlay.json for `go test -overlay`. Each edit names exact text
that must occur once at the head; a miss is reported and that mutant is skipped."""
import json, os, sys

F = '/legion/scratch/tmp/infra9586-tester/fullclone/packages/envoy/'
RP = 'internal/bus/reply_path.go'
NATS = 'internal/bus/nats.go'

MUTANTS = {
    # c-order's 24th: the outbox's connection keeps an inbox under _INBOX.
    'm24': [(RP, '\tsettings.inboxPrefix = inbox\n', '')],
    # 27th: Dispatch ignores a refused subscription (the gating probes answer ready).
    'm27': [(RP, '\tcase RefusedOutcome:\n\t\treturn false\n', '\tcase RefusedOutcome:\n\t\treturn true\n')],
    # 27b: the fence ignores the subscription's state: the outbox sends while the inbox is refused.
    'm27b': [(RP, 'if r := rp.rec; r.up && r.state == ReplyConfirmed && r.pin != nil && lifeCurrent(r.pin.Life()) {', 'if r := rp.rec; r.up && r.pin != nil && lifeCurrent(r.pin.Life()) {')],
    # 27c: the probes' function reads a refused outcome as ready.
    'm27c': [('cmd/dispatch/startup_healthz.go', '\treturn status.Ready(), body\n',
              '\tif _, refused := status.Settled.(bus.RefusedOutcome); refused {\n\t\treturn true, body\n\t}\n\treturn status.Ready(), body\n')],
    # 27h: /healthz's ok leaves the outbox out.
    'm27h': [('cmd/dispatch/startup_healthz.go', 'ok := databaseOK && outboxReady', 'ok := databaseOK && (outboxReady || !outboxReady)')],
    # 28th: the gating probes follow the outbox's connection.
    'm28': [(RP, 'func (s ReplyPathStatus) Ready() bool {\n', 'func (s ReplyPathStatus) Ready() bool {\n\tif !s.Up {\n\t\treturn false\n\t}\n')],
    # 29th: the reply path starts refused.
    'm29': [(RP, '\trp.observer = &connectionObserver{\n', '\trp.rec.settled = RefusedOutcome{Reason: "mutant 29: starts refused"}\n\trp.observer = &connectionObserver{\n')],
    # 30th: the fence is asked once per window (one per scan), not before each send.
    'm30': [('internal/bus/async.go', '\treturn &window{client: c, deadline: deadline, fence: fence, newFastPublisher: newOrbitFastPublisher}\n',
             '\tif fence != nil {\n\t\topen := fence()\n\t\tfence = func() bool { return open }\n\t}\n\treturn &window{client: c, deadline: deadline, fence: fence, newFastPublisher: newOrbitFastPublisher}\n')],
    # 31st: a confirmation replaces a newer refusal, of an earlier life or the same one.
    'm31': [(RP, 'return r.up && ev.held && ev.life == r.life && ev.seq >= r.barrier', 'return r.up && ev.held')],
    # 32nd: the probes read the current life's state, not the last settled outcome.
    'm32': [(RP, 'func (s ReplyPathStatus) Ready() bool {\n', 'func (s ReplyPathStatus) Ready() bool {\n\treturn s.State != ReplyPending && s.State != ReplyRefused\n}\n\nfunc readyAsDecided(s ReplyPathStatus) bool {\n')],
    # 34th: a confirmation in the same life after a refusal permits sends, with no new connection.
    'm34': [(RP, '\t\tcase r.state == ReplyRefused:\n\t\t\tr.reconnectDue = true\n', '\t\tcase r.state == ReplyRefused:\n\t\t\tr.state, r.settled = ReplyConfirmed, ConfirmedOutcome{}\n')],
    # 35th: a refusal counts in the life the connection reports when the callback is handled.
    'm35': [(RP, '\tev := replyEvent{kind: refusalCalled, conn: nc, life: rp.rec.life, reason: reason}\n',
             '\tlife := rp.rec.life\n\tif rp.rec.pin != nil && !lifeCurrent(rp.rec.pin.Life()) {\n\t\tlife++\n\t}\n\tev := replyEvent{kind: refusalCalled, conn: nc, life: life, reason: reason}\n')],
    # step 1's flush-before-callback mutant: a flush that returned settles admitted, the probe's record unread.
    'mflushcb': [(RP, '\tswitch {\n\tcase errors.Is(read, nats.ErrPermissionViolation):\n', '\tswitch {\n\tcase flushed == nil:\n\t\treturn probeAdmitted, ""\n\tcase errors.Is(read, nats.ErrPermissionViolation):\n')],
    # step 1's flush-error mutant: a flush error confirms.
    'mflusherr': [(RP, '\tcase flushed != nil:\n\t\treturn probeUnsettled, ""\n', '\tcase flushed != nil:\n\t\treturn probeAdmitted, ""\n')],
    # connected_flag's observer mutants.
    'mobsdial': [(NATS, 'c.observer.installed(nc, report.up)', 'c.observer.installed(nc, dialedUp)')],
    'mobsbegan': [(NATS, '\tif c.installedConn != nc {\n\t\treturn\n\t}\n\tif c.observer != nil {\n\t\tif connected {\n\t\t\tc.observer.began(nc)\n\t\t} else {\n\t\t\tc.observer.ended(nc)\n\t\t}\n\t}\n',
                   '\tif c.observer != nil {\n\t\tif connected {\n\t\t\tc.observer.began(nc)\n\t\t} else {\n\t\t\tc.observer.ended(nc)\n\t\t}\n\t}\n\tif c.installedConn != nc {\n\t\treturn\n\t}\n')],
    # the redial mutant: PermissionErrOnSubscribe on the first dial only.
    'mredial': [(NATS, '\tif o.permissionErrOnSubscribe {\n', '\tif o.permissionErrOnSubscribe && !permissionErrFirstDialOnly.Swap(true) {\n'),
                (NATS, '\nconst maxSubjectBytes = ', '\nvar permissionErrFirstDialOnly atomic.Bool\n\nconst maxSubjectBytes = ')],
    # c-order's 1st: the lane sends its window as plain asynchronous publishes, with no batch.
    'm01': [('internal/bus/window_batch.go', '\t\tgive(w.publishBatch(batchCtx, messages, answers))\n',
             '\t\t_, _ = messages, answers\n\t\tout := BatchOutcome{Sent: len(items)}\n\t\tchans := make([]<-chan error, len(items))\n'
             '\t\tfor i, item := range items {\n\t\t\tid := item.MsgID\n\t\t\tif id == "" {\n\t\t\t\tid = StoredMsgID(item.Item)\n\t\t\t}\n'
             '\t\t\tchans[i] = w.PublishStoredAsync(item.Item.Topic, item.Item, id)\n\t\t}\n\t\tvar first error\n'
             '\t\tfor i, ch := range chans {\n\t\t\tif err := <-ch; err == nil && first == nil {\n\t\t\t\tout.Stored = i + 1\n\t\t\t} else if err != nil && first == nil {\n\t\t\t\tfirst = err\n\t\t\t}\n\t\t}\n'
             '\t\tif first != nil {\n\t\t\tout.Err = &BatchStopError{Cause: first}\n\t\t}\n\t\tgive(out)\n')],
    # 3rd: the lane does not send the rest of a stopped window again in the same pass.
    'm03': [('internal/dispatch/outbox/batch.go', '\t\tif send.batched && errors.Is(err, bus.ErrBatchStopped) {\n\t\t\tc.stopRun()\n\t\t\tissue(c)\n\t\t\treturn\n\t\t}\n',
             '\t\tif send.batched && errors.Is(err, bus.ErrBatchStopped) {\n\t\t\tfor end := c.next; end < len(c.sends) && (end == c.next || c.sends[end].batched); end++ {\n'
             '\t\t\t\tc.sends[end].state = lost\n\t\t\t}\n\t\t\tc.next = len(c.sends)\n\t\t\tfinish(c)\n\t\t\treturn\n\t\t}\n')],
    # 7th: the run takes another chain's role forward of the same owner into the topic batch.
    'm07': [('internal/dispatch/outbox/batch.go', 'issueRun(ctx, deps, sender, c, window)', 'issueRun(ctx, deps, sender, c, window, chains)'),
            ('internal/dispatch/outbox/lane_batch.go', 'func issueRun(ctx context.Context, deps Deps, sender bus.Sender, c *chain, window int) (bool, <-chan bus.BatchOutcome) {',
             'func issueRun(ctx context.Context, deps Deps, sender bus.Sender, c *chain, window int, chains []*chain) (bool, <-chan bus.BatchOutcome) {'),
            ('internal/dispatch/outbox/lane_batch.go', '\tif len(run) < minLaneBatch {\n\t\treturn false, nil\n\t}\n\titems := make([]bus.BatchItem, len(run))\n',
             '\tif len(run) < minLaneBatch {\n\t\treturn false, nil\n\t}\n\tfor _, other := range chains {\n'
             '\t\tif other != c && other.owner == c.owner && other.next < len(other.sends) && other.sends[other.next].dest.forward != nil && !other.sends[other.next].batched {\n'
             '\t\t\trun = append([]*chainSend{other.sends[other.next]}, run...)\n\t\t\tbreak\n\t\t}\n\t}\n\titems := make([]bus.BatchItem, len(run))\n')],
    # 8th: the bus sends batches with no gate on the server's version.
    'm08': [('internal/bus/window_batch.go', '\tif !ok || major < 2 || (major == 2 && (minor < 14 || (minor == 14 && patch == 0 && prerelease))) {\n\t\treturn versionRead, ErrServerTakesNoBatch\n\t}\n',
             '\t_, _, _, _, _ = major, minor, patch, prerelease, ok\n')],
    # 9th: neither gate: no version gate and no allow_batched gate.
    'm09': [('internal/bus/window_batch.go', '\tif !ok || major < 2 || (major == 2 && (minor < 14 || (minor == 14 && patch == 0 && prerelease))) {\n\t\treturn versionRead, ErrServerTakesNoBatch\n\t}\n',
             '\t_, _, _, _, _ = major, minor, patch, prerelease, ok\n'),
            ('internal/bus/window_batch.go', '\treturn w.batchGateRead, w.batchGateErr\n', '\t_ = w.batchGateErr\n\treturn w.batchGateRead, nil\n')],
    # 33rd: a send answered after the pass stopped settles by that answer (the window's book keeps
    # its slots open after the stop's mark, and the stop reads each window send by waiting).
    'm33': [('internal/bus/window_answers.go', '\tb.mu.Lock()\n\tdefer b.mu.Unlock()\n\tif b.stopped {\n\t\terr = ErrWindowStopped\n\t}\n\tb.giveLocked(s, err)\n', '\tb.mu.Lock()\n\tdefer b.mu.Unlock()\n\tb.giveLocked(s, err)\n'),
            ('internal/bus/window_answers.go', '\tfor s := range b.empty {\n\t\tif !s.batched {\n\t\t\tb.giveLocked(s, ErrWindowStopped)\n\t\t}\n\t}\n', '')],
    # b5b's replacement: the batch gives covered items their nil only with its outcome.
    'mb5b': [('internal/bus/window_batch.go', '\tcover := func() {\n\t\tif stored := min(outcome.Stored, len(answers)); stored > covered {\n\t\t\tw.answers.cover(answers[covered:stored])\n\t\t\tcovered = stored\n\t\t}\n\t}\n',
              '\tcover := func() { _ = covered }\n')],
}


def main():
    dest = sys.argv[1]
    only = set(sys.argv[2:])
    for name, edits in MUTANTS.items():
        if only and name not in only:
            continue
        files, ok = {}, True
        for path, old, new in edits:
            text = files.get(path)
            if text is None:
                text = open(F + path).read()
            n = text.count(old)
            if n != 1:
                print(f'{name}: {path}: the text to mutate occurs {n} times: {old[:60]!r}')
                ok = False
                break
            files[path] = text.replace(old, new)
        if not ok:
            continue
        out = os.path.join(dest, name)
        replace = {}
        for path, text in files.items():
            target = os.path.join(out, 'tree', path)
            os.makedirs(os.path.dirname(target), exist_ok=True)
            open(target, 'w').write(text)
            replace[F + path] = target
        json.dump({'Replace': replace}, open(os.path.join(out, 'overlay.json'), 'w'))
        print(f'{name}: written ({", ".join(files)})')


main()
