# Each seed built twice: which entry differs, and in what.
flags=(--config=ci --check_visibility=false --remote_download_outputs=toplevel --noshow_progress --jobs=8 --local_resources=cpu=4 --local_resources=memory=7992)
seeds=(//packages/envoy/scripts:forced_order_seed //packages/envoy/scripts:lastseqfault_seed //packages/envoy/internal/dispatch/api:counted_walk_seed)
bz 5400 build "${flags[@]}" "${seeds[@]}" > "$out/first.log" 2>&1 || fail "no seeds: $(tail -5 "$out/first.log")"
execroot=$(bz 300 info --config=ci execution_root 2> /dev/null)
path() { printf '%s/%s' "$execroot" "$(bz 600 cquery --config=ci "$1" --output=files 2> /dev/null | head -1)"; }
for seed in "${seeds[@]}"; do cp -RL "$(path "$seed")" "$work/first-${seed##*:}"; done
say "built once"
for round in 1 2; do
  bz 5400 build "${flags[@]}" --modify_execution_info='GoModuleSeed=+no-remote-cache' --action_env=NOTHING=$round "${seeds[@]}" > "$out/again$round.log" 2>&1 || fail "no second seeds"
  say "round $round: $(grep -E 'processes:' "$out/again$round.log")"
  for seed in "${seeds[@]}"; do
    one=$work/first-${seed##*:} two=$(path "$seed")
    diff -rq "$one" "$two/" > "$out/diff-${seed##*:}-$round.txt"
    say "round $round ${seed##*:}: $(wc -l < "$out/diff-${seed##*:}-$round.txt") lines of differences among $(find "$one" -type f | wc -l) files"
    diff "$one/index" "$two/index" | cut -c1-240
    old=$(grep -oE "^Only in $one/[^ ]+: [^ ]+$" "$out/diff-${seed##*:}-$round.txt" | sed 's#^Only in \(.*\): #\1/#' | head -1)
    new=$(grep -oE "^Only in $two/*[^ ]+: [^ ]+$" "$out/diff-${seed##*:}-$round.txt" | sed 's#^Only in \(.*\): #\1/#' | head -1)
    if [[ -f $old && -f $new ]]; then
      ls -l "$old" "$new"
      head -c 300 "$old" | tr -c '[:print:]\n' '.' | head -5
      cmp -l "$old" "$new" | wc -l
      strings -n 6 "$old" > "$work/a"; strings -n 6 "$new" > "$work/b"
      diff "$work/a" "$work/b" | cut -c1-300 | head -40
      cp "$old" "$out/${seed##*:}-$round.old"; cp "$new" "$out/${seed##*:}-$round.new"
    fi
  done
done
