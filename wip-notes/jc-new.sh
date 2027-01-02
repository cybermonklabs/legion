# jc-new.sh <my side> <#22534's side>: a fresh clone jc with the merge started. Earlier solutions come back through rerere, which keeps them in og/rr-cache.
set -u
R=/legion/workspaces/cybermonklabs/legion/infra-10514.old-gone; J=$TMPDIR/og/jc; RR=$TMPDIR/og/rr-cache; mkdir -p $RR; rm -rf $J
git clone -q --shared --no-checkout "$(git -C $R rev-parse --path-format=absolute --git-common-dir)" $J 2>/dev/null; cd $J
rm -rf .git/rr-cache; ln -s $RR .git/rr-cache
git config rerere.enabled true; git config merge.conflictstyle diff3
git config user.name "$(git log -1 --format=%an 88a54ff685cb84a4be4bb568320968937cd76cd7)"; git config user.email "$(git log -1 --format=%ae 88a54ff685cb84a4be4bb568320968937cd76cd7)"
git sparse-checkout set --cone packages/envoy packages/contracts >/dev/null 2>&1
git checkout -q --detach $1 && git merge --no-commit --no-ff $2 2>&1 | grep -E "CONFLICT|Recorded|Resolved" | cut -c1-140
echo "== open"; git diff --name-only --diff-filter=U
