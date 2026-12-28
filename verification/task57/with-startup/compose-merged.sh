#!/usr/bin/env bash
set -euo pipefail
main=5cedd85fc028e6b9c8171f6eb8d744b2fef1b5a6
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
startup=ec4bbb447ac4f8d652dbbfa481db45644e930e8a
pre="$merge"
tree=$(git merge-tree --write-tree "$pre" "$startup")
merge=$(revision -p "$pre" -p "$startup" -m 'Private exact task 57 with approved startup correction')
printf 'current main with task 57 %s\nstartup %s\n' "$pre" "$startup"
transport=$(revision -p "$main" -m 'Verification transport for exact current-main task 57 tree')
test "$(git rev-parse "$merge^{tree}")" = "$(git rev-parse "$transport^{tree}")"
git update-ref refs/reminder-proof/5cedd85fc028e6b9c8171f6eb8d744b2fef1b5a6-startup "$transport" ""
git bundle create /work/src/legion/ReminderView/proof/with-startup.TGxqE9nY/merged.bundle refs/reminder-proof/5cedd85fc028e6b9c8171f6eb8d744b2fef1b5a6-startup "^$main"
printf '%s\n' "$transport" > /work/src/legion/ReminderView/proof/with-startup.TGxqE9nY/merged-ref
printf '%s\n' "$tree" > /work/src/legion/ReminderView/proof/with-startup.TGxqE9nY/merged-tree
printf 'main %s\naccepted %s\nmerge %s\ntransport %s\ntree %s\n' "$main" "$accepted" "$merge" "$transport" "$tree"
git bundle verify /work/src/legion/ReminderView/proof/with-startup.TGxqE9nY/merged.bundle
sha256sum /work/src/legion/ReminderView/proof/with-startup.TGxqE9nY/merged.bundle
