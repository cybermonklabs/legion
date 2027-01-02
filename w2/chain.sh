# chain.sh: the second wave at w2/head: the vet, then Y2, then Y3, one Job at a time
export LEGION_REMOTE_TEST_SRC_BUNDLE=off REF=$(cat /legion/scratch/tmp/w2/head); cd /legion/scratch/tmp/rq
[ "$(git -C /legion/repos/github.com/cybermonklabs/legion ls-remote origin refs/heads/scratch/INFRA-10507-w2-refs | cut -f1)" = "$REF" ] || { echo "origin does not hold $REF"; exit 6; }
echo "== vet at $REF"; bash rt.sh VETW2 --tail 200 --cpus 16 --cpu-request 12 --mem 48Gi --work-disk 96Gi --sh "$(cat vet.sh)" | tail -4 | cut -c1-250
grep -aE '^== .*exit|^== bad' VETW2.log | cut -c1-160
grep -qa '^== bad=0' VETW2.log || { echo "vet failed: stop"; grep -av '^==' VETW2.log | tail -40 | cut -c1-250; exit 1; }
for y in Y2 Y3; do echo "== $y"; bash ../w2/y.sh $y | tail -2 | cut -c1-250; grep -aE 'Executed [0-9]+ out of' $y.log | tail -1; grep -aoE '(FAIL|TIMEOUT): //\S+' $y.log | sort -u | cut -c1-160; done
