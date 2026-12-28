# //packages/pi-legion:bun_test in this tree and in the second one, each once and uncached.
flags=(--config=ci --remote_download_outputs=toplevel --noshow_progress --jobs=8 --local_resources=cpu=4 --local_resources=memory=7992)
first=$root
for tree in "$first" /work/second; do
  [[ -d $tree ]] || continue
  label=$(git -C "$tree" rev-parse --short HEAD)
  code=0
  root=$tree bz 5400 test "${flags[@]}" --cache_test_results=no --test_output=errors //packages/pi-legion:bun_test > "$out/buntest-$label.log" 2>&1 || code=$?
  say "BUN $label ($(git -C "$tree" log -1 --format=%s | cut -c1-60)): exit $code, $(grep -E '^//packages/pi-legion:bun_test ' "$out/buntest-$label.log" | tr -s ' ')"
  say "BUN $label fails: $(grep -oE '\(fail\) .*' "$out/buntest-$label.log" | sed 's/ \[[0-9.]*ms\]//' | sort -u | tr '\n' '|' | cut -c1-900)"
  root=$tree bz 120 shutdown > /dev/null 2>&1
done
