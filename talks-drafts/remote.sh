# remote.sh <name> <ref> <args...>: one remote run; the whole log stays in remote-<name>.log
L=/legion/scratch/tmp/talks/remote-$1.log; R=$2; N=$1; shift 2
cd /legion/workspaces/cybermonklabs/legion/infra-10516.talks
"$LEGION_REMOTE_TEST" --ref "$R" "$@" > "$L" 2>&1; echo "remote $N exit $?"
grep -nE '^\s*--- FAIL|^--- (FAIL|PASS|SKIP)|^//.*(PASSED|FAILED|TIMEOUT)|Executed [0-9]+|artifacts.tar.gz' "$L" | cut -c1-220 | tail -40
