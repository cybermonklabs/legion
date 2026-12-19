#!/usr/bin/env bash
# Task 4a's proof, not for merge: the catalog difference (packages/dispatch/e2e/
# backlink-count-catalog-difference.sql) judged by the catalog listing alone, on a head database
# and a base database, each migrated by its own tree's runner. Run at the head's checkout's root,
# with the base's checkout in RT_SECOND_ROOT and the Job's Postgres in DISPATCH_TEST_DATABASE_URL.
# Every line a reader acts on starts with PROOF-.
set -uo pipefail
say() { echo "PROOF-$*"; }
fail() { echo "PROOF-FAILED $*"; exit 1; }
HEAD_ROOT=$PWD
BASE_ROOT=${RT_SECOND_ROOT:?the base checkout}
SERVER=${DISPATCH_TEST_DATABASE_URL:?the Job Postgres URL}
SQL=$HEAD_ROOT/packages/dispatch/e2e/backlink-count-catalog-difference.sql
export GOFLAGS=-modcacherw
mkdir -p /work/proof
url_of() { printf '%s' "$SERVER" | sed -E "s#(://[^/]+/)[^?]*#\\1$1#"; }
sql_on() { psql "$(url_of "$1")" -X -tA -v ON_ERROR_STOP=1 -c "$2"; }

say "TREES head=$(git -C "$HEAD_ROOT" rev-parse HEAD) base=$(git -C "$BASE_ROOT" rev-parse HEAD)"
say "PSQL $(psql --version) SERVER $(sql_on postgres 'select version()')"
for side in head base; do
  root=$HEAD_ROOT
  [ "$side" = base ] && root=$BASE_ROOT
  mkdir -p "$root/packages/envoy/internal/dispatch/store/cmd/task4aproofmigrate"
  cp "$HEAD_ROOT/task4a-proof/migrate.go.txt" "$root/packages/envoy/internal/dispatch/store/cmd/task4aproofmigrate/main.go"
  (cd "$root/packages/envoy" && go build -o "/work/proof/migrate-$side" ./internal/dispatch/store/cmd/task4aproofmigrate) \
    > "/work/proof/build-$side.log" 2>&1 || { tail -n 40 "/work/proof/build-$side.log"; fail "build the $side's migrator"; }
  sql_on postgres "create database proof_$side" > /dev/null || fail "create proof_$side"
  started=$SECONDS
  "/work/proof/migrate-$side" "$(url_of "proof_$side")" || fail "migrate proof_$side with the $side's runner"
  say "MIGRATED proof_$side by the $side's runner in $((SECONDS - started)) s, $(sql_on "proof_$side" 'select count(*) from schema_migrations') migrations"
done

# difference <database> <name>: the comparison run on database over the base's listing.
difference() {
  local started=$SECONDS
  psql "$(url_of "$1")" -X -tA -v ON_ERROR_STOP=1 -v base_listing_file=/work/proof/base-listing.json -f "$SQL" \
    > "/work/proof/difference-$2.json" || fail "the comparison run on $1"
  say "RAN the comparison on $1 in $((SECONDS - started)) s"
}
# summary <name>: one line of what the difference lists.
summary() {
  jq -c '{triggers: (.triggers | length), relations: ([.triggers[].relation] | unique), functions: [.functions[].signature],
    calls: .calls, failures: .failures, extra_triggers: [.triggers[] | select(.name | startswith("issue_backlink_mark_") | not)]}' \
    "/work/proof/difference-$1.json"
}
# variant <name> <sql>: a copy of the head's database with sql applied.
variant() {
  sql_on postgres "create database proof_$1 template proof_head strategy file_copy" > /dev/null || fail "copy the head for $1"
  psql "$(url_of "proof_$1")" -X -q -v ON_ERROR_STOP=1 -c "$2" || fail "apply $1"
  difference "proof_$1" "$1"
}
expect() { # expect <case> <jq condition> <what>
  if jq -e "$2" "/work/proof/difference-$1.json" > /dev/null; then
    say "PASS $1: $3"
  else
    say "CASE $1 $(summary "$1")"
    fail "$1: $3"
  fi
}

# A new function that inserts a mark, which each of the eighth control's objects calls.
mark_function() {
  echo "create function public.task4a_$1() returns $2 language plpgsql as \$\$
begin
  insert into public.issue_backlink_marks (relation, op, issues, nodes) values ('', 'task4a control', '{}', '[]');
  return $3;
end \$\$;"
}

started=$SECONDS
psql "$(url_of proof_base)" -X -tA -v ON_ERROR_STOP=1 -f "$SQL" > /work/proof/base-listing.json || fail "the listing run on the base"
say "CASE 1 the base's listing: $(wc -c < /work/proof/base-listing.json) bytes in $((SECONDS - started)) s, $(jq -c '{triggers: (.triggers | length),
  functions: (.functions | length), rules: (.rules | length), dependents: (.dependents | length),
  count_objects: ([.triggers[], .functions[] | tostring | select(test("issue_backlink"))] | length)}' /work/proof/base-listing.json)"
jq -e 'has("triggers") and has("functions") and has("rules") and has("dependents")' /work/proof/base-listing.json > /dev/null \
  || fail "the base's listing lacks a list"

difference proof_head head
say "CASE 2 the plain head: $(summary head)"
expect head '(.failures | length) == 0' "fails nothing"
expect head '(.triggers | length) == 56 and ([.triggers[].relation] | unique | length) == 14
  and ([.triggers[].relation] | unique) == ["public.artifacts","public.ask_block_refs","public.ask_blocks","public.block_refs",
    "public.comment_block_refs","public.comment_blocks","public.document_blocks","public.graph_nodes","public.graph_tuples",
    "public.issue_links","public.issues","public.message_block_refs","public.message_blocks","public.refs"]' \
  "lists the four triggers of each of the 14 counted relations, and no other"
expect head '(.functions | length) == 15' "sums the 15 distinct functions of those triggers"

variant trigger "create function public.task4a_wait() returns trigger language plpgsql as \$\$
begin
  perform pg_catalog.pg_sleep(0.02);
  return null;
end \$\$;
create trigger task4a_wait_document_blocks after insert on public.document_blocks
  for each statement execute function public.task4a_wait();"
say "CASE 3 an unlisted trigger that waits 20 ms: $(summary trigger)"
expect trigger 'any(.triggers[]; .name == "task4a_wait_document_blocks" and .relation == "public.document_blocks")
  and any(.functions[]; .signature == "task4a_wait()") and (.triggers | length) == 57' "the difference takes the unlisted trigger and its function into its list"

variant default "$(mark_function marked_default text "'marked'")
alter table public.document_blocks add column task4a_marked text default public.task4a_marked_default();"
say "CASE 4 a column default that calls a new function that inserts a mark: $(summary default)"
expect default 'any(.failures[]; .object == "default value for column task4a_marked of table document_blocks"
  and .functions == ["task4a_marked_default()"])' "fails on the column default, naming the function it calls"

variant rule "create rule task4a_mark_on_delete as on delete to public.refs
  do also insert into public.issue_backlink_marks (relation, op, issues, nodes) values ('refs', 'task4a control', '{}', '[]');"
say "CASE 5 a DO ALSO rule on DELETE of refs that inserts a mark: $(summary rule)"
expect rule 'any(.failures[]; .object == "rule task4a_mark_on_delete on public.refs")' "fails on the rule the head adds"

variant view "$(mark_function marked_view integer 1)
create view public.task4a_marking_view as select public.task4a_marked_view() as marked;"
say "CASE 6 a view that calls a new function that inserts a mark: $(summary view)"
expect view 'any(.failures[]; .object == "rule _RETURN on view task4a_marking_view" and .functions == ["task4a_marked_view()"])' \
  "fails on the view's _RETURN rule, naming the function it calls"

variant when "$(mark_function marked_when boolean true)
create or replace trigger issue_backlink_mark_refs_delete after delete on public.refs
  referencing old table as old_rows
  for each statement when (public.task4a_marked_when()) execute function public.issue_backlink_mark_refs();"
say "CASE 7 a WHEN condition on a listed trigger that calls a new function that inserts a mark: $(summary when)"
expect when 'any(.failures[]; .object == "trigger issue_backlink_mark_refs_delete on table refs" and .functions == ["task4a_marked_when()"])' \
  "fails on the trigger's WHEN condition, naming the function it calls"

difference proof_base base
say "EXTRA the base over its own listing: $(summary base)"
expect base '(.triggers | length) == 0 and (.functions | length) == 0 and any(.failures[]; .failure | test("lists no trigger"))' \
  "an empty difference fails"
say "DONE every case behaved as stated"
