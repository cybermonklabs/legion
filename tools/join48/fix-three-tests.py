import re
S='/legion/scratch/tmp/edit-size.EMSQLO/'; D=S+'fix-tree/packages/envoy/internal/dispatch/docs/'
def edit(f,*pairs):
    t=open(f).read()
    for a,b in pairs:
        assert t.count(a)==1,(f,t.count(a),a[:90]); t=t.replace(a,b)
    open(f,'w').write(t)
edit(D+'page_update_work_test.go',
('''		judge, first := &roomRendering{}, []guardedRange{{clock: 5, length: 10}}
		for index := range waiting {
			judge.messages.waiting = append(judge.messages.waiting, &waitingMessage{
				ranges: []guardedRange{{client: crdt.ClientID(index), clock: 5, length: 10}}, record: new(messageRecord)})
		}
''','''		judge := &roomRendering{}
		part := func(index int, length uint64) []guardedRange {
			return []guardedRange{{client: crdt.ClientID(index), clock: 5, length: length}}
		}
		for index := range waiting {
			judge.messages.waiting = append(judge.messages.waiting, &waitingMessage{ranges: part(index, 10), record: new(messageRecord)})
		}
'''),
('''				first[0].client = crdt.ClientID(index)
				if slices.Equal(message.ranges, []guardedRange{{client: first[0].client, clock: 5, length: 3}}) &&
					!message.record.refusedWhole(map[crdt.ClientID]uint64{first[0].client: 8}, first) {
''','''				if slices.Equal(message.ranges, part(index, 3)) &&
					!message.record.refusedWhole(map[crdt.ClientID]uint64{crdt.ClientID(index): 8}, part(index, 10)) {
'''))
edit(S+'join46/command-review.in',
("LIMIT=10m\nstage control-bytes","""stage control-drop control drop TestEachOfMany 2 waiting_messages.go 'rangesBefore(from, message.ranges)' 'withoutRanges(message.ranges, refusedRanges(from))'
stage control-beside control beside TestEachOfMany 2 guarded_markers.go 'for _, own := range ranges {' 'for client := range refused {
		own := guardedRange{client: client}'
LIMIT=10m
stage control-small control small TestASmallEditThatMakes 3 page_update_size.go ' || typedNearTheLimit(prior, shown)' ''
stage control-bytes"""),
("TestATextThatDoesNotRenderKeepsItsSizeLimit|TestAPageEdit","TestATextThatDoesNotRenderKeepsItsSizeLimit|TestASmallEditThatMakes|TestAPageEdit"))
t=open(S+'join46/command-review.in').read()
t=t.replace('\\\n',' ')
# every control: each text to replace stands once in its file
for m in re.finditer(r"^stage control-(\S+) control \S+ (\S+) (\d+) (\S+) '((?:[^']|'\\'')*)'",t,re.M):
    name,_,_,f,old=m.groups()
    src=open(D+f).read()
    for part in old.split('@@'):
        print(name,f,src.count(part),'' if src.count(part)==1 else '<<<<')
