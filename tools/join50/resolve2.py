"""resolve2.py: after resolve.py; the own-only calls, the shared row's credit, the measuring test. Reads join50/tree, writes join50/out."""
import pathlib
exec(open('join50/resolve.py').read().split("for n in ('closed_issue")[0])
T=pathlib.Path('join50/src')
def edit(name,*pairs,src=None):
    s=(src or O/(name+'.go')).read_text()
    (O/(name+'.go')).write_text(sub(s,*pairs))
edit('websocket',('		if class.roomCredit != nil && wroteTextOrBlock(logged.Update) {\n','		if class.roomCredit != nil && (wroteTextOrBlock(logged.Update) || sharesRow && wrote) {\n'))
edit('guarded_markers_test',
 ('room, f.update, message.record)','room, BrowserUpdate{Update: f.update, message: message.record})'),
 ('room, mergedEdits(t, f.update, land), nil)','room, BrowserUpdate{Update: mergedEdits(t, f.update, land)})'))
edit('guarded_message_size_test',
 ('p.AppendGuardedUpdate(context.Background(), room, update, message.record)','p.AppendGuardedUpdate(context.Background(), room, BrowserUpdate{Update: update, message: message.record})'),
 ('room, f.update, message.record)','room, BrowserUpdate{Update: f.update, message: message.record})'),
 ('p.AppendParkedUpdate(ctx, room, f.update)','p.AppendParkedUpdate(ctx, room, BrowserUpdate{Update: f.update})'),
 ('p.AppendGuardedUpdate(ctx, room, message, arrivedMessage(ranges, nil, nil).record)','p.AppendGuardedUpdate(ctx, room, BrowserUpdate{Update: message, message: arrivedMessage(ranges, nil, nil).record})'),
 ('p.AppendGuardedUpdate(ctx, room, f.update, message)','p.AppendGuardedUpdate(ctx, room, BrowserUpdate{Update: f.update, message: message})'),src=T/'guarded_message_size_test.go')
edit('page_update_size_transition_test',
 ('p.AppendGuardedUpdate(ctx, room, next, arrivedMessage(ranges, nil, &messageSize{}).record)','p.AppendGuardedUpdate(ctx, room, BrowserUpdate{Update: next, message: arrivedMessage(ranges, nil, &messageSize{}).record})'),src=T/'page_update_size_transition_test.go')
put('two_process_measure_test',solve('two_process_measure_test',
 lambda a,b:a+b,
 lambda a,b:'''			parks := slices.Contains([]string{awaited, awaitedID, replacedID, resentID, awaitedBold, awaitedRemoval}, c.pageRetypes)
			waits := parks || c.pageRetypes == idAndAwaited
			ontoCopy := c.order == ontoOpenCopy || c.order == ontoStoredCopy
'''),
 ("""		awaitedRemoval = "the agent's words taken out"
""","""		awaitedRemoval = "the agent's words taken out"
		twoIDs         = "the plan's id and the id of the agent's heading"
		writerLeft     = "the page's process stores the edit before it takes in the agent's, and the edit's writer leaves between the two"
"""),
 ("""		{name: "a text is typed again and the page sets a heading's id in one update", order: behind,""","""		{name: "the page sets a heading's id in one update with a text that waits for the agent's", order: writerLeft, agentReplaces: "Second.", pageRetypes: idAndAwaited, changed: true, version: true, named: true},
		{name: "the page sets a heading's id in one update with one that waits for the agent's heading", order: behind, pageRetypes: twoIDs, changed: true},
		{name: "a text is typed again and the page sets a heading's id in one update", order: behind,"""),
 ("			waits := parks || c.pageRetypes == idAndAwaited\n","			waits := parks || c.pageRetypes == idAndAwaited || c.pageRetypes == twoIDs\n"),
 ("			if slices.Contains([]string{awaitedID, replacedID, resentID}, c.pageRetypes) {\n","			if slices.Contains([]string{awaitedID, twoIDs, replacedID, resentID}, c.pageRetypes) {\n"),
 ("""			case idAndAwaited:
				id := transactedEdit(t, room, setHeadingID("plan"))
				text := transactedEdit(t, agent.srv.GetDoc(document), replaceRun(agentsText, strings.TrimSuffix(agentsText, ".")+", bob."))
				merged, err := crdt.MergeUpdatesV1(id, text)
""","""			case idAndAwaited, twoIDs:
				id := transactedEdit(t, room, setHeadingID("plan"))
				edit := replaceRun(agentsText, strings.TrimSuffix(agentsText, ".")+", bob.")
				if c.pageRetypes == twoIDs {
					edit = setLastHeadingID("agents-plan")
				}
				merged, err := crdt.MergeUpdatesV1(id, transactedEdit(t, agent.srv.GetDoc(document), edit))
"""),
 ("""			case behind:
				if !waits {
					agentWrites()
				}
				pageTypes()
				pageStores()
				pageTakesIn()
""","""			case behind, writerLeft:
				if !waits {
					agentWrites()
				}
				pageTypes()
				pageStores()
				if c.order == writerLeft {
					page.addConnection(document, 2, carol)
					page.removeConnection(document, 1)
				}
				pageTakesIn()
"""))
print(sorted(p.name for p in O.iterdir()),len(list(O.iterdir())))
