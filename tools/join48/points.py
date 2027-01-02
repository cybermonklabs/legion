R='/legion/scratch/tmp/edit-size.EMSQLO/second-tree/packages/'; D=R+'envoy/internal/dispatch/docs/'
def sub(path,*pairs):
    t=open(path).read()
    for old,new,*n in pairs:
        want=n[0] if n else 1
        assert t.count(old)==want,(path,t.count(old),old)
        t=t.replace(old,new)
    open(path,'w').write(t)
sub(D+'guarded_markers.go',('			known.owed = slices.Concat(known.owed, message.owed)\n','			known.owed = guardedRangesOf(idsForRanges(slices.Concat(known.owed, message.owed)))\n'))
sub(D+'room_catch_up.go',('''	if applied == nil {
		return catchUpApplied, nil
	}
	if err := s.srv.BroadcastUpdate(''','''	if slices.ContainsFunc(guarded.messages, waitingMessage.unfinished) {
		s.reviseRoomCharge(ctx, room)
	}
	if applied == nil {
		return catchUpApplied, nil
	}
	if err := s.srv.BroadcastUpdate('''))
sub(D+'page_update_check.go',
('refusalDecision{items: items, cause: cause, alone: refusesOnlyItems(cause), applied: view.StateVector()})','refusalDecision{items: items, cause: cause, alone: refusesOnlyItems(cause), applied: view.StateVector(), follows: judge.seq})'),
('''	ranges, unread := insertedRanges(info.Update)
	if unread != nil {
		return err
	}
	var holds crdt.StateVector
	info.Doc.View(func(view *crdt.ApplyView) { holds = view.StateVector() })
	items := itemsBesideWaiting(ranges, holds, judge.waitingRanges())
''','''	content, unread := crdt.ContentIDsFromUpdateV1(info.Update)
	if unread != nil {
		return err
	}
	repeats := repeatedEdit{ranges: guardedRangesOf(content.Inserts), deletes: guardedRangesOf(content.Deletes)}
	var holds crdt.StateVector
	info.Doc.View(func(view *crdt.ApplyView) { holds = view.StateVector() })
	items := itemsBesideWaiting(repeats, holds, judge.waitingEdits())
'''),
('applied: holds, repeats: ranges, sender','applied: holds, repeats: &repeats, sender'))
sub(D+'owed_parts.go',
('func (r *roomRendering) waitingRanges() [][]guardedRange {','func (r *roomRendering) waitingEdits() []repeatedEdit {'),
('	waiting := make([][]guardedRange, len(r.messages.waiting))\n','	waiting := make([]repeatedEdit, len(r.messages.waiting))\n'),
('		waiting[index] = slices.Clone(message.ranges)\n','		waiting[index] = repeatedEdit{ranges: slices.Clone(message.ranges), deletes: slices.Clone(message.deletes)}\n'))
sub(D+'guarded_refusals.go',
('''	repeats  []guardedRange
	sender   *schemaAdmission
}
''','''	repeats  *repeatedEdit
	sender   *schemaAdmission
	follows  uint64
}

type repeatedEdit struct{ ranges, deletes []guardedRange }

func (e repeatedEdit) holds(other repeatedEdit) bool {
	_, ranges := rangesIn(e.ranges, other.ranges)
	_, deletes := rangesIn(e.deletes, other.deletes)
	return ranges && deletes
}
'''),
('func itemsBesideWaiting(repeats []guardedRange, holds crdt.StateVector, waiting [][]guardedRange) []crdt.ID {','func itemsBesideWaiting(repeats repeatedEdit, holds crdt.StateVector, waiting []repeatedEdit) []crdt.ID {'),
('clockFrom(repeats, client, kept[client])','clockFrom(repeats.ranges, client, kept[client])'),
('''	for edit, ranges := range waiting {
		if _, whole := rangesIn(repeats, ranges); !whole {
			undecided = append(undecided, edit)
			continue
		}
		for _, span := range ranges {
''','''	for edit, other := range waiting {
		if !repeats.holds(other) {
			undecided = append(undecided, edit)
			continue
		}
		for _, span := range other.ranges {
'''),
('slices.ContainsFunc(waiting[edit], func','slices.ContainsFunc(waiting[edit].ranges, func'),
('for _, span := range waiting[edit] {','for _, span := range waiting[edit].ranges {'),
('firstClocks(rangesFrom(repeats, kept))','firstClocks(rangesFrom(repeats.ranges, kept))'),
('''func takesAPart(from map[crdt.ClientID]uint64, repeats, waiting []guardedRange) bool {
	_, whole := rangesIn(repeats, waiting)
	return anyRefused(from, waiting) && (!whole || slices.ContainsFunc(waiting, func(span guardedRange) bool {
''','''func takesAPart(from map[crdt.ClientID]uint64, repeats, waiting repeatedEdit) bool {
	return anyRefused(from, waiting.ranges) && (!repeats.holds(waiting) || slices.ContainsFunc(waiting.ranges, func(span guardedRange) bool {
'''),
('takesAPart(from, decision.repeats, rangesFrom(message.ranges, decision.applied))','takesAPart(from, *decision.repeats, repeatedEdit{ranges: rangesFrom(message.ranges, decision.applied), deletes: message.deletes})'),
('''	_, known, err := readRefusedSuffixes(ctx, tx, room)
	if err != nil {
		return storedRefusal{}, err
	}
''','''	refused, known, err := readRefusedSuffixes(ctx, tx, room)
	if err != nil {
		return storedRefusal{}, err
	}
	var earlier *refusedSuffixError
	if errors.As(decision.cause, &earlier) && !earlier.storedIn(refused) {
		return storedRefusal{}, fmt.Errorf("%w: room %s refuses an edit for the refusal of %v, which the document does not hold", ErrRoomBehindHead, room, earlier.pairs)
	}
'''))
sub(D+'page_update_check.go',('''// Error starts with the close reason of a refusal for size, as textLimitRefusal's does:
''','''func (r *refusedSuffixError) storedIn(refused map[crdt.ClientID]uint64) bool {
	return !slices.ContainsFunc(r.pairs, func(pair [2]uint64) bool {
		clock, stored := refused[crdt.ClientID(pair[0])]
		return !stored || clock > pair[1]
	})
}

// Error starts with the close reason of a refusal for size, as textLimitRefusal's does:
'''))
sub(D+'refused_clients.go',
('''		if err := write.awaitCause(decision.cause); err != nil {
			s.log().Info("dispatch: stored no refusal that follows from one that was not stored", "room", room, "error", LoggedFault(err))
''','''		if err := s.awaitCause(write, decision); err != nil {
			s.log().Info("dispatch: stored no refusal, since the document did not store what it follows from", "room", room, "error", LoggedFault(err))
			if write.instance.deliveryFailure() == nil {
				s.failRefusal(room, write.instance, err)
			}
'''),
('''func (write *refusalWrite) awaitCause(cause error) error {
	var again *refusedSuffixError
	if write.instance == nil || !errors.As(cause, &again) {
		return nil
	}
	for earlier := write.previous(); earlier != nil; earlier = write.previous() {
		<-earlier.ended
	}
	return write.instance.deliveryFailure()
}
''','''func (s *Service) awaitCause(write *refusalWrite, decision refusalDecision) error {
	if write.instance == nil {
		return nil
	}
	if decision.follows > 0 {
		ctx, cancel := s.clock.WithDeadline(context.Background(), s.clock.Now().Add(s.storeDelivery))
		defer cancel()
		if _, err := s.awaitStored(ctx, write.instance, decision.follows); err != nil {
			return err
		}
	}
	var again *refusedSuffixError
	if !errors.As(decision.cause, &again) {
		return nil
	}
	for earlier := write.previous(); earlier != nil; earlier = write.previous() {
		<-earlier.ended
	}
	return write.instance.deliveryFailure()
}
'''))
# tests that call the changed functions
t=D+'page_update_work_test.go'; s=open(t).read(); i=s.index('itemsBesideWaiting(repeats, nil, edits)'); print(s[i-1800:i+300])
W=R+'dispatch/web/src/features/doc/'
sub(W+'connection.ts',('''function standingNotice(pending: ShownPending): string | undefined {
  if (pending.readOnly) {
    return readOnlyNotice(pending);
  }
  return pending.stored ? undefined : "Edits typed now will not survive a reload.";
}
''','''export function unstoredNotice(pending: PendingState | undefined): string | undefined {
  return pending === undefined || pending.readOnly || pending.stored
    ? undefined
    : "Edits typed now will not survive a reload.";
}

function standingNotice(pending: ShownPending): string | undefined {
  return pending.readOnly ? readOnlyNotice(pending) : unstoredNotice(pending);
}
'''))
sub(W+'UnsentEditsLine.tsx',('  unconfirmedNotice,\n','  unconfirmedNotice,\n  unstoredNotice,\n'),
('''  const readOnly = hasConnectionDot ? undefined : readOnlyNotice(pending);
''','''  const unstored = hasConnectionDot ? undefined : unstoredNotice(pending);
  const readOnly = hasConnectionDot ? undefined : readOnlyNotice(pending);
'''),
('''    unconfirmed === undefined &&
''','''    unconfirmed === undefined &&
    unstored === undefined &&
'''),
('''      {unconfirmed === undefined ? null : `${unconfirmed} `}
''','''      {unconfirmed === undefined ? null : `${unconfirmed} `}
      {unstored === undefined ? null : `${unstored} `}
'''))
