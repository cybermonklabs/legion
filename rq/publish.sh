set -u
G=/legion/repos/github.com/cybermonklabs/legion; D=/legion/scratch/tmp/rq; C=$(cat $D/head); B=legion/INFRA-10507.ref-queues; cd /legion/scratch/tmp
N=$(git -C $G rev-list --merges --count --first-parent refs/impl8/main..$C); echo "first-parent merges above main: $N"
M=$(git -C $G merge-base refs/impl8/main $C); python3 -I $D/fill.py $C $M || exit 3
grep -q '@@' $D/body.out.md && { echo "open slot"; exit 3; }
/usr/local/bin/gitleaks detect --no-git --redact --no-banner -c "$PRIVATE_NAMES_GITLEAKS_CONFIG" --source $D/body.out.md 2>&1 | tail -1
wc -c < $D/body.out.md
timeout 60 gh pr ready --undo 21499 -R cybermonklabs/legion || exit 4
timeout 280 git -C $G push origin $C:refs/heads/$B 2>&1 | grep -v '^remote' | tail -2
[ "$(timeout 40 git -C $G ls-remote origin refs/heads/$B | cut -f1)" = "$C" ] || { echo "origin does not hold $C"; exit 5; }
echo "origin holds $C"
timeout 60 gh pr edit 21499 -R cybermonklabs/legion --body-file $D/body.out.md || exit 6
timeout 60 gh pr ready 21499 -R cybermonklabs/legion || exit 7
timeout 40 gh pr view 21499 -R cybermonklabs/legion --json isDraft,headRefOid,mergeable,body --jq '"draft=\(.isDraft) head=\(.headRefOid) mergeable=\(.mergeable) checks=\(.body|split("\n")|map(select(startswith("Checks:")))|.[0])"'
