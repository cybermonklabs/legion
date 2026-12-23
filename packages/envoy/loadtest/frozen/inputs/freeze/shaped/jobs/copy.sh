# copy.sh (after lib.sh and corpus.sh): the copy of R7 (decision P9) that c-shaped reads, in place of
# the corpus. The head's seed-issue-shape writes it at the base's schema from COPY_SHAPES (the three
# issues' shapes) and COPY_READ (the read: links_by_rank, links_spread and each of the three's
# census line, every key the copy's), with the filler of links its read names; the copy's gate is
# loadgen issue-reads-copy-gate built from HARNESS (a measuring commit of the head with the harness,
# or the harness branch's commit), with that commit's census.sql; the base's server settles it. READ
# names the read beside the gate's sum of the links ahead of the last of the three (for R7's copy,
# census-r7-jsonl@v2). Every input names placeholders and sizes alone.
: "${COPY_SHAPES:?COPY_SHAPES holds the shapes of the three issues}" "${COPY_READ:?COPY_READ holds the read}" "${READ:?READ names the read}"
: "${HARNESS:?HARNESS names the commit whose loadgen gates the copy}"
printf '%s\n' "$COPY_SHAPES" > /work/copy-shapes.json
printf '%s\n' "$COPY_READ" > /work/copy-read.jsonl
THREE=$(jq -r 'select(.part == "links_by_rank") | [.three[].key] | join(" ")' /work/copy-read.jsonl)
[ -n "$THREE" ] || fail "COPY_READ holds no links_by_rank line naming the three"
LAST=${THREE##* }
FILL_CLASSID=1179208780 # refs.backlinkFillSlotNamespace, "FILL", the first key of every fill slot

# build_copy_tools: the head's seed as a test binary, and loadgen and census.sql from HARNESS.
build_copy_tools() {
  checkout /work/harness "$HARNESS"
  (cd /work/head/packages/envoy && go test -c -o /work/seed.test ./internal/dispatch/cmd/seed-issue-shape) > /work/seed-build.log 2>&1 ||
    { tail -n 40 /work/seed-build.log; fail "build the seed"; }
  (cd /work/harness/packages/envoy && go build -o /work/loadgen ./loadtest) > /work/loadgen-build.log 2>&1 ||
    { tail -n 40 /work/loadgen-build.log; fail "build loadgen at $HARNESS"; }
  CENSUS_SQL=/work/harness/packages/envoy/loadtest/testdata/issue-reads/census.sql
  [ -f "$CENSUS_SQL" ] || fail "no census.sql at $HARNESS"
  say "COPY-INPUTS read=$READ shapes=$(sha256sum /work/copy-shapes.json | cut -c1-16) read_sha256=$(sha256sum /work/copy-read.jsonl | cut -c1-16) census.sql=$(sha256sum "$CENSUS_SQL" | cut -c1-16) harness=$HARNESS three='$THREE'"
}

# seed_copy <db>: the copy at the base's schema, the filler's record in /work/filler.json.
seed_copy() {
  local started=$SECONDS schema
  q postgres "create database $1" > /dev/null && q "$1" 'create extension vector' > /dev/null || fail "create $1"
  (cd /work/head/packages/envoy/internal/dispatch/cmd/seed-issue-shape &&
    ISSUE_SHAPE_DATABASE_URL="$(PGURL "$1")" ISSUE_SHAPE_FILE=/work/copy-shapes.json ISSUE_SHAPE_LINKS_READ=/work/copy-read.jsonl \
      ISSUE_SHAPE_FILLER_OUT=/work/filler.json ISSUE_SHAPE_MIGRATE_THROUGH="$SEED_THROUGH" \
      /work/seed.test -test.run '^TestSeedIssueShape$' -test.count=1 -test.v -test.timeout 0) > /work/seed.log 2>&1 ||
    { tail -n 80 /work/seed.log | sed "s/^/$P-SEEDLOG /"; fail "seed $1"; }
  schema=$(q "$1" 'select max(version) from schema_migrations')
  say "SEEDED $1 seconds=$((SECONDS - started)) schema=$schema size=$(q postgres "select pg_size_pretty(pg_database_size('$1'))")"
  [ "$schema" = "$BASE_NEWEST" ] || fail "the seed left schema $schema, not the base's $BASE_NEWEST"
  grep -E '^\s*--- (PASS|FAIL)' /work/seed.log | sed "s/^/$P-SEEDLOG /"
}

# copy_gate <db>: the copy's gate, each of its counts against the read's floor; a short count stops
# the run. Then the counts of the copy in SQL, as the fill orders the issues (most links first, then
# key collate "C"): its issues with links and rows of refs and block_refs that point into an issue,
# each of the three's links and rank, and the links of the issues ahead of the last of the three,
# beside the read that floors them. /work/ranked.txt keeps "rank key links".
copy_gate() {
  local db=$1 status k rank links ahead
  printf '%s\n' "$(PGURL "$db")" > /work/copy.pg
  /work/loadgen issue-reads-copy-gate -pg-file /work/copy.pg -read /work/copy-read.jsonl -filler /work/filler.json \
    -census-sql "$CENSUS_SQL" -out /work/copy-gate.json -rng-seed 7290 > /work/copy-gate.log 2>&1
  status=$?
  sed "s/^/$P-GATE /" /work/copy-gate.log
  q "$db" "with links (key, n) as (
      select l.to_id, count(*) from (
        select r.to_id from public.refs r where r.to_kind = 'issue'
        union all
        select b.to_id from public.block_refs b where b.to_kind = 'issue'
      ) l (to_id) group by l.to_id)
    select i.key, links.n from public.issues i join links on links.key = i.key
    order by links.n desc, i.key collate \"C\"" | awk -F'|' '{print NR, $1, $2}' > /work/ranked.txt
  say "COPY issues_with_links=$(wc -l < /work/ranked.txt) rows=$(awk '{s += $3} END {print s + 0}' /work/ranked.txt) issues=$(q "$db" 'select count(*) from public.issues')"
  for k in $THREE; do
    read -r rank _ links < <(awk -v k="$k" '$2 == k' /work/ranked.txt)
    say "COPY $k links=${links:-0} rank=${rank:-none} read=$(jq -c --arg k "$k" 'select(.part == "links_by_rank") | .three[] | select(.key == $k) | {links, rank}' /work/copy-read.jsonl)"
  done
  read -r rank _ _ < <(awk -v k="$LAST" '$2 == k' /work/ranked.txt)
  ahead=$(awk -v r="${rank:-0}" '$1 < r {s += $3} END {print s + 0}' /work/ranked.txt)
  say "COPY ahead-of-$LAST issues=$((${rank:-1} - 1)) links=$ahead read=$READ read_ahead=$(jq -s '[.[] | select(.part == "links_spread") | .ahead | add] | first' /work/copy-read.jsonl)"
  [ "$status" = 0 ] || fail "the copy's gate: the copy holds less than its read $READ"
  say "GATE PASS read=$READ"
}

# build_copy_templates: copy (the base's schema, gated, settled by the base's server, analyzed) and
# copy_head (a clone the head's server migrated and filled, settled).
build_copy_templates() {
  seed_copy copy
  copy_gate copy
  start_server settle-base /work/dispatch-base copy 8801
  settle copy
  stop_server settle-base
  q copy 'vacuum analyze' > /dev/null || fail "vacuum analyze copy"
  clone copy copy_head
  start_server settle-head /work/dispatch-head copy_head 8802
  settle copy_head fill
  stop_server settle-head
  say "FILL template $(q copy_head "select id || ' fill_started_at=' || fill_started_at || ' fill_ended_at=' || fill_ended_at from issue_backlink_count_definitions")"
}

# elapsed_src <server name> <user agent prefix>: "<elapsed> <status> <count_source> <ua>" of each
# logged request whose user agent starts with the prefix; "-" where the line names no source.
elapsed_src() {
  grep 'msg="dispatch: request"' "/work/server-$1.log" | grep -E "user_agent=\"?$2" | awk '{
    delete v; ua = ""
    for (i = 1; i <= NF; i++) { if (split($i, kv, "=") == 2) v[kv[1]] = kv[2] }
    if (match($0, /user_agent="[^"]*"/)) ua = substr($0, RSTART + 12, RLENGTH - 13)
    else if (match($0, /user_agent=[^ ]*/)) ua = substr($0, RSTART + 11, RLENGTH - 11)
    print v["elapsed_ms"], v["status"], (v["count_source"] == "" ? "-" : v["count_source"]), ua
  }'
}
