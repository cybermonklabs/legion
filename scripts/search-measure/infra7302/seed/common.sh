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

# SEED_SMOKE is set by a launcher's --smoke alone. A smoke builds a small database with the head's
# own cmd/dispatch-seed in place of the restored seed and runs every step on it in minutes; the
# measurements read DISPATCH_BENCH_SMOKE to shrink their sizes and to print, not judge, the bars that
# only the full seed's size can meet.
smoke=${SEED_SMOKE:-}
case $smoke in
"") ;;
1) export DISPATCH_BENCH_SMOKE=1 ;;
*) printf 'SEED_SMOKE is %q; only the launcher sets it, to 1\n' "$smoke" >&2; exit 64 ;;
esac
# smoke_scale seeds about 160 issues and 3,800 search_items rows in expert-press: the least at which
# every subject the measurements choose (a public project of 10 issues, a title phrase, words of
# several item counts) is there.
smoke_scale=0.01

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
		test -n "${DISPATCH_TEST_DATABASE_URL:-}" && { [[ -n $smoke ]] || test -n "${RT_STORE:-}"; } &&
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
# $seed_database, then analyzes it and prints its census, which must be the seed's. A smoke seeds
# $seed_database with the head's cmd/dispatch-seed instead (seed_small).
restore_seed() {
	[[ -z $smoke ]] || { seed_small; return; }
	"$RT_STORE" get "$seed_object" /work/tmp/seed.tar || return 1
	local sum
	sum=$(sha256sum /work/tmp/seed.tar | cut -d' ' -f1)
	[[ $sum == "$seed_sha256" ]] || { printf 'the seed is %s, not %s\n' "$sum" "$seed_sha256"; return 1; }
	mkdir -p /work/tmp/seed && tar -xf /work/tmp/seed.tar -C /work/tmp/seed && rm -f /work/tmp/seed.tar || return 1
	psql "$DISPATCH_TEST_DATABASE_URL" -X -v ON_ERROR_STOP=1 -c "create database $seed_database" || return 1
	# A parallel index build takes a shared memory segment of maintenance_work_mem on the sidecar's
	# /dev/shm, a 1Gi volume, so the restore's concurrent HNSW builds each run without workers, in
	# 1GB of their own memory whatever the Job's server sets: four at most, beside shared_buffers in
	# the sidecar's 16Gi. pg_restore exits 1 on any error it passed over; the one a restore of the
	# seed may pass over is the public schema, which a new database already holds.
	PGOPTIONS='-c max_parallel_maintenance_workers=0 -c maintenance_work_mem=1GB' pg_restore --jobs 4 \
		--no-owner --no-privileges -d "$(admin_url "$seed_database")" /work/tmp/seed/expert-press-scale1 2>/work/tmp/restore.err
	local rc=$?
	cat /work/tmp/restore.err
	rm -rf /work/tmp/seed
	if grep 'pg_restore: error:' /work/tmp/restore.err | grep -qv 'schema "public" already exists'; then
		printf 'pg_restore exited %d and failed on an object of the seed; its errors are above\n' "$rc"
		return 1
	fi
	psql "$(admin_url "$seed_database")" -X -v ON_ERROR_STOP=1 -c 'vacuum (analyze)' || return 1
	seed_census
}

# seed_small fills a new $seed_database with the head's cmd/dispatch-seed, the expert-press profile at
# $smoke_scale, which migrates it to the head as the measurements' first step migrates the full seed.
# That migration gives the server's role its default statement_timeout in this database (store
# migration 20261224031500), which the full seed's sessions meet from that first step on.
seed_small() {
	(cd "$head_root/packages/envoy" && go build -o /work/tmp/bin/dispatch-seed ./cmd/dispatch-seed) || return 1
	psql "$DISPATCH_TEST_DATABASE_URL" -X -v ON_ERROR_STOP=1 -c "create database $seed_database" || return 1
	/work/tmp/bin/dispatch-seed --database-url "$(admin_url "$seed_database")" --profile expert-press --scale "$smoke_scale" || return 1
	psql "$(admin_url "$seed_database")" -X -v ON_ERROR_STOP=1 -c 'vacuum (analyze)' || return 1
	seed_census
}

# seed_census prints the database's counts and the settings a new session of the measurements' role
# starts with; it holds a done search_items fill, and the full seed to its own counts.
seed_census() {
	psql "$(admin_url "$seed_database")" -X -v ON_ERROR_STOP=1 -v smoke="${smoke:-0}" -At -F $'\t' <<'SQL'
select 'issues', count(*) from issues;
select 'search_items', count(*) from search_items;
select 'search_items_queue', count(*) from search_items_queue;
select 'search_items_fill_done', done from search_items_fill;
select 'embeddings', count(*) from embeddings;
select 'database_bytes', pg_database_size(current_database());
select 'session statement_timeout', current_setting('statement_timeout');
select 'role setting', coalesce(r.rolname, 'every role'), array_to_string(s.setconfig, ',')
  from pg_db_role_setting s left join pg_roles r on r.oid = s.setrole
 where s.setdatabase in (0, (select oid from pg_database where datname = current_database()));
do $$ begin
  if not (select done from search_items_fill) then
    raise exception 'the database''s search_items fill is not done';
  end if;
end $$;
\if :smoke
\else
do $$ begin
  if (select count(*) from issues) <> 16371 or (select count(*) from search_items) <> 383525 then
    raise exception 'the restored database is not the expert-press scale-1 seed: 16,371 issues and 383,525 search_items rows';
  end if;
end $$;
\endif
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
