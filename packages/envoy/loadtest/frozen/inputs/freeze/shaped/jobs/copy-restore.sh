# The copy's seed code supplies the expected filler plan without writing another database.
# Restoring the drained dump avoids repeating the text-index and window work.
: "${COPY_DUMP:?COPY_DUMP names the dump: <object> <generation> <sha256>}"
build_copy_tools() {
  local plan=/work/head/packages/envoy/internal/dispatch/cmd/seed-issue-shape/zz_fill_copy_plan_test.go status
  checkout /work/harness "$HARNESS"
  (cd /work/harness/packages/envoy && go build -o /work/loadgen ./loadtest) > /work/loadgen-build.log 2>&1 ||
    { tail -n 40 /work/loadgen-build.log; fail "build loadgen at $HARNESS"; }
  cat > "$plan" <<'PLAN_TEST'
package seedissueshape

import (
	"encoding/json"
	"os"
	"testing"
)

func TestWriteTheRestoredCopyPlan(t *testing.T) {
	shapes, err := readShapes("/work/copy-shapes.json", nil)
	if err != nil {
		t.Fatal(err)
	}
	read, err := readLinksRead("/work/copy-read.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	shapes, err = copyOfR7(shapes, read)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(fillerRecords(shapes))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("/work/filler.json", append(data, '\n'), 0600); err != nil {
		t.Fatal(err)
	}
}
PLAN_TEST
  (cd /work/head/packages/envoy && go test ./internal/dispatch/cmd/seed-issue-shape -run '^TestWriteTheRestoredCopyPlan$' -count=1 -v) > /work/copy-plan.log 2>&1
  status=$?
  rm "$plan"
  cat /work/copy-plan.log
  [ "$status" = 0 ] || fail "derive the filler plan from the seed"
  CENSUS_SQL=/work/harness/packages/envoy/loadtest/testdata/issue-reads/census.sql
  say "COPY-INPUTS read=$READ shapes=$(sha256sum /work/copy-shapes.json | cut -d' ' -f1) read_sha256=$(sha256sum /work/copy-read.jsonl | cut -d' ' -f1) filler_sha256=$(sha256sum /work/filler.json | cut -d' ' -f1) harness=$HARNESS"
  git -C /work/head diff --exit-code || fail "the head changed while deriving the copy plan"
}

build_copy_templates() {
  local started=$SECONDS schema
  fetch_object "$COPY_DUMP" /work/copy.dump
  say "COPY-DUMP filler plan comes from the seed code; no replacement seed runs"
  say "COPY-DUMP fetched seconds=$((SECONDS - started))"
  started=$SECONDS
  q postgres 'create database copy' > /dev/null || fail "create copy"
  pg_restore --exit-on-error -h 127.0.0.1 -U postgres -j 8 -d copy /work/copy.dump 2> /work/restore.err ||
    { cat /work/restore.err; fail "restore the drained copy"; }
  schema=$(q copy 'select max(version) from schema_migrations')
  say "COPY-DUMP restored seconds=$((SECONDS - started)) schema=$schema size=$(q postgres "select pg_size_pretty(pg_database_size('copy'))")"
  [ "$schema" = "$BASE_NEWEST" ] || say "COPY-DUMP the dump's schema $schema is not BASE_NEWEST $BASE_NEWEST: the base's server migrates it at its start"
  copy_gate copy
  start_server settle-base /work/dispatch-base copy 8801
  settle copy
  stop_server settle-base
  say "COPY-DUMP after the base's server schema=$(q copy 'select max(version) from schema_migrations')"
  q copy 'vacuum analyze' > /dev/null || fail "vacuum analyze copy"
  clone copy copy_head
  start_server settle-head /work/dispatch-head copy_head 8802
  settle copy_head fill
  stop_server settle-head
  say "FILL template $(q copy_head "select id || ' fill_started_at=' || fill_started_at || ' fill_ended_at=' || fill_ended_at from issue_backlink_count_definitions")"
}
