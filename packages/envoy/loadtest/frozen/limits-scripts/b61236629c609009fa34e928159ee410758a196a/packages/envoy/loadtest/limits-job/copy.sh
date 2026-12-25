# copy.sh: the copy of the settled template, sourced by run.sh after lib.sh. The template the writes
# phase settles (the census's shapes, the writes, the block-index drain: about 16 hours at the copy of
# R7) depends on the base alone, so it is built once per base and kept as a physical copy of the
# whole Postgres directory, taken from a cleanly stopped cluster; a later run at that base restores it
# byte for byte in place of the seed, the writes and the drain (README.txt, "The copy of the settled
# template").
#
# SNAPSHOT_TEMPLATE=1, a producing run: at the writes phase's end, after the copy gate and the largest
# walk, copy_produce stores the copy and prints the TEMPLATE_SNAPSHOT value that names it.
# TEMPLATE_SNAPSHOT="<object> <generation> <sha256>", a restoring run: the template phase restores the
# copy (copy_restore_template) and the writes phase reads its gates again (copy_restore_writes).
# Either needs counted-relations.txt among the inputs: the relations the physical readings name.

# results/ of the build bucket, where no age rule deletes an object (in/ is deleted at 7 days, out/
# at 60).
COPY_PREFIX=results/INFRA-7290/copies
COPY_ROOT=$LOADTEST_ROOT/copy
COPY_PGDATA=$LOADTEST_ROOT/pg/data
# The inputs the template and writes phases read, whose bytes the copy is made of. skeletons.json and
# counted-relations.txt are read only after it, and may differ between the runs that read one copy.
COPY_INPUTS='shapes.json writes.json links-read.jsonl workload.json'
COUNTED_RELATIONS=$IN/counted-relations.txt
# A restore keeps these files of its own stack.sh setup's cluster: the copy brings the data and the
# restoring run's stack its settings, which copy_postgres_check holds to the producing run's.
PG_CONF_FILES='postgresql.conf postgresql.auto.conf pg_hba.conf pg_ident.conf'
# The file store's own pinned environment (start_file_store's moto 5.2.6), whose boto3 reads and
# writes its objects.
FILE_STORE_PY=(uv run --no-project --exclude-newer 2026-12-03T00:00:00Z --with 'moto[server]==5.2.6' python3 -)

# copy_mode_check: refuses a run that both stores and restores a copy, and a run of either without
# counted-relations.txt, with a line in it that is no schema-qualified name (or such a name after
# toast: or toast-index:, as a statement-capture run's scan-list.txt names a table's TOAST table and
# index), or (producing) without SCRIPTS_COMMIT, the commit of these scripts that the copy records,
# with TOOLS_REPLACES not '<full commit> <why>' (the pinned tools commit MEASURE replaces and why,
# which meta.json records), or without pg_visibility and pgstattuple in the image's Postgres (a
# restoring run names the one it lacks, and its reading leaves those measures out). Keeps the list's
# names in COUNTED_NAMES (a JSON array) and COUNTED_SQL (an SQL text[]). Run in the builds phase, so
# a bad list stops the run before the hours of the template.
copy_mode_check() {
  local name re='^(toast:|toast-index:)?[a-z_][a-z0-9_$]*\.[a-z_][a-z0-9_$]*$' object generation sha share extension missing=''
  local -a names=()
  [ -z "${SNAPSHOT_TEMPLATE:-}" ] || [ -z "${TEMPLATE_SNAPSHOT:-}" ] ||
    fail "SNAPSHOT_TEMPLATE and TEMPLATE_SNAPSHOT: a run stores a copy or restores one, not both"
  [ -n "${SNAPSHOT_TEMPLATE:-}${TEMPLATE_SNAPSHOT:-}" ] || return 0
  [ -s "$COUNTED_RELATIONS" ] || fail "no staged counted-relations.txt (INPUTS): the copy's physical readings name its relations"
  while read -r name; do
    case $name in '' | '#'*) continue ;; esac
    [[ $name =~ $re ]] || fail "counted-relations.txt: '$name' is no schema-qualified relation name"
    names+=("$name")
  done < "$COUNTED_RELATIONS"
  COUNTED_NAMES='[]' COUNTED_SQL='array[]::text[]'
  if [ "${#names[@]}" -gt 0 ]; then
    COUNTED_NAMES=$(printf '%s\n' "${names[@]}" | jq -Rsc 'split("\n") | map(select(. != ""))')
    COUNTED_SQL="array[$(printf "'%s'," "${names[@]}" | sed 's/,$//')]::text[]"
  fi
  share=$("$PGBIN/pg_config" --sharedir) || fail "read $PGBIN/pg_config"
  for extension in pg_visibility pgstattuple; do
    [ -f "$share/extension/$extension.control" ] || missing+=" $extension"
  done
  if [ -n "$missing" ]; then
    [ -z "${SNAPSHOT_TEMPLATE:-}" ] ||
      fail "the image's Postgres holds no$missing ($share/extension): a copy is stored only with its physical readings"
    say "COPY-EXTENSIONS the image's Postgres holds no$missing: the physical readings leave its fields null"
  else
    say "COPY-EXTENSIONS pg_visibility and pgstattuple in $share/extension: the physical readings install them in a throwaway clone"
  fi
  if [ -n "${SNAPSHOT_TEMPLATE:-}" ]; then
    [[ ${SCRIPTS_COMMIT:-} =~ ^[0-9a-f]{40}$ ]] ||
      fail "SNAPSHOT_TEMPLATE needs SCRIPTS_COMMIT, the full commit of these scripts, which the copy's meta.json records"
    if [ -n "${TOOLS_REPLACES:-}" ]; then
      [[ $TOOLS_REPLACES =~ ^[0-9a-f]{40}\ +[^\ ] ]] ||
        fail "TOOLS_REPLACES='$TOOLS_REPLACES': want '<the replaced tools commit> <why>'"
      say "COPY-TOOLS $MEASURE replaces ${TOOLS_REPLACES%% *}: ${TOOLS_REPLACES#* }"
    fi
    say "COPY-MODE produce: the writes phase stores the copy; counted relations ${#names[@]}; scripts $SCRIPTS_COMMIT"
  else
    read -r object generation sha <<< "$TEMPLATE_SNAPSHOT"
    [[ -n $object && $generation =~ ^[0-9]+$ && $sha =~ ^[0-9a-f]{64}$ ]] ||
      fail "TEMPLATE_SNAPSHOT='$TEMPLATE_SNAPSHOT': want '<object> <generation> <sha256>'"
    say "COPY-MODE restore: $object#$generation sha256=$sha; counted relations ${#names[@]}; scripts ${SCRIPTS_COMMIT:-unnamed}"
  fi
}

# input_sha NAME: the sha256 of the staged input NAME, or none.
input_sha() {
  if [ -f "$IN/$1" ]; then sha256sum "$IN/$1" | cut -d' ' -f1; else echo none; fi
}

# copy_inputs_json: {"<name>": "<sha256>"} of every input INPUTS staged.
copy_inputs_json() {
  local name rest
  while read -r name rest; do
    [ -n "$name" ] && printf '%s %s\n' "$name" "$(input_sha "$name")"
  done <<< "${INPUTS:-}" | jq -Rn '[inputs | split(" ") | {key: .[0], value: .[1]}] | from_entries'
}

COPY_EXTENSIONS_SQL="select coalesce(json_object_agg(e.extname, json_build_object('installed', e.extversion, 'available', a.default_version) order by e.extname), '{}')
  from pg_extension e left join pg_available_extensions a on a.name = e.extname"

# copy_identity: one JSON object naming the running Postgres: version(), server_version_num, the
# Debian packages of the server and of pgvector, the pg_textsearch commit make-job.py builds, the
# extensions of the databases postgres and dispatch_seed with their installed and available versions,
# and each setting that a configuration file, the command line or the environment sets (pg_settings'
# source), which is what initdb, stack.sh and run.sh set beside Postgres's built-in defaults.
copy_identity() {
  local server ext_postgres ext_seed packages textsearch
  server=$(q postgres "select json_build_object('version', version(), 'server_version_num', current_setting('server_version_num')::int,
      'settings', (select json_object_agg(name, setting order by name) from pg_settings
        where source in ('configuration file', 'command line', 'environment variable')))") || return 1
  ext_postgres=$(q postgres "$COPY_EXTENSIONS_SQL") && ext_seed=$(q dispatch_seed "$COPY_EXTENSIONS_SQL") || return 1
  packages=$({ dpkg-query -W -f '${Package} ${Version}\n' postgresql-18 postgresql-18-pgvector 2> /dev/null || true; } |
    jq -Rn '[inputs | select(. != "") | split(" ") | {key: .[0], value: .[1]}] | from_entries') || return 1
  textsearch=$(git -c safe.directory=/tmp/pg_textsearch -C /tmp/pg_textsearch rev-parse HEAD 2> /dev/null) || textsearch=unknown
  jq -cn --argjson s "$server" --argjson ep "$ext_postgres" --argjson es "$ext_seed" --argjson p "$packages" --arg t "$textsearch" \
    '$s + {packages: $p, pg_textsearch_commit: $t, extensions: {postgres: $ep, dispatch_seed: $es}}'
}

# copy_postgres_check META: refuses (fail) a restore whose running Postgres is not the copy's: its
# version, packages, pg_textsearch commit, extensions and settings (copy_identity) must read as the
# producing run read them right before the copy. Prints each difference as a COPY-POSTGRES-DIFFERS
# line.
copy_postgres_check() {
  local meta=$1 now differs flat='paths(scalars) as $p | "\($p | map(tostring) | join("."))=\(getpath($p))"'
  now=$(copy_identity) || fail "read the restored Postgres's version, extensions and settings"
  differs=$(diff <(jq -r ".postgres | $flat" "$meta" | sort) <(jq -r "$flat" <<< "$now" | sort) | sed -n 's/^< /copy: /p; s/^> /this run: /p')
  if [ -n "$differs" ]; then
    sed "s/^/$P-COPY-POSTGRES-DIFFERS /" <<< "$differs"
    fail "the restored copy runs on another Postgres version, extension or setting than it was made on (COPY-POSTGRES-DIFFERS lines): no run counts on it"
  fi
  say "COPY-POSTGRES the producing run's version, packages, extensions and $(jq '.settings | length' <<< "$now") settings: $(jq -r .version <<< "$now")"
}

# copy_key_check META: refuses (fail) a copy whose key is not this run's: the base commit and the base
# binary's sha256, each input of COPY_INPUTS (the same sha256, or staged in neither run), the
# workload's first cohort issue (the issue the writes give c-v1-same's message and handoff) and
# RNG_SEED (the copy gate's draw). Prints each difference as a COPY-KEY-DIFFERS line.
copy_key_check() {
  local meta=$1 want got name binary
  local -a differs=()
  want=$(jq -r .base.commit "$meta")
  [ "$want" = "$BASE" ] || differs+=("base commit: copy $want, this run $BASE")
  want=$(jq -r .base.binary_sha256 "$meta") binary=$(jq -r .dispatch_binary_sha256 "$BIN/dispatch-base.json")
  [ "$want" = "$binary" ] || differs+=("base binary sha256: copy $want, this run $binary")
  for name in $COPY_INPUTS; do
    want=$(jq -r --arg n "$name" '.inputs[$n] // "none"' "$meta") got=$(input_sha "$name")
    [ "$want" = "$got" ] || differs+=("$name sha256: copy $want, this run $got")
  done
  want=$(jq -r .workload_first_issue "$meta") got=$(jq -r '.cohort[0]' "$WORKLOAD")
  [ "$want" = "$got" ] || differs+=("the workload's first cohort issue: copy $want, this run $got")
  want=$(jq -r .rng_seed "$meta")
  [ "$want" = "$RNG_SEED" ] || differs+=("RNG_SEED: copy $want, this run $RNG_SEED")
  if [ "${#differs[@]}" -gt 0 ]; then
    printf "$P-COPY-KEY-DIFFERS %s\n" "${differs[@]}"
    fail "the copy's key is not this run's (COPY-KEY-DIFFERS lines): it is not restored"
  fi
  say "COPY-KEY base $BASE binary $binary, inputs $(for name in $COPY_INPUTS; do printf '%s=%s ' "$name" "$(input_sha "$name" | cut -c1-12)"; done)first issue $got, RNG_SEED $RNG_SEED: the copy's"
}

# autovacuum_hold: no autovacuum from here (autovacuum = off, reloaded and read back, each running
# worker ended), so that a physical reading describes the pages that stay until the copy is taken,
# or until the reading ends; autovacuum on its own schedule could vacuum a relation between the two.
# autovacuum_release turns it on again (reset, read back) before any later phase.
autovacuum_hold() {
  local now tries
  q postgres 'alter system set autovacuum = off' > /dev/null && q postgres 'select pg_reload_conf()' > /dev/null || fail "turn autovacuum off"
  for tries in $(seq 1 30); do
    now=$(q postgres 'show autovacuum') && [ "$now" = off ] && break
    sleep 1
  done
  [ "$now" = off ] || fail "autovacuum reads '$now' after the reload, not off"
  for tries in $(seq 1 30); do
    now=$(q postgres "select count(pg_terminate_backend(pid)) from pg_stat_activity where backend_type = 'autovacuum worker'") || fail "end the autovacuum workers"
    [ "$now" = 0 ] && break
    sleep 1
  done
  [ "$now" = 0 ] || fail "autovacuum workers still run 30 s after autovacuum = off"
  say "AUTOVACUUM off for the physical reading, no worker running"
}

autovacuum_release() {
  local now tries
  q postgres 'alter system reset autovacuum' > /dev/null && q postgres 'select pg_reload_conf()' > /dev/null || fail "turn autovacuum on again"
  for tries in $(seq 1 30); do
    now=$(q postgres 'show autovacuum') && [ "$now" = on ] && break
    sleep 1
  done
  [ "$now" = on ] || fail "autovacuum reads '$now' after the reset, not on"
  say "AUTOVACUUM on again"
}

# physical_measures DB: compare_physical.py read (CompareRule's, beside these scripts) on DB, whose
# search path then reaches the schema copy_readings that holds pg_visibility and pgstattuple: every
# relation of schema public, then the pg_catalog relations counted-relations.txt names, each with its
# TOAST table and TOAST index.
physical_measures() {
  local catalog st
  local -a psql=(-h 127.0.0.1 -p "$(pg_port)" -U postgres -d "$1")
  catalog=$(mktemp "$TMPDIR/catalog-relations.XXXXXX") || return 1
  jq -r '.[] | select(startswith("pg_catalog."))' <<< "$COUNTED_NAMES" > "$catalog" &&
    PATH="$PGBIN:$PATH" PGOPTIONS='-c search_path=public,copy_readings' python3 "$here/compare_physical.py" read "${psql[@]}" &&
    { [ ! -s "$catalog" ] || PATH="$PGBIN:$PATH" PGOPTIONS='-c search_path=public,copy_readings' python3 "$here/compare_physical.py" read --relations "$catalog" "${psql[@]}"; }
  st=$?
  rm -f "$catalog"
  return "$st"
}

# copy_readings DB STAGE OUT: the physical state of DB, as OUT.txt and OUT.jsonl. OUT.txt holds the
# measures in compare_physical.py's form (physical_measures), which its gate reads: for each relation
# of schema public, each pg_catalog relation counted-relations.txt names, and each such table's TOAST
# table and TOAST index (toast:<table>, toast-index:<table>: their pg_toast names differ between
# copies), its pages and bytes from its files and, for a table, its all-visible pages from its
# visibility map and its dead rows counted in the relation (pgstattuple). OUT.jsonl holds one line per
# relation with those measures and, as figures beside them, its kind, access method, relpages,
# relallvisible, reltuples (pg_class), n_live_tup, n_dead_tup and its vacuums (pg_stat_all_tables, read
# on DB itself: a clone has no counters, and a clean stop keeps DB's); a relation the list names that
# DB does not hold is a line with present=false. pg_visibility and pgstattuple are installed only in a
# throwaway clone of DB (a file copy: the same pages, visibility map included), so DB, the template
# every phase clones, and the stored copy never hold them; the clone's catalogs do, so its pg_catalog
# measures read those catalogs after that install. An extension the image lacks is named unavailable
# and the measures are left out, except in a producing run, which stops: every copy is stored with
# its readings. Run between autovacuum_hold and autovacuum_release. STAGE names the reading (source,
# restored). Prints a PHYSICAL-READING line.
copy_readings() {
  local db=$1 stage=$2 out=$3 dir started=$SECONDS clone=copy_readings vm=available dead=available measured=yes
  dir=$(mktemp -d "$TMPDIR/readings.XXXXXX") || fail "make a directory for the $stage reading"
  cat > "$dir/catalog.sql" <<SQL
with base as (
  select c.oid, n.nspname || '.' || c.relname as name, c.reltoastrelid from pg_class c join pg_namespace n on n.oid = c.relnamespace
  where n.nspname = 'public' or (n.nspname || '.' || c.relname) = any ($COUNTED_SQL)
), rels as (
  select b.oid, b.name, null::text as toast_of from base b
  union all
  select b.reltoastrelid, 'toast:' || b.name, b.name from base b where b.reltoastrelid <> 0
  union all
  select i.indexrelid, 'toast-index:' || b.name, b.name from base b join pg_index i on i.indrelid = b.reltoastrelid where b.reltoastrelid <> 0
)
select json_build_object(
    'relation', r.name, 'toast_of', r.toast_of, 'listed', r.name = any ($COUNTED_SQL), 'present', true,
    'kind', case c.relkind when 'r' then 'table' when 'i' then 'index' when 'S' then 'sequence' when 't' then 'toast table'
      when 'm' then 'materialized view' when 'p' then 'partitioned table' when 'I' then 'partitioned index'
      when 'v' then 'view' when 'c' then 'composite type' when 'f' then 'foreign table' else c.relkind::text end,
    'am', a.amname, 'relpages', c.relpages, 'relallvisible', c.relallvisible, 'reltuples', c.reltuples,
    'n_live_tup', s.n_live_tup, 'n_dead_tup', s.n_dead_tup, 'vacuum_count', s.vacuum_count, 'autovacuum_count', s.autovacuum_count,
    'last_vacuum', s.last_vacuum, 'last_autovacuum', s.last_autovacuum)
  from rels r
  join pg_class c on c.oid = r.oid
  left join pg_am a on a.oid = c.relam
  left join pg_stat_all_tables s on s.relid = c.oid
  order by r.name;
SQL
  qf "$db" "$dir/catalog.sql" > "$dir/catalog.jsonl" || fail "the $stage physical reading of $db"
  q postgres "drop database if exists $clone" > /dev/null &&
    q postgres "create database $clone template $db strategy file_copy" > /dev/null &&
    q "$clone" "create schema copy_readings" > /dev/null ||
    fail "make $clone, a clone of $db, for the $stage reading's extensions"
  q "$clone" 'create extension pg_visibility with schema copy_readings' > /dev/null 2>&1 || vm=unavailable
  q "$clone" 'create extension pgstattuple with schema copy_readings' > /dev/null 2>&1 || dead=unavailable
  if [ "$vm $dead" != 'available available' ]; then
    [ -z "${SNAPSHOT_TEMPLATE:-}" ] ||
      fail "the $stage reading: pg_visibility $vm, pgstattuple $dead in this Postgres; a copy is stored only with its readings"
    measured=no
    : > "$out.txt"
  else
    physical_measures "$clone" > "$out.txt" || fail "the $stage reading's measures on $clone (compare_physical.py read)"
  fi
  q postgres "drop database $clone" > /dev/null || fail "drop $clone"
  python3 - "$out.txt" "$dir/catalog.jsonl" "$COUNTED_NAMES" "$out.jsonl" <<'READINGS' || fail "write the $stage reading $out.jsonl"
import json, sys
measures_path, catalog_path, listed, out_path = sys.argv[1:5]
measures = {}
for line in open(measures_path):
    if not line.strip():
        continue
    kind, name, *pairs = line.split()
    got = dict(p.split("=", 1) for p in pairs if "=" in p)
    measures[name] = {k: (int(got[k]) if got[k].isdigit() else got[k]) if k in got else None for k in ("pages", "bytes", "all_visible", "dead")}
empty = {"pages": None, "bytes": None, "all_visible": None, "dead": None}
have = set()
with open(out_path, "w") as out:
    for row in map(json.loads, open(catalog_path)):
        have.add(row["relation"])
        out.write(json.dumps({**row, **measures.get(row["relation"], empty)}) + "\n")
    for name in json.loads(listed):
        if name not in have:
            out.write(json.dumps({"relation": name, "listed": True, "present": False}) + "\n")
READINGS
  rm -rf "$dir"
  say "PHYSICAL-READING stage=$stage database=$db files=$out.txt,$out.jsonl relations=$(jq -s 'map(select(.present)) | length' "$out.jsonl") measured=$(grep -c '' "$out.txt") listed=$(jq -s 'map(select(.listed and .present)) | length' "$out.jsonl") listed_absent=$(jq -s 'map(select(.present | not)) | length' "$out.jsonl") pg_visibility=$vm pgstattuple=$dead measures=$measured seconds=$((SECONDS - started))"
}

# copy_physical_compare SOURCE RESTORED OUT: each relation's measures in the restored reading (its
# JSON lines) against the producing run's, exactly (a record beside the gates, never one of them):
# OUT holds one line per relation that differs or is in one reading alone, and a PHYSICAL-COMPARE
# line counts them.
copy_physical_compare() {
  local line
  line=$(python3 - "$@" <<'PHYSICAL_COMPARE'
import json, sys
fields = ("pages", "bytes", "all_visible", "dead")
def load(path):
    with open(path) as f:
        return {r["relation"]: r for r in map(json.loads, f) if r.get("present")}
source, restored = load(sys.argv[1]), load(sys.argv[2])
if source and not any("pages" in r for r in source.values()):
    # A source reading with no pages field (blocks, vm_all_visible, dead_tuple_count, pg_toast names)
    # was taken in another form: it is named, not held to these fields.
    print("not compared: the copy's source reading is of the older form (blocks, vm_all_visible, dead_tuple_count)")
    sys.exit(0)
same = differ = listed_differ = 0
with open(sys.argv[3], "w") as out:
    for name in sorted(source.keys() | restored.keys()):
        if name not in restored or name not in source:
            print(f"{'ONLY-SOURCE' if name in source else 'ONLY-RESTORED'} {name}", file=out)
            differ += 1
            continue
        a = {k: source[name].get(k) for k in fields}
        b = {k: restored[name].get(k) for k in fields}
        if a == b:
            same += 1
            continue
        differ += 1
        listed_differ += bool(restored[name].get("listed"))
        print(f"DIFFERS {name} " + " ".join(f"{k}={a[k]}->{b[k]}" for k in fields if a[k] != b[k]), file=out)
print(f"same={same} differ={differ} listed_differ={listed_differ}")
PHYSICAL_COMPARE
) || fail "compare the restored physical reading with the copy's"
  say "PHYSICAL-COMPARE $line (fields: pages bytes all_visible dead; each difference in $3)"
}

# copy_plan_shapes STATEMENTS OUT: the plan shape of each statement text of STATEMENTS (the base
# server's dry pass, as a statement-capture run for this code pair kept it, staged as
# base-statements.jsonl) on the restored copy, dispatch_seed, by compare_carry.py plan-shapes
# (CompareRule's, beside these scripts: EXPLAIN (GENERIC_PLAN, FORMAT JSON), which runs nothing). A
# figure that decides nothing in this Job: a text that does not plan is named and the run goes on.
copy_plan_shapes() {
  local started=$SECONDS
  if PATH="$PGBIN:$PATH" python3 "$here/compare_carry.py" plan-shapes "$1" "$2" -h 127.0.0.1 -p "$(pg_port)" -U postgres -d dispatch_seed > "$2.log" 2>&1; then
    say "PLAN-SHAPES $(grep -c '' "$2") texts of $(grep -c '' "$1") planned on dispatch_seed (the restored copy) into $2 in $((SECONDS - started)) s"
  else
    say "PLAN-SHAPES-FAILED compare_carry.py plan-shapes on dispatch_seed: $(tail -n 3 "$2.log" | tr '\n' ' ') (a figure; the run goes on)"
  fi
}

# file_store_py ACTION DIR: moto's objects out of the running file store into DIR (export) or from DIR
# into it (import), each with its content type, its user metadata and the SHA-256 checksum Dispatch
# stores with it (files/s3.go, Put); moto keeps its objects in the server's memory, so the copy must
# carry them. DIR holds objects/<n> and manifest.jsonl (each object's key, file, content type,
# metadata, checksum, sha256 and size). An import refuses a file whose sha256 is not its manifest's,
# and then reads the bucket back: its keys and sizes must be the manifest's. Prints a summary. boto3
# takes the file store's region and keys from the environment, the lines start_file_store wrote
# (file_store_env), as the seed's go test does.
file_store_py() {
  local -a store_env
  mapfile -t store_env < <(file_store_env)
  env "${store_env[@]}" "${FILE_STORE_PY[@]}" "$1" "$FILE_STORE_URL" "$FILE_STORE_BUCKET" "$2" <<'FILE_STORE'
import hashlib, json, os, sys
from concurrent.futures import ThreadPoolExecutor

import boto3
from botocore.config import Config

action, url, bucket, root = sys.argv[1:5]
s3 = boto3.client(
    "s3", endpoint_url=url,
    config=Config(s3={"addressing_style": "path"}, max_pool_connections=16,
                  request_checksum_calculation="when_required", response_checksum_validation="when_required"))
manifest = os.path.join(root, "manifest.jsonl")

def listing():
    held = {}
    for page in s3.get_paginator("list_objects_v2").paginate(Bucket=bucket):
        for item in page.get("Contents", []):
            held[item["Key"]] = item["Size"]
    return held

def export_one(numbered):
    n, key = numbered
    got = s3.get_object(Bucket=bucket, Key=key, ChecksumMode="ENABLED")
    name = f"objects/{n}"
    digest, size = hashlib.sha256(), 0
    with open(os.path.join(root, name), "wb") as f:
        for chunk in got["Body"].iter_chunks(1 << 20):
            f.write(chunk)
            digest.update(chunk)
            size += len(chunk)
    return {"key": key, "file": name, "content_type": got.get("ContentType"), "metadata": got.get("Metadata") or {},
            "checksum_sha256": got.get("ChecksumSHA256"), "sha256": digest.hexdigest(), "size": size}

def import_one(entry):
    path = os.path.join(root, entry["file"])
    digest = hashlib.sha256()
    with open(path, "rb") as f:
        for chunk in iter(lambda: f.read(1 << 20), b""):
            digest.update(chunk)
    if digest.hexdigest() != entry["sha256"]:
        raise ValueError(f"{entry['file']} ({entry['key']}): sha256 {digest.hexdigest()}, the manifest's {entry['sha256']}")
    put = {"Bucket": bucket, "Key": entry["key"], "ContentLength": entry["size"], "Metadata": entry["metadata"]}
    if entry["content_type"]:
        put["ContentType"] = entry["content_type"]
    if entry["checksum_sha256"]:
        put.update(ChecksumAlgorithm="SHA256", ChecksumSHA256=entry["checksum_sha256"])
    with open(path, "rb") as f:
        s3.put_object(Body=f, **put)

try:
    if action == "export":
        with ThreadPoolExecutor(16) as pool:
            entries = list(pool.map(export_one, enumerate(sorted(listing()))))
        with open(manifest, "w") as f:
            for entry in entries:
                f.write(json.dumps(entry, sort_keys=True) + "\n")
    elif action == "import":
        with open(manifest) as f:
            entries = [json.loads(line) for line in f]
        with ThreadPoolExecutor(16) as pool:
            list(pool.map(import_one, entries))
        held, want = listing(), {e["key"]: e["size"] for e in entries}
        if held != want:
            wrong = sorted(k for k in held.keys() | want.keys() if held.get(k) != want.get(k))
            raise ValueError(f"the bucket holds {len(held)} objects after the import, the manifest {len(want)}; "
                             f"{len(wrong)} keys differ in presence or size, first {wrong[:3]}")
    else:
        raise ValueError(f"unknown action {action}")
except Exception as error:
    print(f"file store {action}: {error}", file=sys.stderr)
    sys.exit(1)
print(f"objects={len(entries)} bytes={sum(e['size'] for e in entries)} with_checksum={sum(1 for e in entries if e['checksum_sha256'])} "
      f"content_types={len({e['content_type'] for e in entries})}")
FILE_STORE
}

file_store_export() {
  local summary
  mkdir -p "$1/objects" || fail "make $1/objects"
  summary=$(file_store_py export "$1") || fail "export the file store's objects to $1"
  say "FILE-STORE-EXPORT $summary"
}

file_store_import() {
  local summary
  summary=$(file_store_py import "$1") || fail "load the copy's file store objects from $1"
  say "FILE-STORE-IMPORT $summary"
}

# copy_lineage: the copy's lineage, as JSON: the base it was seeded at and each base whose server has
# migrated it since. A copy this run seeded has none since; a copy this run restored (COPY_SOURCE_META,
# its meta.json) and then stores again keeps the source's, with this run's base added where it is a
# later base than the source's (a carried copy).
copy_lineage() {
  if [ -s "${COPY_SOURCE_META:-}" ]; then
    jq -c --arg base "$BASE" '{seeded_base: (.lineage.seeded_base // .base.commit),
      migrated_by: ((.lineage.migrated_by // []) + (if .base.commit == $base then [] else [$base] end))}' "$COPY_SOURCE_META"
  else
    jq -cn --arg base "$BASE" '{seeded_base: $base, migrated_by: []}'
  fi
}

# copy_meta IDENTITY OUT: meta.json, the copy's key and record: the base (commit, binary sha256,
# newest migration); the lineage (copy_lineage); the tools (the measuring commit loadgen and the seed
# are built from, loadgen's sha256, the seed's and the loadtest package's trees, and the pinned tools
# commit it replaces with why, TOOLS_REPLACES, or null); these scripts
# (SCRIPTS_COMMIT and the sha256 of the Job's file bundle); every staged input's sha256 and the
# workload's; RNG_SEED; Postgres (copy_identity) and the image; the drain's evidence (the template
# wait's initial and final READINESS lines, its seconds, the KEPT-SETTLED line); c-v1-same's message
# and handoff ids; the clean stop (pg_controldata); the file store's summary; the producing run; and
# COPY_NOTE, what the producing run's maker records beside its inputs (null without it).
copy_meta() {
  local identity=$1 out=$2 evidence=$PHASE_DIR/block-window-readiness.txt initial final lineage
  lineage=$(copy_lineage) || fail "read the copy's lineage"
  initial=$(grep -m1 'READINESS .*stage=initial' "$evidence" 2> /dev/null)
  final=$(grep 'READINESS .*stage=final' "$evidence" 2> /dev/null | tail -n1)
  jq -n \
    --arg base "$BASE" --arg base_sha "$(jq -r .dispatch_binary_sha256 "$BIN/dispatch-base.json")" \
    --arg newest "$(jq -r .newest_migration "$BIN/dispatch-base.json")" \
    --arg tools "$MEASURE" --arg loadgen "$(sha256sum "$BIN/loadgen" | cut -d' ' -f1)" --arg replaces "${TOOLS_REPLACES:-}" --arg note "${COPY_NOTE:-}" \
    --arg seed_tree "$(git -C "$SRC" rev-parse "$MEASURE:packages/envoy/internal/dispatch/cmd/seed-issue-shape" 2> /dev/null)" \
    --arg loadtest_tree "$(git -C "$SRC" rev-parse "$MEASURE:packages/envoy/loadtest" 2> /dev/null)" \
    --arg scripts "$SCRIPTS_COMMIT" --arg bundle "$(base64 -d <<< "${JOB_FILES_BUNDLE:-}" | sha256sum | cut -d' ' -f1)" \
    --argjson inputs "$(copy_inputs_json)" --arg workload "$(sha256sum "$WORKLOAD" | cut -d' ' -f1)" \
    --arg first "$(jq -r '.cohort[0]' "$WORKLOAD")" --arg rng "$RNG_SEED" \
    --argjson postgres "$identity" --arg image "${JOB_IMAGE:-unknown}" --argjson lineage "$lineage" \
    --arg initial "${initial#*-}" --arg final "${final#*-}" \
    --arg drain "$(grep -o ' seconds=[0-9]*' <<< "$final" | cut -d= -f2)" \
    --arg kept "$(grep -h 'KEPT-SETTLED' "$PHASE_DIR/kept-settle.txt" 2> /dev/null | tail -n1 | sed 's/^[A-Z]*-//')" \
    --arg message "$(jq -r '.message.id // .id // "none"' "$PHASE_DIR/message.json" 2> /dev/null)" \
    --arg handoff "$(jq -r '.id // "none"' "$PHASE_DIR/handoff.json" 2> /dev/null)" \
    --rawfile control "$COPY_ROOT/stage/copy/pg_controldata.txt" \
    --argjson files "$(jq -s '{objects: length, bytes: (map(.size) | add // 0)}' "$COPY_ROOT/stage/copy/files/manifest.jsonl")" \
    --arg run "$RUN_ID" --arg pod "${POD_NAME:-pod}" --arg head "$HEAD" --arg at "$(date -u +%FT%TZ)" '
    def control($k): $control | split("\n") | map(select(startswith($k + ":"))) | first // "" | sub("^[^:]*: *"; "");
    {format: "infra-7290-copy/1", method: "clean-stop",
     base: {commit: $base, binary_sha256: $base_sha, newest_migration: $newest}, lineage: $lineage,
     tools: {commit: $tools, loadgen_sha256: $loadgen, seed_tree: $seed_tree, loadtest_tree: $loadtest_tree,
             replaces: (if $replaces == "" then null
                        else ($replaces | capture("^(?<commit>[0-9a-f]{40}) +(?<why>.*)$")) end)},
     scripts: {commit: $scripts, bundle_sha256: $bundle},
     inputs: $inputs, workload_sha256: $workload, workload_first_issue: $first, rng_seed: $rng,
     postgres: $postgres, image: $image,
     drain: {readiness_initial: $initial, readiness_final: $final, drain_seconds: ($drain | tonumber? // null), kept_settled: $kept},
     v1same_subids: {issue: $first, message: $message, implement_handoff: $handoff},
     clean_stop: {cluster_state: control("Database cluster state"), latest_checkpoint: control("Latest checkpoint location"),
                  system_identifier: control("Database system identifier"), data_checksums: control("Data page checksum version")},
     file_store: $files,
     physical_reading: ["copy/physical-source.txt", "copy/physical-source.jsonl"],
     produced: {run_id: $run, pod: $pod, head: $head, at: $at},
     note: (if $note == "" then null else $note end)}' > "$out" || fail "write $out"
}

# copy_produce: the producing run's copy, at the writes phase's end (the copy gate and the largest walk
# done, Dispatch stopped): the file store's objects, targets.json, filler.json, c-v1-same's message
# and handoff, the gate's and the drain's records, the physical reading right before the stop with
# autovacuum held from it through the stop, so the reading describes the stored pages, then Postgres
# stopped cleanly (a checkpoint first, so the fast shutdown has little left to write; a cluster that
# pg_controldata does not read as shut down is never copied), meta.json, and the whole Postgres
# directory with them as one tar, zstd-compressed, streamed to the build bucket from the file.
# Postgres starts again after the tar, autovacuum on. The object's size and MD5 must be the file's.
copy_produce() {
  local stage=$COPY_ROOT/stage archive=$COPY_ROOT/copy.tar.zst started=$SECONDS f identity state prefix object answer generation sha md5
  rm -rf "$COPY_ROOT" && mkdir -p "$stage/copy" || fail "make $stage"
  cp -f "$TARGETS" "$stage/copy/targets.json" || fail "keep targets.json in the copy"
  [ ! -s "${FILLER:-}" ] || cp -f "$FILLER" "$stage/copy/filler.json" || fail "keep filler.json in the copy"
  for f in message.json handoff.json copy-gate.json copy-gate.txt block-window-readiness.txt kept-settle.txt; do
    [ ! -f "$PHASE_DIR/$f" ] || cp -f "$PHASE_DIR/$f" "$stage/copy/" || fail "keep $f in the copy"
  done
  file_store_export "$stage/copy/files"
  identity=$(copy_identity) || fail "read Postgres's version, extensions and settings for the copy"
  autovacuum_hold
  copy_readings dispatch_seed source "$stage/copy/physical-source"
  cp -f "$stage/copy/physical-source.txt" "$stage/copy/physical-source.jsonl" "$PHASE_DIR/" || fail "keep the source reading in $PHASE_DIR"
  q postgres checkpoint > /dev/null || fail "checkpoint before the copy"
  # pg_ctl waits for the fast shutdown as long as it takes; stack.sh stop sends SIGKILL after 60 s,
  # which would leave a cluster that needs crash recovery.
  "$PGBIN/pg_ctl" -D "$COPY_PGDATA" -m fast -t 3600 -w stop > "$PHASE_DIR/copy-stop.log" 2>&1 &&
    stack stop postgres >> "$PHASE_DIR/copy-stop.log" 2>&1 || fail "stop Postgres for the copy"
  "$PGBIN/pg_controldata" "$COPY_PGDATA" > "$stage/copy/pg_controldata.txt" || fail "read pg_controldata of $COPY_PGDATA"
  state=$(sed -n 's/^Database cluster state: *//p' "$stage/copy/pg_controldata.txt")
  [ "$state" = 'shut down' ] || fail "Postgres did not stop cleanly (pg_controldata reads '$state'): no copy is taken"
  copy_meta "$identity" "$stage/copy/meta.json"
  cp -f "$stage/copy/meta.json" "$stage/copy/pg_controldata.txt" "$PHASE_DIR/" || fail "keep meta.json in $PHASE_DIR"
  tar --exclude=data/postmaster.pid --exclude=data/postmaster.opts -C "$stage" -cf - copy -C "$(dirname "$COPY_PGDATA")" data |
    zstd -q -T0 -c > "$archive" || fail "write the copy $archive"
  stack start >> "$PHASE_DIR/copy-stop.log" 2>&1 || { tail -n 40 "$PHASE_DIR/copy-stop.log"; fail "start Postgres again after the copy"; }
  autovacuum_release
  read -r sha md5 < <(python3 - "$archive" <<'SUMS'
import base64, hashlib, sys
sha, md5 = hashlib.sha256(), hashlib.md5()
with open(sys.argv[1], "rb") as f:
    for chunk in iter(lambda: f.read(1 << 22), b""):
        sha.update(chunk)
        md5.update(chunk)
print(sha.hexdigest(), base64.b64encode(md5.digest()).decode())
SUMS
)
  [ -n "$md5" ] || fail "hash the copy $archive"
  prefix=$COPY_PREFIX/base-$BASE/$RUN_ID/${POD_NAME:-pod}
  object=$prefix/copy.tar.zst
  answer=$(put_object "$archive" "$object") || fail "store the copy as gs://$BUCKET/$object"
  generation=$(jq -r .generation <<< "$answer")
  [ "$(jq -r .size <<< "$answer")" = "$(stat -c %s "$archive")" ] && [ "$(jq -r .md5Hash <<< "$answer")" = "$md5" ] ||
    fail "the stored copy gs://$BUCKET/$object#$generation is not the file written: size $(jq -r .size <<< "$answer") md5 $(jq -r .md5Hash <<< "$answer"), the file's $(stat -c %s "$archive") $md5"
  put_object "$stage/copy/meta.json" "$prefix/meta.json" > /dev/null || fail "store the copy's meta.json beside it"
  printf 'TEMPLATE_SNAPSHOT=%s %s %s\n' "$object" "$generation" "$sha" > "$PHASE_DIR/copy-object.txt"
  say "COPY-STORED gs://$BUCKET/$object generation=$generation sha256=$sha bytes=$(stat -c %s "$archive") seconds=$((SECONDS - started)); TEMPLATE_SNAPSHOT='$object $generation $sha'"
  rm -rf "$COPY_ROOT"
}

# copy_fetch OBJECT GENERATION SHA256 FILE: the copy's object at that generation into FILE, refused
# unless its sha256 is the one given: another generation, or a damaged object, stops the run before
# anything is unpacked or the stack's Postgres is touched. Prints the COPY-OBJECT line.
copy_fetch() {
  local object=$1 generation=$2 want=$3 file=$4 meta got
  meta=$(object_meta "$object" "$generation") || fail "read the copy's object gs://$BUCKET/$object#$generation"
  get_object "$object" "$generation" "$file" || fail "fetch the copy's object gs://$BUCKET/$object#$generation"
  got=$(sha256sum "$file" | cut -d' ' -f1)
  [ "$got" = "$want" ] || fail "the copy's object gs://$BUCKET/$object#$generation: sha256 $got, want $want; nothing is restored"
  say "COPY-OBJECT gs://$BUCKET/$object generation=$(jq -r .generation <<< "$meta") sha256=$got bytes=$(stat -c %s "$file") created=$(jq -r .timeCreated <<< "$meta")"
}

# copy_swap_pgdata DATA: the stack's own cluster (stack.sh setup's initdb) replaced by the copy's data
# directory DATA, keeping its PG_CONF_FILES, and started again.
copy_swap_pgdata() {
  local data=$1 keep=$COPY_ROOT/conf f
  mkdir -p "$keep" || fail "make $keep"
  for f in $PG_CONF_FILES; do cp -p "$COPY_PGDATA/$f" "$keep/$f" || fail "keep $f of this run's cluster"; done
  stack stop postgres >> "$PHASE_DIR/start.log" 2>&1 || fail "stop Postgres for the copy"
  rm -rf "$COPY_PGDATA" && mv "$data" "$COPY_PGDATA" || fail "put the copy's data directory at $COPY_PGDATA"
  for f in $PG_CONF_FILES; do cp -p "$keep/$f" "$COPY_PGDATA/$f" || fail "put this run's $f in the copy's data directory"; done
  chmod 700 "$COPY_PGDATA" || fail "chmod $COPY_PGDATA"
  stack start >> "$PHASE_DIR/start.log" 2>&1 || { tail -n 40 "$PHASE_DIR/start.log"; fail "start Postgres on the copy"; }
}

# copy_restore_template: the template phase of a restoring run, after the stack's first start: the
# copy fetched and checked (copy_fetch), unpacked beside the cluster, its lineage printed (the base it
# was seeded at, each base that has migrated it since), its key checked (copy_key_check), put in
# place of the cluster and started, held to the producing run's Postgres (copy_postgres_check) and to
# the base's newest migration, read (copy_readings, then copy_physical_compare), its file store
# objects loaded into a new file store, and the credentials written. A failed gate stops the run
# before any window. copy-restored.json, uploaded with the phase, names the copy's object,
# generation, sha256 and lineage, and the part of the split that restored it.
copy_restore_template() {
  local object generation want restore=$COPY_ROOT/restore archive=$COPY_ROOT/copy.tar.zst meta schema newest
  read -r object generation want <<< "$TEMPLATE_SNAPSHOT"
  rm -rf "$COPY_ROOT" && mkdir -p "$restore" || fail "make $restore"
  copy_fetch "$object" "$generation" "$want" "$archive"
  zstd -q -dc "$archive" | tar -xf - -C "$restore" || fail "unpack the copy gs://$BUCKET/$object#$generation"
  rm -f "$archive"
  meta=$restore/copy/meta.json
  [ -s "$meta" ] && [ -f "$restore/data/PG_VERSION" ] || fail "the copy gs://$BUCKET/$object#$generation holds no copy/meta.json or no data directory"
  cp -f "$meta" "$PHASE_DIR/copy-meta.json" || fail "keep the copy's meta.json in $PHASE_DIR"
  COPY_SOURCE_META=$PHASE_DIR/copy-meta.json
  say "COPY-LINEAGE seeded at base $(jq -r '.lineage.seeded_base' "$meta"); migrated since by $(jq -r '.lineage.migrated_by | if length == 0 then "no base" else join(", ") end' "$meta")"
  copy_key_check "$meta"
  copy_swap_pgdata "$restore/data"
  [ "$(q postgres 'show pg_stat_statements.max')" = 10000 ] || fail "the restored Postgres does not keep 10,000 statements in pg_stat_statements"
  q postgres 'create extension if not exists pg_stat_statements' > /dev/null || fail "create pg_stat_statements in the database postgres"
  copy_postgres_check "$meta"
  say "POSTGRES $(q postgres 'select version()'); shared_preload_libraries=$(q postgres 'show shared_preload_libraries')"
  schema=$(q dispatch_seed 'select max(version) from schema_migrations') || fail "read the copy's schema"
  newest=$(jq -r .newest_migration "$BIN/dispatch-base.json")
  [ "$schema" = "$newest" ] || fail "the copy's schema is at $schema, not the base's newest migration $newest"
  autovacuum_hold
  copy_readings dispatch_seed restored "$PHASE_DIR/physical-restored"
  autovacuum_release
  copy_physical_compare "$restore/copy/physical-source.jsonl" "$PHASE_DIR/physical-restored.jsonl" "$PHASE_DIR/physical-compare.txt"
  start_file_store
  file_store_import "$restore/copy/files"
  write_credentials
  FILLER=$PHASE_DIR/filler.json
  [ ! -f "$restore/copy/filler.json" ] || cp -f "$restore/copy/filler.json" "$FILLER" || fail "restore filler.json"
  jq -n --arg object "gs://$BUCKET/$object" --arg generation "$generation" --arg sha "$want" --arg schema "$schema" \
    --arg part "${LIMITS_PART:-}" --slurpfile meta "$meta" \
    '{object: $object, generation: $generation, sha256: $sha, schema: $schema, lineage: $meta[0].lineage,
      produced: $meta[0].produced, part: (if $part == "" then null else $part end)}' > "$PHASE_DIR/copy-restored.json" ||
    fail "keep the restored copy's record in $PHASE_DIR"
  say "COPY-RESTORED gs://$BUCKET/$object#$generation sha256=$want at schema $schema: seeded at base $(jq -r .lineage.seeded_base "$meta"), migrated by $(jq -r '.lineage.migrated_by | length' "$meta") later bases; made by run $(jq -r '.produced.run_id + " pod " + .produced.pod + " at " + .produced.at' "$meta"), scripts $(jq -r .scripts.commit "$meta"), tools $(jq -r .tools.commit "$meta"), drain $(jq -r .drain.drain_seconds "$meta") s"
}

# copy_gate_compare SOURCE RESTORED: the copy gate's counts as this run read them against the
# producing run's, one COPY-GATE-SOURCE line (equal, or each count that differs).
copy_gate_compare() {
  local pick='[.. | objects | select(has("name") and has("copy")) | {key: .name, value: .copy}] | from_entries' differs
  differs=$(jq -rn --argjson a "$(jq -c "$pick" "$1")" --argjson b "$(jq -c "$pick" "$2")" \
    '($a + $b | keys[]) as $k | select($a[$k] != $b[$k]) | "\($k): copy \($a[$k]), restored \($b[$k])"') ||
    fail "compare the copy gate's counts with the producing run's"
  if [ -z "$differs" ]; then
    say "COPY-GATE-SOURCE equal: each of the $(jq "$pick | length" "$2") counts reads as the producing run read it"
  else
    say "COPY-GATE-SOURCE differs: $(tr '\n' ';' <<< "$differs")"
  fi
}

# copy_restore_writes: the writes phase of a restoring run: targets.json, c-v1-same's message and
# handoff ids, the copy's kept count read on dispatch_seed (settled, at once), the one source rule's
# queues read on it (none owed, at once: no server runs here, and head-load's fill window starts its
# load as its server starts), then the copy's gate and the largest walk again (template_gates), whose
# counts are set beside the producing run's.
copy_restore_writes() {
  local copy=$COPY_ROOT/restore/copy
  cp -f "$copy/targets.json" "$TARGETS" && cp -f "$TARGETS" "$PHASE_DIR/targets.json" || fail "restore targets.json"
  if [ -f "$copy/message.json" ]; then
    cp -f "$copy/message.json" "$copy/handoff.json" "$PHASE_DIR/" || fail "restore c-v1-same's message and handoff"
    v1same_subids_say "$(jq -r .v1same_subids.issue "$copy/meta.json")"
  fi
  PATH="$PGBIN:$PATH" kept_settle base-template-copy 0 -h 127.0.0.1 -p "$(pg_port)" -U postgres -d dispatch_seed ||
    fail "the copy's ask kept count does not read settled (KEPT-SETTLE lines above)"
  one_source_settle base-template restored 0 dispatch_seed
  say "TEMPLATE dispatch_seed bytes=$(q postgres "select pg_database_size('dispatch_seed')") artifacts=$(jq '.artifacts | length' "$TARGETS") issues=$(jq '.issues | length' "$TARGETS") (restored)"
  template_gates
  [ ! -s "$copy/copy-gate.json" ] || copy_gate_compare "$copy/copy-gate.json" "$PHASE_DIR/copy-gate.json"
  rm -rf "$COPY_ROOT"
}
