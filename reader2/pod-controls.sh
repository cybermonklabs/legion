# in the pod, at the commit of rules/: the fault rows and the model's rules, as built and planted
B=/legion/scratch/tmp/t8535b; cd $B/rules/packages/envoy; R=$B/runs
rm -f internal/roleservice/zz_*.go; cp $B/reader2/zz_acts_test.go $B/reader2/zz_norecord_test.go internal/roleservice/
go test -count=1 -p 1 -run '^(TestZZAFaultAtEachCallOfTheOtherActs|TestZZALostMailboxAfterASendWithoutItsOutcome)$' -v ./internal/roleservice > $R/acts-built.log 2>&1; echo "acts built exit $?"
python3 -I $B/reader2/plant_acts.py > $R/acts-planted.log 2>&1; echo "acts planted done $?"
rm -f internal/roleservice/zz_*.go
export PATH=$B/quint-bin:$PATH QUINT_HOME=$B/quint-home
go test -count=1 -p 1 -run '^TestTheRulesFollowTheModel$' -v ./modelreplay/roleservice > $R/rules-built.log 2>&1; echo "rules built exit $?"
python3 -I - <<'P'
f='rolelease/act.go'; s=open(f).read(); a="h != nil && h.Session == by.Session && f.Lease.Epoch == epoch:"; assert s.count(a)==1; open(f,'w').write(s.replace(a,"h != nil:"))
P
go test -vet=off -count=1 -p 1 -run '^TestTheRulesFollowTheModel$' -v ./modelreplay/roleservice > $R/rules-planted.log 2>&1; echo "rules planted exit $?"
git checkout -q -- rolelease/act.go; git log -1 --format='at %H'; git status --short
grep -aE 'FACT (a hard|the)|^ *--- ' $R/acts-built.log | head -14; grep -aE '^PLANT|_test.go:[0-9]+:' $R/acts-planted.log | grep -v FACT | cut -c1-300 | awk '/^PLANT/{n=0} n++<3'; grep -ahE '^--- |^(ok|FAIL)|the model says|declared and not used|\.go:[0-9]+:[0-9]+:' $R/rules-built.log $R/rules-planted.log | cut -c1-260 | head -12
