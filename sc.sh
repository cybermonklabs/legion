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
make('retry-nokey',(M,[('	if attempt > 1 {\n		key += ":" + strconv.Itoa(attempt)\n','	if attempt < 0 {\n		key += ":" + strconv.Itoa(attempt)\n',None)]))
make('retry-newnumber',(M,[('	if attempt > 1 {\n		key += ":" + strconv.Itoa(attempt)\n','	if attempt > 0 {\n		key += ":" + strconv.FormatInt(time.Now().UnixNano(), 10)\n',None)]))
make('retry-equalkeys',(D+'outbox/intents.go',[("(newer.post_kind = 'comment' or newer.dedupe_id = ` + row + `.dedupe_id)","newer.dedupe_id = ` + row + `.dedupe_id",None)]))
L='cmd/listener/'
make('direct-norule',(L+'copy_scope.go',[('	if err == nil && named == "" {\n		named, err = directPostSession(','	if false && err == nil && named == "" {\n		named, err = directPostSession(',None)]))
make('direct-anyunnamed',(L+'private_frames.go',[('(scope.direct && scope.ownSubject() || text.Event == nil','(text.Event != nil || scope.direct && scope.ownSubject() || text.Event == nil',None)]))
c='\n			  and not `+model.MentionLeftToLaterReleaseSQL("d")+`'
make('copy-decision',(D+'outbox/intents_copy.go',[(c,'',0)]))
make('copy-kept',(D+'outbox/intents_copy.go',[(c,'',1)]))
make('copy-lookup',(D+'outbox/lookups.go',[('\n	  and not ` + model.MentionLeftToLaterReleaseSQL("d") + `','',None)]))
make('copy-fallback',(D+'outbox/mentions.go',[('\n		  and not `+model.MentionLeftToLaterReleaseSQL("comment_deliveries")+`','',None)]))
make('copy-sendit',(D+'outbox/publisher.go',[('if ei.laterRelease || ei.intent.Attempt != 1','if ei.intent.Attempt != 1',None)]),(D+'api/relay_comment_intent.go',[('	if laterRelease {\n','	if false && laterRelease {\n',None)]))
PY
t() { n=$1; p=$2; re=$3; over=${4:-}; go test $over -c -o $W/$n.test ./$p > /work/evidence/$n.build 2>&1 || { echo "SC $n BUILD FAILED"; head -n 10 /work/evidence/$n.build | sed 's/^/SC > /'; return; }; (cd $p && $W/$n.test -test.v -test.timeout 12m -test.run "$re") > /work/evidence/$n.log 2>&1; rc=$?; echo "SC $n RC=$rc pass=$(grep -acE '^ *--- PASS' /work/evidence/$n.log) fail=$(grep -acE '^ *--- FAIL' /work/evidence/$n.log)"; [ $rc = 0 ] && grep -aE '^--- PASS' /work/evidence/$n.log | sed 's/^/SC /'; [ $rc = 0 ] || { grep -aE '^ *--- FAIL' /work/evidence/$n.log | head -n 12 | cut -c1-200 | sed 's/^/SC /'; grep -aE '_test.go:[0-9]+: ' /work/evidence/$n.log | grep -v storetest: | grep -vE 'cloned|INFO|level=' | head -n 3 | cut -c1-330 | sed 's/^/SC > /'; }; }
R='^TestARetryOfAMentionGoesOutInItsOwnMode$'; P='^TestThePrivateRulePassesADirectPostToItsOwnSession$'; N='^TestALaterReleasesAttemptEndsNoSessionsCopy$'; RT='^TestAnAttemptTheLaterReleaseTakesDuringABatchFailsNoEvent$'
t retry cmd/dispatch "$R"; t direct cmd/listener "$P"; t nolost $D/outbox "$N"; t race $D/outbox "$RT"
for c in nokey newnumber equalkeys; do t retry-$c cmd/dispatch "$R" "-overlay=$W/retry-$c.json"; done
for c in norule anyunnamed; do t direct-$c cmd/listener "$P" "-overlay=$W/direct-$c.json"; done
for c in decision kept lookup fallback sendit; do t copy-$c $D/outbox "$N" "-overlay=$W/copy-$c.json"; done
echo "SC end"
