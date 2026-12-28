# The tests larger than small that this head reaches, as ci selects them, each run once and uncached at the head.
source "$here/selection.sh"
flags=(--config=ci --remote_download_outputs=toplevel --noshow_progress --local_resources=cpu=4 --local_resources=memory=7992)
sed -E 's/^/"/; s/$/"/' "$out/selected-head.txt" | tr '\n' ' ' > "$work/set.txt"
printf 'let t = tests(set(%s)) in attr(size, "medium|large|enormous", $t) except attr(tags, "\\bmanual\\b", $t)' "$(< "$work/set.txt")" > "$work/query.txt"
bz 1800 query --query_file="$work/query.txt" > "$out/medium.txt" 2> "$out/medium-query.log" || fail "no sizes: $(tail -3 "$out/medium-query.log")"
printf 'let t = tests(set(%s)) in $t' "$(< "$work/set.txt")" > "$work/query-all.txt"
say "MEDIUM $(wc -l < "$out/medium.txt") of $(bz 1800 query --query_file="$work/query-all.txt" 2> /dev/null | wc -l) selected tests are larger than small: $(tr '\n' ' ' < "$out/medium.txt")"
[[ -s $out/medium.txt ]] || { say "MEDIUM none to run"; return 0; }
code=0
mapfile -t medium < "$out/medium.txt"
bz 9000 test "${flags[@]}" --keep_going --nocache_test_results --test_size_filters= --test_output=errors "${medium[@]}" > "$out/medium.log" 2>&1 || code=$?
say "MEDIUM run: exit $code; $(grep -E 'Executed [0-9]+ out' "$out/medium.log" | tail -1)"
grep -E '^//' "$out/medium.log" | grep -E 'PASSED|FAILED|TIMEOUT|FLAKY|NO STATUS|SKIPPED' | tr -s ' ' | sort -u | while IFS= read -r line; do say "  MEDIUM $line"; done
