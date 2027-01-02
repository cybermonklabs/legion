cd /legion/scratch/tmp/talks; L=$(cat landing6.txt); C=$(cat lost.txt)
up() { for i in 1 2 3 4 5; do timeout 400 git -C /legion/scratch/tmp/join push -q -f origin "$1:refs/heads/INFRA-10516/$2" 2>&1 | tail -2; [ "$(git -C /legion/scratch/tmp/join ls-remote origin "refs/heads/INFRA-10516/$2" | cut -f1)" = "$1" ] && { echo "pushed $2 $1"; return 0; }; done; echo "NOT pushed $2"; return 1; }
again() { n=$1; shift; for i in 1 2 3; do bash remote.sh $n "$@" > $n.out 2>&1; grep -q 'exit 70' $n.out || break; done; echo "## $n"; head -1 $n.out; }
two() { again $1 $2 --bazel //packages/envoy/cmd/dispatch:dispatch_twobuild_previous_test --test-arg '-test.run=^(TestBothBuildsMarkConversationsAtOnce|TestConversationMarksOfTheReleaseBeforeCrossTheMigration)$' --deadline 5400 --tail 300; grep -aE 'FAILED|Executed' $1.out | cut -c1-200; grep -aE -- '--- FAIL|twobuild_conversation_marks_test.go:[0-9]+:|the one client of another person' remote-$1.log | sort -u | cut -c1-420 | head -14; }
up $L scratch-talks-landing && up $C scratch-talks-control-lost
( again gaps $L --sh "$(cat gaps-pod.sh)" --cpus 16 --mem 32Gi --postgres-cpus 4 --deadline 5400 --tail 400; grep -aE '^vet|^RUN|--- |_test.go:|SWAP|^ok|^FAIL' remote-gaps.log | cut -c1-420 | head -120 ) &
sleep 2; two gaps-two $L & sleep 2; two gaps-lost $C & wait
