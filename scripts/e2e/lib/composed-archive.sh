# shellcheck shell=bash disable=SC2154,SC2034
# Sourced by composed-workflows.sh for manual builds and writer captures.
# Archive production bytes by hash. If a shallow checkout lacks them, fetch into a scratch Git
# repository, never into the caller's checkout or its branches. The archive is kept in evidence
# by checksum, not copied into a public fixture or an artifact with installed dependencies.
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
# The reader case starts the previous release's Dispatch, before and after the current one, and
# runs that release's daemon client (PlanDocument) against the current server. The client's test
# binary is compiled from the same archive with one _test.go file added after the Dispatch build;
# no production source or generated file is rewritten, and the archive hash above is of the
# unchanged producer. The overlay's own hash is recorded apart. A writer capture builds neither:
# its driver builds the producer's Dispatch from the archive itself (LEGION_E2E_REPO_ROOT).
reader_overlay=packages/daemon/internal/dispatch/composed_previous_reader_test.go
reader_overlay_sha=
if [[ -z "$writer" ]]; then
  go -C "$scratch/previous/packages/envoy" build -tags testhooks -o "$scratch/previous-dispatch" ./cmd/dispatch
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
      server:"production_source Dispatch; previous_source Dispatch also creates and migrates the database before production_source migrates it forward, and gives the DOC_NEWER_CONTENT refusal"}
      else null end),
    cases:(if $writer == "" then $cases else "" end), forms:$forms, capture_writer:$writer,
    command:(if $writer == "" then "bash scripts/e2e/composed-workflows.sh --cases readers --evidence-dir DIR"
      else "bash scripts/e2e/composed-workflows.sh --capture-writer " + $writer + " --forms " + $forms + " --evidence-dir DIR" end),
    credentials:"isolated fixture credentials only; redacted from captures"}' >"$evidence/producer-manifest.json"
