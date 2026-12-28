#!/usr/bin/env python3
"""mk45.py <packages/envoy of a clean checkout> <dest>: writes the 31 controls of Verification v45's
c-order, and a few of the tester's own, as mutated copies with an overlay.json each (paths relative
to the checkout, resolved by the runner). An edit names text that must occur exactly n times."""
import json, os, sys
F, D = sys.argv[1].rstrip('/') + '/', sys.argv[2]
B, O, RP = 'internal/bus/', 'internal/dispatch/outbox/', 'internal/bus/reply_path.go'
WB, LB, BA, PU, LE, PS, BR = B+'window_batch.go', O+'lane_batch.go', O+'batch.go', O+'publisher.go', O+'lease.go', O+'prior_sends.go', O+'batch_read.go'
HO = 'internal/dispatch/duty/hold.go'
VERSION = '\tif !ok || major < 2 || (major == 2 && (minor < 14 || (minor == 14 && patch == 0 && prerelease))) {\n\t\treturn versionRead, ErrServerTakesNoBatch\n\t}\n'
NOVERSION = '\t_, _, _, _, _, _ = major, minor, patch, prerelease, ok, versionRead\n'
READY = 'func (s ReplyPathStatus) Ready() bool {\n'
M = {
 'c01': [(WB, '\t\tgive(w.publishBatch(batchCtx, messages, answers))\n',
   '\t\t_, _, _ = batchCtx, messages, answers\n\t\tout := BatchOutcome{Sent: len(items)}\n\t\tchans := make([]<-chan error, len(items))\n\t\tfor i, item := range items {\n\t\t\tchans[i] = w.PublishAsync(item)\n\t\t}\n\t\tvar first error\n\t\tfor i, ch := range chans {\n\t\t\tif err := <-ch; err == nil && first == nil {\n\t\t\t\tout.Stored = i + 1\n\t\t\t} else if err != nil && first == nil {\n\t\t\t\tfirst = err\n\t\t\t}\n\t\t}\n\t\tif first != nil {\n\t\t\tout.Err = &BatchStopError{Cause: first}\n\t\t}\n\t\tgive(out)\n')],
 'c02': [(WB, 'MaxOutstandingAcks: uint16(len(messages))},\n', 'MaxOutstandingAcks: uint16(len(messages))},\n\t\tjetstreamext.WithFastPublisherContinueOnGap(true),\n')],
 'c03': [(BA, '\t\tif send.batched && errors.Is(err, bus.ErrBatchStopped) {\n\t\t\tc.stopRun()\n\t\t\tissue(c)\n\t\t\treturn\n\t\t}\n',
   '\t\tif send.batched && errors.Is(err, bus.ErrBatchStopped) {\n\t\t\tfor end := c.next; end < len(c.sends) && (end == c.next || c.sends[end].batched); end++ {\n\t\t\t\tc.sends[end].state = lost\n\t\t\t}\n\t\t\tc.next = len(c.sends)\n\t\t\tfinish(c)\n\t\t\treturn\n\t\t}\n')],
 'c04': [(WB, 'Header: windowHeader(StoredMsgID(item))}, nil', 'Header: windowHeader("")}, nil')],
 'c05': [(WB, '\t"sync"\n\t"time"\n', '\t"strings"\n\t"sync"\n\t"time"\n'), (LB, '\t\tdeps.replaceRefused(run[i], err)\n\t\titems[i] = routedEnvelope(run[i])\n\t\tstandIns = append(standIns, i)\n', '\t\titems[i].Payload = "mutant-empty-place"\n'),
         (WB, '\t\tbegan := time.Now()\n\t\toutcome.Sent++\n', '\t\tif strings.Contains(string(msg.Data), "mutant-empty-place") {\n\t\t\tmsg.Subject = "mutant.empty.place"\n\t\t}\n\t\tbegan := time.Now()\n\t\toutcome.Sent++\n')],
 'c06': [(LB, '\trun := laneRun(c, window)\n', '\tif deps.batches != nil {\n\t\tdeps.batches.mu.Lock()\n\t\trefusedOnce := deps.batches.refused\n\t\tdeps.batches.mu.Unlock()\n\t\tif refusedOnce {\n\t\t\treturn false, nil\n\t\t}\n\t}\n\trun := laneRun(c, window)\n')],
 'c07': [(BA, 'issueRun(ctx, deps, sender, c, window)', 'issueRun(ctx, deps, sender, c, window, chains)'),
         (LB, 'sender bus.Sender, c *chain, window int) (bool, <-chan bus.BatchOutcome) {', 'sender bus.Sender, c *chain, window int, chains []*chain) (bool, <-chan bus.BatchOutcome) {'),
         (LB, '\titems := make([]contracts.Envelope, len(run))\n', '\tfor _, other := range chains {\n\t\tif other != c && other.owner == c.owner && other.next < len(other.sends) && other.sends[other.next].dest.forward != nil && !other.sends[other.next].batched {\n\t\t\trun = append(run[:len(run):len(run)], other.sends[other.next])\n\t\t\tbreak\n\t\t}\n\t}\n\titems := make([]contracts.Envelope, len(run))\n'),
         (LB, '\t\titems[i] = routedEnvelope(send)\n', '\t\titems[i] = routedEnvelope(send)\n\t\tif send.dest.forward != nil {\n\t\t\titems[i].Topic = contracts.LegacyAgentSubject(send.dest.forward.holder)\n\t\t}\n')],
 'c08': [(WB, VERSION, NOVERSION)],
 'c09': [(WB, VERSION, NOVERSION), (WB, '\treturn w.batchGateRead, w.batchGateErr\n', '\t_ = w.batchGateErr\n\treturn w.batchGateRead, nil\n')],
 'c10': [(RP, '\tsettings.inboxPrefix = inbox\n', '')],
 'c11': [(RP, '\treturn !refused && s.State != ReplyPending\n', '\t_ = refused\n\treturn s.State != ReplyPending\n')],
 'c12': [(RP, READY, READY + '\tif !s.Up {\n\t\treturn false\n\t}\n')],
 'c13': [(RP, '\trp.observer = &connectionObserver{\n', '\trp.rec.settled = RefusedOutcome{Reason: "mutant 13: starts refused"}\n\trp.observer = &connectionObserver{\n')],
 'c14': [(B+'async.go', '\treturn &window{client: c, deadline: deadline, fence: fence, newFastPublisher: newOrbitFastPublisher}\n', '\tif fence != nil {\n\t\topen := fence()\n\t\tfence = func() bool { return open }\n\t}\n\treturn &window{client: c, deadline: deadline, fence: fence, newFastPublisher: newOrbitFastPublisher}\n')],
 'c15': [(RP, '\t\tif !r.counts(ev) {\n', '\t\tolder := !r.counts(ev)\n\t\tif !r.up || !ev.held {\n'),
         (RP, '\t\tcase r.state == ReplyRefused:\n', '\t\tcase r.state == ReplyRefused && !older:\n')],
 'c16': [(RP, READY, READY + '\treturn s.State != ReplyPending && s.State != ReplyRefused\n}\n\nfunc readyAsDecided(s ReplyPathStatus) bool {\n')],
 'c17': [(B+'window_answers.go', '\tif b.stopped {\n\t\terr = ErrWindowStopped\n\t}\n\tb.giveLocked(s, err)\n', '\tb.giveLocked(s, err)\n'),
         (B+'window_answers.go', '\tfor s := range b.empty {\n\t\tif !s.batched {\n\t\t\tb.giveLocked(s, ErrWindowStopped)\n\t\t}\n\t}\n', '')],
 'c18': [(RP, '\t\tcase r.state == ReplyRefused:\n\t\t\tr.reconnectDue = true\n', '\t\tcase r.state == ReplyRefused:\n\t\t\tr.state, r.settled = ReplyConfirmed, ConfirmedOutcome{}\n'),
         ('cmd/dispatch/outbox_connection_live_test.go', '\t\tt.Fatalf("the reply path\'s fence opened on connection %d', '\t\tt.Errorf("the reply path\'s fence opened on connection %d')],
 'c19': [(RP, '\tev := replyEvent{kind: refusalCalled, conn: nc, life: rp.rec.life, subject: subject, reason: reason}\n', '\tev := replyEvent{kind: refusalCalled, conn: nc, life: rp.rec.life, subject: subject, reason: reason}\n\tif rp.rec.pin != nil && !lifeCurrent(rp.rec.pin.Life()) {\n\t\trp.rec.late = append(rp.rec.late, ev)\n\t}\n'),
         (RP, '\treconnectDue bool\n}\n', '\treconnectDue bool\n\tlate         []replyEvent\n}\n'),
         (RP, '\tcase lifeBegan:\n\t\tif ev.conn == r.conn && !r.up {\n\t\t\tr = r.began()\n\t\t}\n', '\tcase lifeBegan:\n\t\tif ev.conn == r.conn && !r.up {\n\t\t\tr = r.began()\n\t\t\tfor _, held := range r.late {\n\t\t\t\tr = r.refused(held.reason)\n\t\t\t}\n\t\t\tr.late = nil\n\t\t}\n')],
 'c20': [(LE, '\t\tend = o.readPriorSends(ctx)\n', '\t\tend = ""\n')],
 'c20b': [(LE, '\t\tend = o.readPriorSends(ctx)\n', '\t\tif !o.readOnce {\n\t\t\to.readOnce = true\n\t\t\tend = o.readPriorSends(ctx)\n\t\t}\n'),
          (LE, '\tprobeBeforeHold bool\n', '\tprobeBeforeHold bool\n\treadOnce        bool\n')],
 'c21': [(HO, '\ttake   uuid.UUID\n', '\ttake   uuid.UUID\n\tThrough int64\n'),
         (HO, 'and (not $5::boolean or duty_holds.token = excluded.token)`', 'and (not $5::boolean or duty_holds.token = excluded.token)\n\t\treturning (select coalesce(max(id), 0) from events)`'),
         (HO, '\ttag, err := db.Exec(ctx, takeHold, name, holder, opts.Token, opts.TTL.Seconds(), opts.CompareToken, write)\n\tif err != nil {\n', '\tvar through int64\n\terr := db.QueryRow(ctx, takeHold, name, holder, opts.Token, opts.TTL.Seconds(), opts.CompareToken, write).Scan(&through)\n\tif errors.Is(err, pgx.ErrNoRows) {\n\t\treturn nil, nil\n\t}\n\tif err != nil {\n'),
         (HO, '\t\treturn nil, fmt.Errorf("take hold %q: %w", name, err)\n\t}\n\tif tag.RowsAffected() == 0 {\n\t\treturn nil, nil\n\t}\n', '\t\treturn nil, fmt.Errorf("take hold %q: %w", name, err)\n\t}\n'),
         (HO, '\t\ttake:     write,\n', '\t\ttake:     write,\n\t\tThrough:  through,\n'),
         (LE, '\t\tend = o.readPriorSends(ctx)\n', '\t\to.deps.prior.startTurn(hold.Through)\n')],
 'c22': [(LE, '\tdeps.take = hold.TakeID()\n', '\tdeps.take = hold.TakeID()\n\tdeps.prior.startTurn(deps.prior.through)\n')],
 'c23': [(PS, 'ownerTopicSend(send.dest) && send.sent()', 'ownerTopicSend(send.dest) && send.sent() && send.handedOff')],
 'c24': [(BR, 'and expires_at > now()\n\t\t) as mine', 'and expires_at > now()\n\t\t) or true as mine'), (BR, '\t\tif !held {\n', '\t\tif false && !held {\n')],
 'c25': [(PU, "o.state = 'published' and (h.mine or not o.batched) as marked", "o.state = 'published' as marked"), (PU, '\t\t\twhere h.mine or not batched\n', '')],
 'c26': [(PS, '\t\treturn priorSendsUnread\n', '\t\treturn ""\n'),
         (O+'prior_sends_test.go', '\tfake.AwaitArmedAt(t, "the wait before the next take", retryAt)\n\twaitFor(t, "the turn\'s hold released", func() bool {\n', '\tscene.waitForMarks(t, written)\n\twaitFor(t, "the turn\'s hold released", func() bool {\n\t\tif len(written) > 0 {\n\t\t\treturn true\n\t\t}\n')],
 'c27': [(BA, 'send.answer = sender.PublishAsync(routed)', 'send.answer = sender.PublishStoredAsync(routed.Topic, routed, "own-"+routed.Topic+"-"+routed.SourceEventID)')],
 'c28': [(PU, 'and token_write = $21 and', 'and $21::uuid is not null and'), (BR, 'and token_write = $8 and', 'and $8::uuid is not null and'), (BR, 'and token_write = $3)', 'and $3::uuid is not null)')],
 'c29': [('cmd/dispatch/startup_message_bus.go', '\treturn bus.SharedInbox(), 1\n', '\treturn bus.SharedInbox(), laneWindow\n'), (RP, '\tw.sharedInbox = strings.HasPrefix(rp.inbox, nats.InboxPrefix)\n', '\tw.sharedInbox = false\n'),
         ('cmd/dispatch/outbox_machine_id_test.go', '\t\t\tif shared {\n\t\t\t\trequireNoBatchUnderASharedInbox(t, path)\n', '\t\t\tif false && shared {\n\t\t\t\trequireNoBatchUnderASharedInbox(t, path)\n')],
 # the tester's own
 'x05': [(PS, 'ownerTopicSend(send.dest) && send.sent()', 'ownerTopicSend(send.dest)')],
 'x09': [(BA, '\t\t\t\trest.handedOff = busHandedOff(<-rest.answer)\n', '\t\t\t\t<-rest.answer\n')],
 'x11': [(WB, '\t\tif life == original {\n\t\t\tw.closeBatch(publisher, original, wait)\n\t\t} else {\n', '\t\tif life == original {\n\t\t\t_ = wait\n\t\t} else {\n')],
 'x12': [(LE, '\t\tvar changed <-chan struct{}\n\t\tif o.deps.Publisher != nil {\n\t\t\tchanged = o.deps.Publisher.ConnectionChanged()\n\t\t}\n\t\tvar lapse clock.Timer\n', '\t\tvar lapse clock.Timer\n'),
   (LE, '\t\tselect {\n\t\tcase <-ctx.Done():\n\t\tcase <-changed:\n', '\t\tvar changed <-chan struct{}\n\t\tif o.deps.Publisher != nil {\n\t\t\tchanged = o.deps.Publisher.ConnectionChanged()\n\t\t}\n\t\tselect {\n\t\tcase <-ctx.Done():\n\t\tcase <-changed:\n')],
 'x13': [(WB, '\t\tif life == original {\n\t\t\tw.closeBatch(publisher, original, wait)\n\t\t} else {\n', '\t\tif life != nil || original == nil {\n\t\t\tw.closeBatch(publisher, life, wait)\n\t\t} else {\n')],
 'c30': [(RP, '\tif s.EverConfirmed {\n', '\tif _, confirmed := s.Settled.(ConfirmedOutcome); confirmed {\n')],
 'c31': [(RP, '\t_, refused := s.Settled.(RefusedOutcome)\n', '\trefused := s.State == ReplyRefused\n')],
 'x14': [(RP, '\tif after.State == ReplyRefused && before.State != ReplyRefused {\n', '\tif false {\n')],
 'x15': [(RP, '\tif after.State == ReplyRefused && before.State != ReplyRefused {\n', '\tif after.State == ReplyRefused {\n')],
 'z3': [('internal/testnats/proxy.go', 'func (w *Withheld) Release() {\n\tw.proxy.stopWithholding(w)\n', 'func (w *Withheld) Release() {\n\tw.proxy.stopWithholding(w)\n\ttime.Sleep(60 * time.Millisecond)\n')],
 'st1': [(WB, '\tfor i, msg := range messages {\n\t', '\tfor i, msg := range messages {\n\t\tif i == 10 {\n\t\t\ttime.Sleep(30 * time.Millisecond)\n\t\t}\n\t')],
 'st2': [('internal/testnats/proxy.go', 'func (p *Proxy) FreezeServerReplies() {\n', 'func (p *Proxy) FreezeServerReplies() {\n\ttime.Sleep(300 * time.Millisecond)\n')],
 'z1': [('internal/testnats/proxy.go', '\tdefault:\n\t\tclose(w.held)\n\t}\n\tw.ops', '\tdefault:\n\t\tif len(w.ops) == 0 {\n\t\t\ttime.AfterFunc(3*time.Second, func() { close(w.held) })\n\t\t}\n\t}\n\tw.ops'), ('internal/testnats/proxy.go', 'func (w *Withheld) Release() {\n', 'func (w *Withheld) Release() {\n\ttime.Sleep(3 * time.Second)\n')],
 'r1': [('cmd/dispatch/startup_message_bus.go', '\t\tif runner.allows(jobOutboxPublisher) {\n\t\t\toutboxDialed = state.startOutboxDial()', '\t\tif runner.allows(jobNATSStreamPresence) {\n\t\t\toutboxDialed = state.startOutboxDial()')],
 'r2': [(BA, '\tif key, ok := dispatchFormKey(subject); ok {\n\t\treturn key\n\t}\n\tif strings.HasPrefix(subject, dispatchTopicPrefix) {\n\t\treturn ownerTopicKey\n\t}\n\treturn subject\n', '\tif strings.HasPrefix(subject, dispatchTopicPrefix) {\n\t\treturn ownerTopicKey\n\t}\n\tif key, ok := dispatchFormKey(subject); ok {\n\t\treturn key\n\t}\n\treturn subject\n')],
 'y5': [('natsgrant/natsgrant.go', 'Publish: []string{replies, contracts.AgentStreamFramesSubject(sessionID)},\n', 'Publish: []string{replies, contracts.AgentStreamFramesSubject(sessionID), ReplyRoot + ".dispatch.>"},\n')],
 'y1': [(B+'stream.go', '\t\tif ended := pause(ctx, bucketAppliedInterval); ended != nil {\n\t\t\treturn result, fmt.Errorf("%w, and the wait ended before it was sent again', '\t\tif len(name) > 0 {\n\t\t\treturn result, err\n\t\t}\n\t\tif ended := pause(ctx, bucketAppliedInterval); ended != nil {\n\t\t\treturn result, fmt.Errorf("%w, and the wait ended before it was sent again')],
 'y2': [(WB, '\t\tw.batchGateSet = true\n', '\t\tw.batchGateSet = err == nil\n')],
 'y3': [(WB, '\t\treturn w.client.publishAcknowledgementClock.WithTimeout(ctx, publishAcknowledgementTimeout)\n', '\t\treturn w.client.publishAcknowledgementClock.WithTimeout(ctx, 2*publishAcknowledgementTimeout)\n')],
 'y4': [(WB, 'MaxOutstandingAcks: uint16(len(messages))},\n', 'MaxOutstandingAcks: 2},\n')],
 'x10': [(O+'plan_chains.go', '\t\t\tafter = topic.sends[len(topic.sends)-1]\n', '\t\t\tafter = topic.sends[len(topic.sends)-1]\n\t\t\tfor _, earlier := range topic.sends {\n\t\t\t\tif earlier.event == after.event {\n\t\t\t\t\tafter = earlier\n\t\t\t\t\tbreak\n\t\t\t\t}\n\t\t\t}\n')],
 'x06': [(BR, 'and expires_at > now()\n\t\t) as mine', 'and expires_at > clock_timestamp()\n\t\t) as mine')],
 'x07': [('cmd/dispatch/startup_message_bus.go', '\treturn bus.SharedInbox(), 1\n', '\treturn bus.SharedInbox(), laneWindow\n')],
 'x08': [(RP, '\tw.sharedInbox = strings.HasPrefix(rp.inbox, nats.InboxPrefix)\n', '\tw.sharedInbox = false\n')],
 'x01': [(PU, '\t\t\t\t\tdeps.prior.recorded(result.id)\n\t\t\t\t}\n', '\t\t\t\t}\n\t\t\t\tdeps.prior.recorded(result.id)\n')],
 'x02': [(PU, '\t\t\twhere h.mine or not batched\n', '')],
 'x03': [(BR, '\t\tif !held {\n', '\t\tif false && !held {\n')],
 'x04': [(PS, '\tp.through, p.unmarked = through, map[int64]struct{}{}\n', '\tp.through, p.unmarked = max(0, through-1), map[int64]struct{}{}\n')],
 'w1':  [(O+'lane_window_fixture_test.go', '\tbox.deps.LaneWindow = 200\n', '\tbox.deps.LaneWindow = 1\n')],
 's1': [(B+'stream.go', '\tkeeps := name == Stream\n', '\tkeeps := name == Stream && false\n')],
 's2': [(B+'reconnecting.go', '\tif !settings.allowBatched {\n\t\treturn j.UpdateStream(cfg, opts...)\n\t}\n', '\t_ = settings\n')],
 's3': [(B+'stream.go', '\treturn serverDefaultsAnUnsetCap(version), nil\n', '\tif major, minor, _, _, ok := natsversion.Parse(version); !ok || major < 2 || (major == 2 && minor < 14) {\n\t\treturn false, fmt.Errorf("bus: the server %s knows no fast batch", version)\n\t}\n\treturn serverDefaultsAnUnsetCap(version), nil\n')],
}
bad = False
for name, edits in sorted(M.items()):
    if not edits: continue
    files, err = {}, ''
    for path, a, b in edits:
        if a is None: err = 'unwritten'; break
        t = files.get(path) or open(F+path).read()
        if t.count(a) != 1: err = f'{path}: {t.count(a)} of {a[:70]!r}'; break
        files[path] = t.replace(a, b)
    if err: bad = True; print('MISS', name, err); continue
    for path, t in files.items():
        p = f'{D}/{name}/{path}'; os.makedirs(os.path.dirname(p), exist_ok=True); open(p, 'w').write(t)
    json.dump({'files': sorted(files)}, open(f'{D}/{name}/files.json', 'w'))
print('written', len(os.listdir(D)) if os.path.isdir(D) else 0); sys.exit(bad)
