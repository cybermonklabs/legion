# usage: record.sh <head> <check>...: records only if #19752 stands at that head
set -u; H=$1; shift
N=$(legion gh pr view 19752 -R cybermonklabs/legion --json headRefOid,mergeable,state -q '[.headRefOid,.mergeable,.state]|@tsv'); echo "head $N"
case "$N" in $H*) ;; *) echo "the pull request does not stand at $H"; exit 1;; esac
for c in "$@"; do
  dispatch result --issue INFRA-8535 --check $c --commit $H --verdict pass --surface cli --run-file $c.run --observed-file $c.observed --negative-control-file $c.negative 2>&1 | tail -6 | cut -c1-400; echo "== $c exit ${PIPESTATUS[0]}"
done
