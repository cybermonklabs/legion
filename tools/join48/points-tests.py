R='/legion/scratch/tmp/edit-size.EMSQLO/second-tree/packages/'; D=R+'envoy/internal/dispatch/docs/'
def sub(path,*pairs):
    t=open(path).read()
    for old,new,*n in pairs:
        want=n[0] if n else 1
        assert t.count(old)==want,(path,t.count(old),old)
        t=t.replace(old,new)
    open(path,'w').write(t)
sub(D+'page_update_work_test.go',
('''	docspeer.Transact(writer, appendParagraphs(writer, "Earlier."))
	waiting := docspeer.Transact(writer, appendParagraphs(writer, "It waited."))
	requireWaits(t, other, "an edit whose earlier part is missing", waiting)
	waitForLandedAppends(t, s, room)
	whole := mustInsertedRanges(t, waiting)
	part := whole[0]
	part.length--
	decision := refusalDecision{items: firstClocks(whole), cause: crdt.ErrApplyBudget, alone: true, repeats: []guardedRange{part}}
	if _, err := s.persistence.pgVersioned().refuseDecided(context.Background(), room, decision); !errors.Is(err, ErrRoomBehindHead) {
		t.Fatalf("the refusal of a message that repeats a part of the waiting edit: %v, want the room behind its history", err)
	}
	requireRefusedClients(t, s.store, room, nil)
	decision.repeats = whole
	if _, err''','''	docspeer.Transact(writer, appendParagraphs(writer, "Earlier."))
	fragment := writer.GetXmlFragment(fragmentName)
	waiting := docspeer.Transact(writer, func(tx *crdt.Transaction) {
		appendParagraphs(writer, "It waited.")(tx)
		fragment.Delete(tx, fragment.Len()-2, 1)
	})
	requireWaits(t, other, "an edit whose earlier part is missing", waiting)
	waitForLandedAppends(t, s, room)
	whole := mustInsertedRanges(t, waiting)
	deletes, err := deletedRanges(waiting)
	if err != nil || len(deletes) == 0 {
		t.Fatalf("the edit deletes %v (%v), want its earlier part", deletes, err)
	}
	part := whole[0]
	part.length--
	decision := refusalDecision{items: firstClocks(whole), cause: crdt.ErrApplyBudget, alone: true}
	for name, repeats := range map[string]repeatedEdit{
		"a part of its text":     {ranges: []guardedRange{part}, deletes: deletes},
		"none of what it deletes": {ranges: whole},
	} {
		decision.repeats = &repeats
		if _, err := s.persistence.pgVersioned().refuseDecided(context.Background(), room, decision); !errors.Is(err, ErrRoomBehindHead) {
			t.Fatalf("the refusal of a message that repeats %s of the waiting edit: %v, want the room behind its history", name, err)
		}
		requireRefusedClients(t, s.store, room, nil)
		if items := itemsBesideWaiting(repeats, nil, []repeatedEdit{{ranges: whole, deletes: deletes}}); len(items) != 0 {
			t.Fatalf("the refusal of a message that repeats %s of the waiting edit takes out %v of it", name, items)
		}
	}
	decision.repeats = &repeatedEdit{ranges: whole, deletes: deletes}
	if _, err'''),
('''	requireRefusedClients(t, s.store, room, map[crdt.ClientID]uint64{1304: whole[0].clock})
}
''','''	requireRefusedClients(t, s.store, room, map[crdt.ClientID]uint64{1304: whole[0].clock})
}

func TestARefusalThatFollowsFromOneTheDocumentDoesNotHoldIsNotStored(t *testing.T) {
	t.Parallel()
	s, room, _, _, _ := pageCheckRoom(t, "Seed.")
	refuse := func(client crdt.ClientID, cause error) error {
		_, err := s.persistence.pgVersioned().refuseDecided(context.Background(), room, refusalDecision{items: []crdt.ID{{Client: client}}, cause: cause})
		return err
	}
	follows := &refusedSuffixError{pairs: [][2]uint64{{1310, 0}}}
	if err := refuse(1311, follows); !errors.Is(err, ErrRoomBehindHead) {
		t.Fatalf("the refusal that follows from none: %v, want the room behind its history", err)
	}
	requireRefusedClients(t, s.store, room, nil)
	for _, err := range []error{refuse(1310, crdt.ErrApplyBudget), refuse(1311, follows)} {
		if err != nil {
			t.Fatal(err)
		}
	}
	requireRefusedClients(t, s.store, room, map[crdt.ClientID]uint64{1310: 0, 1311: 0})
}

func TestAWaitingEditIsNotRefusedForTextThatTheDocumentDoesNotStore(t *testing.T) {
	t.Parallel()
	r := openSizeRoom(t, textOfBytes("", 1_047_000), nil)
	page := r.dial(t, currentPageCapabilities)
	leaving, revoked := dialLeavingPage(t, r.service, r.room)
	ended := make(chan error, 1)
	r.service.afterGuardedRefusal = func(_ string, _ []crdt.ID, err error) { ended <- err }
	writer := r.writer(t, 1312)
	before := docspeer.Transact(writer, typeParagraph(writer, "before"))
	requireWaits(t, page, "4,096 characters", insertedText(t, copyPageDocument(t, crdt.EncodeStateAsUpdateV1(writer, nil), 1313), strings.Repeat("z", 4096), nil))
	waitForLandedAppends(t, r.service, r.room)
	revoked.Store(true)
	leaving.sendSync(ygsync.EncodeUpdate(before))
	if err := testwait.Receive(t, "the end of the waiting edit's refusal", ended); err == nil {
		t.Error("the waiting edit was refused for a text whose last edit the document did not store")
	}
	requireRefusedClients(t, r.service.store, r.room, nil)
}
'''),
('''	storing, release, ended := make(chan struct{}), make(chan struct{}), make(chan error, 2)
	s.beforeGuardedRefusal''','''	storing, release, ended := make(chan struct{}), make(chan struct{}), make(chan error, 2)
	let := sync.OnceFunc(func() { close(release) })
	testcleanup.Add(t, let)
	s.beforeGuardedRefusal'''),
('''	revoked.Store(true)
	close(release)
''','''	revoked.Store(true)
	let()
'''),
('''		var repeats []guardedRange
		edits := make([][]guardedRange, waiting)
		for index := range edits {
			own, next := crdt.ClientID(index), crdt.ClientID(index+1)
			edits[index] = []guardedRange{{client: own, clock: 5, length: 1}, {client: next, clock: 10, length: 1}}
			repeats = append(repeats, guardedRange{client: next, length: 20})
		}
''','''		var repeats repeatedEdit
		edits := make([]repeatedEdit, waiting)
		for index := range edits {
			own, next := crdt.ClientID(index), crdt.ClientID(index+1)
			edits[index].ranges = []guardedRange{{client: own, clock: 5, length: 1}, {client: next, clock: 10, length: 1}}
			repeats.ranges = append(repeats.ranges, guardedRange{client: next, length: 20})
		}
'''))
s=open(D+'page_update_work_test.go').read()
i=s.index('import ('); j=s.index(')',i)
if '\t"sync"\n' not in s[i:j]:
    s=s[:i]+s[i:j].replace('\t"sync/atomic"\n','\t"sync"\n\t"sync/atomic"\n',1)+s[j:]; assert '\t"sync"\n' in s
open(D+'page_update_work_test.go','w').write(s)
sub(D+'owed_parts_test.go',('func TestARetryOfTheWaitingMessagesIsGivenOncePerState(','''func TestACatchUpChargesItsRoomForPartsThatSendersKeep(t *testing.T) {
	t.Parallel()
	full, page := openFullRoom(t, 100, 100)
	waitForLandedAppends(t, full.service, full.room)
	service, live := openInAnotherProcess(t, full.sizeRoom)
	full.saveStart(t, page)
	if _, err := service.catchUpRoom(context.Background(), service.store.Pool, full.room, live); err != nil {
		t.Fatal(err)
	}
	if text := markdownIn(live); !strings.Contains(text, "nEarlier.") {
		t.Fatalf("the other process reads %q, want the saved start", text)
	}
	if stored := storedLogOf(t, service, full.room); stored.owed == (owedCost{}) {
		t.Fatal("the document stores no part that its sender keeps")
	}
	if charge, want := chargeOf(service, full.room), openDocumentCharge(t, service, full.room); !chargedAs(charge, want) {
		t.Fatalf("the room that caught up is charged %d, want %d", charge, want)
	}
}

func TestARetryOfTheWaitingMessagesIsGivenOncePerState('''))
W=R+'dispatch/web/src/features/doc/ProofDocument.admission.test.tsx'
sub(W,('''test("a page with no connection dot says that a sent edit is late to be confirmed, until it is", async () => {
''','''test("a page with no connection dot says that its browser cannot store edits", async () => {
  for (const hasConnectionDot of [false, true]) {
    const { pending, sync, view } = renderProofDocument({ hasConnectionDot });
    const line = () => within(view.container).queryByRole("status");
    try {
      await sync();
      act(() => pending({ count: 0, kept: 0, readOnly: false, stored: false }));
      if (hasConnectionDot) {
        expect(line()).toBeNull();
        continue;
      }
      expect(line()).toHaveTextContent("Edits typed now will not survive a reload.");
      act(() => pending({ count: 0, kept: 0, readOnly: true, stored: false }));
      expect(line()).toBeNull();
    } finally {
      view.unmount();
    }
  }
});

test("a page with no connection dot says that a sent edit is late to be confirmed, until it is", async () => {
'''))
