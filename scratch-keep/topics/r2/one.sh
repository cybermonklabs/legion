# one.sh: one binary (one-3.test) of my tree with the probes, for the table of the rival, the search three events deep and the slow orders.
R=/legion/scratch/tmp/infra9024-r12.Vz7asB/topics/packages/envoy; O=/legion/scratch/tmp/core62/topics/r2; N=$R/nativeclient
sed 's/^\t\tdepth := 2$/\t\tdepth := searchDepth()/' $N/follows_test.go > $O/one_follows_test.go; grep -c 'searchDepth' $O/one_follows_test.go
printf 'package nativeclient\n\nimport "os"\n\nfunc searchDepth() int {\n\tif os.Getenv("THREE") != "" {\n\t\treturn 3\n\t}\n\treturn 2\n}\n' > $O/one_depth_test.go
cat > $O/hook.py <<'P'
import sys
for p in sys.argv[1:]:
    s=open(p).read()
    a='func (w *followWorld) happens(event string) (happened bool) {\n'; assert s.count(a)==1,p
    s=s.replace(a,a+'\tdefer func() {\n\t\tif happened && showStep != nil {\n\t\t\tshowStep(w, event)\n\t\t}\n\t}()\n')
    a='\t\tcase a.ends:\n\t\t\tw.heard'; assert s.count(a)==1,p
    s=s.replace(a,'\t\tcase a.isRemoved:\n\t\t\tw.heard = append(w.heard, "removed "+short(a.topic))\n'+a); open(p,'w').write(s)
P
python3 $O/hook.py $O/one_follows_test.go
echo "{\"Replace\":{\"$N/follows_test.go\":\"$O/one_follows_test.go\",\"$N/zz_depth_test.go\":\"$O/one_depth_test.go\",\"$N/zz_loop_test.go\":\"$O/loop_test.go\",\"$N/zz_trace_test.go\":\"$O/trace_test.go\",\"$N/zz_heard_test.go\":\"$O/heard_test.go\",\"$N/zz_steps_test.go\":\"$O/steps_test.go\"}}" > $O/one.json
cd $R; rm -f $O/one-3.test; ( flock 8; GOWORK=off GOFLAGS=-p=2 GOMEMLIMIT=2GiB go test -c -vet=off -overlay $O/one.json -o $O/one-3.test ./nativeclient 8>&- 2>&1 | head -30 ) 8>/legion/scratch/tmp/infra9024-compile6.lock; ls -la $O/one-3.test | cut -c20-
