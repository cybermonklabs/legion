# trial.sh <commit>: build, vets, generators and checks of the landing head on the group's final tree
cd /legion/scratch/tmp/talks; M=$1; B=INFRA-10516/scratch-talks-trial
for i in 1 2 3 4 5; do timeout 600 git -C /legion/scratch/tmp/join push -q -f origin "$M:refs/heads/$B" 2>&1 | tail -2; [ "$(git -C /legion/scratch/tmp/join ls-remote origin refs/heads/$B | cut -f1)" = $M ] && { echo "pushed $M"; break; }; done
for i in 1 2 3; do bash remote.sh gen-trial $M --sh "$(cat gen.sh)" --artifacts /work/art --cpus 16 --mem 48Gi --postgres-cpus 2 --deadline 5400 --tail 400 > gen-trial.out 2>&1; grep -q 'exit 70' gen-trial.out || break; done
head -1 gen-trial.out; grep -aE ' exit [0-9]+$|gen.patch|^FAIL|^--- FAIL|^# |\.go:[0-9]+:[0-9]+:' remote-gen-trial.log | cut -c1-260 | head -60
