# two-runs.sh: push the landing head and two controls, then the two-build runs, each shard's lines read from its stored logs
cd /legion/scratch/tmp/talks; N=$(cat landing2.txt); C=$(cat control-two.txt); M=$(cat control-muted.txt)
up() { for i in 1 2 3 4 5 6; do [ "$(git -C /legion/scratch/tmp/join ls-remote origin refs/heads/INFRA-10516/$2 | cut -f1)" = $1 ] && return 0; git -C /legion/scratch/tmp/join push origin "+$1:refs/heads/INFRA-10516/$2" 2>&1 | tail -1; done; echo "NOT PUSHED $2"; return 1; }
T=//packages/envoy/cmd/dispatch:dispatch_twobuild_previous_test
run() { n=$1; h=$2; shift 2; for i in 1 2 3; do bash remote.sh $n $h --bazel $T --test-arg -test.v "$@" --deadline 5400 --tail 400 > $n.out 2>&1; grep -q 'exit 70' $n.out || break; done
 u=$(grep -ahoE 'gs://[^ ,]*artifacts.tar.gz' remote-$n.log $n.out | sort -u | head -1); d=art-$n; rm -rf $d; mkdir $d; gcloud storage cp "$u" $d/ >/dev/null 2>&1; tar -xzf $d/artifacts.tar.gz -C $d --no-same-owner
 echo "## $n $h $u"; grep -E "^remote|^[0-9]+://" $n.out | cut -c1-200; find $d -name test.log -path '*testlogs*' | xargs -r grep -hE '^.?--- (PASS|FAIL|SKIP): ' | tr -d '\016\026' | sort | uniq -c > $n.tests; grep -oE -- '--- (PASS|FAIL|SKIP)' $n.tests | sort | uniq -c; grep -E 'FAIL|SKIP|ConversationMarks|MarkConversations|AgentMarksOf' $n.tests; }
up $N scratch-talks-landing && run tb-all $N & sleep 1
( up $C scratch-talks-two && run tb-two $C --test-arg '-test.run=ConversationMarks|MarkConversations' ) & sleep 1
( up $M scratch-talks-muted && run tb-muted $M --test-arg '-test.run=ConversationMarks|MarkConversations' ) & wait
