set -euo pipefail
cd /legion/scratch/tmp/impl; G="git -C w-lossj"; N=packages/envoy/internal/cipher/natscallout
for f in decide.go login_end_test.go; do [ "$($G rev-parse refs/keep/alone2-s4join3:$N/$f)" = "$($G rev-parse 6dde15f9426e:$N/$f)" ]; done
bash commit2.sh alone2-s4tmp refs/keep/alone2-s4A3 alone/s4/a $PWD/alone/s4/msg-a.txt $PWD/alone/s4/list-f.txt
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_COMMITTER_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com' GIT_COMMITTER_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'
c=$($G show -s --format=%B refs/keep/alone2-s4A3 | $G commit-tree "refs/keep/alone2-s4tmp^{tree}" -p refs/keep/alone2-s4join3); $G update-ref refs/keep/alone2-s4A4 $c
bash alone/s4/pick.sh alone2-s4B4 refs/keep/alone2-s4B refs/keep/alone2-s4A4
bash commit2.sh alone2-s4C4 refs/keep/alone2-s4B4 alone/s4/c $PWD/alone/s4/msg-c.txt $PWD/alone/s4/list-c.txt
$G -c pack.threads=1 push -q origin +$($G rev-parse refs/keep/alone2-s4C4):refs/heads/legion/INFRA-9351.wip-small4-1
echo pushed; $G log --oneline --no-decorate -4 refs/keep/alone2-s4C4 | cat
bash alone/p4/faults.sh refs/keep/alone2-s4C4 refs/keep/alone2-s4join3
