S='/legion/scratch/tmp/edit-size.EMSQLO/'; f=S+'fix-tree/packages/envoy/internal/dispatch/docs/page_update_work_test.go'
t=open(f).read()
a=t.index('func TestAPageWithoutItsProjectStoresNoRefusal('); b=t.index('func TestARefusalThatFollowsFromAnUnstoredOneIsNotStored(')
t=t[:a]+'''func TestAPageWithoutItsProjectStoresNoRefusal(t *testing.T) {
	t.Parallel()
	s, room, page, other, _ := pageCheckRoom(t, "Seed.")
	leaving, revoked := dialLeavingPage(t, s, room)
	_, edit := pastTheBound(t, s, room, other, other.doc.ClientID())
	revoked.Store(true)
	leaving.sendSync(ygsync.EncodeUpdate(edit))
	leaving.readUntil("the end of the page without its project", func() bool { return leaving.ended != nil })
	requireRefusedClients(t, s.store, room, nil)
	waitForNoLiveDocument(t, s, room)

	again := dialWritableStatusFramePage(t, page.serverURL, room)
	again.doc = other.doc
	again.handshake()
	requireSaved(t, again, "the next edit of the other page", docspeer.Transact(other.doc, appendParagraphs(other.doc, "Still saved.")))
	if text := markdownIn(s.srv.GetDoc(room)); !strings.Contains(text, "Still saved.") {
		t.Fatalf("the document lacks the other page's next edit: %q", text)
	}
}

func TestAPageWithoutItsProjectStoresNoRefusalOfAMessageThatItBegan(t *testing.T) {
	t.Parallel()
	full, other := openFullRoom(t, 600_000, 600_000)
	leaving, revoked := dialLeavingPage(t, full.service, full.room)
	full.saveStart(t, leaving)
	revoked.Store(true)
	other.sendSync(ygsync.EncodeUpdate(full.waiting))
	leaving.readUntil("the end of the page without its project", func() bool { return leaving.ended != nil })
	requireRefusedClients(t, full.service.store, full.room, nil)
	waitForNoLiveDocument(t, full.service, full.room)
}

'''+t[b:]
open(f,'w').write(t)
p=S+'join46/command-review.in'; c=open(p).read()
def one(x,y):
    global c
    assert c.count(x)==1,(c.count(x),x); c=c.replace(x,y)
one("control access TestAPageWithoutItsProject 2 ","control access TestAPageWithoutItsProject 1 ")
one("control parked TestAPageWithoutItsProject 2 ","control parked TestAPageWithoutItsProject 1 ")
one("-skip 'TestAPageWithoutItsProject/a_block'","-skip 'NoRefusalOfAMessageThatItBegan'")
open(p,'w').write(c)
