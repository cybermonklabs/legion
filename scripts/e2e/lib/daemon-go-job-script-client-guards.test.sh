#!/usr/bin/env bash
set -euo pipefail

lib=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
# shellcheck source-path=SCRIPTDIR source=daemon-go-job-fakes.sh
. "$lib/daemon-go-job-fakes.sh"
daemon_go_fakes daemon-go-job-script-client-guards
daemon_go_script_repo
mapfile -t guards < <(grep -o 'script:scripts/e2e/[A-Za-z0-9_][A-Za-z0-9_.-]*[.]sh' "$e2e/docs/daemon-go-job.md" | sort -u)
for guard in "${guards[@]}"; do
  name=$(basename "$guard" .sh)
  printf '#!/usr/bin/env bash\n' >"$repo/scripts/e2e/$name.sh"
  cp "$e2e/docs/$name.md" "$repo/scripts/e2e/docs/$name.md"
done
daemon_go_commit
daemon_go_settings "$scratch/settings.json"

expect 'daemon-go-job.md names a script the Job runs' "$([ "${#guards[@]}" -gt 0 ] && echo named || echo 'none named')" named
for guard in "${guards[@]}"; do
  name=$(basename "$guard" .sh)
  submit "documented-$name" --step "$guard"
  expect "$guard, which daemon-go-job.md runs: the client reads the tools of its doc" "$status" 0
  [ "$status" = 0 ] || cat "$scratch/documented-$name.log" >&2
  expect "$guard, which daemon-go-job.md runs: its doc names a tool" \
    "$(jq '.steps[0].tools | length > 0' "$scratch/documented-$name/config.json" 2>/dev/null)" true
  expect "$guard, which daemon-go-job.md runs: its doc names a case" \
    "$(jq '.steps[0].cases | length > 0' "$scratch/documented-$name/config.json" 2>/dev/null)" true
done

exit "$failed"
