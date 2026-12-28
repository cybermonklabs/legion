set -u; mkdir -p /work/evidence; W=$(mktemp -d); cd packages/envoy; D=internal/dispatch
python3 - "$PWD" "$W" <<'PY'
import json,sys
root,w=sys.argv[1:3]
def make(name,*files):
    rep={}
    for k,(f,pairs) in enumerate(files):
        t=open(f'{root}/{f}').read()
        for o,n,at in pairs:
            parts=t.split(o); assert len(parts)>1,(name,f,o[:60])
            if at is None: assert len(parts)==2,(name,len(parts)-1); t=n.join(parts)
            else: t=o.join(parts[:at+1])+n+o.join(parts[at+1:])
        p=f'{w}/{name}{k}.go'; open(p,'w').write(t); rep[f'{root}/{f}']=p
    json.dump({'Replace':rep},open(f'{w}/{name}.json','w'))
D='internal/dispatch/'; M=D+'model/model.go'
O=D+'outbox/'
c='\n			  and not `+model.MentionLeftToLaterReleaseSQL("d")+`'
st='`+intentAttemptStateSQL+`,'
sk="case when `+model.LaterReleaseSendsAloneSQL(\"d\")+` then 'sent' else (`+intentAttemptStateSQL+`) end,"
make('skip-decision',(O+'intents_copy.go',[(c,'',0),(st,sk,0)]))
make('skip-kept',(O+'intents_copy.go',[(c,'',1),(st,sk,1)]))
make('skip-lookup',(O+'lookups.go',[('\n	  and not ` + model.MentionLeftToLaterReleaseSQL("d") + `','',None),('newestAttemptSQL(`d.state in `+model.DeliveryTakenStatesSQL)','newestAttemptSQL(`d.state in `+model.DeliveryTakenStatesSQL+` or `+model.LaterReleaseSendsAloneSQL("d"))',None)]))
f='\n		  and not `+model.MentionLeftToLaterReleaseSQL("comment_deliveries")+`'
s='select coalesce(bool_or(state in `+model.DeliveryTakenStatesSQL+`), false),\n		       coalesce(bool_or(state = \'pending\' and `+model.MentionResumedSQL("comment_deliveries")'
make('skip-settle',(O+'mentions.go',[(f,'',None),(s,s.replace('DeliveryTakenStatesSQL+`)','DeliveryTakenStatesSQL+` or `+model.LaterReleaseSendsAloneSQL("comment_deliveries")+`)'),None)]))
make('wait-settle',(O+'mentions.go',[(f,'',None)]))
make('sendit',(O+'publisher.go',[('if ei.laterRelease || ei.intent.Attempt != 1','if ei.intent.Attempt != 1',None)]),(D+'api/relay_comment_intent.go',[('	if laterRelease {\n','	if false && laterRelease {\n',None)]))
PY
t() { n=$1; p=$2; re=$3; over=${4:-}; go test $over -c -o $W/$n.test ./$p > /work/evidence/$n.build 2>&1 || { echo "SD $n BUILD FAILED"; head -n 10 /work/evidence/$n.build | sed 's/^/SD > /'; return; }; (cd $p && $W/$n.test -test.v -test.timeout 12m -test.run "$re") > /work/evidence/$n.log 2>&1; rc=$?; echo "SD $n RC=$rc pass=$(grep -acE '^ *--- PASS' /work/evidence/$n.log) fail=$(grep -acE '^ *--- FAIL' /work/evidence/$n.log)"; [ $rc = 0 ] && grep -aE '^--- PASS' /work/evidence/$n.log | sed 's/^/SD /'; [ $rc = 0 ] || { grep -aE '^ *--- FAIL' /work/evidence/$n.log | head -n 30 | cut -c1-200 | sed 's/^/SD /'; grep -aE '_test.go:[0-9]+: ' /work/evidence/$n.log | grep -v storetest: | grep -vE 'cloned|INFO|level=' | head -n 3 | cut -c1-330 | sed 's/^/SD > /'; }; }
N='^(TestALaterReleases|TestTheOutboxSendsNoMentionOfALaterReleasesAnswer)'
t whole $D/outbox "$N"
for c in skip-decision skip-kept skip-lookup skip-settle wait-settle sendit; do t $c $D/outbox "$N" "-overlay=$W/$c.json"; done
echo "SD end"
