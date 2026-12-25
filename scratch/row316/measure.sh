#!/usr/bin/env bash
# Times the two shards of //tools/moves/cmd/legion-carry:legion-carry_test on one node: each shard
# alone, both together, both among the eleven go_stdlib tests, and each beside busy CPU processes,
# and what one start of the programs the tests run costs idle and loaded.
# usage: measure.sh <output dir> <rounds> <spinner count>...
set -u
usage='usage: measure.sh <output dir> <rounds> <spinner count>...'
out=${1:?$usage}
rounds=${2:?$usage}
shift 2
spinners=("$@")
scratch=${RUNNER_TEMP:?}/row316
mkdir -p "$out" "$scratch"
cpus=${GOMAXPROCS:-$(nproc)}

note() { printf '%s %s\n' "$(date -u +%H:%M:%S)" "$*" | tee -a "$out/notes.txt"; }
since() { awk -v a="$1" -v b="$EPOCHREALTIME" 'BEGIN { printf "%.1f", b - a }'; }

# The Bazel that .bazelversion names, from the row of .github/ci-tools.yaml for this CPU.
row() { awk -v n="$1" -v f="$2:" '$1 == "-" && $2 == "name:" { cur = $3 } cur == n && $1 == f { print $2; exit }' .github/ci-tools.yaml; }
case $(uname -m) in aarch64) suffix=-aarch64 ;; x86_64) suffix='' ;; *) note "no Bazel row for $(uname -m)"; exit 2 ;; esac
url=$(row "bazel$suffix" primary) sha=$(row "bazel$suffix" digest)
curl -fsSL --retry 3 -o "$scratch/bazel" "$url" && echo "$sha  $scratch/bazel" | sha256sum -c --quiet - || { note "cannot fetch Bazel $url"; exit 3; }
chmod 0755 "$scratch/bazel"

B() { "$scratch/bazel" --output_user_root="$scratch/root" --host_jvm_args=-Xmx3g "$@"; }
build_flags=(--config=ci --repository_cache="$scratch/repository-cache" "--local_resources=cpu=$cpus")
test_flags=("${build_flags[@]}" --nocache_test_results --test_env=GOMAXPROCS)

pkg=//tools/moves/cmd/legion-carry
shard0=$pkg:legion-carry_test
shard1=$pkg:legion-carry_test_shard_2
eleven=("$shard0" "$shard1" "$pkg:legion-carry_test_shards_test"
	//tools/moves/internal/carry:carry_test //tools/moves/internal/carry:carry_test_shard_{2..6}
	//tools/moves/internal/carry:carry_test_shards_test //tools/moves/internal/transform:transform_test)

note "node: $(uname -m), nproc $(nproc), GOMAXPROCS ${GOMAXPROCS:-unset}, cpus $cpus, commit $(git rev-parse HEAD 2>/dev/null)"
note "cgroup cpu.max: $(cat /sys/fs/cgroup/cpu.max 2>/dev/null || echo none); memory $(awk '/MemTotal/ { print $2 " kB" }' /proc/meminfo)"
note "cpu: $(grep -m1 -i -E 'model name|^CPU part' /proc/cpuinfo)"

if [[ -x /work/bin/rt-npm-cache ]]; then /work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts
else bun install --frozen-lockfile --ignore-scripts; fi >"$out/bun-install.txt" 2>&1 || note "bun install exited $?"

t0=$EPOCHREALTIME
B build "${build_flags[@]}" "${eleven[@]}" //bazel/sh:test_path_ci //bazel/tools:git //bazel/tools:jj //bazel/tools:go >"$out/build.txt" 2>&1
rc=$?
note "build exited $rc in $(since "$t0") s"
((rc == 0)) || { tail -n 80 "$out/build.txt"; exit 4; }
output_base=$(B info "${build_flags[@]}" output_base 2>/dev/null)

# CPU of this container (cgroup v2 cpu.stat, microseconds), forks of the whole node since boot
# (/proc/stat is not namespaced) and the load average.
snap() {
	{
		echo "time $EPOCHREALTIME"
		sed 's/^/cg_/' /sys/fs/cgroup/cpu.stat 2>/dev/null
		awk '$1 == "processes" { print "forks " $2 }' /proc/stat
		echo "loadavg $(cat /proc/loadavg)"
	} >"$1"
}
delta() { awk -v k="$3" '$1 == k { v[FILENAME] = $2 } END { printf "%.3f", v[ARGV[2]] - v[ARGV[1]] }' "$1" "$2"; }
cpu_s() { awk -v u="$(delta "$1" "$2" cg_usage_usec)" 'BEGIN { printf "%.1f", u / 1e6 }'; }

spin_pids=()
spin() { local i; for ((i = 0; i < $1; i++)); do (while :; do :; done) & spin_pids+=($!); done; }
unspin() { ((${#spin_pids[@]} == 0)) || { kill "${spin_pids[@]}" 2>/dev/null; wait "${spin_pids[@]}" 2>/dev/null; }; spin_pids=(); }
trap unspin EXIT

# The result line of LABEL in a bazel test's summary: its status and seconds, as PASSED:36.0s.
result() { awk -v l="$1" '$1 == l && $3 == "in" { r = $2 ":" $4 } END { print (r == "" ? "-" : r) }' "$2"; }

printf 'run\tround\tcondition\tspinners\texit\twall_s\tcpu_s\tforks\tshard0\tshard1\n' >"$out/runs.tsv"
# run NAME ROUND CONDITION SPINNERS LABEL...: one bazel test of the labels beside SPINNERS busy
# processes, with each legion-carry shard's test.log and test.xml copied under NAME.
run() {
	local name=$1 round=$2 condition=$3 n=$4 dir=$out/$1 rc t d f logs
	shift 4
	mkdir -p "$dir"
	spin "$n"
	snap "$dir/before"
	B test "${test_flags[@]}" "$@" >"$dir/console.txt" 2>&1
	rc=$?
	snap "$dir/after"
	unspin
	for d in legion-carry_test legion-carry_test_shard_2; do
		[[ " $* " == *" $pkg:$d "* ]] || continue
		logs=$(find "$output_base/execroot/_main/bazel-out" -path "*/testlogs/tools/moves/cmd/legion-carry/$d" -type d 2>/dev/null | head -n 1)
		for f in test.log test.xml; do
			cp "$logs/$f" "$dir/$d.${f#test.}" 2>/dev/null || note "$name: no $d/$f under ${logs:-any testlogs}"
		done
	done
	t=$(delta "$dir/before" "$dir/after" time)
	printf '%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n' "$name" "$round" "$condition" "$n" "$rc" "$t" \
		"$(cpu_s "$dir/before" "$dir/after")" "$(delta "$dir/before" "$dir/after" forks)" \
		"$(result "$shard0" "$dir/console.txt")" "$(result "$shard1" "$dir/console.txt")" >>"$out/runs.tsv"
	note "$name exit $rc in $t s: shard0 $(result "$shard0" "$dir/console.txt"), shard1 $(result "$shard1" "$dir/console.txt")"
}

# The node's own forks and this container's CPU over a quiet span: the background of each run's.
snap "$out/quiet-before"
sleep 20
snap "$out/quiet-after"
note "quiet 20 s: $(delta "$out/quiet-before" "$out/quiet-after" forks) forks, $(cpu_s "$out/quiet-before" "$out/quiet-after") CPU s"

run warmup 0 warmup 0 "${eleven[@]}"

conditions=(alone0 alone1 pair eleven)
for n in "${spinners[@]}"; do conditions+=("spin$n-0" "spin$n-1"); done
for ((r = 1; r <= rounds; r++)); do
	order=("${conditions[@]}")
	if ((r % 2 == 0)); then
		order=()
		for ((i = ${#conditions[@]} - 1; i >= 0; i--)); do order+=("${conditions[i]}"); done
	fi
	for c in "${order[@]}"; do
		case $c in
			alone0) run "r$r-$c" "$r" alone 0 "$shard0" ;;
			alone1) run "r$r-$c" "$r" alone 0 "$shard1" ;;
			pair) run "r$r-$c" "$r" pair 0 "$shard0" "$shard1" ;;
			eleven) run "r$r-$c" "$r" eleven 0 "${eleven[@]}" ;;
			spin*-0) n=${c#spin} && run "r$r-$c" "$r" spin "${n%-0}" "$shard0" ;;
			spin*-1) n=${c#spin} && run "r$r-$c" "$r" spin "${n%-1}" "$shard1" ;;
		esac
	done
done

# The start cost of the programs the tests run, through the same files the tests reach.
git_bin=$(find "$output_base/external" -maxdepth 3 -path '*/bin/git' -type f 2>/dev/null | head -n 1)
jj_bin=$(find "$output_base/external" -maxdepth 3 -name jj -type f -perm -u+x 2>/dev/null | head -n 1)
go_bin=$(find "$output_base/external" -maxdepth 4 -path '*/bin/go' -type f 2>/dev/null | head -n 1)
note "programs: git ${git_bin:-none}, jj ${jj_bin:-none}, go ${go_bin:-none}"
bench() { # LABEL COUNT COMMAND...: the wall seconds of one start, over COUNT starts
	local label=$1 count=$2 i t
	shift 2
	t=$EPOCHREALTIME
	for ((i = 0; i < count; i++)); do "$@" >/dev/null 2>&1; done
	printf '%s\t%s\t%s\n' "$label" "$count" "$(awk -v a="$t" -v b="$EPOCHREALTIME" -v c="$count" 'BEGIN { printf "%.5f", (b - a) / c }')"
}
printf 'spinners\tprogram\tcount\twall_s_per_start\n' >"$out/starts.tsv"
work=$(mktemp -d "$scratch/starts.XXXXXX")
for n in 0 "${spinners[@]}"; do
	spin "$n"
	{
		bench true 300 /bin/true
		[[ -z $git_bin ]] || bench git-version 200 "$git_bin" --version
		[[ -z $git_bin ]] || bench git-init 100 "$git_bin" init -q "$work/repo"
		[[ -z $jj_bin ]] || bench jj-version 100 "$jj_bin" --version
		[[ -z $go_bin ]] || bench go-version 50 "$go_bin" version
	} | sed "s/^/$n\t/" >>"$out/starts.tsv"
	unspin
done
rm -rf "$work"
note "done"
# The log carries the results too, for a run whose artifact upload is lost.
echo "=== ARCHIVE BEGIN"
tar -C "$out" -czf - . | base64 -w 0
echo
echo "=== ARCHIVE END"
