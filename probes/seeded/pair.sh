# The replay parsers with go limited to the two CPUs they reserve, and without the limit, in turn on one machine.
cpus=$(($(cut -d' ' -f1 /sys/fs/cgroup/cpu.max) / 100000))
flags=(--config=ci --check_visibility=false --remote_download_outputs=toplevel --noshow_progress --jobs=8 --local_resources=cpu=$cpus --local_resources=memory=7992
  "--modify_execution_info=(RepositoryParsers|ServedParsers)=+no-remote-cache")
p=//packages/pi-legion bzl=packages/pi-legion/scripts/skill-scenarios/served-parsers.bzl
git -C "$root" worktree add --quiet --detach "$work/unlimited" "$(git -C "$root" rev-parse HEAD)" || fail "no second tree"
python3 - "$work/unlimited/$bzl" <<'E'
import sys
text = open(sys.argv[1]).read()
old = '"GOMAXPROCS": str(_build_resources(None, 0)["cpu"]), '
assert text.count(old) == 1
open(sys.argv[1], "w").write(text.replace(old, ""))
E
declare -A at=([limited]=$root [unlimited]=$work/unlimited)
python3 "$here/anon.py" "$out/anon.jsonl" & sampler=$!
trap 'kill $sampler 2> /dev/null' EXIT
cpu() { awk '/^usage_usec/ {print int($2 / 1000000)}' /sys/fs/cgroup/cpu.stat; }
for which in limited unlimited; do
  root=${at[$which]} bz 7200 build "${flags[@]}" "$p:repository_parsers" "$p:served_parsers" > "$out/first-$which.log" 2>&1 || fail "$which does not build: $(tail -5 "$out/first-$which.log")"
done
for round in 1 2 3; do
  for which in limited unlimited; do
    for target in repository_parsers served_parsers; do
      bin=$(root=${at[$which]} bz 300 info --config=ci bazel-bin 2> /dev/null)/packages/pi-legion/$target
      chmod -R u+w "$bin" && rm -rf "$bin"
      sleep 4
      start=$(date +%s) used=$(cpu) code=0
      root=${at[$which]} bz 7200 build "${flags[@]}" --execution_log_json_file="$out/$which-$target-$round.json" "$p:$target" > "$out/$which-$target-$round.log" 2>&1 || code=$?
      say "PAIR $cpus CPUs, round $round, $which, $target: exit $code, $(python3 "$here/spawns.py" "$out/$which-$target-$round.json" | awk '/RepositoryParsers |ServedParsers / {print $1 " s"}' | tr '\n' ' '), $(($(cpu) - used)) CPU s, held $(python3 "$here/anon.py" peak "$out/anon.jsonl" "$start" "$(date +%s)") MB"
      (cd "$bin" && find -L . -type f -exec sha256sum {} + | sort -k2 | sha256sum | cut -c1-16) > "$out/$which-$target.sum"
    done
  done
done
for target in repository_parsers served_parsers; do
  if cmp -s "$out/limited-$target.sum" "$out/unlimited-$target.sum"; then say "PAIR SAME BYTES $target"; else say "PAIR OTHER BYTES $target"; fi
done
kill $sampler 2> /dev/null
