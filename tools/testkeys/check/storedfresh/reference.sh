#!/usr/bin/env bash
# The executed reference of c-stored-equals-fresh, from the repository's own test targets.
#
#   SF_INVENTORY=<checkout of tools/inventory> SF_RULES=<directory of rule graphs> \
#     tools/testkeys/check/storedfresh/reference.sh <commit> <labels.tsv> <workdir>
#
# The expected subtests are those "that an unchanged, uncached full run reports". No --script or
# --go build Job can make such a run for a program that needs a service: the runner starts
# PostgreSQL and NATS only for a manifest-backed Job, and `ad0ac473f84` (2026-12-24, #11787)
# deleted .github/ci-images.yaml from main, so no commit of main since then holds one, the ten of
# this window among them. Bazel's rules bring each target's services, so the reference is `bazel
# test` at the commit itself, through the build runner's own --bazel mode: the Job's --ref is
# <commit>, never the head of the tool, and the runner stores the build event file and every
# test.log and test.xml of the run as one archive.
#
# What that archive holds is read by `tools/inventory`, not by hand: `cli.py observe` reads the
# build event file and the report of each test action and gives, for each target, its status,
# whether a cache served it, how many runs it had and the result of each test the binary itself
# reported, each tied to the attempt that produced it. refmap.py maps that answer onto the
# programs of the window. The one reader kept by hand is the script targets' logs, which name
# several programs in one test and which casecap identifies no Go variant of (refmap.py).
#
# ONE Job per commit, with no test argument. `.bazelrc` gives `--config=ci` the test environment
# GO_TEST_WRAP_TESTV=1, so rules_go runs each Go test binary with -test.v=test2json and its
# test.xml holds every test and subtest it ran (measured on the probe: alertrules_test, 25 cases,
# 19 of them subtests, with no test argument). A `-test.v` of our own would reach a script target
# as one of its own positional arguments, which `forced-order.sh` ends with usage on.
#
# The build runner refuses a label that is no test rule, and refuses the whole Job before any test
# runs, so one such word would cost the reference of every program of the commit. Each refusal
# names its label: the label is dropped, written to refused.<kind>, and the Job is started again.
#
# This runs on the box that reaches the build service, not inside a Job.
set -uo pipefail

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
usage='usage: reference.sh <commit> <labels.tsv> <workdir>'
commit=${1:?$usage}
labels_file=${2:?$usage}
W=${3:?$usage}
[[ $commit =~ ^[0-9a-f]{40}$ ]] || { echo "FATAL: '$commit' is no full commit hash" >&2; exit 64; }
inventory=${SF_INVENTORY:?SF_INVENTORY: a checkout that holds tools/inventory and bazel/casecap}
rules_dir=${SF_RULES:?SF_RULES: the directory that holds the rule graphs of rulegraph.sh}

runner=${SF_RUNNER:-/opt/legion-remote-test/legion-remote-test.sh}
mkdir -p "$W/inventory/$commit" "$W/logs" "$W/bazel/$commit" || exit 70
say() { printf '%s %s\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "$*"; }

mapfile -t rows < <(grep -v '^#' "$labels_file" | grep -v '^$')
((${#rows[@]})) || { say "FATAL: $labels_file names no program"; exit 70; }

# The rule graph of this commit, which the plan is made from. rulegraph.sh keeps each answer
# gzipped; both spellings are taken.
rules=$W/bazel/$commit/rules.jsonl
if [ ! -s "$rules" ]; then
	if [ -s "$rules_dir/$commit.rules.jsonl" ]; then
		cp "$rules_dir/$commit.rules.jsonl" "$rules"
	elif [ -s "$rules_dir/$commit.rules.jsonl.gz" ]; then
		gunzip -c "$rules_dir/$commit.rules.jsonl.gz" >"$rules"
	else
		say "FATAL: no rule graph of $commit under $rules_dir"
		exit 70
	fi
fi

# A row's third column can hold something that is no Bazel label, and a row can name none at all.
# The runner refuses such a word and makes no Job, so each is dropped here and the programs that
# have nothing left are named; compare.py reports them incomplete, and the others still run.
bad=()
for kind in all; do
	list=$W/bazel/$commit/labels.$kind
	[ -s "$list" ] && continue
	: >"$list"
	for row in "${rows[@]}"; do
		# A tab is an IFS whitespace character, so `read` with IFS=tab collapses a run of them
		# and a row with an empty field is read one field short: the kind of a row that names
		# no target would arrive in the labels. The unit separator is no whitespace, so each
		# field keeps its place, empty or not.
		IFS=$'\x1f' read -r _ _ row_labels _ _ <<<"${row//$'\t'/$'\x1f'}"
		for label in $row_labels; do
			if [[ $label =~ ^//[A-Za-z0-9._+/-]+:[A-Za-z0-9._+/=,@~-]+$ ]]; then
				echo "$label" >>"$list"
			else
				bad+=("$label")
			fi
		done
	done
	sort -u -o "$list" "$list"
done
if ((${#bad[@]})); then
	say "${#bad[@]} word(s) of $labels_file are no Bazel label, so no Job runs them: ${bad[*]}"
fi
say "$commit: ${#rows[@]} program(s), $(wc -l <"$W/bazel/$commit/labels.all") label(s) in one Job"

# leg <kind>: the Job of one kind of target, with every refused label dropped and the Job started
# again. Writes $W/bazel/$commit/artifacts.<kind>.tar.gz, or leaves it absent.
leg() {
	# One name a statement: bash expands every word of one `local` before it assigns any of them,
	# so a second name on the same line would read $kind as unset.
	local kind=$1
	local list=$W/bazel/$commit/labels.$kind
	local archive=$W/bazel/$commit/artifacts.$kind.tar.gz
	local refused=$W/bazel/$commit/refused.$kind
	[ ! -s "$archive" ] || { say "$commit $kind: the archive is already here"; return 0; }
	[ -f "$refused" ] || : >"$refused"
	local try=0 status object log bad_label
	local -a labels args extra
	while :; do
		mapfile -t labels <"$list"
		((${#labels[@]})) || { say "$commit $kind: no label is left to run"; return 1; }
		args=()
		for label in "${labels[@]}"; do args+=(--bazel "$label"); done
		# No --test-arg of ours: the ci configuration already runs each Go test binary verbosely.
		extra=()
		log=$W/logs/bazel-$kind-$commit.$try.log
		say "$commit $kind: Job $try over ${#labels[@]} label(s)"
		"$runner" --owner "${SF_OWNER:-sami}" --project "${SF_PROJECT:-infra}" --ref "$commit" \
			--deadline "${SF_BAZEL_DEADLINE:-43200}" --expect-secs "${SF_BAZEL_EXPECT:-21600}" \
			--mem "${SF_BAZEL_MEM:-32Gi}" --work-disk "${SF_BAZEL_DISK:-64Gi}" \
			--out "$log" --tail 40 "${extra[@]}" "${args[@]}"
		status=$?
		say "$commit $kind: the Job of try $try exited $status"
		bad_label=$(sed -nE 's#^legion-remote-test: --bazel: (//[^ ]+) is no test rule.*#\1#p' "$log" | tail -n 1)
		if [ -n "$bad_label" ] && ((try < ${SF_BAZEL_TRIES:-25})); then
			printf '%s\tthe runner refused it: no test rule of that name at this commit\n' "$bad_label" >>"$refused"
			grep -vxF "$bad_label" "$list" >"$list.next" && mv "$list.next" "$list"
			say "$commit $kind: dropped $bad_label, which is no test rule here; starting again"
			try=$((try + 1))
			continue
		fi
		object=$(sed -nE 's#.*--bazel: stored (gs://[^,]+/artifacts\.tar\.gz),.*#\1#p' "$log" | tail -n 1)
		if [ -z "$object" ]; then
			say "$commit $kind: the log names no stored artifacts, so this leg has no test log"
			return 1
		fi
		gcloud storage cp --no-user-output-enabled "$object" "$archive.part" &&
			mv "$archive.part" "$archive" || { say "$commit $kind: cannot take $object"; return 1; }
		printf '%s\n' "$object" >"$W/bazel/$commit/object.$kind"
		say "$commit $kind: took $object"
		return 0
	done
}

# The plan of this commit, which `observe` needs for the directory of each Bun runner. The plan of
# the whole repository is made once and both legs read it.
plan=$W/bazel/$commit/plan.json
if [ ! -s "$plan" ]; then
	python3 "$inventory/tools/inventory/cli.py" plan --rules "$rules" --root "$inventory" --out "$plan" >"$W/logs/plan-$commit.out" 2>&1
	say "$commit: the plan exited $? ($(head -c 200 "$W/logs/plan-$commit.out" | tr '\n' ' '))"
	[ -s "$plan" ] || { say "FATAL: no plan of $commit"; exit 70; }
fi

# The run its own events name, left beside the reports, as tools/inventory's own gatherer does
# (collect.sh, `invocation`): a report is matched to a test action by the path the run wrote it
# to, and another run's tree, laid out the same way, matches as well.
invocation() { # BEP OUT
	python3 - "$1" "$2" <<-'PY'
		import json, sys
		found = ""
		with open(sys.argv[1]) as handle:
		    for line in handle:
		        if not line.strip():
		            continue
		        event = json.loads(line)
		        if "started" in (event.get("id") or {}):
		            found = event.get("started", {}).get("uuid") or found
		if not found:
		    raise SystemExit("the build event file names no invocation")
		with open(sys.argv[2], "w") as handle:
		    handle.write(found + "\n")
	PY
}

failed=0
for kind in all; do
	tree=$W/bazel/$commit/tree.$kind
	if ! leg "$kind"; then
		say "$commit: the $kind leg made no archive; every program it would answer is incomplete"
		failed=$((failed + 1))
		continue
	fi
	rm -rf "$tree"
	mkdir -p "$tree"
	tar -xzf "$W/bazel/$commit/artifacts.$kind.tar.gz" -C "$tree" ||
		{ say "FATAL: cannot unpack the $kind archive of $commit"; exit 70; }
	bep=$tree/ordinary/bep.json
	testlogs=$tree/ordinary/testlogs
	if [ ! -s "$bep" ] || [ ! -d "$testlogs" ]; then
		say "$commit $kind: the archive holds no build event file or no test logs, so this leg says nothing"
		failed=$((failed + 1))
		continue
	fi
	invocation "$bep" "$testlogs/INVOCATION" ||
		{ say "$commit $kind: $(cat "$testlogs/INVOCATION" 2>/dev/null)"; failed=$((failed + 1)); continue; }
	observations=$W/bazel/$commit/observations.$kind.json
	configuration="bazel test --config=ci --nocache_test_results"
	# What this gathering itself could not read. Without the file, observe of #14272's head adds
	# an unknown item of its own and the observations are no reference.
	: >"$W/bazel/$commit/unreadable.txt"
	sed -E 's/^/a label this commit has no test rule of: /' "$W/bazel/$commit/refused.$kind" \
		>>"$W/bazel/$commit/unreadable.txt" 2>/dev/null || true
	python3 "$inventory/tools/inventory/cli.py" observe --bep "$bep" --testlogs "$testlogs" \
		--plan "$plan" --commit "$commit" --configuration "$configuration" --role reference \
		--unreadable "$W/bazel/$commit/unreadable.txt" \
		--run-id "storedfresh-${commit:0:12}" --out "$observations" \
		>"$W/logs/observe-$kind-$commit.out" 2>&1
	say "$commit $kind: observe exited $? over $(python3 -c 'import json,sys; d=json.load(open(sys.argv[1])); print(len(d["targets"]), "target(s),", len(d["unknown"]), "unknown item(s)")' "$observations" 2>/dev/null || echo "no observations")"
	[ -s "$observations" ] || { say "$commit $kind: observe wrote nothing"; failed=$((failed + 1)); continue; }
	for rows_of in go script; do
		python3 "$here/refmap.py" --observations "$observations" --labels "$labels_file" \
			--tree "$tree" --commit "$commit" --workdir "$W" --kind "$rows_of"
		[ $? -le 1 ] || failed=$((failed + 1))
	done
done

say "$commit: the reference is made; $failed leg(s) of it are not whole"
exit $((failed > 0))
