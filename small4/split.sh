set -euo pipefail
cd /legion/scratch/tmp/impl; G="git -C w-lossj"
frag=packages/envoy/.changes/unreleased/INFRA-9351-small-repairs-4-Fixed-20270102-090000.yaml
later='^(docs/site/src/content/docs/broker/operate.md|packages/envoy/cmd/cipherd/connection_cut(_test)?\.go|packages/envoy/internal/cipher/ends/.*)$'
$G diff --name-only refs/keep/alone2-s4join3 refs/keep/alone2-s4A4 > alone/s4/names.txt
grep -vE "$later" alone/s4/names.txt > alone/s4/list-a2.txt
for f in $(cat alone/s4/list-a2.txt); do mkdir -p "alone/s4/a2/$(dirname $f)"; $G show refs/keep/alone2-s4A4:$f > alone/s4/a2/$f; done
python3 -I - "alone/s4/a2/$frag" <<'P'
import sys
p = sys.argv[1]; t = open(p).read()
a = "\n  Where more ends wait than one look for their NATS connections can find, the secrets broker's log says how\n  many are left.\n"
assert t.count(a) == 1
open(p, "w").write(t.replace(a, ""))
P
cat alone/s4/a2/$frag
cat > alone/s4/msg-a2.txt <<'M'
fix(envoy): a pod that ended during a take-over hands on no grants (INFRA-9351)

The end of each predecessor is read again right before its own move. CI selects the three tests
that read the broker's list of refusal texts where that list alone changes.
M
bash commit2.sh alone2-s4A5 refs/keep/alone2-s4join3 alone/s4/a2 $PWD/alone/s4/msg-a2.txt $PWD/alone/s4/list-a2.txt
bash alone/s4/pick.sh alone2-s4B5 refs/keep/alone2-s4B4 refs/keep/alone2-s4A5
bash alone/s4/pick.sh alone2-s4C5 refs/keep/alone2-s4C4 refs/keep/alone2-s4B5
bash alone/s4/pick.sh alone2-s4E5 refs/keep/alone2-s4E4 refs/keep/alone2-s4C5
# the count in the log, as a commit of its own that stands last
new=packages/envoy/.changes/unreleased/INFRA-9351-ends-left-Added-20270102-090000.yaml
grep -E "$later" alone/s4/names.txt > alone/s4/list-d.txt
for f in $(cat alone/s4/list-d.txt); do mkdir -p "alone/s4/d/$(dirname $f)"; $G show refs/keep/alone2-s4E4:$f > alone/s4/d/$f; done
mkdir -p alone/s4/d/$(dirname $new); echo $new >> alone/s4/list-d.txt
cat > alone/s4/d/$new <<'Y'
kind: Added
body: |-
  Where more ends wait than one look for their NATS connections can find, the secrets broker's log says how
  many are left.
time: 2027-01-02T09:00:00Z
custom:
  Issue: INFRA-9351
Y
cat > alone/s4/msg-d.txt <<'M'
feat(envoy): the log says how many ends no look has found yet (INFRA-9351)

A look finds 20,000 ends at most, the newest first. Where it finds that many, it counts the rest.
M
bash commit2.sh alone2-s4D5 refs/keep/alone2-s4E5 alone/s4/d $PWD/alone/s4/msg-d.txt $PWD/alone/s4/list-d.txt
echo "== the whole against what was green"; $G diff --stat refs/keep/alone2-s4E4 refs/keep/alone2-s4D5
