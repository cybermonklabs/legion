# Are the files that the chain test runs with the same bytes at #14767's parent and head? The four other medium tests beside it.
flags=(--config=ci --remote_download_outputs=toplevel --noshow_progress --test_size_filters= --build_runfile_links)
tests=(packages/daemon/internal/daemon:daemon_step_models_chain_test packages/daemon/internal/daemon:daemon_plugin_pack_test
  packages/envoy/internal/dispatch/pmdoc:pmdoc_counted_test packages/pi-legion:bun_test tools/models/internal/runner:runner_buildgo_test)
head=$(git -C "$root" rev-parse HEAD^)
declare -A at=([head]=$head [parent]=$(git -C "$root" merge-base "$head" "$(< "$here/base.txt")"))
[[ ${at[head]} != "${at[parent]}" ]] || fail "the head is its own parent"
for which in parent head; do
  tree=$work/tree-inputs
  [[ -d $tree ]] || git -C "$root" worktree add --quiet --detach "$tree" "${at[$which]}" || fail "no tree of $which"
  git -C "$tree" checkout --quiet --detach "${at[$which]}" || fail "no checkout of $which"
  root=$tree bz 7200 build "${flags[@]}" --remote_download_outputs=all "${tests[@]/#///}" > "$out/build-$which.log" 2>&1 || fail "$which does not build: $(tail -5 "$out/build-$which.log")"
  bin=$(root=$tree bz 300 info --config=ci bazel-bin 2> /dev/null) # .bazelrc has --symlink_prefix=/: the tree has no bazel-bin
  [[ -d $bin ]] || fail "no bazel-bin of $which: '$bin'"
  for test in "${tests[@]}"; do
    name=${test##*:}
    runfiles=$bin/${test%:*}/$name.runfiles
    [[ -d $runfiles ]] || fail "no runfiles of $which $test"
    (cd "$runfiles" && find -L . -type f ! -name MANIFEST ! -name '*.repo_mapping' ! -name _repo_mapping -print0 | sort -z | xargs -0 sha256sum) > "$out/inputs-$which-$name.txt" 2> "$out/inputs-$which-$name.err"
    [[ -s $out/inputs-$which-$name.txt ]] || fail "$which $name: nothing listed"
    root=$tree bz 300 cquery --config=ci --output=build "//$test" 2> /dev/null | grep -v '^#' > "$out/rule-$which-$name.txt"
    [[ -s $out/rule-$which-$name.txt ]] || fail "$which $name: no rule"
    say "INPUTS $which $name: $(wc -l < "$out/inputs-$which-$name.txt") files, $(wc -l < "$out/inputs-$which-$name.err") unread, list $(sha256sum < "$out/inputs-$which-$name.txt" | cut -c1-16)"
  done
done
for test in "${tests[@]}"; do
  name=${test##*:}
  changed=$(diff "$out/inputs-parent-$name.txt" "$out/inputs-head-$name.txt" | sed -n 's/^[<>] [0-9a-f]*  //p' | sort -u)
  if [[ -z $changed ]]; then say "SAME $name: every file, by name and sha256"; else say "DIFFERENT $name: $(wc -l <<< "$changed") files: $(sed -n '1,8p' <<< "$changed" | tr '\n' ' ')"; fi
  if diff -q "$out/rule-parent-$name.txt" "$out/rule-head-$name.txt" > /dev/null; then say "SAME RULE $name"; else say "DIFFERENT RULE $name: $(diff "$out/rule-parent-$name.txt" "$out/rule-head-$name.txt" | cut -c1-200 | sed -n '1,4p' | tr '\n' ' ')"; fi
done
