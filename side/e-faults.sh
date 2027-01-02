cd packages/envoy || exit 2
cat > /tmp/plant.py <<'EOF'
import pathlib, sys
name, old, new = sys.argv[1:4]
p = pathlib.Path(name); t = p.read_text()
if t.count(old) != 1:
    sys.exit(f"{name}: {t.count(old)} times: {old}")
p.write_text(t.replace(old, new))
EOF
bad=0
S=internal/rolemove/serviceside
A=internal/rolemove/atleader/atleader.go
fault() {
  local what=$1 run=$2; shift 2
  while [ $# -gt 0 ]; do
    python3 /tmp/plant.py "$1" "$2" "$3" || { echo "UNKNOWN: $what: the fault was not planted"; bad=1; git checkout -q -- .; return; }
    shift 3
  done
  go test -count=1 -timeout 4m -tags testhooks,natslive -run "$run" ./$S > /tmp/out 2>&1
  local r=$?
  if [ $r = 0 ]; then echo "FAIL: $what: $run stays green"; bad=1
  elif grep -q 'build failed' /tmp/out; then echo "UNKNOWN: $what: it does not build"; grep -m3 '\.go:' /tmp/out; bad=1
  else echo "PASS: $what: red in $(grep -aoE -- '--- FAIL: [^ ]+' /tmp/out | sed 's/--- FAIL: //' | sort -u | tr '\n' ' ' | cut -c1-500)"; fi
  git checkout -q -- .
}
go vet -tags testhooks,natslive ./internal/rolemove/... || exit 3
go test -race -count=1 -timeout 8m -tags testhooks,natslive ./$S > /tmp/whole 2>&1
whole=$?
grep -aE '^(ok|FAIL|panic)|--- FAIL|DATA RACE|_test.go:[0-9]+:|\.go:[0-9]+:[0-9]+' /tmp/whole | cut -c1-400 | sed 's/^/whole: /' | head -60
[ $whole = 0 ] || { echo "FAIL: the tests are red without a fault"; exit 3; }

# what the side takes and reads
fault "options without a group" '^TestTheOptionsAreWhole$' $S/side.go 'case options.Group != contracts.CutoffSmall && options.Group != contracts.CutoffRest:' 'case false:'
fault "options without a clock or the public projects" '^TestTheOptionsAreWhole$' $S/side.go 'case options.Public == nil || options.Now == nil:' 'case false:'
fault "a lost connection is no error" '^TestTheConnectionsAreReachedAtTheStart$' $S/side.go 'if err := conn.FlushWithContext(ctx); err != nil {' 'if err := conn.FlushWithContext(ctx); false {'
fault "the connections need a deadline" '^TestTheConnectionsAreReachedAtTheStart$' $S/side.go 'ctx, cancel := context.WithTimeout(ctx, reachWait)' 'ctx, cancel := context.WithCancel(ctx)'
fault "a cutoff of the log is passed over" '^TestTheSideRefusesWhatLiesInTheLog$' $S/side.go 'if !ofSide(own.Store) {' 'if false {'
fault "a store that is missing is unknown" '^TestAStoreThatIsNotThereIsMissing$' $S/side.go 'if atleader.NoStream(err) {' 'if false {'
fault "each group is read" '^TestOnlyWhatBelongsToTheGroupIsRead$' $S/side.go 'return q.small[role.Key()] == (q.group == contracts.CutoffSmall)' 'return true'

# whether a reading is whole
fault "a former leader's reading counts" '^TestAReadingWaitsForTheCutoffsThatItIsAskedFor$' $S/shelf.go 'if !shows() {' 'if false {'
fault "the leases need not show the cutoff" '^TestAReadingWaitsForTheCutoffsThatItIsAskedFor$/^leases$' $S/leases.go 'return last.Seq >= q.after[at]' 'return last.Seq >= 0'
fault "the mail need not show the cutoff" '^TestAReadingWaitsForTheCutoffsThatItIsAskedFor$/^mail$' $S/mail.go 'if q.after[at] == 0 {' 'if true {'
fault "a list that lacks a message counts" '^TestAStoreWhoseListAndCountDifferIsUnread$' $S/shelf.go 'if total != listed.Messages {' 'if false {'
fault "an older state counts" '^TestAStateOlderThanTheReadingIsNotTaken$' $S/shelf.go 'if listed.Last < s.last {' 'if false {'
fault "an answer to another question counts" '^TestAnAnswerToAnotherQuestionIsNotTaken$' $S/shelf.go 'if f.Seq <= s.last {' 'if false {'
fault "a copy that nobody can read is passed over" '^TestACopyThatNobodyCanReadIsNamed$' $S/shelf.go 'lost = append(lost, subject)' 'delete(listed.Subjects, subject)'
fault "a copy that went is unreadable" '^TestACopyThatComesDuringAReadingIsLeftToTheNext$/^and_goes$' $S/shelf.go 'if again.Subjects[subject] == 0 {' 'if again.Subjects[subject] == 0 && false {'
fault "a cutoff of the mail that nobody can read is passed over" '^TestACutoffOrALeaseThatNobodyCanReadLeavesTheSideUnread$' $S/mail.go 'case ours(subject):' 'case false:'
fault "a lease that nobody can read is passed over" '^TestACutoffOrALeaseThatNobodyCanReadLeavesTheSideUnread$' $S/leases.go 'if len(lost) > 0 {' 'if false {'
fault "a stream without an identity counts" '^TestAStreamWithoutAnIdentityIsUnread$' $S/mail.go 'if mailbox == "" {' 'if false {'
fault "a spoiled lease is no lease" '^TestALeaseIsReadAsTheServiceReadsIt$' $S/leases.go 'return cutoff, nil, fmt.Errorf("the lease of role %s: %w", key, err)' 'continue'
fault "a deleted lease holds" '^TestALeaseIsReadAsTheServiceReadsIt$' $S/leases.go 'case deletion(f):' 'case false:'
fault "a cutoff of the mail counts whoever wrote it" '^TestAValueThatNoMoverWroteIsForeign$' $S/mail.go 'if f.Header.Get(nats.ExpectedLastSubjSeqHdr) == "" {' 'if f.Header.Get(nats.ExpectedLastSubjSeqHdr) == "" && false {'
fault "a cutoff of the leases counts whoever wrote it" '^TestAValueThatNoMoverWroteIsForeign$' $S/leases.go 'Foreign: !said.Ours}' 'Foreign: false}'
fault "a message of Dispatch is read without its name" '^TestAMessageOfDispatchNeedsItsName$' $S/mail.go 'if record.From.Kind == rolelease.CallerDispatch && s.dispatch == "" {' 'if false {'
fault "a copy of a text that is no message counts" '^TestOnlyWhatBelongsToTheGroupIsRead$' $S/mail.go 'if !ours {
		return m, false, nil' 'if false {
		return m, false, nil'
fault "a copy with a spoiled record is passed over" '^TestACopyThatSaysNoSenderOrNoIDIsNotPassedOver$' $S/mail.go 'return m, true, fmt.Errorf("the copy %s for the role %s: %w", id, role.Key(), err)' 'return m, false, nil'
fault "a copy without an id is passed over" '^TestACopyThatSaysNoSenderOrNoIDIsNotPassedOver$' $S/mail.go 'return m, true, fmt.Errorf("the text of the copy %s for the role %s: %w", id, role.Key(), err)' 'return m, false, nil'
fault "a copy's own id is that of its text" '^TestACopyComesBackAsItWentIn$' $S/mail.go 'err == nil && len(named) > 0 {' 'err == nil && false {'
fault "a copy's first time is its own" '^TestACopyComesBackAsItWentIn$' $S/mail.go 'err == nil && millis > 0 {' 'err == nil && false {'

# writes
fault "a cutoff of the log is written" '^TestACutoffGoesOverTheLastValueAlone$' $S/write.go 'if !ofSide(write.Store) {' 'if false {'
fault "a cutoff has no condition" '^TestACutoffGoesOverTheLastValueAlone$' $S/write.go 'atleader.Conditioned(&nats.Msg{Subject: subject, Data: value}, on)' '&nats.Msg{Subject: subject, Data: value}'
fault "a copy has no condition" '^TestAWriteAfterTheNextCutoffIsRefused$' $S/write.go 'atleader.Conditioned(&nats.Msg{Subject: subject, Header: header, Data: m.Frame}, s.condition(write.Cutoff.Store, write.Cutoff.Revision))' '&nats.Msg{Subject: subject, Header: header, Data: m.Frame}'
fault "a holder has no condition" '^TestAWriteAfterTheNextCutoffIsRefused$' $S/write.go 'return s.stores.Write(ctx, atleader.Conditioned(
		&nats.Msg{Subject: leaseSubjects + write.Holder.Lease.Role.Key(), Data: value}, s.condition(write.Cutoff.Store, write.Cutoff.Revision)))' 'return s.stores.Write(ctx, &nats.Msg{Subject: leaseSubjects + write.Holder.Lease.Role.Key(), Data: value})'
fault "a copy takes any cutoff" '^TestAWriteNamesTheCutoffOfItsOwnStore$' $S/write.go 'case write.Cutoff.Store != rolemove.Store{Kind: rolemove.StoreMailbox, Number: uint8(number)} || write.Cutoff.Revision == 0:' 'case false:'
fault "a copy takes any stored id" '^TestAWriteNamesTheCutoffOfItsOwnStore$' $S/write.go 'case m.StoredID == "" || strings.ContainsAny(m.StoredID, ".*> \t\r\n"):' 'case false:'
fault "a copy needs no id, move or first time" '^TestAWriteNamesTheCutoffOfItsOwnStore$' $S/write.go 'case m.ID == "" || m.Record.Move == 0 || m.First.IsZero():' 'case false:'
fault "a holder takes any cutoff" '^TestAWriteNamesTheCutoffOfItsOwnStore$' $S/write.go 'if write.Cutoff.Store != (rolemove.Store{Kind: rolemove.StoreLeases}) || write.Cutoff.Revision == 0 {' 'if false {'
fault "a deletion of a lease" '^TestACopyIsDeletedOnceAndASecondTimeWithoutHarm$' $S/write.go 'if write.Store.Kind != rolemove.StoreMailbox || !ofSide(write.Store) {' 'if false {'
fault "a deletion by a pattern" '^TestACopyIsDeletedOnceAndASecondTimeWithoutHarm$' $S/write.go 'strings.ContainsAny(write.Subject, "*> ") || ' ''
fault "a deletion of what is no copy" '^TestACopyIsDeletedOnceAndASecondTimeWithoutHarm$' $S/write.go '!copied && !bus.SubjectContains(cutoffsIn(number, s.group), write.Subject) {' '!copied && !bus.SubjectContains(number.Prefix()+">", write.Subject) {'
fault "a copy that stays is called deleted" '^TestACopyThatTheServerCannotDeleteIsNotCalledDeleted$' $S/write.go 'case listed.Subjects[write.Subject] > 0:' 'case listed.Subjects[write.Subject] > 0 && false:'
fault "a notice is taken" '^TestTheSideRefusesWhatLiesInTheLog$' $S/write.go 'return wrongSide("notice")' 'return rolemove.WriteResult{State: rolemove.WriteDone}'
fault "the mark of a lane is taken" '^TestTheSideRefusesWhatLiesInTheLog$' $S/write.go 'return wrongSide("mark of a lane")' 'return rolemove.WriteResult{State: rolemove.WriteDone}'

# the end of a copy that nobody can read
fault "the end of what is no copy" '^TestOnlyACopyOfRoleMailCanEndUnread$' $S/end.go 'unread.StoredID == "" || unread.Sequence == 0 {' 'false {'
fault "the end of a copy that is gone" '^TestOnlyACopyOfRoleMailCanEndUnread$' $S/end.go 'if listed.Subjects[unread.Subject] == 0 {' 'if false {'
fault "an end in a stream without an identity" '^TestAStreamWithoutAnIdentityIsUnread$' $S/end.go 'name != "" {' 'true {'
fault "an end over an outcome that nobody can read" '^TestAnEndNeedsAnOutcomeThatCanBeRead$' $S/end.go 'case noted.spoiled:' 'case false:'
fault "a second end" '^TestAnEndThatStandsStays$' $S/end.go 'case noted.outcome.EndedIn(mailbox):' 'case false:'
fault "an end that nobody hears of" '^TestAnEndThatIsNotToldIsNotWritten$' $S/end.go 'said.State != rolemove.WriteDone {' 'false {'
fault "an end over an outcome that changed" '^TestAnEndLosesAgainstAnOutcomeThatChanges$' $S/end.go 'atleader.Conditioned(&nats.Msg{Subject: subject, Data: value}, bus.LastOn{Subject: subject, Sequence: noted.revision})' '&nats.Msg{Subject: subject, Data: value}'
fault "a letter about a private project on the open lane" '^TestTheEndOfAnUnreadableCopyIsWrittenAndTold$' $S/end.go 'if role.Project == contracts.NoProject || ' 'if true || '
fault "a letter without a fixed id" '^TestAnEndThatWasToldAndNotWrittenIsToldOnce$' $S/end.go 'nats.MsgIdHdr: {id}, ' ''
fault "Dispatch hears of no source event" '^TestDispatchAndADaemonHearOfAnEndInTheirOwnForm$' $S/end.go 'SourceEventID: sent.SourceEventID, ' ''
fault "Dispatch and a daemon get the letter of a session" '^TestDispatchAndADaemonHearOfAnEndInTheirOwnForm$' $S/end.go 'if notice.Reader == rolelease.CallerDispatch || notice.Reader == rolelease.CallerDaemon {' 'if false {'
fault "the holder is not told" '^TestTheHolderHearsOfACopyWhoseOutcomeIsGone$' $S/end.go 'if holder != "" {' 'if false {'

# the groups' records
fault "a former leader's record counts" '^TestAFormerLeadersRecordIsNotTaken$' $S/notes.go 'return values.last >= slices.Max(n.seen[store][:])' 'return true'
fault "a store of records that is missing is unknown" '^TestAStoreOfRecordsThatIsNotThereIsMissing$' $S/notes.go 'if atleader.NoStream(err) {' 'if false {'
fault "a record that nobody can read is absent" '^TestARecordThatNobodyCanReadIsUnread$' $S/notes.go 'case slices.Contains(lost, prefix+key):' 'case false && len(lost) > 0:'
fault "a record of a later release is passed over" '^TestARecordIsJudgedAsTheServiceJudgesIt$' $S/notes.go 'case errors.Is(err, roles.ErrNewerGroup):' 'case false && errors.Is(err, roles.ErrNewerGroup):'
fault "a deleted record stands" '^TestARecordIsJudgedAsTheServiceJudgesIt$' $S/notes.go 'case deletion(f):' 'case false:'
fault "an older record counts" '^TestARecordIsJudgedAsTheServiceJudgesIt$' $S/notes.go 'if read.Answer.Said == roles.GroupGood && ' 'if false && '
fault "a record of no group is written" '^TestARecordIsWrittenOverTheNamedValueAlone$' $S/notes.go 'if group < 0 || write.Store < 0 || write.Store >= len(noteStores) {' 'if false {'
fault "a record that nobody reads is written" '^TestARecordIsWrittenOverTheNamedValueAlone$' $S/notes.go 'if err != nil {
		return atleader.Refused(err.Error())' 'if false {
		return atleader.Refused(err.Error())'
fault "a record has no condition" '^TestARecordIsWrittenOverTheNamedValueAlone$' $S/notes.go 'atleader.Conditioned(&nats.Msg{Subject: subject, Data: value}, bus.LastOn{Subject: subject, Sequence: write.Revision})' '&nats.Msg{Subject: subject, Data: value, Header: nats.Header{"x": {bus.Stream}}}'

# what an answer means
fault "a busy cutoff has no name" '^TestABusyCutoffIsNamed$' $A 'if bus.LastOnBusy(stored.Error) {' 'if false && bus.LastOnBusy(stored.Error) {'
fault "an empty answer is a write" '^TestABusyCutoffIsNamed$' $A 'case stored.Seq == 0:' 'case false:'
fault "a write that nobody takes is unknown" '^TestAWriteIsCalledRefusedOnlyIfNoStoreWillTakeIt$' $A 'case errors.Is(err, nats.ErrNoResponders):' 'case false:'
fault "a write that is not sent is unknown" '^TestAWriteIsCalledRefusedOnlyIfNoStoreWillTakeIt$' $A 'case bus.RequestUnsent(err), errors.Is(err, bus.ErrPublishDenied), errors.Is(err, bus.ErrTooLarge):' 'case false:'
fault "a write without an answer is refused" '^TestAWriteIsCalledRefusedOnlyIfNoStoreWillTakeIt$' $A 'return unknown(err.Error()), false
	}
	if err := json' 'return Refused(err.Error()), false
	}
	if err := json'
fault "a deletion that says nothing is done" '^TestAWriteIsCalledRefusedOnlyIfNoStoreWillTakeIt$' $A 'case !purged.Success:' 'case false:'
fault "a deletion that the store refuses is unknown" '^TestAWriteIsCalledRefusedOnlyIfNoStoreWillTakeIt$' $A 'case purged.Error != nil:' 'case false:'
fault "a question is asked once" '^TestAQuestionIsAskedAgain$' $A 'if Pause(ctx) != nil {' 'if true {'
fault "the first page is the whole state" '^TestTheStateComesInPages$' $A 'offset >= said.Total {' 'true {'
exit $bad
