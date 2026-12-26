# copy-tools-h6.sh (after copy-restore.sh, replacing its build_copy_tools): loadgen and census.sql
# from HARNESS, and the filler record that the rebuild Job of the record copy wrote beside its dump
# (COPY_FILLER), so the gate holds the restored copy to the filler it was seeded with.
build_copy_tools() {
  : "${COPY_FILLER:?COPY_FILLER names the filler record: <object> <generation> <sha256>}"
  checkout /work/harness "$HARNESS"
  (cd /work/harness/packages/envoy && go build -o /work/loadgen ./loadtest) > /work/loadgen-build.log 2>&1 ||
    { cat /work/loadgen-build.log; fail "build loadgen at $HARNESS"; }
  fetch_object "$COPY_FILLER" /work/filler.json
  CENSUS_SQL=/work/harness/packages/envoy/loadtest/testdata/issue-reads/census.sql
  say "COPY-INPUTS read=$READ shapes=$(sha256sum /work/copy-shapes.json | cut -d' ' -f1) read_sha256=$(sha256sum /work/copy-read.jsonl | cut -d' ' -f1) filler_sha256=$(sha256sum /work/filler.json | cut -d' ' -f1) harness=$HARNESS loadgen_sha256=$(sha256sum /work/loadgen | cut -d' ' -f1)"
}
