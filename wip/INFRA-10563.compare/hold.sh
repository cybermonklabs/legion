set -euo pipefail
# hold.sh <commit>...: add scratch commits as parents of the holder branch and push it
cd "$TMPDIR/impl/compare"
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_COMMITTER_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com' GIT_COMMITTER_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'
p=(-p holder); for c in "$@"; do p+=(-p "$c"); done
h=$(printf 'Scratch: hold trial commits\n\nOmp-Session: 01a2d45a-0a32-7215-bdf4-25dbba53660d\nLegion-Role: implementer\n' | git commit-tree 'holder^{tree}' "${p[@]}")
git update-ref refs/heads/holder "$h"; git push origin "$h:refs/heads/legion/INFRA-10563.trials" 2>&1 | tail -2
