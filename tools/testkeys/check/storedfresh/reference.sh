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
# No test argument. `.bazelrc` gives `--config=ci` the test environment GO_TEST_WRAP_TESTV=1, so
# rules_go runs each Go test binary with -test.v=test2json and its test.xml holds every test and
# subtest it ran (measured on the probe: alertrules_test, 25 cases, 19 of them subtests, with no
# test argument). A `-test.v` of our own would reach a script target as one of its own positional
# arguments, which `forced-order.sh` ends with usage on.
#
# The commit's labels are cut into chunks of at most SF_BAZEL_LABELS (200), one Job each, because
# the runner writes them all into one argv string of its pod's command three times over and the
# kernel refuses a single argument longer than 131072 bytes. The reference of the commit is the
# union of what those Jobs reported, and a chunk holds whole rows of the label list, so no
# program's targets are split between two Jobs.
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
#
# The labels of a commit do not fit in ONE Job. The runner writes every label into one argv string
# of the command its pod runs, three times over — the test-rule loop, the `set(…)` of its rule
# query and the `bazel test` itself (legion-remote-test.sh, `rt_cmd`) — and the kernel refuses a
# single argument longer than 131072 bytes: the 1014 labels of f2129c8d5a47 make 192946 bytes of
# it, and the Job of 2026-12-26T20:40:36Z died with "/usr/bin/jq: Argument list too long" before it
# was made. So the rows are cut into chunks of at most SF_BAZEL_LABELS labels, one Job each, and
# the reference of the commit is the union of what those Jobs reported. A chunk holds whole rows,
# so every target of one program stays in one Job, and it keeps its own rows beside its labels: the
# refmap of a chunk reads those rows alone and leaves every other chunk's rows as they are. 400
# labels fit that argument, and filled a 64Gi work disk: four of those pods were evicted for it.
# 200 labels with 150Gi ran every chunk of the window.
cap=${SF_BAZEL_LABELS:-200}
chunks=$W/bazel/$commit/chunks
bad=()
if [ ! -s "$chunks" ]; then
	declare -A held=()
	kind=0
	rm -f "$W/bazel/$commit"/labels.[0-9]* "$W/bazel/$commit"/rows.[0-9]*.tsv
	for row in "${rows[@]}"; do
		# A tab is an IFS whitespace character, so `read` with IFS=tab collapses a run of them
		# and a row with an empty field is read one field short: the kind of a row that names
		# no target would arrive in the labels. The unit separator is no whitespace, so each
		# field keeps its place, empty or not.
		IFS=$'\x1f' read -r _ _ row_labels _ _ <<<"${row//$'\t'/$'\x1f'}"
		good=()
		for label in $row_labels; do
			if [[ $label =~ ^//[A-Za-z0-9._+/-]+:[A-Za-z0-9._+/=,@~-]+$ ]]; then
				good+=("$label")
			else
				bad+=("$label")
			fi
		done
		# A label two rows share costs the chunk nothing the second time, since the Job takes
		# each label once: the runner refuses the same label twice with exit 64.
		new=0
		for label in "${good[@]}"; do [ -n "${held[$label]:-}" ] || new=$((new + 1)); done
		if ((${#held[@]} && ${#held[@]} + new > cap)); then
			kind=$((kind + 1))
			held=()
		fi
		for label in "${good[@]}"; do
			held[$label]=1
			echo "$label" >>"$W/bazel/$commit/labels.$kind"
		done
		printf '%s\n' "$row" >>"$W/bazel/$commit/rows.$kind.tsv"
	done
	: >"$chunks.next"
	for n in $(seq 0 "$kind"); do
		[ -e "$W/bazel/$commit/labels.$n" ] || : >"$W/bazel/$commit/labels.$n"
		sort -u -o "$W/bazel/$commit/labels.$n" "$W/bazel/$commit/labels.$n"
		echo "$n" >>"$chunks.next"
	done
	mv "$chunks.next" "$chunks"
fi
mapfile -t kinds <"$chunks"

# A target whose own target_compatible_with names a constraint the Job's linux/amd64 pod does not
# meet is skipped by bazel, and the runner then stores nothing of its whole leg. The rule graph of
# the commit says which those are, so each is dropped before its Job and named in refused.<chunk>.
# The words "on this pod: @platforms//" are what refmap.py reads: it is a fact of the platform, and
# no other missing result is.
python3 - "$rules" "$W/bazel/$commit" "${kinds[@]}" <<'PY' || { say "FATAL: the platform constraints of $commit are unread"; exit 70; }
import json, sys
rules, where, chunks = sys.argv[1], sys.argv[2], sys.argv[3:]
met = {"@platforms//os:linux", "@platforms//cpu:x86_64"}
unmet, named = {}, set()
for line in open(rules):
    rule = json.loads(line).get("rule") or {}
    for attribute in rule.get("attribute", []):
        if attribute.get("name") == "target_compatible_with":
            named.add(rule["name"])
            left = [v for v in attribute.get("stringListValue") or [] if v not in met]
            if left:
                unmet[rule["name"]] = left
for chunk in chunks:
    path = "%s/labels.%s" % (where, chunk)
    labels = open(path).read().split()
    unread = [l for l in labels if l not in named]
    if unread:
        raise SystemExit("the rule graph gives no target_compatible_with for %s" % unread[:3])
    drop = [l for l in labels if l in unmet]
    if drop:
        with open("%s/refused.%s" % (where, chunk), "a") as handle:
            for label in drop:
                handle.write("%s\tthe run can make no result of it on this pod: %s\n" % (label, " ".join(unmet[label])))
        with open(path, "w") as handle:
            handle.write("".join(l + "\n" for l in labels if l not in unmet))
        print("chunk %s: dropped %s" % (chunk, " ".join(drop)))
PY
((${#kinds[@]})) || { say "FATAL: $labels_file left no chunk of labels"; exit 70; }
if ((${#bad[@]})); then
	say "${#bad[@]} word(s) of $labels_file are no Bazel label, so no Job runs them: ${bad[*]}"
fi
say "$commit: ${#rows[@]} program(s), $(cat "$W/bazel/$commit"/labels.[0-9]* | sort -u | wc -l) label(s) in ${#kinds[@]} Job(s) of at most $cap label(s)"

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
	# SF_LEG=script runs the chunk through bazelleg.sh in a --script pod, which stages the
	# change-base snapshots and exports LEGION_BASE_SNAPSHOTS before Bazel starts. The runner's
	# own --bazel mode cannot: a repository rule reads the Bazel client's environment, the
	# runner exports LEGION_BASE_SHA there, stages nothing, and takes no variable of ours, so
	# the chunk that holds //packages/envoy/internal/dispatch/store ends in
	# "change_base: @dispatch_migrations_base requires LEGION_BASE_SNAPSHOTS" and the runner
	# stores no leg at all. Every other chunk of this window was read through --bazel, which is
	# the default.
	local mode=${SF_LEG:-bazel}
	# SF_LEG_KEY sets apart the leg of a label list that is a part of a commit's own, so that it does
	# not overwrite the archive that a chunk of the whole list stored.
	local key=storedfresh-ref-${commit:0:12}-${SF_LEG_KEY:-}$kind
	local base=""
	while :; do
		mapfile -t labels <"$list"
		((${#labels[@]})) || { say "$commit $kind: no label is left to run"; return 1; }
		args=()
		ref_of_job=$commit
		if [ "$mode" = script ]; then
			# The base the runner itself would take: the merge base with main, or the first
			# parent where the commit is on main (legion-remote-test.sh, bazel_base_sha).
			base=$(git -C "${SF_CLONE:-/work/legion}" merge-base "$commit" origin/main 2>/dev/null)
			[ "$base" = "$commit" ] && base=$(git -C "${SF_CLONE:-/work/legion}" rev-parse --verify "$commit^1" 2>/dev/null)
			[[ $base =~ ^[0-9a-f]{40}$ ]] || { say "$commit $kind: no change base of this commit"; return 1; }
			# The runner takes a script that is a tracked file at the Job's own --ref, and no
			# window commit holds this harness. make_leg_refs.sh writes a ref a commit: that
			# commit's tree with the harness laid over it, and the commit as its parent, so the
			# pod holds the whole history that bazel/stage-change-base.py reads. The labels are
			# of packages/envoy, which the overlay does not touch.
			ref_of_job=$(cat "$W/bazel/$commit/legref" 2>/dev/null)
			[[ $ref_of_job =~ ^[0-9a-f]{40}$ ]] ||
				{ say "$commit $kind: no leg ref in $W/bazel/$commit/legref; run make_leg_refs.sh $W"; return 1; }
			args=(--class "${SF_LEG_CLASS:-build-nosandbox}" --store-key "$key"
				--script tools/testkeys/check/storedfresh/bazelleg.sh "$base" "$commit" "${labels[@]}")
		else
			for label in "${labels[@]}"; do args+=(--bazel "$label"); done
		fi
		# No --test-arg of ours: the ci configuration already runs each Go test binary verbosely.
		extra=()
		log=$W/logs/bazel-$kind-$commit.$try.log
		say "$commit $kind: Job $try over ${#labels[@]} label(s) in $mode mode${base:+, change base ${base:0:12}, leg ref ${ref_of_job:0:12}}"
		# The runner's own words go to a file of this try's own. It writes --out only once its
		# Job exists, so a refusal before that — "jq: Argument list too long" for a command
		# line that does not fit — would otherwise reach the caller's log alone, and the two
		# readings below would read a file that is not there.
		"$runner" --owner "${SF_OWNER:-sami}" --project "${SF_PROJECT:-infra}" --ref "$ref_of_job" \
			--deadline "${SF_BAZEL_DEADLINE:-43200}" --expect-secs "${SF_BAZEL_EXPECT:-21600}" \
			--mem "${SF_BAZEL_MEM:-32Gi}" --work-disk "${SF_BAZEL_DISK:-150Gi}" \
			--out "$log" --tail 40 "${extra[@]}" "${args[@]}" >"$log.runner" 2>&1
		status=$?
		say "$commit $kind: the Job of try $try exited $status ($(tail -n 2 "$log.runner" | tr '\n' ' ' | cut -c1-300))"
		# Two ways one label costs the whole leg, and the same answer to both: drop it, write it
		# to refused.<chunk>, which `observe` records as an unknown item, and start the Job
		# again. The runner refuses a label that is no test rule before any test runs; and it
		# stores nothing where the build event file holds no result of a label, which is what a
		# target this pod cannot build leaves behind. `//packages/envoy:intake_receiver_image_arm64`
		# is such a target ("target platform (@@platforms//host:host) didn't satisfy constraint
		# @@platforms//cpu:aarch64"), and a leg of 155 tests, 152 of them passing, was thrown away
		# for it at 23:30:35Z on 2026-12-26.
		bad_label=$(cat "$log" "$log.runner" 2>/dev/null | sed -nE \
			-e 's#^legion-remote-test: --bazel: (//[^ ]+) is no test rule.*#\1\tno test rule of that name at this commit#p' \
			-e 's#.*the build event file holds no result of (//[^)]+)\).*#\1\tthe run left no result of it#p' |
			tail -n 1)
		bad_why=${bad_label#*$'\t'}
		bad_label=${bad_label%%$'\t'*}
		# A refusal of a label this list no longer holds is of an earlier try, and starting the
		# Job again for it would drop nothing and run the same labels over.
		if [ -n "$bad_label" ] && grep -qxF "$bad_label" "$list" && ((try < ${SF_BAZEL_TRIES:-25})); then
			printf '%s\tthe runner refused it: %s\n' "$bad_label" "$bad_why" >>"$refused"
			grep -vxF "$bad_label" "$list" >"$list.next" && mv "$list.next" "$list"
			say "$commit $kind: dropped $bad_label ($bad_why); starting again"
			try=$((try + 1))
			continue
		fi
		# Where the leg left its archive: --bazel names the object in its own words, and the
		# script leg stored it under the Job's store key, which this call chose.
		if [ "$mode" = script ]; then
			object=gs://theorem-build-io/out/legion/scored/$key/artifacts.tar.gz
			gcloud storage ls "$object" >/dev/null 2>&1 || object=""
		else
			object=$(cat "$log" "$log.runner" 2>/dev/null |
				sed -nE 's#.*--bazel: stored (gs://[^,]+/artifacts\.tar\.gz),.*#\1#p' | tail -n 1)
		fi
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
for kind in "${kinds[@]}"; do
	# A chunk whose observations are written is read: its Job ran, observe answered, and
	# refmap wrote the rows. Re-running it would start the Job again where the local archive
	# has been freed, and the bucket keeps that archive anyway (object.<chunk>).
	if [ -s "$W/bazel/$commit/observations.$kind.json" ]; then
		say "$commit $kind: already read ($(python3 -c 'import json,sys; print(len(json.load(open(sys.argv[1]))["targets"]), "target(s)")' "$W/bazel/$commit/observations.$kind.json" 2>/dev/null || echo "its own answer"))"
		continue
	fi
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
	# an unknown item of its own and the observations are no reference. Each line starts with the
	# label it is about, which is how refmap.py ties it to the programs that target runs: a line
	# that starts with anything else is about the whole run, and leaves every row of the chunk
	# without a reference.
	: >"$W/bazel/$commit/unreadable.$kind.txt"
	awk -F'\t' 'NF { printf "%s: %s\n", $1, ($2 == "" ? "the runner refused it" : $2) }' \
		"$W/bazel/$commit/refused.$kind" >>"$W/bazel/$commit/unreadable.$kind.txt" 2>/dev/null || true
	python3 "$inventory/tools/inventory/cli.py" observe --bep "$bep" --testlogs "$testlogs" \
		--plan "$plan" --commit "$commit" --configuration "$configuration" --role reference \
		--unreadable "$W/bazel/$commit/unreadable.$kind.txt" \
		--run-id "storedfresh-${commit:0:12}" --out "$observations" \
		>"$W/logs/observe-$kind-$commit.out" 2>&1
	say "$commit $kind: observe exited $? over $(python3 -c 'import json,sys; d=json.load(open(sys.argv[1])); print(len(d["targets"]), "target(s),", len(d["unknown"]), "unknown item(s)")' "$observations" 2>/dev/null || echo "no observations")"
	[ -s "$observations" ] || { say "$commit $kind: observe wrote nothing"; failed=$((failed + 1)); continue; }
	# Each chunk answers its own rows and no others: a row of another chunk has its reference
	# from that chunk's Job, and this one knows nothing of it.
	for rows_of in go script; do
		python3 "$here/refmap.py" --observations "$observations" \
			--labels "$W/bazel/$commit/rows.$kind.tsv" \
			--tree "$tree" --commit "$commit" --workdir "$W" --kind "$rows_of"
		[ $? -le 1 ] || failed=$((failed + 1))
	done
done

say "$commit: the reference is made; $failed leg(s) of it are not whole"
exit $((failed > 0))
