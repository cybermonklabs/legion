#!/usr/bin/env bash
set -euo pipefail
main=6c8242e49ed8ef449f7626c181b7c789197581bb
accepted=709e452eadc3dc77f12219d859285237cb2ccfe9
for dep in b63ca0b831bec030ebca294a6666d6e6c734ffc3 a971e6f599bd28c50f199fbd7a04132a16310bfb 0b3c10378fba7bf0cc75dfd4a71ceeb34f7b17f8; do
  git merge-base --is-ancestor "$dep" "$main"
done
tree=$(git merge-tree --write-tree "$main" "$accepted")
time=$(git show -s --format=%cI "$main")
revision() {
  GIT_AUTHOR_DATE="$time" GIT_COMMITTER_DATE="$time" git -c user.name='Dispatch private verification' \
    -c user.email='verify@localhost' commit-tree "$tree" "$@"
}
merge=$(revision -p "$main" -p "$accepted" -m 'Private exact current main with approved task 57')
transport=$(revision -p "$main" -m 'Verification transport for exact current-main task 57 tree')
test "$(git rev-parse "$merge^{tree}")" = "$(git rev-parse "$transport^{tree}")"
git update-ref refs/heads/private/reminder-merged "$transport"
git bundle create proof/merged.bundle refs/heads/private/reminder-merged "^$main"
printf '%s\n' "$transport" > proof/merged-ref
printf '%s\n' "$tree" > proof/merged-tree
printf 'main %s\naccepted %s\nmerge %s\ntransport %s\ntree %s\n' "$main" "$accepted" "$merge" "$transport" "$tree"
git bundle verify proof/merged.bundle
sha256sum proof/merged.bundle
