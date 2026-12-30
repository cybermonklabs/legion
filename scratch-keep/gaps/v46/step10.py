"""step10.py : reach by what was learned in the present mailbox; the read after a recovery without giving the old one up."""
K='/legion/scratch/tmp/infra9024-r12.Vz7asB/box/packages/envoy/nativeclient/'; G='/legion/scratch/tmp/core62/gaps/v46/'
def edit(p,pairs):
    t=open(p).read()
    for a,b in pairs:
        assert t.count(a)==1,(p,t.count(a),a); t=t.replace(a,b)
    open(p,'w').write(t)
edit(K+'messages.go',[
('	isShown   bool\n','	isShown   bool\n	isHere    bool\n'),
('	heard := messageCopy{spot: at, store: store, heardWith: read}\n','	heard := messageCopy{spot: at, store: store, heardWith: read, isHere: store == m.store}\n'),
('		k.copies[i] = heard\n','		heard.isHere = heard.isHere || k.copies[i].isHere\n		k.copies[i] = heard\n'),
('if c.store == m.store && !c.isPassed && c.Seq > highest','if c.isHere && c.store == m.store && !c.isPassed && c.Seq > highest'),
])
edit(K+'inbox.go',[('		b.read.number, b.read.tries, b.read.at = 0, 0, b.read.until\n','		b.read.tries, b.read.at = 0, b.read.until\n')])
edit(K+'inbox_test.go',[
('		if w.mail != nil {\n			w.earlier, w.mail = w.mail, nil\n		}\n',''),
('	if was != nil && w.now.Sub(was.at) < w.box.limits.repeat {\n','	if was != nil && was.sign == c.sign && w.now.Sub(was.at) < w.box.limits.repeat {\n'),
('c.isPassed, c.isShown, c.heardWith','c.isPassed, c.isShown, c.isHere, c.heardWith'),
('isPassed isShown"','isPassed isShown isHere"'),
])
t=open(K+'inbox_cases_test.go').read()
def q(a,b,n=1):
    global t; assert t.count(a)==n,(t.count(a),a); t=t.replace(a,b)
q('''		w.sees("mail after=map[ses_a:0] reach=1", "")
		w.beats(boxBeat{store: storeTwo, confirms: true})
		if !w.b.nothingMissing.IsZero() {
			t.Fatalf("nothing is missing at %s, and 1 of m2 is known and unread", w.b.nothingMissing)
		}
''','''		w.sees("mail after=map[ses_a:0] reach=0", "")
''')
q('''		w.after(time.Minute)
		w.sees("mail after=map[ses_a:0] reach=1", "")
''','''		w.after(time.Minute)
		w.sees("mail after=map[ses_a:0] reach=0", "")
''')
q('''			if run.stored {
				w.opens()
			}
			w.sees("", "")
			if run.answered {
''','''			reach, calls := uint64(42), ""
			if run.stored {
				w.opens()
				calls = "mail after=map[] reach=42"
			}
			w.sees(calls, "")
			if run.answered {
''')
q('''			reach := uint64(42)
			if run.answered {
				reach = 43
			}
''','''			if run.answered && !run.stored {
				reach = 43
			}
''')
q('''			if !run.answered {
				w.after(5 * time.Second)
			}
			w.pump()
			w.page(p)
			if len(w.b.items) != 4''','''			w.page(p)
			if len(w.b.items) != 4''')
q('''			if w.b.items[0].slept != isOpen || w.given[gapKey(caseGap(1).GapID)] != 2 {
''','''			if w.b.items[0].slept != isOpen || w.heard[len(w.heard)-1] != gapKey(caseGap(1).GapID) {
''')
q('''	w.says(1, boxHandled)
	w.confirms()
	w.opens()
	w.getsDropped(''','''	w.says(1, boxHandled)
	w.opens()
	w.confirms()
	w.getsDropped(''')
q('''	w.page(pageOf(1, 1))
	w.hears("copy 1")
	w.b.said(first.key''','''	w.page(pageOf(1, 1))
	w.after(5 * time.Second)
	w.hears("copy 1")
	w.b.said(first.key''')
t=t.rstrip('\n')+'''

func TestInbox_LV12_ANumberHeardOfBeforeItsMailboxStoodIsNoReach(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageOf(1))
	w.confirms()
	w.livesAs(48213, 48214, "another", storeTwo)
	w.calls = nil
	w.beats(boxBeat{store: storeTwo})
	w.mail = nil
	if _, err := w.b.paged(w.b.read.number, &native.SessionCallAnswer[native.SessionMailPage]{Refusal: &native.SessionCallRefusal{
		Code: native.SessionCallRefusalOtherMailbox, MailboxID: storeTwo,
	}}, w.now); err != nil {
		t.Fatal(err)
	}
	w.pump()
	w.sees("mail after=map[] reach=0", "")
	w.page(pageWith(storeTwo, 47500))
	w.livesAs(47500, 47501, "the next", storeTwo)
	w.hears("the next")
}

func TestInbox_LV12_ANumberLearnedWhileItsMailboxStoodIsReachAgain(t *testing.T) {
	t.Parallel()
	inTwo := func(t *testing.T) *inboxCase {
		t.Helper()
		w := newInboxCase(t, 16)
		w.page(pageOf(1))
		w.confirms()
		w.live(4, 5)
		w.page(pageWith(storeTwo, 0))
		w.calls = nil
		return w
	}
	t.Run("a heartbeat names the mailbox", func(t *testing.T) {
		t.Parallel()
		w := inTwo(t)
		w.beats(boxBeat{store: storeOne})
		w.pump()
		w.sees("mail after=map[] reach=5", "")
	})
	t.Run("a page names the mailbox", func(t *testing.T) {
		t.Parallel()
		w := inTwo(t)
		w.reconnect()
		w.page(pageOf(1))
		w.sees("mail after=map[] reach=0; mail after=map[ses_a:1] reach=5", "")
	})
}
'''
open(K+'inbox_cases_test.go','w').write(t)
edit(G+'builds.py',[
("'		b.read.number, b.read.tries, b.read.at = 0, 0, b.read.until\\n','		if b.read.number == 0","'		b.read.tries, b.read.at = 0, b.read.until\\n','		if b.read.number == 0"),
("'b.read.number, b.read.tries, b.read.at = 0, 0, b.read.until','b.read.number, b.read.tries, b.read.at = 0, 0, time.Time{}'","'b.read.tries, b.read.at = 0, b.read.until','b.read.tries, b.read.at = 0, time.Time{}'"),
("b('rev-11',","b('rev-16','2 LV12 | the number of another mailbox\\'s time is reach once that mailbox stands',(R,'if c.isHere && c.store == m.store','if c.store == m.store'))\nb('rev-11',"),
])
edit(G+'older_builds.py',[("'b.read.number, b.read.tries, b.read.at = 0, 0, b.read.until','b.read.number, b.read.tries = 0, 0'","'b.read.tries, b.read.at = 0, b.read.until','b.read.tries = 0'")])
