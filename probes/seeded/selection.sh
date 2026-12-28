# ci.yaml's own selection of the commit under the scratch commit, against the base that base.txt names,
# with the control of an unchanged tree, which must select nothing.
base=$(< "$here/base.txt")
change=$(git -C "$root" rev-parse HEAD^)
curl -fsSL -o "$work/bin/bazel-diff" https://github.com/Tinder/bazel-diff/releases/download/v81.1.0/bazel-diff-rust-linux-amd64 &&
  echo "49fcf45491240eb414503f43fda673ffb310b05043dbf52b629f96bb1a57151e  $work/bin/bazel-diff" | sha256sum -c --quiet && chmod +x "$work/bin/bazel-diff" || fail "no bazel-diff"
say "shared inputs that changed: [$(cd "$root" && python3 .github/scripts/ci-selection-inputs.py shared "$base" "$change" | tr '\n' ' ')]"
for tree in base head; do
  commit=$base
  [[ $tree == head ]] && commit=$change
  git -C "$root" worktree add --quiet --detach "$work/$tree" "$commit" || fail "no worktree of $commit"
done
diffed() { # <seconds> <bazel-diff argument>...
  local seconds=$1
  shift
  (cd "$work" && env -i PATH="$work/bin:/usr/local/bin:/usr/bin:/bin" HOME="$work/home" USER=runner TMPDIR="$work/tmp" CI=true GITHUB_ACTIONS=true \
    timeout --kill-after=30s "$seconds" bazel-diff "$@")
}
hashes() { # <tree> <output> <argument>...
  local tree=$1 to=$2
  shift 2
  diffed 3000 generate-hashes --workspacePath "$work/$tree" --bazelPath "$work/bin/bazel" --bazelStartupOptions=--batch \
    --bazelStartupOptions="--output_base=$work/diff-$tree" --bazelCommandOptions=--config=ci --partialGraph "$@" "$to" > "$out/$(basename "$to").log" 2>&1 ||
    { tail -20 "$out/$(basename "$to").log"; fail "no hashes of $tree"; }
}
hashes base "$work/base.json"
say "hashes of the base $base"
hashes head "$work/head.json" --baseHashes "$work/base.json" --partialGraphRebuildPattern go.mod,go.sum,go.work.sum
say "hashes of the change $change"
hashes base "$work/same.json" --baseHashes "$work/base.json" --partialGraphRebuildPattern go.mod,go.sum,go.work.sum
for final in head same; do
  diffed 600 get-impacted-targets --startingHashes "$work/base.json" --finalHashes "$work/$final.json" --targetType Rule --output "$out/selected-$final.txt"
  say "SELECTED $final: $(wc -l < "$out/selected-$final.txt") patterns"
done
sed -E 's/:.*//' "$out/selected-head.txt" | sort | uniq -c | sort -rn | head -60
