# Shared steps of INFRA-7302's seed measurement Jobs, sourced by each check's job.sh. A Job runs at
# --ref <a commit of legion/INFRA-7302-measure whose tree is eb7fdeac plus these harness files>,
# whose .github/ci-images.yaml gives the pod its PostgreSQL sidecar, and --second-ref <the search
# head>, whose code it measures from RT_SECOND_ROOT. The step form is the counts measurement Job's
# (legion/INFRA-7302-wip-measure-3, measure.sh).
# shellcheck shell=bash

export LC_ALL=C GOFLAGS=-p=4
measure_root=${RT_ROOT:?the runner names the harness checkout}
head_root=${RT_SECOND_ROOT:?the Job takes the head as --second-ref}
seed_dir=$measure_root/scripts/search-measure/infra7302/seed
: "${out:?job.sh sets out}"
# The runner owns /work/bin; the command may write only under /work/tmp and /work/out.
mkdir -p "$out" /work/tmp/bin || exit 2
first=0

# The seed: dispatch-seed's expert-press scale 1, kept in rt-store under the Job's --store-key.
seed_key=infra7302-expert-press-scale1-20261219
seed_object=expert-press-scale1.tar
seed_generation=1797655595626487
seed_sha256=8a9e2b95dca8213fff818081437efdea347674126578a209b0d6e7d59971b120
seed_database=dispatch_bench

step() {
	local name=$1
	shift
	printf '%s\tstart\t%s\n' "$name" "$(date -u +%FT%TZ)" >>"$out/steps.tsv"
	"$@" >"$out/$name.log" 2>&1
	local rc=$?
	printf '%s\texit %d\t%s\n' "$name" "$rc" "$(date -u +%FT%TZ)" >>"$out/steps.tsv"
	printf '%s: exit %d\n' "$name" "$rc"
	tail -n 40 "$out/$name.log"
	if ((rc != 0 && first == 0)); then first=$rc; fi
	return "$rc"
}

# identity prints what the Job measures: the harness commit and the head, that the harness commit
# changes nothing beside eb7fdeac but these harnesses, each harness file's SHA-256, the toolchain and
# the database server.
identity() {
	git -C "$measure_root" rev-parse HEAD "HEAD^{tree}" &&
		git -C "$head_root" rev-parse HEAD "HEAD^{tree}" &&
		go version && psql --version && pg_restore --version &&
		test -n "${DISPATCH_TEST_DATABASE_URL:-}" && test -n "${RT_STORE:-}" &&
		psql "$DISPATCH_TEST_DATABASE_URL" -X -At -c 'select version()' -c 'show shared_buffers' -c 'show max_connections' \
			-c "select extname || ' ' || extversion from pg_available_extensions join pg_extension using (extname) order by 1" \
			-c "select current_setting('is_superuser')" &&
		(cd "$measure_root/scripts/search-measure/infra7302" && find . -type f | sort | xargs sha256sum)
}

# admin_url is DISPATCH_TEST_DATABASE_URL's server with database $1.
admin_url() {
	python3 - "$DISPATCH_TEST_DATABASE_URL" "$1" <<'PY'
import sys, urllib.parse
parts = urllib.parse.urlsplit(sys.argv[1])
print(urllib.parse.urlunsplit(parts._replace(path="/" + sys.argv[2])))
PY
}

# restore_seed fetches the seed from rt-store, holds it to its SHA-256, and restores it into
# $seed_database, then analyzes it and prints its census, which must be the seed's.
restore_seed() {
	"$RT_STORE" get "$seed_object" /work/tmp/seed.tar || return 1
	local sum
	sum=$(sha256sum /work/tmp/seed.tar | cut -d' ' -f1)
	[[ $sum == "$seed_sha256" ]] || { printf 'the seed is %s, not %s\n' "$sum" "$seed_sha256"; return 1; }
	mkdir -p /work/tmp/seed && tar -xf /work/tmp/seed.tar -C /work/tmp/seed && rm -f /work/tmp/seed.tar || return 1
	psql "$DISPATCH_TEST_DATABASE_URL" -X -v ON_ERROR_STOP=1 -c "create database $seed_database" || return 1
	# pg_restore exits 1 on any error it passed over, such as an object the target server already
	# has (the public schema); the census below is what holds the restored data to the seed's.
	pg_restore --jobs 4 --no-owner --no-privileges -d "$(admin_url "$seed_database")" /work/tmp/seed/expert-press-scale1 ||
		printf 'pg_restore exited %d; its errors are above\n' "$?"
	rm -rf /work/tmp/seed
	psql "$(admin_url "$seed_database")" -X -v ON_ERROR_STOP=1 -c 'vacuum (analyze)' || return 1
	seed_census
}

seed_census() {
	psql "$(admin_url "$seed_database")" -X -v ON_ERROR_STOP=1 -At -F $'\t' <<'SQL'
select 'issues', count(*) from issues;
select 'search_items', count(*) from search_items;
select 'search_items_queue', count(*) from search_items_queue;
select 'search_items_fill_done', done from search_items_fill;
select 'embeddings', count(*) from embeddings;
select 'database_bytes', pg_database_size(current_database());
do $$ begin
  if (select count(*) from issues) <> 16371 or (select count(*) from search_items) <> 383525 or not (select done from search_items_fill) then
    raise exception 'the restored database is not the expert-press scale-1 seed: 16,371 issues, 383,525 search_items rows and a done search_items fill';
  end if;
end $$;
SQL
}

# place_measurement copies this check's measurement files into the head's packages: each file named
# <package>__<file>, such as api__search_present_index_measure_test.go, goes to
# internal/dispatch/<package>/<file>. Each is built under the measure tag alone.
place_measurement() {
	local tree=$1 file base package
	for file in "$here"/*__*_test.go; do
		base=$(basename "$file")
		package=${base%%__*}
		cp "$file" "$tree/packages/envoy/internal/dispatch/$package/${base#*__}" || return 1
	done
	git -C "$tree" status --porcelain
}

# build_test builds the test binary of package internal/dispatch/$2 of tree $1 under the measure
# tag, as $3.
build_test() {
	(cd "$1/packages/envoy" && go test -c -tags measure -o "$3" "./internal/dispatch/$2") && ls -la "$3"
}

# collect_default_logs copies the API tests' default-logger files into the output, which the API
# test binary writes in place of its standard error (sendDefaultLoggerToFile).
collect_default_logs() {
	local log
	for log in "${TMPDIR:-/tmp}"/dispatch-api-default-logger-*.log; do
		[[ -f $log ]] && gzip -c "$log" >"$out/$(basename "$log").gz"
	done
	return 0
}
