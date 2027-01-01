#!/usr/bin/env bash
set -euo pipefail
shopt -s inherit_errexit

while read -r name; do
  unset "$name"
done < <(compgen -e GIT_)

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
script="$script_dir/squawk-migrations.sh"
change_base="$script_dir/../../../bazel/change-base.sh"

# shellcheck source=bazel/sh/test-lib.sh
source "$script_dir/../../../bazel/sh/test-lib.sh"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

git_fixture() {
  GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 git -c user.name='CI test' \
    -c user.email=ci-test@example.com "$@"
}

stub="$work/squawk"
cat >"$stub" <<'STUB'
#!/usr/bin/env bash
mode=none
files=()
while (($#)); do
  case $1 in
    --config)
      shift
      [[ -r $1 ]] || { echo "cannot read config: $1" >&2; exit 2; }
      ;;
    --assume-in-transaction) mode=transaction ;;
    --no-assume-in-transaction) mode=none ;;
    *) files+=("$1") ;;
  esac
  shift
done
echo "$mode ${files[*]}" >>"$CALLS"
status=0
for file in "${files[@]}"; do
  [[ -r $file ]] || { echo "cannot read migration: $file" >&2; exit 2; }
  if grep -q FINDING "$file"; then
    echo "warning[stub-finding]: $file"
    status=1
  fi
done
exit "$status"
STUB
chmod +x "$stub"
migration_linter=$stub

store=packages/envoy/internal/dispatch/store/migrations
cipher=packages/envoy/internal/cipher/store/migrations

repo() {
  local dir="$work/$1"
  mkdir -p "$dir/$store" "$dir/$cipher"
  git_fixture init -q "$dir"
  printf 'FINDING held by the base\n' >"$dir/$store/0001_held.up.sql"
  printf 'excluded_rules = []\n' >"$dir/.squawk.toml"
  git_fixture -C "$dir" add -A
  git_fixture -C "$dir" commit -q -m base
  echo "$dir"
}

run() {
  local dir=$1 from=${2:-$1}
  base="$work/base-${dir##*/}"
  rm -rf "$base"
  GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 bash "$change_base" --name '*.up.sql' "$dir" \
    "$(git_fixture -C "$dir" rev-parse HEAD~1)" "$base" .squawk.toml
  echo base >"$base/state"
  printf '*.up.sql\n' >"$base/names"
  mkdir -p "$dir/packages/envoy/scripts"
  cp "$script" "$dir/packages/envoy/scripts/squawk-migrations.sh"
  again "$dir" "$from" "$base/state"
}

again() {
  local dir=$1 from=$2
  shift 2
  : >"$work/calls"
  set +e
  out=$(cd "$from" && CALLS="$work/calls" SQUAWK="$migration_linter" "$dir/packages/envoy/scripts/squawk-migrations.sh" "$@" 2>&1)
  status=$?
  set -e
  calls=$(cat "$work/calls")
}

echo "case: a change that adds no migration passes and runs Squawk on nothing"
dir=$(repo none)
printf 'no migration\n' >"$dir/README.md"
printf 'FINDING in an edit of the held migration\n' >>"$dir/$store/0001_held.up.sql"
git_fixture -C "$dir" add -A && git_fixture -C "$dir" commit -q -m head
run "$dir"
check "it exits 0" "$(is "$status" 0)"
check "it says the change adds no migration" "$(contains "$out" 'adds no migration')"
check "it calls Squawk no time" "$(is "$calls" '')"

echo "case: an empty change passes and runs Squawk on nothing"
dir=$(repo empty)
git_fixture -C "$dir" commit -q --allow-empty -m head
run "$dir"
check "it exits 0 for an empty change" "$(is "$status" 0)"
check "it calls Squawk no time for an empty change" "$(is "$calls" '')"

echo "case: an added transactional migration with a finding fails, linted inside a transaction"
dir=$(repo finding)
printf 'create index i on t (c); -- FINDING\n' >"$dir/$store/20261231000001_plain_index.up.sql"
git_fixture -C "$dir" add -A && git_fixture -C "$dir" commit -q -m head
run "$dir"
check "it exits 1" "$(is "$status" 1)"
check "it prints Squawk's report" "$(contains "$out" 'stub-finding')"
check "it lints the added file alone, assuming a transaction" \
  "$(is "$calls" "transaction $store/20261231000001_plain_index.up.sql")"

warning_at() {
  awk -v location="$2:$3:" -v rule="$4" '
    index(previous, rule) && index($0, location) { found = 1 }
    { previous = $0 }
    END { print found ? "true" : "false" }
  ' <<<"$1"
}

echo "case: only the landed migration receives the two existing primary-key exceptions"
dir=$(repo historical)
cp "$script_dir/../../../.squawk.toml" "$dir/.squawk.toml"
historical_file=$store/20261225133430_workflow_task_carry_base.up.sql
new_file=$store/20261231000014_new_primary_key.up.sql
same_name_in_cipher=$cipher/${historical_file##*/}
cat >"$work/carry-base.sql" <<'SQL'
alter table workflow_task_carried_heads drop constraint workflow_task_carried_heads_pkey;
alter table workflow_task_carried_heads add primary key
    (issue_key, repository, pull_request, base_ref, head_sha, receipt_id, base_sha);
SQL
cp "$work/carry-base.sql" "$dir/$historical_file"
git_fixture -C "$dir" add -A && git_fixture -C "$dir" commit -q -m head
migration_linter=${SQUAWK:-squawk}
run "$dir"
check "it accepts the two known findings from the landed file" "$(is "$status" 0)"
check "it leaves the SQL bytes unchanged" "$(cmp -s "$work/carry-base.sql" "$dir/$historical_file" && echo true || echo false)"

cp "$work/carry-base.sql" "$dir/$new_file"
cp "$work/carry-base.sql" "$dir/$same_name_in_cipher"
again "$dir" "$dir" "$base/state"
check "the same SQL in a new migration fails beside the historical file" "$(is "$status" 1)"
check "the new migration reports ban-drop-constraint at line 1" \
  "$(warning_at "$out" "$new_file" 1 ban-drop-constraint)"
check "the new migration reports adding-serial-primary-key-field at line 2" \
  "$(warning_at "$out" "$new_file" 2 adding-serial-primary-key-field)"
check "the Cipher copy reports ban-drop-constraint at line 1" \
  "$(warning_at "$out" "$same_name_in_cipher" 1 ban-drop-constraint)"
check "the Cipher copy reports adding-serial-primary-key-field at line 2" \
  "$(warning_at "$out" "$same_name_in_cipher" 2 adding-serial-primary-key-field)"
check "the historical file emits no diagnostic beside the two copies" \
  "$(is "$(contains "$out" "$historical_file:[0-9][0-9]*:[0-9]")" false)"
rm -- "$dir/$new_file" "$dir/$same_name_in_cipher"

printf 'alter table workflow_task_carried_heads drop column base_ref;\n' >>"$dir/$historical_file"
again "$dir" "$dir" "$base/state"
check "an edited historical migration with a new finding fails" "$(is "$status" 1)"
check "the edited migration reports ban-drop-column at line 4" \
  "$(warning_at "$out" "$historical_file" 4 ban-drop-column)"
check "the edited migration reports ban-drop-constraint at line 1" \
  "$(warning_at "$out" "$historical_file" 1 ban-drop-constraint)"
check "the edited migration reports adding-serial-primary-key-field at line 2" \
  "$(warning_at "$out" "$historical_file" 2 adding-serial-primary-key-field)"

cp "$work/carry-base.sql" "$dir/$historical_file"
migration_linter=$work/no-such-squawk
again "$dir" "$dir" "$base/state"
check "a Squawk execution failure is red for the historical file" "$(is "$status" 1)"
check "it shows the failed executable" "$(contains "$out" 'no-such-squawk')"
migration_linter=$stub

echo "case: an added migration with a non-ASCII filename is linted"
dir=$(repo non-ascii)
printf 'create index i on t (c); -- FINDING\n' >"$dir/$store/20261209120000_café.up.sql"
git_fixture -C "$dir" add -A && git_fixture -C "$dir" commit -q -m head
run "$dir"
check "it exits 1 for a finding in a non-ASCII filename" "$(is "$status" 1)"
check "it prints the non-ASCII file's finding" "$(contains "$out" 'stub-finding')"
check "it hands Squawk the unquoted non-ASCII filename" \
  "$(is "$calls" "transaction $store/20261209120000_café.up.sql")"

refusal="squawk-migrations: refusing an added migration whose name holds a control character, which no migration name needs and which Squawk's report would print raw:"

echo "case: an added migration whose filename holds a newline is refused and starts no line of the log"
dir=$(repo newline)
newline_file=$store/$'20261231000006_x\n::warning::x.up.sql'
printf 'select 1;\n' >"$dir/$newline_file"
git_fixture -C "$dir" add -A && git_fixture -C "$dir" commit -q -m head
run "$dir"
check "it exits 1 for a filename that holds a newline" "$(is "$status" 1)"
check "it calls Squawk no time for a filename that holds a newline" "$(is "$calls" '')"
check "it refuses the filename, printed shell-quoted" \
  "$(is "$out" "$refusal \$'$store/20261231000006_x\\n::warning::x.up.sql'")"
check "no line of its output starts with ::" "$(is "$(contains "$out" '^::')" false)"

echo "case: an added migration whose filename holds a newline and whose text has a finding is refused and starts no line of the log"
dir=$(repo newline-finding)
newline_finding_file=$store/$'20261231000007_x\n::error file=a::injected.up.sql'
printf 'create index i on t (c); -- FINDING\n' >"$dir/$newline_finding_file"
git_fixture -C "$dir" add -A && git_fixture -C "$dir" commit -q -m head
run "$dir"
check "it exits 1 for a finding in a filename that holds a newline" "$(is "$status" 1)"
check "it calls Squawk no time for a finding in a filename that holds a newline" "$(is "$calls" '')"
check "it refuses the filename with the finding, printed shell-quoted" \
  "$(is "$out" "$refusal \$'$store/20261231000007_x\\n::error file=a::injected.up.sql'")"
check "no line of its output starts with :: for a finding in such a filename" \
  "$(is "$(contains "$out" '^::')" false)"

echo "case: an added migration whose filename holds a tab is refused, and no migration of the change is linted"
dir=$(repo tab)
printf 'select 1;\n' >"$dir/$store/"$'20261231000008_x\ty.up.sql'
printf 'select 1;\n' >"$dir/$store/20261231000009_ordinary.up.sql"
git_fixture -C "$dir" add -A && git_fixture -C "$dir" commit -q -m head
run "$dir"
check "it exits 1 for a filename that holds a tab" "$(is "$status" 1)"
check "it calls Squawk no time, for the ordinary file either" "$(is "$calls" '')"
check "it refuses the tab's filename alone, printed shell-quoted" \
  "$(is "$out" "$refusal \$'$store/20261231000008_x\\ty.up.sql'")"

echo "case: invocation from a subdirectory still lints an added migration"
dir=$(repo subdirectory)
printf 'create index i on t (c); -- FINDING\n' >"$dir/$store/20261231000001_plain_index.up.sql"
git_fixture -C "$dir" add -A && git_fixture -C "$dir" commit -q -m head
run "$dir" "$dir/packages/envoy"
check "it exits 1 for a finding when invoked from a subdirectory" "$(is "$status" 1)"
check "it prints the finding from the repository root" "$(contains "$out" 'stub-finding')"
check "it hands Squawk the path from the repository root" \
  "$(is "$calls" "transaction $store/20261231000001_plain_index.up.sql")"

echo "case: an added non-transactional migration is linted as it runs, outside a transaction"
dir=$(repo concurrent)
printf -- '-- pgmigrate:non-transactional\ncreate index concurrently if not exists i on t (c);\n' \
  >"$dir/$store/20261231000002_concurrent_index.up.sql"
git_fixture -C "$dir" add -A && git_fixture -C "$dir" commit -q -m head
run "$dir"
check "it exits 0" "$(is "$status" 0)"
check "it lints the file without a transaction" \
  "$(is "$calls" "none $store/20261231000002_concurrent_index.up.sql")"

echo "case: a CRLF non-transactional marker selects the runner's transaction mode"
dir=$(repo crlf)
printf -- '-- pgmigrate:non-transactional\r\ncreate index concurrently if not exists i on t (c);\r\n' \
  >"$dir/$store/20261231000002_concurrent_index.up.sql"
git_fixture -C "$dir" add -A && git_fixture -C "$dir" commit -q -m head
run "$dir"
check "it exits 0 for a CRLF migration" "$(is "$status" 0)"
check "it lints the CRLF file without a transaction" \
  "$(is "$calls" "none $store/20261231000002_concurrent_index.up.sql")"

echo "case: the held migration, a rollback script and a testdata fixture are not linted"
dir=$(repo skipped)
printf 'FINDING in a rollback script\n' >"$dir/$store/20261231000003_x.down.sql"
mkdir -p "$dir/packages/envoy/internal/dispatch/tables/testdata/lint/$store"
printf 'FINDING in a fixture\n' >"$dir/packages/envoy/internal/dispatch/tables/testdata/lint/$store/001.up.sql"
mkdir -p "$dir/packages/daemon/internal/store/migrations"
printf 'FINDING outside packages/envoy\n' \
  >"$dir/packages/daemon/internal/store/migrations/0002_elsewhere.up.sql"
printf 'select 1;\n' >"$dir/$cipher/0058_added.up.sql"
git_fixture -C "$dir" add -A && git_fixture -C "$dir" commit -q -m head
run "$dir"
check "it exits 0" "$(is "$status" 0)"
check "it lints the cipher store's added migration alone" "$(is "$calls" "transaction $cipher/0058_added.up.sql")"

echo "case: a transactional and a non-transactional migration added together are linted in two calls"
dir=$(repo both)
printf 'select 1;\n' >"$dir/$store/20261231000004_a.up.sql"
printf -- '-- pgmigrate:non-transactional\ndrop index concurrently if exists i; -- FINDING\n' \
  >"$dir/$store/20261231000005_b.up.sql"
git_fixture -C "$dir" add -A && git_fixture -C "$dir" commit -q -m head
run "$dir"
check "it exits 1, for the non-transactional file's finding" "$(is "$status" 1)"
check "it makes one call for each mode" \
  "$(is "$calls" "transaction $store/20261231000004_a.up.sql
none $store/20261231000005_b.up.sql")"

echo "case: a migration moved to another migrations directory is linted at its new path, as git lists it added"
dir=$(repo moved)
git_fixture -C "$dir" mv "$store/0001_held.up.sql" "$cipher/0001_held.up.sql"
git_fixture -C "$dir" commit -q -m head
run "$dir"
check "it exits 1, for the moved file's finding" "$(is "$status" 1)"
check "it lints the moved file at its new path alone" "$(is "$calls" "transaction $cipher/0001_held.up.sql")"

echo "case: added migrations are handed to Squawk in the byte order of their paths, whatever order the tree lists them in"
dir=$(repo order)
for n in 3 1 5 2 4; do
  printf 'select %s;\n' "$n" >"$dir/$store/2026123100001${n}_order.up.sql"
done
git_fixture -C "$dir" add -A && git_fixture -C "$dir" commit -q -m head
run "$dir"
check "it exits 0" "$(is "$status" 0)"
check "it hands Squawk the five files in byte order" \
  "$(is "$calls" "transaction$(for n in 1 2 3 4 5; do printf ' %s' "$store/2026123100001${n}_order.up.sql"; done)")"

echo "case: a new migrations directory anywhere under packages/envoy is linted, and a *.up.sql of another directory is not"
dir=$(repo new-directory)
mkdir -p "$dir/packages/envoy/internal/newstore/migrations" "$dir/packages/envoy/migrations" \
  "$dir/packages/envoy/internal/dispatch/telemetry/schema"
printf 'select 1;\n' >"$dir/packages/envoy/internal/newstore/migrations/0001_init.up.sql"
printf 'select 1;\n' >"$dir/packages/envoy/migrations/0001_top.up.sql"
printf 'FINDING in a ClickHouse schema file\n' \
  >"$dir/packages/envoy/internal/dispatch/telemetry/schema/20261217065554_events_store.up.sql"
git_fixture -C "$dir" add -A && git_fixture -C "$dir" commit -q -m head
run "$dir"
check "it exits 0" "$(is "$status" 0)"
check "it lints both new directories' migrations, in byte order, and not the schema file" \
  "$(is "$calls" "transaction packages/envoy/internal/newstore/migrations/0001_init.up.sql packages/envoy/migrations/0001_top.up.sql")"

echo "case: an added baseline is not linted, and one line names each baseline it skips"
dir=$(repo baseline)
printf -- '-- pgmigrate:baseline\ncreate table t (c int); -- FINDING\n' >"$dir/$store/20261231000010_baseline.up.sql"
printf -- '-- pgmigrate:baseline\r\ncreate index i on t (c); -- FINDING\r\n' >"$dir/$store/20261231000011_baseline.up.sql"
printf 'select 1;\n' >"$dir/$store/20261231000012_after.up.sql"
printf 'select 1;\n-- pgmigrate:baseline\n' >"$dir/$store/20261231000013_marker_later.up.sql"
git_fixture -C "$dir" add -A && git_fixture -C "$dir" commit -q -m head
run "$dir"
check "it exits 0, for the baselines' findings are not read" "$(is "$status" 0)"
check "it lints the migrations beside them, the one whose marker is not its first line among them" \
  "$(is "$calls" "transaction $store/20261231000012_after.up.sql $store/20261231000013_marker_later.up.sql")"
check "one line names both baselines, the CRLF one too" \
  "$(contains "$out" "^squawk-migrations: skipping 2 baseline(s), .*: $store/20261231000010_baseline.up.sql $store/20261231000011_baseline.up.sql\$")"

echo "case: a change that adds a baseline alone runs Squawk on nothing"
dir=$(repo baseline-alone)
printf -- '-- pgmigrate:baseline\ncreate table t (c int); -- FINDING\n' >"$dir/$store/20261231000010_baseline.up.sql"
git_fixture -C "$dir" add -A && git_fixture -C "$dir" commit -q -m head
run "$dir"
check "it exits 0 for a baseline alone" "$(is "$status" 0)"
check "it calls Squawk no time for a baseline alone" "$(is "$calls" '')"
check "it names the baseline it skips" "$(contains "$out" "^squawk-migrations: skipping 1 baseline(s), .*: $store/20261231000010_baseline.up.sql\$")"
check "it says no migration is left to lint" "$(contains "$out" 'adds no migration to lint')"

has() { [[ $1 == *"$2"* ]] && echo true || echo false; }

echo "control: a run with no base, or a base it cannot read, refuses to run, naming why"
dir=$(repo control)
printf 'create index i on t (c); -- FINDING\n' >"$dir/$store/20261231000001_plain_index.up.sql"
git_fixture -C "$dir" add -A && git_fixture -C "$dir" commit -q -m head
run "$dir"
check "with its base it exits 1, for the added finding" "$(is "$status" 1)"
for given in "none|this run has no base (CI_COMPARISON_KIND=none)" \
  "unset|no change base: LEGION_BASE_SHA is unset in Bazel's environment" \
  "commit|holds \"commit\", not base, none or unset"; do
  echo "${given%%|*}" >"$base/state"
  again "$dir" "$dir" "$base/state"
  check "state ${given%%|*}: it exits 2" "$(is "$status" 2)"
  check "state ${given%%|*}: it says why" "$(has "$out" "${given#*|}")"
  check "state ${given%%|*}: it calls Squawk no time" "$(is "$calls" '')"
done
echo base >"$base/state"
printf '*.sql.up\n' >"$base/names"
again "$dir" "$dir" "$base/state"
check "a base whose names lack *.up.sql: it exits 2" "$(is "$status" 2)"
check "a base whose names lack *.up.sql: it says so" "$(has "$out" "do not hold *.up.sql")"
printf '*.up.sql\n' >"$base/names"
rm "$base/named"
again "$dir" "$dir" "$base/state"
check "a base with no named listing: it exits 2" "$(is "$status" 2)"
check "a base with no named listing: it says so" "$(has "$out" "holds no named listing")"
again "$dir" "$dir" "$work/no-such-state"
check "a state file that is not there: it exits 2" "$(is "$status" 2)"
check "a state file that is not there: it says so" "$(has "$out" "cannot read the change-base repository's state file")"
again "$dir" "$dir"
check "no argument: it exits 2" "$(is "$status" 2)"
check "no argument: it prints its usage" "$(has "$out" "usage: squawk-migrations.sh")"
check "the refusals called Squawk no time" "$(is "$calls" '')"

summary "the migrations the CI lint hands Squawk"
