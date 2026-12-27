#!/usr/bin/env bash
# c-stored-equals-fresh (dispatch://INFRA-9656/artifact/verification-md): the check's own run.
#
#   tools/testkeys/check/storedfresh/run.sh <shard> <shards>
#
# For each test program of packages/envoy that falls in this shard, at each commit of commits.txt in
# order, two runs of testkeys: one with a store kept across the commits, one with a store that holds
# nothing, so the run can read no stored analysis. Both are made by the traced binary
# (check/trace), which records every parse, type-check and open from inside the Go toolchain, so
# what each run analysed is read from outside the tool.
#
# Beside them, the independent inventory of the expected names, none of it from testkeys: the test
# binary built at the commit, the names its -test.list prints and the SHA-256 of that binary, with
# check/subtestnames as the source-side list of the names the source fixes. The executed reference
# of the reported names is made outside this Job, by the repository's own test targets at the
# commit (reference.sh, through tools/inventory's collect.sh).
#
# The unit of work is one (program, variant) over all the commits: it has its own kept store, and
# nothing of it depends on another program. A finished one is marked in done/ and stored at once, so
# a pod that dies costs the programs it was holding, not the run. A later run skips the finished
# ones, and SF_PROGRAMS can name exactly the ones that are left.
#
# Environment: SF_OUT (default $TMPDIR/storedfresh: in a build Job /work itself is root's, and the
# command runs as uid 1000, so the run writes under TMPDIR, which the pod sets to /work/tmp),
# SF_COMMITS, SF_PROGRAMS, SF_JOBS, SF_LIST_TIMEOUT (default 120 seconds).
#
# No --script or --go pod of this repository gets PostgreSQL or NATS, so this Job runs no test: it
# builds each program's test binary and lists its names, and nothing here stands in for the
# executed reference.
set -uo pipefail

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
root=$(cd "$here/../../../.." && pwd)
shard=${1:?usage: run.sh <shard> <shards>}
shards=${2:?usage: run.sh <shard> <shards>}

W=${SF_OUT:-${TMPDIR:-/tmp}/storedfresh}
COMMITS_FILE=${SF_COMMITS:-$here/commits.txt}
PROGRAMS_FILE=${SF_PROGRAMS:-$here/programs.tsv}
JOBS=${SF_JOBS:-4}

mkdir -p "$W"/{results,meta,stores,inventory,logs,trees,done,bin,digests} ||
	{ echo "FATAL: cannot make $W; give SF_OUT a directory this user can write" >&2; exit 70; }
exec > >(tee -a "$W/logs/run-$shard.log") 2>&1

say() { printf '%s %s\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "$*"; }

mapfile -t COMMITS < <(grep -v '^#' "$COMMITS_FILE" | grep -v '^$')
((${#COMMITS[@]})) || { say "FATAL: $COMMITS_FILE names no commit"; exit 70; }
mapfile -t ROWS < <(grep -v '^#' "$PROGRAMS_FILE" | grep -v '^$')
((${#ROWS[@]})) || { say "FATAL: $PROGRAMS_FILE names no program"; exit 70; }
say "commits ${#COMMITS[@]}, programs ${#ROWS[@]}, shard $shard of $shards, jobs $JOBS"

# ---------------------------------------------------------------- the tools of the run
# SF_BIN names a traced binary that is already built: the negative controls give their own.
if [ -n "${SF_BIN:-}" ]; then
	BIN=$SF_BIN
else
	if [ ! -x "$W/traced/testkeys-traced" ]; then
		say "building the traced testkeys from $root"
		# The harness's own copy of the tracer, which records the SHA-256 of the bytes of each
		# parse beside its name: the tool parses every file by its base name, so the name alone
		# names no package, and the judge places the pair among the files of the commit's tree.
		# check/trace on the tool branch, which records the name alone, stays as it is.
		"$here/build-traced-testkeys.sh" "$W/traced" >"$W/logs/traced-build.out" 2>"$W/logs/traced-build.err" ||
			{ say "FATAL: the traced build failed"; tail -n 20 "$W/logs/traced-build.err"; exit 70; }
	fi
	BIN=$W/traced/testkeys-traced
	cp -f "$W/traced/traced-build-note.txt" "$W/logs/" 2>/dev/null
fi
[ -x "$BIN" ] || { say "FATAL: no $BIN"; exit 70; }
if [ ! -x "$W/bin/subtestnames" ]; then
	# A copy of check/subtestnames with one more column on each refusal, what the source says of
	# the refused name: constant, computed or opaque (subtestnames-kind.patch). The judge needs it
	# to tell a name the code computes, which has no key, from a constant name the scanner could
	# not settle, which leaves its row incomplete. Every other column, and the JSON form, are the
	# program's own. check/subtestnames on the tool branch stays as it is.
	rm -rf "$W/scanner" && mkdir -p "$W/scanner" &&
		cp "$root/tools/testkeys/check/subtestnames/main.go" "$W/scanner/" &&
		patch --batch --forward --fuzz=0 -p4 -d "$W/scanner" <"$here/subtestnames-kind.patch" >"$W/logs/scanner-patch.out" &&
		printf 'module subtestnames\n\ngo %s\n' "$(go env GOVERSION | sed -E 's/^go//; s/^([0-9]+\.[0-9]+).*/\1/')" >"$W/scanner/go.mod" &&
		(cd "$W/scanner" && GOWORK=off GOFLAGS= go build -o "$W/bin/subtestnames" .) ||
		{ say "FATAL: cannot build the copy of check/subtestnames"; cat "$W/logs/scanner-patch.out" 2>/dev/null; exit 70; }
fi
SCANNER=$W/bin/subtestnames
say "tool under test: $BIN, from $(git -C "$root" rev-parse HEAD)"
if [ ! -f "$W/meta/.fetched" ]; then
	say "fetching the files of ${#COMMITS[@]} commits"
	git -C "$root" fetch --no-tags --no-write-fetch-head -q origin "${COMMITS[@]}" >"$W/logs/fetch.out" 2>&1 ||
		say "WARNING: the fetch of the commits failed; git will fetch each file on demand"
	: >"$W/meta/.fetched"
fi
# Whether a row of this run needs the hooked workspace, which the loop below makes once a tree.
hooked_rows=0
for row in "${ROWS[@]}"; do
	case ${row#*$'\t'} in *odatrace*) hooked_rows=1 ;; esac
done
previous=""
for c in "${COMMITS[@]}"; do
	if [ ! -d "$W/trees/$c/.git" ] && [ ! -f "$W/trees/$c/.git" ]; then
		# -f takes back this one path where an earlier run with the same output directory left its
		# registration behind. `git worktree prune` would do it by dropping every stale entry of
		# the clone, which in a shared clone is other sessions' business, not this run's.
		git -C "$root" worktree add -f --detach -q "$W/trees/$c" "$c" ||
			{ say "FATAL: cannot make a worktree at $c"; exit 70; }
	fi
	got=$(git -C "$W/trees/$c" rev-parse HEAD)
	[ "${got#"$c"}" != "$got" ] || { say "FATAL: the worktree of $c holds $got"; exit 70; }
	if [ ! -s "$W/meta/$c.changed-files" ]; then
		# What the kept store has to catch up on at this commit is everything that changed since
		# the commit it last saw, which is the one before this in the window. Those two need not be
		# adjacent in main: the window names ten commits that change Go packages, and commits that
		# change none may lie between them. A diff against this commit's own parent would miss what
		# those changed, and a file of theirs that a key covers would then look like work the kept
		# arm did outside the packages the check expects.
		from=${previous:-$c~1}
		echo "$from" >"$W/meta/$c.changed-from"
		git -C "$root" diff --name-only "$from" "$c" >"$W/meta/$c.changed-files" ||
			{ say "FATAL: cannot read the diff of $from..$c"; exit 70; }
		# The check names the packages whose files `git diff` shows changed: the directories of
		# the Go files of the diff, as paths from the repository's root.
		grep '\.go$' "$W/meta/$c.changed-files" | sed 's#/[^/]*$##' | sort -u >"$W/meta/$c.changed-dirs"
	fi
	# The digests of every Go file of the commit's tree. A parse line of the trace names a base
	# name and the SHA-256 of the bytes the parser was given, and that pair names one file of this
	# tree, and so one package: compare.py places each parse by it, and reports a parse it cannot
	# place rather than taking it as inside the changed packages.
	if [ ! -s "$W/digests/$c.digests.tsv" ]; then
		(cd "$W/trees/$c" && find . -name '*.go' -type f -exec sha256sum {} +) >"$W/digests/$c.digests.tsv.part" ||
			{ say "FATAL: cannot digest the Go files of $c"; exit 70; }
		mv "$W/digests/$c.digests.tsv.part" "$W/digests/$c.digests.tsv"
		say "$c: $(wc -l <"$W/digests/$c.digests.tsv") Go file(s) digested"
	fi
	# The odatrace variants build against a hooked nats-server: internal/testnats names
	# natsserver.MeasureEvent, which only the copy forced-order.sh patches holds, so a plain tree
	# lists, scans and builds none of them. `-prepare` makes that copy and prints the workspace
	# file that replaces nats-server with it; the rows of this tree then run under that GOWORK.
	if ((hooked_rows)) && [ ! -s "$W/meta/$c.hooked-gowork" ]; then
		mkdir -p "$W/hooked/$c"
		if hooked_out=$(cd "$W/trees/$c/packages/envoy" && timeout "${SF_HOOK_TIMEOUT:-1800}" \
			scripts/forced-order.sh -prepare "$W/hooked/$c" 2>"$W/logs/hooked-$c.err"); then
			hooked_work=${hooked_out#GOWORK=}
			# Each window commit's script names the copy by its absolute path, which reaches the
			# binary and so the key, and differs at each commit. The script on main names it by a
			# path from the workspace file since #14509 (60e5c7876253), so one source gives one
			# binary. This makes that edit at every commit, and the verdict says so.
			if [ -d "$(dirname "$hooked_work")/nats-server" ] &&
				go work edit -replace=github.com/nats-io/nats-server/v2=./nats-server "$hooked_work" &&
				go work edit -json "$hooked_work" | grep -qF '"Path": "./nats-server"'; then
				printf '%s\n' "$hooked_work" >"$W/meta/$c.hooked-gowork"
				say "$c: the hooked workspace is $hooked_work, its copy named ./nats-server"
			else
				say "WARNING: $c: $hooked_work does not name the copy beside it; its odatrace rows will be incomplete"
			fi
		else
			say "WARNING: $c: no hooked workspace ($(tail -n 1 "$W/logs/hooked-$c.err" | cut -c1-160)); its odatrace rows will be incomplete"
		fi
	fi
	say "$c $(git -C "$root" log -1 --format='%h %s' "$c"); since $(cut -c1-12 <"$W/meta/$c.changed-from"): $(wc -l <"$W/meta/$c.changed-files") file(s) changed, $(wc -l <"$W/meta/$c.changed-dirs") Go directory(ies)"
	previous=$c
done

# The digests of the window's trees, as one archive of this Job's store, so that `collect` unpacks
# them into the workdir the judge reads: they belong to the commits, not to any one program, and a
# copy in each program's archive would be 2 MiB a commit over 444 programs.
if [ -n "${RT_STORE:-}" ] && [ -x "${RT_STORE:-}" ] && [ ! -f "$W/logs/digests-stored" ]; then
	if (cd "$W" && tar --force-local -czf "$W/logs/digests.tar.gz" digests) &&
		"$RT_STORE" put "$W/logs/digests.tar.gz" "digests.tar.gz"; then
		: >"$W/logs/digests-stored"
	else
		say "WARNING: the digests of the trees were not stored; the judge reports each parse it cannot place"
	fi
	rm -f "$W/logs/digests.tar.gz"
fi

# ---------------------------------------------------------------- one program, every commit
slug_of() { echo "${1#./}" | tr '/' '_'; }

# variant_flags VARIANT: prints, one a line, CGO_ENABLED, the go build flags and the testkeys flags.
variant_flags() {
	local v=$1 cgo=0 goflags=() tkflags=() tags=""
	case $v in
	plain) ;;
	race) cgo=1 goflags+=(-race) tkflags+=(-race) ;;
	tags:*) tags=${v#tags:} ;;
	race+tags:*) cgo=1 goflags+=(-race) tkflags+=(-race) tags=${v#race+tags:} ;;
	*) return 1 ;;
	esac
	if [ -n "$tags" ]; then goflags+=(-tags "$tags"); tkflags+=(-tags "$tags"); fi
	printf '%s\n' "$cgo" "${#goflags[@]}" "${goflags[@]}" "${#tkflags[@]}" "${tkflags[@]}"
}

# place COMMIT DIR VARIANT TREE CGO: where a row is built and how. It sets root_dir (the directory
# the tool and the go command run from), package (the name they are given there) and build (an
# `env` command with the settings of the build), which its caller declares local.
#
# A program of packages/envoy is a package of a module go.work holds, so its root is the tree and
# its name its own path. Two programs are modules of their own outside go.work (alerts/check and
# infra/frontdoor-tailscale/servetest, which bazel/test-inventory.sh names): nothing at the root
# finds a package of them, so each has its own directory as the root, `.` as the package and
# GOWORK=off, as gotestref.sh runs them. The tool runs the go command with GOTOOLCHAIN=local, so
# such a module gets the Go its own go.mod asks for first on PATH. An odatrace variant takes the
# hooked workspace of its tree; without one it is built in the plain tree, fails, and says so.
place() {
	local commit=$1 dir=$2 variant=$3 tree=$4 cgo=$5 goroot
	root_dir=$tree package=$dir
	build=(env "CGO_ENABLED=$cgo" GOFLAGS=)
	if [ -f "$tree/${dir#./}/go.mod" ]; then
		root_dir=$tree/${dir#./} package=.
		goroot=$(cd "$root_dir" && GOWORK=off GOTOOLCHAIN=auto go env GOROOT) || goroot=""
		build+=(GOWORK=off ${goroot:+"PATH=$goroot/bin:$PATH"})
	elif [[ $variant == *odatrace* ]] && [ -s "$W/meta/$commit.hooked-gowork" ]; then
		build+=("GOWORK=$(<"$W/meta/$commit.hooked-gowork")")
	fi
}

run_arm() { # commit dir variant arm store tree cgo tkflags...
	local commit=$1 dir=$2 variant=$3 arm=$4 store=$5 tree=$6 cgo=$7
	shift 7
	local slug out start end status root_dir package build
	place "$commit" "$dir" "$variant" "$tree" "$cgo"
	slug=$(slug_of "$dir")
	out=$W/results/$commit/$slug.$variant.$arm
	mkdir -p "$W/results/$commit"
	echo "$store" >"$out.store"
	: >"$out.trace"
	start=$(date -u +%s.%N)
	"${build[@]}" TESTKEYS_TRACE="$out.trace" BUILD_WORKSPACE_DIRECTORY="$root_dir" \
		LEGION_PLATFORM=stored-equals-fresh "$BIN" keys -store "$store" -analysed "$out.analysed" "$@" "$package" \
		>"$out.keys" 2>"$out.log"
	status=$?
	end=$(date -u +%s.%N)
	echo "$status" >"$out.status"
	awk -v s="$start" -v e="$end" 'BEGIN { printf "%.2f\n", e - s }' >"$out.wall"
	return $status
}

inventory() { # commit dir variant tree cgo goflags...
	local commit=$1 dir=$2 variant=$3 tree=$4 cgo=$5
	shift 5
	local slug out bin pkgdir root_dir package build
	place "$commit" "$dir" "$variant" "$tree" "$cgo"
	slug=$(slug_of "$dir")
	out=$W/inventory/$commit/$slug.$variant
	mkdir -p "$W/inventory/$commit"
	pkgdir=$tree/${dir#./}

	# What the binary of the test program links, for the expected analysis. A directory of the
	# checkout is written relative to its root, so a package of the module cache is the one whose
	# directory stays absolute.
	(cd "$root_dir" && "${build[@]}" go list -deps -test "$@" \
		-f '{{.ImportPath}}	{{.Dir}}	{{join .Deps " "}}	{{range .GoFiles}}{{.}}|{{end}}{{range .CgoFiles}}{{.}}|{{end}}{{range .SFiles}}{{.}}|{{end}}{{range .CFiles}}{{.}}|{{end}}{{range .CXXFiles}}{{.}}|{{end}}{{range .MFiles}}{{.}}|{{end}}{{range .FFiles}}{{.}}|{{end}}{{range .HFiles}}{{.}}|{{end}}{{range .SysoFiles}}{{.}}|{{end}}{{range .SwigFiles}}{{.}}|{{end}}{{range .SwigCXXFiles}}{{.}}|{{end}}{{range .EmbedFiles}}{{.}}|{{end}}{{range .TestEmbedFiles}}{{.}}|{{end}}	{{range .IgnoredGoFiles}}{{.}}|{{end}}{{range .IgnoredOtherFiles}}{{.}}|{{end}}' "$package") 2>"$W/meta/$commit.$slug.$variant.deps.err" |
		awk -F'\t' -v OFS='\t' -v r="$tree/" '{ if (index($2, r) == 1) $2 = substr($2, length(r) + 1); print }' \
			>"$W/meta/$commit.$slug.$variant.deps"
	echo "${PIPESTATUS[0]}" >"$W/meta/$commit.$slug.$variant.deps.status"

	# The source-side list of names, which says which of the names a run reports the source fixes.
	# It is of the variant's own build: a tagged variant compiles test files that the plain build
	# leaves out, and the names in them are constant names of that variant and of no other. The
	# scanner takes no build flag, but the `go list` it runs reads GOFLAGS.
	local scanflags=""
	case $variant in race*) scanflags=-race ;; esac
	case $variant in *tags:*) scanflags="$scanflags -tags=${variant#*tags:}" ;; esac
	(cd "$root_dir" && "${build[@]}" GOFLAGS="${scanflags# }" "$SCANNER" "$pkgdir") >"$out.subtests" 2>"$out.subtests.err"
	echo "$?" >"$out.subtests.status"

	# The test binary of the commit and the names it lists. Its SHA-256 goes beside them, so a
	# reader of the reference can tell a binary that did not change between two commits of the
	# window from one that did.
	bin=$W/bin/$slug.$variant.test
	(cd "$root_dir" && "${build[@]}" \
		go test -c -o "$bin" -count=1 "$@" "$package") >"$out.build.out" 2>&1
	echo "$?" >"$out.build.status"
	if [ ! -x "$bin" ]; then
		echo "the test binary did not build" >"$out.list.err"
		echo 1 >"$out.list.status"
		return 0
	fi
	sha256sum "$bin" | cut -d' ' -f1 >"$out.binsha"
	# -test.list prints the names and runs no test, but TestMain runs before it, and in this
	# repository a TestMain that opens PostgreSQL or NATS finds neither in a build Job: it can fail,
	# and it can wait. A bound keeps one program from taking the Job's whole deadline.
	(cd "$pkgdir" && timeout "${SF_LIST_TIMEOUT:-120}" "$bin" -test.list '.*') >"$out.list" 2>"$out.list.err"
	echo "$?" >"$out.list.status"
	# A run.jsonl left here would stand in for an executed run this pod never made: the arms make
	# none, since no --script pod of this repository gets PostgreSQL or NATS and the reference of
	# the window is reference.sh's. SF_INPOD_REFERENCE=1 asks for the binary's own run here, which
	# is what controls.sh uses: a control of the judge needs a whole row. Tests that need a server
	# skip themselves in that run, so it is no reference for the window.
	rm -f "$out.run.jsonl" "$out.run.status" "$out.runfrom"
	[ "${SF_INPOD_REFERENCE:-0}" = 1 ] || return 0
	echo "$commit" >"$out.runfrom"
	(cd "$pkgdir" && "$bin" -test.v=true -test.count=1 -test.timeout="${SF_TEST_TIMEOUT:-20m}" 2>&1 |
		go tool test2json -t -p "${dir#./}") >"$out.run.jsonl" 2>"$out.run.err"
	echo "${PIPESTATUS[0]}" >"$out.run.status"
}

one_program() { # dir variant
	local dir=$1 variant=$2 slug store fresh cgo ngo ntk i
	slug=$(slug_of "$dir")
	local flags
	mapfile -t flags < <(variant_flags "$variant")
	((${#flags[@]} >= 3)) || { say "SKIP $dir $variant: unknown build variant"; return 1; }
	cgo=${flags[0]}
	ngo=${flags[1]}
	local goflags=() tkflags=()
	for ((i = 0; i < ngo; i++)); do goflags+=("${flags[2 + i]}"); done
	ntk=${flags[2 + ngo]}
	for ((i = 0; i < ntk; i++)); do tkflags+=("${flags[3 + ngo + i]}"); done

	store=$W/stores/$slug.$variant
	rm -rf "$store"
	mkdir -p "$store"
	for c in "${COMMITS[@]}"; do
		local tree=$W/trees/$c
		run_arm "$c" "$dir" "$variant" kept "$store" "$tree" "$cgo" "${tkflags[@]}"
		fresh=$(mktemp -d "$W/fresh-XXXXXXXX")
		run_arm "$c" "$dir" "$variant" fresh "$fresh" "$tree" "$cgo" "${tkflags[@]}"
		rm -rf "$fresh"
		inventory "$c" "$dir" "$variant" "$tree" "$cgo" "${goflags[@]}"
	done
	rm -f "$W/bin/$slug.$variant.test"
	: >"$W/done/$slug.$variant"
	store_program "$slug" "$variant"
	say "done $dir $variant"
}

# stored_name: the name of a program's archive. A variant holds : + and , which an object name may
# not, and which tar reads as a remote host in an archive's name. SF_STORE_PREFIX names what made
# the archive where one store serves more than one tool: the controls run two builds of testkeys in
# one Job, under one RT_STORE, and without it c1's run took back the archive c2's run had just
# stored and ran nothing. The arms leave it empty, so a later Job of the same ref and shard finds
# what an earlier one stored.
stored_name() { printf '%s%s.%s.tar.gz' "${SF_STORE_PREFIX:-}" "$1" "$2" | tr ':+,' '___'; }

# store_program: put this program's whole result where a dead pod cannot take it with it: every
# file that compare.py reads, the traces and the exit statuses among them. A program that could not
# be stored is named, and the shard then ends nonzero.
store_program() {
	local slug=$1 variant=$2 name tar c files=()
	[ -n "${RT_STORE:-}" ] && [ -x "${RT_STORE:-}" ] || return 0
	name=$(stored_name "$slug" "$variant")
	tar=$W/logs/$name
	# An unmatched pattern must disappear, not stay as a literal name: tar would then fail on a
	# file that does not exist and a finished program would be reported as one that was not stored.
	local had_nullglob=0
	shopt -q nullglob && had_nullglob=1
	shopt -s nullglob
	files=("done/$slug.$variant")
	for c in "${COMMITS[@]}"; do
		files+=("$W/results/$c/$slug.$variant".* "$W/inventory/$c/$slug.$variant".* "$W/meta/$c.$slug.$variant".* "$W/meta/$c".changed-*)
	done
	((had_nullglob)) || shopt -u nullglob
	if ((${#files[@]} < 2)); then
		say "NOT STORED: $slug $variant: it wrote no file to store"
		echo "$slug $variant" >>"$W/logs/not-stored-$shard"
		return 0
	fi
	if (cd "$W" && tar --force-local -czf "$tar" "${files[@]#"$W"/}") && "$RT_STORE" put "$tar" "$name"; then
		rm -f "$tar"
	else
		say "NOT STORED: $slug $variant"
		echo "$slug $variant" >>"$W/logs/not-stored-$shard"
	fi
}

# restore_program: take back what an earlier Job of this ref and shard stored. True only where the
# archive holds the program's done mark.
restore_program() {
	local slug=$1 variant=$2 name tar
	[ -n "${RT_STORE:-}" ] && [ -x "${RT_STORE:-}" ] || return 1
	name=$(stored_name "$slug" "$variant")
	tar=$W/logs/$name
	"$RT_STORE" get "$name" "$tar" >/dev/null 2>&1 && tar --force-local -xzf "$tar" -C "$W"
	rm -f "$tar"
	[ -f "$W/done/$slug.$variant" ]
}

# ---------------------------------------------------------------- the shard
pending=()
index=0
for row in "${ROWS[@]}"; do
	dir=${row%%$'\t'*}
	variant=${row#*$'\t'}
	if ((index % shards == shard)); then
		if [ -f "$W/done/$(slug_of "$dir").$variant" ]; then
			say "already done, skipping: $dir $variant"
		elif restore_program "$(slug_of "$dir")" "$variant"; then
			say "restored from an earlier Job, skipping: $dir $variant"
		else
			pending+=("$row")
		fi
	fi
	index=$((index + 1))
done
say "this shard holds ${#pending[@]} program(s) still to run"
if ((${#pending[@]} == 0)); then
	say "the shard enumerated no program to run: either every one is done or the shard is empty"
fi

running=0
started=()
for row in "${pending[@]}"; do
	dir=${row%%$'\t'*}
	variant=${row#*$'\t'}
	one_program "$dir" "$variant" &
	started+=($!)
	running=$((running + 1))
	# `wait` with no name waits for every job of the shell, and bash 5.1 and later count the
	# process substitution of this script's own log among them: the tee of
	# `exec > >(tee -a ...)` reads until its pipe closes, which happens when this script ends,
	# so a bare `wait` here never returns. Six Jobs of this check sat in that wait for hours at
	# about 25 millicores, and three runs of it on the session's own machine sat there for four.
	# Naming the programs' own jobs waits for them and for nothing else.
	if ((running % JOBS == 0)); then
		wait "${started[@]}" 2>/dev/null
		started=()
	fi
done
((${#started[@]} == 0)) || wait "${started[@]}" 2>/dev/null

failed=0
for row in "${pending[@]}"; do
	dir=${row%%$'\t'*}
	variant=${row#*$'\t'}
	[ -f "$W/done/$(slug_of "$dir").$variant" ] || { say "NOT DONE: $dir $variant"; failed=$((failed + 1)); }
done
unstored=0
[ ! -f "$W/logs/not-stored-$shard" ] || unstored=$(wc -l <"$W/logs/not-stored-$shard")
say "shard $shard: ${#pending[@]} program(s) attempted, $failed not finished, $unstored not stored"
exit $((failed > 0 || unstored > 0))
