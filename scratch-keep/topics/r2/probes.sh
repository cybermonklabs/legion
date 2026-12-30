# probes.sh PATTERN: the reviewer's plays of d8f26ef0 on my tree (or, with BASE=1, on 68e798c9). KEEP=1 keeps the binary. RUNS, LEN, SEED, SECONDS go to his searches.
R=/legion/scratch/tmp/infra9024-r12.Vz7asB/topics/packages/envoy; T=/legion/scratch/tmp/core62/topics; O=$T/r2; P=/legion/scratch/tmp/core62/gaps/review-d8f2/probes; B=$O/probes${BASE:+-base}.test
if [ -z "$KEEP" ]; then python3 - "$R" "$T" "$P" "$O" "$BASE" <<'X'
import json,os,sys
R,T,P,O,base=sys.argv[1:]; N=R+'/nativeclient/'; rep={N+'zz_'+n:P+'/'+n for n in os.listdir(P)}
if base:
    for n in os.listdir(T+'/v45base'):
        if n.endswith('.go'): rep[N+n]=T+'/v45base/'+n
json.dump({'Replace':rep},open(O+'/probes.json','w'))
X
cd $R; rm -f $B; ( flock 8; GOWORK=off GOFLAGS=-p=2 GOMEMLIMIT=2GiB go test -c -vet=off -overlay $O/probes.json -o $B ./nativeclient 8>&- 2>&1 | head -30 ) 8>/legion/scratch/tmp/infra9024-compile6.lock; fi
cd $R/nativeclient; $B -test.run "$1" -test.v 2>&1 | sed -E 's/^ *zz_[a-z_]*_test.go:[0-9]+: //'
