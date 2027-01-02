#!/usr/bin/env bash
# commit.sh <base sha> [limit] : the base with my page test in the place of busy-server.e2e.ts and a server limit of two documents.
set -euo pipefail
# CLONE is a clone that holds <base sha>.
here=$(cd "$(dirname "$0")" && pwd) base=$1 limit=${2:-1500000}
cd "${CLONE:?}"
export GIT_AUTHOR_NAME='legion-tester[bot]' GIT_AUTHOR_EMAIL='legion-tester[bot]@users.noreply.github.com' GIT_COMMITTER_NAME='legion-tester[bot]' GIT_COMMITTER_EMAIL='legion-tester[bot]@users.noreply.github.com'
export GIT_NO_LAZY_FETCH=1 GIT_INDEX_FILE=$here/index
E=packages/dispatch/e2e
curl -fsS "https://raw.githubusercontent.com/cybermonklabs/legion/$base/$E/run-server.sh" -o "$here/run-server.sh"
[[ $(grep -c '^  DISPATCH_INSECURE_COOKIE=1 \\$' "$here/run-server.sh") == 1 ]]
sed -i 's|^  DISPATCH_INSECURE_COOKIE=1 \\$|&\n  DISPATCH_OPEN_DOCUMENTS_LIMIT='$limit' \\|' "$here/run-server.sh"
git read-tree "$base"
printf '100644 %s\t%s\n100755 %s\t%s\n' "$(git hash-object -w "$here/busy-server.e2e.ts")" $E/busy-server.e2e.ts "$(git hash-object -w "$here/run-server.sh")" $E/run-server.sh | git update-index --index-info
root=$(git write-tree --missing-ok); rm -f "$GIT_INDEX_FILE"
c=$(git commit-tree "$root" -p "$base" -m 'a test of main, never to merge')
git diff-tree -r "$base" "$c"
git update-ref "refs/heads/${BRANCH:?}" "$c"; echo "$c" | tee "$here/commit"
