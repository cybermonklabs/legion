D='/legion/scratch/tmp/edit-size.EMSQLO/second-tree/packages/envoy/internal/dispatch/docs/'
def sub(name,*pairs):
    t=open(D+name).read()
    for old,new,*n in pairs:
        want=n[0] if n else 1
        assert t.count(old)==want,(name,t.count(old),old)
        t=t.replace(old,new)
    open(D+name,'w').write(t)
sub('uncovered_text.go',('u.pending.Contains(id)','u.pending.HasID(id)'))
sub('inserted_content.go',
('	if !shown || value == nil {\n','	if !shown {\n'),
('''	waiting := make(map[string]waitingMark)
	around := make(map[string]bool)
''','''	waiting, leaving := make(map[string]waitingMark), make(map[string]int)
	around := make(map[string]bool)
'''),
('''			} else if edit.deletes(item.ID) {
				withheld, whole = shownContentBytes(item.Content), true
			}
''','''			} else if edit.deletes(item.ID) {
				if format, mark := item.Content.(*crdt.ContentFormat); mark {
					if delete(leaving, format.Key); format.Val != nil && !plain {
						leaving[format.Key] = shownMarkBytes(format.Key, format.Val)
					}
					return true
				}
				withheld, whole = shownContentBytes(item.Content), true
			}
'''),
('''		for key, mark := range waiting {
			text += mark.visible
''','''		for key, visible := range leaving {
			edit.withheld += visible
			delete(leaving, key)
		}
		for key, mark := range waiting {
			text += mark.visible
'''))
