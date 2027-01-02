# shellcheck shell=bash disable=SC2154,SC2034
source_repo=$root
if ! git -C "$root" cat-file -e "$pinned^{commit}" 2>/dev/null; then
  git init --bare "$scratch/source.git"
  git -C "$scratch/source.git" fetch --depth=1 https://github.com/cybermonklabs/legion.git "$pinned"
  source_repo=$scratch/source.git
fi
mkdir "$scratch/previous"
git -C "$source_repo" archive "$pinned" >"$scratch/producer.tar"
sha256sum "$scratch/producer.tar" | awk '{print $1}' >"$evidence/producer-archive.sha256"
tar -xf "$scratch/producer.tar" -C "$scratch/previous"
(cd "$scratch/previous" && bun install --frozen-lockfile --ignore-scripts)
reader_overlay=packages/daemon/internal/dispatch/composed_previous_reader_test.go
reader_overlay_sha=
if [[ -z "$writer" ]]; then
  pkg=./cmd/dispatchd
  [[ -d "$scratch/previous/packages/envoy/cmd/dispatchd" ]] || pkg=./cmd/dispatch
  go -C "$scratch/previous/packages/envoy" build -tags testhooks -o "$scratch/previous-dispatch" "$pkg"
  cp "$root/$reader_overlay.in" "$scratch/previous/$reader_overlay"
  reader_overlay_sha=$(sha256sum "$scratch/previous/$reader_overlay" | awk '{print $1}')
  go -C "$scratch/previous/packages/daemon" test -c -tags e2e -o "$scratch/previous-plan-reader.test" ./internal/dispatch
fi
harness_revision=${LEGION_E2E_COMPOSED_HARNESS_REVISION:-}
if [[ -z "$harness_revision" ]]; then harness_revision=$(git -C "$root" rev-parse HEAD); fi
harness_file=packages/daemon/internal/daemon/composed_workflows_capture_test.go
harness_sha=$(sha256sum "$root/$harness_file" | awk '{print $1}')
jq -n --arg producer "$pinned" --arg harness "$harness_revision" \
  --arg harness_file "$harness_file" --arg harness_sha "$harness_sha" \
  --arg reader_overlay "$reader_overlay" --arg reader_overlay_sha "$reader_overlay_sha" \
  --arg cases "$cases" --arg forms "$forms" --arg writer "$writer" \
  '{production_source:(if $writer == "" then $harness else $producer end), previous_source:$producer,
    harness_revision:$harness, harness_file:$harness_file, harness_file_sha256:$harness_sha,
    previous_readers_on_current_server:(if $writer == "" then {
      cli:"packages/envoy-client/bin/dispatch.ts of previous_source, unchanged, under bun",
      daemon_client:"PlanDocument of previous_source packages/daemon/internal/dispatch, unchanged",
      daemon_client_overlay:$reader_overlay, daemon_client_overlay_sha256:$reader_overlay_sha,
      daemon_client_build:"go -C PREVIOUS/packages/daemon test -c -tags e2e ./internal/dispatch",
      server:"production_source Dispatch; previous_source Dispatch also creates the database, and the last release that holds the covered migrations migrates it before production_source opens it"}
      else null end),
    cases:(if $writer == "" then $cases else "" end), forms:$forms, capture_writer:$writer,
    command:(if $writer == "" then "bash scripts/e2e/composed-workflows.sh --cases readers --evidence-dir DIR"
      else "bash scripts/e2e/composed-workflows.sh --capture-writer " + $writer + " --forms " + $forms + " --evidence-dir DIR" end),
    credentials:"isolated fixture credentials only; redacted from captures"}' >"$evidence/producer-manifest.json"
