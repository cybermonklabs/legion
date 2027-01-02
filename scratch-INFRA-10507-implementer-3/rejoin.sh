#!/usr/bin/env bash
set -u
D=$TMPDIR/ds; cd "$LEGION_WORKSPACE" || exit 1
OLDG=fd4236351981e694da252e1e976a4db68b198e3f; OLDJ=533b30f7c2857c6641534b86de144caf303a226f; P=ce17082710541a10d7de6213a56a152088803082
REF=${1:-refs/train/check/g0102-5b}
n=${GIT_CONFIG_COUNT:-0}; export GIT_CONFIG_COUNT=$((n+1)) GIT_CONFIG_KEY_$n=pack.threads GIT_CONFIG_VALUE_$n=1
G=$(git ls-remote origin "$REF" | cut -f1); [ -n "$G" ] || { echo "no $REF yet"; exit 2; }
echo "group $REF $G"
git fetch -q --no-tags --no-auto-maintenance --negotiation-tip=$OLDJ --negotiation-tip=refs/remotes/origin/main origin "$G" 2>&1 | grep -v '^remote' | tail -2; echo "fetch exit ${PIPESTATUS[0]} $(date -u +%T)"
MSG='For tests alone. The pull request merges main once the group is there.

Omp-Session: 01a2d44b-a54a-7858-a89c-0e3837eac146
Legion-Role: implementer'
carry() {
  git merge-tree --write-tree --merge-base=$OLDG "$1" "$G" > "$D/rejoin-$2.out" 2>&1; local rc=$?
  echo "merge $2 exit $rc $(date -u +%T)" >&2; grep CONFLICT "$D/rejoin-$2.out" | cut -c1-200 >&2
  [ $rc = 0 ] && head -1 "$D/rejoin-$2.out"
}
TB=$(carry 2a61e79ee0120eb39846518f2b4544619b4af2ca base) || exit 1
TJ=$(carry $OLDJ join) || exit 1
B=$(printf 'scratch: #20252 joined with the train group g0102-5b (INFRA-10507)\n\n%s\n' "$MSG" | git commit-tree "$TB" -p b4296b2d794783998767776180981f49d06bbb2b -p "$G")
C=$(printf 'scratch: #22780 joined with #20252 and the train group g0102-5b (INFRA-10507)\n\n%s\n' "$MSG" | git commit-tree "$TJ" -p $P -p "$B")
echo "base $B"; echo "join $C"; echo "$G" > "$D/rejoin.group"; echo "$B" > "$D/rejoin.base"; echo "$C" > "$D/rejoin.commit"
git diff --no-renames --name-only "$B" "$C" | sort > "$D/files-rejoin.txt"; echo "paths $(wc -l < "$D/files-rejoin.txt"), as before: $(cmp -s "$D/files-join.txt" "$D/files-rejoin.txt" && echo yes || echo no)"
echo "newest daemon migrations:"; git ls-tree --name-only "$C" packages/daemon/internal/store/migrations/ | grep -oE '[0-9]{14}_[a-z0-9_]+' | sort -u | tail -4
echo "daemon numbers twice: [$(git ls-tree --name-only "$C" packages/daemon/internal/store/migrations/ | grep -oE '[0-9]{14}_[^/]*\.up\.sql' | cut -c1-14 | sort | uniq -d | tr '\n' ' ')]"
