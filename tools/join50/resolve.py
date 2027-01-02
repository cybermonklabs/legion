"""resolve.py: solves the 18 conflicts of #17319 with #17019; reads join50/in/*.in, writes join50/out/*.go."""
import re,pathlib
I,O=pathlib.Path('join50/in'),pathlib.Path('join50/out'); O.mkdir(exist_ok=True)
def hunks(s):
    parts=[];pos=0
    while True:
        a=s.find('<<<<<<< ',pos)
        if a<0: parts.append(s[pos:]); return parts
        b=s.index('\n=======\n',a); c=s.index('\n>>>>>>> ',b) if s.find('\n>>>>>>> ',b)>=0 else None
        main=s[s.index('\n',a)+1:b+1]; mine=s[b+9:c+1]; 
        if s[b+9:b+17]=='>>>>>>> ': mine='';c=b+8
        parts+= [s[pos:a],(main,mine)]; pos=s.index('\n',c+1)+1
def solve(name,*choices):
    s=(I/(name+'.in')).read_text()
    s=s.replace('<<<<<<< refs/scratch/main\n=======\n','<<<<<<< refs/scratch/main\n\n=======\n') 
    p=hunks(s); n=sum(isinstance(x,tuple) for x in p); assert n==len(choices),(name,n,len(choices))
    out=[];i=0
    for x in p:
        if isinstance(x,tuple):
            ch=choices[i]; i+=1
            out.append(x[0] if ch=='main' else x[1] if ch=='mine' else ch(x[0],x[1]))
        else: out.append(x)
    r=''.join(out); assert '<<<<<<<' not in r and '>>>>>>>' not in r
    return r
def put(name,r,*pairs):
    for a,b in pairs:
        assert r.count(a)==1,(name,r.count(a),a[:100]); r=r.replace(a,b)
    (O/(name+'.go')).write_text(r)
def sub(s,*pairs):
    for a,b in pairs:
        assert s.count(a)==1,(s.count(a),a[:100]); s=s.replace(a,b)
    return s
for n in ('closed_issue_parked_test','commit_classification_test','compaction_large_test','guarded_markers_hooks_test','room_relay_hooks_test','schema_install_points_test','settlement_item_limit_test'): put(n,solve(n,'main'))
put('rebuild_source_test',solve('rebuild_source_test','main','main'))
put('waiting_edit_landing_hooks_test',solve('waiting_edit_landing_hooks_test','main','main','main'))
put('guarded_markers_test',solve('guarded_markers_test','main','main','main','mine','main','main','main'))
put('service',solve('service','main'))
put('guarded_markers',solve('guarded_markers','main','main'))
put('roomstate',solve('roomstate',lambda a,b:a.rstrip('\n')+'\n\tclass    *queuedClass\n'))
put('flush',solve('flush',lambda a,b:'''\t\t\tUpdate:           class.content(),
\t\t\tContentChanged:   stored[index].changed,
\t\t\tCredit:           stored[index].credit,
\t\t\tObserved:         class.observed,
\t\t\tguarded:          class.guarded,
\t\t\tmessage:          class.message,
\t\t\tpartial:          class.partial,
\t\t\tcontinues:        class.continues,
\t\t\trefusedCut:       &class.refusedCut,
\t\t\tadmission:        class.admission,
\t\t\tinstance:         class.instance,
\t\t\tothersMeasured:   stored[index].othersMeasured,
\t\t\tunmeasuredCredit: class.unmeasuredCredit,
'''))
put('room_appends',solve('room_appends',lambda a,b:b[b.index('func (admission *schemaAdmission) checkProject('):]))
put('parked_appender',solve('parked_appender','mine'),
 ('s.persistence.AppendGuardedUpdate(ctx, room, entry.update, entry.message)','s.persistence.AppendGuardedUpdate(ctx, room, entry.update)'),
 ('s.refuseCutSender(room, entry.instance, entry.admission, entry.origin, entry.message, cut)','s.refuseCutSender(room, entry.instance, entry.update.admission, entry.origin, entry.update.message, cut)'))
put('websocket',solve('websocket',
 lambda a,b:sub(b,('''	if !published && !remote && held && !sharesRow {
''','''	var wrote bool
	if held {
		wrote, instance.waitingRemovals = wroteWhileWaiting(instance.waitingRemovals, logged.Parked, guarded)
	}
	if !published && !remote && held && !sharesRow {
'''),('		if wroteWhileWaiting(logged.Parked, guarded) {\n','		if wrote {\n')),
 lambda a,b:'''		if len(guarded) > 0 {
			queue(guarded, true, message)
'''),
 ('''		queue := func(part []byte, guarded bool) {
			seq, admission := instance.queueParked(logged.Origin)
			entries = append(entries, parkedBytes{
				update:   BrowserUpdate{Update: part, admission: admission, othersMeasured: othersMeasured, unmeasuredCredit: credit},
''','''		queue := func(part []byte, guarded bool, message *messageRecord) {
			seq, admission := instance.queueParked(logged.Origin)
			entries = append(entries, parkedBytes{
				update:   BrowserUpdate{Update: part, admission: admission, message: message, othersMeasured: othersMeasured, unmeasuredCredit: credit},
'''),
 ('			queue(logged.Parked, false)\n','			queue(logged.Parked, false, nil)\n'),
 ('''		seq, admission := instance.queueParked(logged.Origin)
		state := s.lockState(room)
		state.parked = append(state.parked, parkedBytes{class: queued, instance: instance, origin: logged.Origin, admission: admission, seq: seq})
''','''		seq, _ := instance.queueParked(logged.Origin)
		state := s.lockState(room)
		state.parked = append(state.parked, parkedBytes{class: queued, instance: instance, origin: logged.Origin, seq: seq})
'''))
print(sorted(p.name for p in O.iterdir()))
