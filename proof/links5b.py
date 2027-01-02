# links5b.py: run in packages/envoy. Row 5b keeps its case of links alone, in batches of 2,000, and prints every part of each long hold and of the last one.
D='internal/dispatch/docs/'
def ed(f,*pairs):
    s=open(D+f).read()
    for a,b in pairs:
        assert s.count(a)==1,(f,a); s=s.replace(a,b)
    open(D+f,'w').write(s)
ed('block_index_timed_test.go',
('	sizes, all := lockBatches.sizes(t)\n','	sizes, all := []int{2000}, true\n'),
('	hold := m.longest()\n	for _, part := range hold.LargestParts(3) {','''	for index, hold := range m.holds {
		if hold.Held() < 1500*time.Millisecond && index != len(m.holds)-1 && index != len(m.holds)/2 {
			continue
		}
		for _, part := range hold.LargestParts(60) {
			say("SPENT hold %d of %d, held %s: %s between=%t %.260q", index+1, len(m.holds), rounded(hold.Held()), rounded(hold.Took(part)), part.Between, squeeze(part.Statement))
		}
	}
	hold := m.longest()
	for _, part := range hold.LargestParts(3) {'''))
ed('block_index_timed_edit_test.go',
('			h.mostIndexOfAWrite(t, run)\n',''),
('	few := paragraphs(paragraphsOfSmallDocument, citing("New"))\n',''),
('		{"tasks", planTasksCounted()','		// {"tasks", planTasksCounted()'),
('		{"citing", "blocks that each','		// {"citing", "blocks that each'),
('		{"breaks", "the most blocks"','		// {"breaks", "the most blocks"'),
('		h.passAlone(t, h.service, lockMeasurement{row: "5b", run: run, what: "the pass" + of','		h.saysLinks(t, document, "before the pass")\n		h.passAlone(t, h.service, lockMeasurement{row: "5b", run: run, what: "the pass" + of'),
('// mostIndexOfAWrite makes','''func (h *lockHolds) saysLinks(t *testing.T, document, when string) {
	t.Helper()
	var links, blocks, targets int
	if err := h.database.Pool.QueryRow(context.Background(), `select count(*), count(distinct block_id), count(distinct (to_kind, to_id)) from block_refs where artifact_id = $1::uuid`, document).Scan(&links, &blocks, &targets); err != nil {
		t.Fatal(err)
	}
	say("LINKS %s: %d links of %d blocks to %d targets", when, links, blocks, targets)
}

// mostIndexOfAWrite makes'''))
s=open(D+'block_index_timed_edit_test.go').read()
i=s.index('what: "the pass" + of'); j=s.index('\n',i); s=s[:j+1]+'		h.saysLinks(t, document, "after the pass")\n'+s[j+1:]
open(D+'block_index_timed_edit_test.go','w').write(s)
