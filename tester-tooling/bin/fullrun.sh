#!/usr/bin/env bash
# fullrun.sh HEAD TAG: the tester's full set at HEAD. Queues the head's check targets at once, then makes the
# controls on HEAD (merge-tree carry, rule carries for the conflicting ones), maps them to the targets that
# must fail, runs the git-only checks, pushes the controls as one octopus ref (the leak check costs per ref), and queues the controls and the
# builds Jobs of the non-test parts. c-owning's targets come from its query Job (cowning-list.py adds them).
set -u
d=$TMPDIR/tester9444
R=/legion/workspaces/cybermonklabs/legion/infra-9444
H=$1 TAG=$2
cd "$d" || exit 2
timeout 600 git -C "$R" fetch -q origin legion/INFRA-9444 main || exit 2
B=$(git -C "$R" merge-base origin/main "$H")
echo "HEAD $H BASE $B"
git -C wt3 checkout -q --detach -f "$H" && git -C wt3 clean -qfd || exit 2
python3 bin/headlist.py "$H" "$TAG" || exit 2
nohup env RT_SLOTS=16 MAX=24 bin/queue "lists/$TAG-head.txt" > "logs/queue-$TAG-head.out" 2>&1 &
Q="curl -fsSL -o /tmp/bazelisk https://github.com/bazelbuild/bazelisk/releases/download/v1.31.0/bazelisk-linux-amd64 && echo '37c6c243a5a0d2cb6a16a74012c108c47ae9eb5c0455251881e66e7f393a4ce1  /tmp/bazelisk' | sha256sum -c - && chmod +x /tmp/bazelisk && mkdir -p /tmp/bzbin && ln -sf /tmp/bazelisk /tmp/bzbin/bazel && export PATH=/tmp/bzbin:\$PATH BAZEL=bazel && echo $(base64 -w0 bin/cowning-query.py) | base64 -d > /tmp/cwq.py && python3 /tmp/cwq.py $B"
nohup bin/shjob "$TAG-cowning-query" "$H" 12Gi "$Q" > /dev/null 2>&1 &
pkill -f 'bin/autoretry.py' ; nohup python3 bin/autoretry.py "$TAG" "k$TAG" >> logs/autoretry.out 2>&1 &
grep -v -E '^(apply-base-command|scope-holdrecord) ' ctl-names.txt > "ctl-names-$TAG.txt"
bin/rebase-ctl.sh "ctl-names-$TAG.txt" "$H" "ctl-commits-$TAG.txt" | tee "logs/rebase-$TAG.out"
conflicts=$(awk '$1=="CONFLICT"{print $2}' "logs/rebase-$TAG.out")
python3 bin/carry.py "$H" "ctl-commits-$TAG.txt" apply-base-command $conflicts || exit 2
python3 bin/mkctl-targets.py "$H" "k$TAG" "ctl-commits-$TAG.txt" "lists/k$TAG-ctl.txt" | tee "logs/mkctl-$TAG.out"
bin/gitchecks.sh "$H" "gitchecks-$TAG" "ctl-commits-$TAG.txt" | tee "logs/gitchecks-$TAG.out"
ps=()
while read -r n c; do ps+=(-p "$c"); done < "ctl-commits-$TAG.txt"
o=$(git -C "$R" -c user.name=tester -c user.email=tester@invalid commit-tree "$(git -C "$R" rev-parse "$H^{tree}")" "${ps[@]}" -m "scratch: INFRA-9444 tester controls at $H, one ref holding each (never merge)")
s=$(date +%s)
git -C "$R" push origin "+$o:refs/heads/scratch/INFRA-9444/t$TAG-controls" > "logs/push-$TAG.log" 2>&1
echo "push rc=$? $(( $(date +%s) - s ))s octopus $o of $(( ${#ps[@]} / 2 )) controls"
nohup env RT_SLOTS=16 MAX=24 bin/queue "lists/k$TAG-ctl.txt" > "logs/queue-k$TAG-ctl.out" 2>&1 &
bin/podjobs.sh "k$TAG" "$H" "ctl-commits-$TAG.txt" &
echo "queued $(date -u +%T)"
