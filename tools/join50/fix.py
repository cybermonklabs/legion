"""fix.py: the row that names nobody once its waiting text was refused; join50/out -> join50/fix."""
import pathlib
I,O=pathlib.Path('join50/out'),pathlib.Path('join50/fix')
def e(n,*pairs):
    s=(I/n).read_text()
    for a,b in pairs:
        assert s.count(a)==1,(n,s.count(a),a[:90]); s=s.replace(a,b)
    (O/n).write_text(s)
e('roomstate.go',('	unmeasuredCredit *UpdateCredit\n','	unmeasuredCredit *UpdateCredit\n	guardedCredit    *UpdateCredit\n'))
e('room_appends.go',('	unmeasuredCredit *UpdateCredit\n','	unmeasuredCredit *UpdateCredit\n	guardedCredit    *UpdateCredit\n'))
e('flush.go',('			unmeasuredCredit: class.unmeasuredCredit,\n','			unmeasuredCredit: class.unmeasuredCredit,\n			guardedCredit:    class.guardedCredit,\n'))
e('guarded_markers.go',('			update.guarded = withoutRanges(update.guarded, update.refused)\n','''			update.guarded = withoutRanges(update.guarded, update.refused)
			if len(update.guarded) == 0 && update.Credit == update.guardedCredit {
				update.Credit = nil
			}
'''))
e('websocket.go',('''		if class.roomCredit != nil && (wroteTextOrBlock(logged.Update) || sharesRow && wrote) {
			class.unmeasuredCredit = class.roomCredit
		}
''','''		switch {
		case class.roomCredit == nil:
		case wroteTextOrBlock(logged.Update):
			class.unmeasuredCredit = class.roomCredit
		case sharesRow && wrote:
			class.unmeasuredCredit = s.unchangedCredit(room, logged.Origin, &instance.hold)
			if len(logged.Parked) == 0 {
				class.guardedCredit = class.unmeasuredCredit
			}
		}
'''))
row='		{name: "the page sets a heading\'s id in one update with one that waits for the agent\'s heading", order: behind,'
e('two_process_measure_test.go',
 ('	"encoding/json"\n','	"encoding/json"\n	"errors"\n'),
 ('		resentID       = "another id','''		refusedFirst   = "the page's process stores the edit before it takes in the agent's, after another process refused the text that waits"
		idAndReplaced  = "the plan's id and another text in place of the agent's"
		resentID       = "another id'''),
 (row,'''		{name: "the page sets a heading's id in one update with a text that waits for the agent's", order: refusedFirst, agentReplaces: "Second.", pageRetypes: idAndAwaited, changed: true},
		{name: "the page sets a heading's id in one update with a text that waits in place of the agent's", order: refusedFirst, agentReplaces: "Second.", pageRetypes: idAndReplaced, changed: true, version: true, named: true},
'''+row),
 ('waits := parks || c.pageRetypes == idAndAwaited || c.pageRetypes == twoIDs\n','waits := parks || slices.Contains([]string{idAndAwaited, idAndReplaced, twoIDs}, c.pageRetypes)\n'),
 ('			var update []byte\n			var stored int64\n','			var update, awaits []byte\n			var stored int64\n'),
 ('			case idAndAwaited, twoIDs:\n','			case idAndAwaited, idAndReplaced, twoIDs:\n'),
 ('''				if c.pageRetypes == twoIDs {
					edit = setLastHeadingID("agents-plan")
				}
				merged, err := crdt.MergeUpdatesV1(id, transactedEdit(t, agent.srv.GetDoc(document), edit))
''','''				switch c.pageRetypes {
				case idAndReplaced:
					edit = replaceRun(agentsText, "Second, bob.")
				case twoIDs:
					edit = setLastHeadingID("agents-plan")
				}
				awaits = transactedEdit(t, agent.srv.GetDoc(document), edit)
				merged, err := crdt.MergeUpdatesV1(id, awaits)
'''),
 ('''			case behind, writerLeft:
				if !waits {
					agentWrites()
				}
				pageTypes()
				pageStores()
				if c.order == writerLeft {
''','''			case behind, writerLeft, refusedFirst:
				if !waits {
					agentWrites()
				}
				pageTypes()
				if c.order == refusedFirst {
					ranges, err := insertedRanges(awaits)
					if err != nil || len(ranges) != 1 {
						t.Fatalf("the text that waits has the ranges %v (%v), want one", ranges, err)
					}
					elsewhere := NewPgVersioned(storetest.SecondProcess(t, database))
					if _, _, err := elsewhere.RefuseGuarded(ctx, document, []crdt.ID{{Client: ranges[0].client, Clock: ranges[0].clock}}, errors.New("membership")); err != nil {
						t.Fatalf("refuse the text that waits: %v", err)
					}
				}
				pageStores()
				if err := page.refusals.WaitContext(ctx); err != nil {
					t.Fatalf("wait for the page's process to learn of the refusal: %v", err)
				}
				if c.order == writerLeft {
'''))
