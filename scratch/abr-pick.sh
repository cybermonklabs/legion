# abr-pick.sh <commit> <new parent> <keep ref>: <commit> on <new parent> with its own message. It stops at a conflict.
cd /legion/scratch/tmp/clones/presence-write || exit 1
g=/opt/legion/bin/git; c=${1:?}; p=${2:?}; k=${3:?}
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'
export GIT_COMMITTER_NAME="$GIT_AUTHOR_NAME" GIT_COMMITTER_EMAIL="$GIT_AUTHOR_EMAIL"
out=$($g merge-tree --write-tree --name-only --merge-base="$c^" "$p" "$c") || { echo "conflict:"; echo "$out"; exit 1; }
n=$($g log -1 --format=%B "$c" | $g commit-tree "$(echo "$out" | sed -n 1p)" -p "$($g rev-parse "$p")" -F -) || exit 1
$g update-ref "$k" "${n:?}"; echo "commit $n at $k"; $g diff --stat "$p" "$n" | cat
