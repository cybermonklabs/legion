set -euo pipefail
# clean-commits.sh: main with #22326 as one commit, then the third part and part four as one commit each, without wip/
cd "$TMPDIR/impl/compare"
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_COMMITTER_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com' GIT_COMMITTER_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'
trailer=$'\n\nOmp-Session: 01a2d45a-0a32-7215-bdf4-25dbba53660d\nLegion-Role: implementer'
judge=438c99379f7c3f431440b95fbe1314678aedbd0e
M=${1:-$(git rev-parse origin/main)}
if [ "${LANDED:-0}" = 1 ]; then X=$M; else
  T=$(git merge-tree --write-tree "$M" $judge) || { echo "main and #22326 conflict"; exit 1; }
  X=$(git commit-tree "$T" -p "$M" -m "Scratch: #22326 on main$trailer")
fi
T3=$(bash ../third-commit.sh "$X" pr3)
A=$(git commit-tree "$T3" -p "$X" -m "Judge each pull request on new texts, with an editor for each side

Each run makes 400 new texts from a seed of the base's builds, and reads each side
with its own editor. A text fails only where the base answered the same question
right. INFRA-10563.$trailer")
T4=$(bash ../third-commit.sh "$X" pr4)
B=$(git commit-tree "$T4" -p "$A" -m "Judge what the page's editor writes, and documents that only a page can make

Both sides read back the text that the page's editor writes, and a document that
does not come back is a fault. A run that fails prints the shortest text of each
fault. INFRA-10563.$trailer")
echo "$M $X $A $B"
