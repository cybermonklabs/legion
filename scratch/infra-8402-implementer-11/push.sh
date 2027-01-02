# usage: push.sh <refspec>...   pushes from the shared clone with little memory, and tries again when the guard stops it
G=$(git -C $LEGION_WORKSPACE rev-parse --path-format=absolute --git-common-dir)
for n in $(seq 1 12); do
  git -c pack.threads=1 -c pack.window=2 -c pack.windowMemory=16m -c pack.deltaCacheSize=1m -c core.deltaBaseCacheLimit=8m -c core.packedGitLimit=64m -c core.packedGitWindowSize=1m --git-dir=$G push -q origin "$@" 2>$TMPDIR/push.err && { echo "pushed at try $n"; exit 0; }
  tail -1 $TMPDIR/push.err | cut -c1-200; sleep 5
done; exit 1
