# The replay parsers: before (/work/second) and after, each alone; the bytes; what an edit reruns; the tests; the peak.
flags=(--config=ci --remote_download_outputs=toplevel --noshow_progress --jobs=8 --local_resources=cpu=4 --local_resources=memory=7992
  "--modify_execution_info=(RepositoryParsers|ServedParsers|RepositoryParsersPlan|ServedParsersPlan)=+no-remote-cache")
p=//packages/pi-legion
[[ -d /work/second ]] || fail "no base tree"
after=$root before=/work/second
python3 "$here/anon.py" "$out/anon.jsonl" & sampler=$!
trap 'kill $sampler 2> /dev/null' EXIT
cpu() { awk '/^usage_usec/ {print int($2 / 1000000)}' /sys/fs/cgroup/cpu.stat; }
one() { # <before|after> <name> <bazel arguments>...
  local tree=$1 label=$1_$2 start used code=0
  shift 2
  sleep 3
  start=$(date +%s) used=$(cpu)
  root=${!tree} bz 7200 "$@" --execution_log_json_file="$out/$label-exec.json" > "$out/$label.log" 2>&1 || code=$?
  say "$label: exit $code, $(($(date +%s) - start)) s, $(($(cpu) - used)) CPU s, held $(python3 "$here/anon.py" peak "$out/anon.jsonl" "$start" "$(date +%s)") MB; $(grep -E 'processes:|Executed [0-9]+ out' "$out/$label.log" | tr '\n' ' ') $(grep -hE '^seedcache:' "$out/$label.log" | tr '\n' ' ')"
  [[ $code == 0 ]] || grep -vE '^(INFO|Loading|Analyzing)' "$out/$label.log" | cut -c1-600 | tail -n 50
  python3 "$here/spawns.py" "$out/$label-exec.json" | tail -8
  grep -E '^//' "$out/$label.log" | cut -c1-160
  return 0
}
common=(@go_module_proxy//:proxy @go_module_proxy_served//:proxy @bun//:bun @bun_checkout//:install //bazel/tools:go)
one before parts build "${flags[@]}" "${common[@]}"
one after parts build "${flags[@]}" "${common[@]}" //bazel/go/internal/seedcache
one after seed build "${flags[@]}" --check_visibility=false //packages/envoy:pi_legion_parser_seed
one before repository build "${flags[@]}" "$p:repository_parsers"
one before served build "${flags[@]}" "$p:served_parsers"
one after repository build "${flags[@]}" "$p:repository_parsers"
one after served build "${flags[@]}" "$p:served_parsers"
where() { (root=$1 bz 300 info --config=ci bazel-bin 2> /dev/null); }
old=$(where "$before") new=$(where "$after")
for name in repository_parsers served_parsers; do
  (cd "$old/packages/pi-legion/$name" && find -L . -type f -exec sha256sum {} + | sort -k2) > "$out/$name.before"
  (cd "$new/packages/pi-legion/$name" && find -L . -type f -exec sha256sum {} + | sort -k2) > "$out/$name.after"
  if [[ -s $out/$name.before ]] && cmp -s "$out/$name.before" "$out/$name.after"; then say "SAME BYTES $name: $(wc -l < "$out/$name.before") files"; else say "DIFFERENT BYTES $name"; diff "$out/$name.before" "$out/$name.after" | head -12; fi
done
edited=$(ls "$after"/packages/contracts/src/*.ts | grep -v test | head -1)
printf '\n// an edit\n' >> "$edited"
one after an_edit_of_contracts build "${flags[@]}" "$p:repository_parsers" "$p:served_parsers"
git -C "$after" checkout -q -- "$edited"
glue=$after/packages/pi-legion/scripts/skill-scenarios/dispatch-blocks.go
printf '\n// an edit\n' >> "$glue"
one after an_edit_of_the_glue build "${flags[@]}" "$p:repository_parsers" "$p:served_parsers"
git -C "$after" checkout -q -- "$glue"
broken=$after/packages/pi-legion/scripts/skill-scenarios/dispatch-blocks.go
printf '\nvar broken int = "a string"\n' >> "$broken"
one after a_glue_that_does_not_compile build "${flags[@]}" --keep_going "$p:repository_parsers"
say "NAMED: $(grep -hE 'cannot use "a string"|with the files the plan adds' "$out/after_a_glue_that_does_not_compile.log" | cut -c1-300 | sort -u | tr '\n' '|')"
git -C "$after" checkout -q -- "$broken"
one after served_again build "${flags[@]}" "$p:served_parsers"
one after tests test "${flags[@]}" --test_size_filters= --keep_going --build_tests_only "$p:bun_test_replay" "$p:bun_test" "$p:typecheck"
kill $sampler 2> /dev/null
