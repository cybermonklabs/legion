# lists the files of the reading-words copy that differ from commit $1 in packages/envoy/internal/dispatch
set -uo pipefail
G=$(git -C $LEGION_WORKSPACE rev-parse --path-format=absolute --git-common-dir); W=/legion/workspaces/cybermonklabs/legion/infra-8402.reading-words
export GIT_INDEX_FILE=$TMPDIR/rw/wip.index; rm -f $GIT_INDEX_FILE
git --git-dir=$G read-tree $1
git -c core.fileMode=false -c core.autocrlf=false --git-dir=$G --work-tree=$W diff-files --name-status -- packages/envoy/internal/dispatch | grep -v '^D' 
git --git-dir=$G --work-tree=$W ls-files --others -- packages/envoy/internal/dispatch | sed 's/^/NEW\t/'
