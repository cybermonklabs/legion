# abr-commit.sh <parent> <message file> <keep ref> <dir> <file>...: one commit on <parent> with the files of <dir>, kept under <keep ref>.
cd /legion/scratch/tmp/clones/presence-write || exit 1
g=/opt/legion/bin/git; P=${1:?}; M=${2:?}; K=${3:?}; R=${4:?}; shift 4
W=$(mktemp -d /legion/scratch/tmp/abr-commit.XXXXXX); export GIT_INDEX_FILE=$W/index
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'
export GIT_COMMITTER_NAME="$GIT_AUTHOR_NAME" GIT_COMMITTER_EMAIL="$GIT_AUTHOR_EMAIL"
$g read-tree "$P" || exit 1
for f in "$@"; do O=$($g hash-object -w "$R/$f") && $g update-index --add --cacheinfo "100644,$O,$f" || exit 1; done
T=$($g write-tree) && C=$($g commit-tree "$T" -p "$P" -F "$M") || exit 1
$g update-ref "$K" "${C:?}"; rm -r "$W"; echo "commit $C at $K"; $g diff --stat "$P" "$C" | cat; $g diff --check "$P" "$C"
