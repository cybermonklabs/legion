# All four seeds built in two workspaces at two paths, in two output bases, with no remote cache and no shared
# repository contents: the same bytes? Then the control: without the rule that leaves out entries that name the
# directory of the build, the race seed must differ.
seeds=(//packages/envoy/scripts:forced_order_seed //packages/envoy/scripts:lastseqfault_seed //packages/envoy/internal/dispatch/api:counted_walk_seed //packages/envoy:pi_legion_parser_seed)
grep -q pi_legion_parser_seed "$root/packages/envoy/BUILD.bazel" || unset 'seeds[3]'
inputs=(//bazel/tools:go_cgo_stdlib_zig_cache @go_module_proxy//:proxy)
flags=(--config=ci --check_visibility=false --remote_cache= --repo_contents_cache= --disk_cache= --norun_validations --remote_download_outputs=all --noshow_progress --jobs=8 --local_resources=cpu=4 --local_resources=memory=7992)
one=$root two=$work/a-second-place/of/another/length/repository
git -C "$one" worktree add --quiet --detach "$two" "$(git -C "$one" rev-parse HEAD)" || fail "no second workspace"
declare -A user=([one]=$work/root-one [two]=$work/elsewhere/the-second-root)
at() { # <one|two> <seconds> <bazel argument>...
  local which=$1 seconds=$2 home=$work/home-$1
  shift 2
  mkdir -p "$home" "$home/tmp" && cp "$work/home/.bazelrc" "$home/.bazelrc"
  (cd "${!which}" && env -i PATH="$work/bin:/usr/local/bin:/usr/bin:/bin" HOME="$home" USER=runner TMPDIR="$home/tmp" CI=true GITHUB_ACTIONS=true \
    timeout --kill-after=30s "$seconds" bazel --output_user_root="${user[$which]}" "$@")
}
sums() { (cd "$1" && find -L . -type f -exec sha256sum {} + | sort -k2); }
build() { # <one|two> <round> <target>...
  local which=$1 round=$2 start code=0 target path
  shift 2
  start=$(date +%s)
  at "$which" 9000 build "${flags[@]}" --execution_log_json_file="$out/$round-$which-exec.json" "$@" > "$out/$round-$which.log" 2>&1 || code=$?
  say "$round $which: exit $code in $(($(date +%s) - start)) s, $(grep -E 'processes:' "$out/$round-$which.log" | tr '\n' ' ')"
  [[ $code == 0 ]] || { grep -vE '^(INFO|Loading|Analyzing)' "$out/$round-$which.log" | cut -c1-500 | tail -n 40; return 1; }
  python3 "$here/spawns.py" "$out/$round-$which-exec.json" | grep -E 'GoModuleSeed|actions ran'
  local execroot
  execroot=$(at "$which" 300 info --config=ci execution_root 2> /dev/null)
  say "$round $which: workspace ${!which}, execution root $execroot"
  for target in "$@"; do
    path=$execroot/$(at "$which" 900 cquery --config=ci "$target" --output=files 2> /dev/null | head -1)
    if [[ -d $path ]]; then sums "$path" > "$out/$round-$which-${target##*:}.sums"; else sha256sum < "$path" > "$out/$round-$which-${target##*:}.sums"; fi
    if [[ $target == *_seed ]]; then rm -rf "$work/$round-$which-${target##*:}"; cp -RL "$path" "$work/$round-$which-${target##*:}"; fi
  done
}
compare() { # <round> <target>...
  local round=$1 target name a b
  shift
  for target in "$@"; do
    name=${target##*:} a=$out/$round-one-${target##*:}.sums b=$out/$round-two-${target##*:}.sums
    if [[ ! -s $a || ! -s $b ]]; then say "$round UNKNOWN $name: no sums"; continue; fi
    if cmp -s "$a" "$b"; then say "$round SAME BYTES $name: $(wc -l < "$a") files, $(sha256sum < "$a" | cut -c1-16)"; continue; fi
    say "$round DIFFERENT $name: $(diff "$a" "$b" | grep -c '^[<>]') lines of $(wc -l < "$a") files"
    diff "$a" "$b" | head -n 12
    [[ $name == *_seed ]] || continue
    diff "$work/$round-one-$name/index" "$work/$round-two-$name/index" | cut -c1-200 | head -n 12
    local old new
    old=$(diff "$a" "$b" | awk '/^</ && !/index$/ {print $3; exit}') new=$(diff "$a" "$b" | awk '/^>/ && !/index$/ {print $3; exit}')
    [[ -n $old && -n $new ]] && diff <(strings -n 6 "$work/$round-one-$name/$old") <(strings -n 6 "$work/$round-two-$name/$new") | cut -c1-260 | head -n 12
  done
}
build one main "${inputs[@]}" "${seeds[@]}" || fail "no seeds in the first base"
at one 120 shutdown > /dev/null 2>&1
build two main "${inputs[@]}" "${seeds[@]}" || fail "no seeds in the second base"
compare main "${inputs[@]}" "${seeds[@]}"
for name in "${seeds[@]##*:}"; do
  say "names a path of a build, $name: $(grep -rlaF -e "$one" -e "$two" -e "${user[one]}" -e "${user[two]}" -e module-seed. "$work/main-one-$name" "$work/main-two-$name" | wc -l) files"
done
for tree in "$one" "$two"; do
  python3 - "$tree/bazel/go/internal/seedcache/main.go" <<'E'
import sys
text = open(sys.argv[1]).read()
old = "\t\tif bytes.Contains(content, []byte(builtIn)) {\n"
assert text.count(old) == 1
open(sys.argv[1], "w").write(text.replace(old, "\t\tif false && bytes.Contains(content, []byte(builtIn)) {\n"))
E
done
build two control "${seeds[0]}" && at two 120 shutdown > /dev/null 2>&1
build one control "${seeds[0]}"
compare control "${seeds[0]}"
at one 120 shutdown > /dev/null 2>&1
