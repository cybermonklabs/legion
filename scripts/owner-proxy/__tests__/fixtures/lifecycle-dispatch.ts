import { writeFileSync } from "node:fs";
import { join } from "node:path";

export function writeLifecycleDispatchFixture(directory: string, otherCommands = "") {
  writeFileSync(
    join(directory, "dispatch"),
    `#!/bin/bash
set -eu
issue="$OWNER_PROXY_DOWNTIME_ISSUE"
events="\${0%/*}/lifecycle-events.jsonl"
case "$1 $2 $3" in
  "api --path /api/v1/issues/$issue/events?"*)
    [[ "\${DISPATCH_TOKEN_BROKER:-}" == 1 ]] || exit 2
    query="\${3#*\\?}"
    page='^order=desc&limit=([1-9][0-9]*)(&before=([1-9][0-9]*))?$'
    [[ "$query" =~ $page ]] || exit 2
    mapfile -t rows < "$events"
    limit=\${BASH_REMATCH[1]}
    seq=\${#rows[@]}
    before=\${BASH_REMATCH[3]:-$((seq + 1))}
    ((seq < before)) || seq=$((before - 1))
    printf '['
    sep=
    for ((; seq > 0 && limit > 0; seq--)); do
      printf '%s%s' "$sep" "\${rows[seq - 1]}"
      sep=,
      limit=$((limit - 1))
    done
    printf ']\\n' ;;
  "comment --issue $issue")
    [[ "\${DISPATCH_TOKEN_BROKER:-}" == 1 ]] || exit 2
    IFS= read -r -d '' body || [[ -n "$body" ]] || exit 2
    marker='^owner-proxy [a-z0-9-]+ (route|start|stop) [0-9a-f-]{36} (-|[A-Z][A-Z0-9]*-[1-9][0-9]*)$'
    [[ "$body" =~ $marker && "$OMP_SESSION_ID" =~ ^[0-9a-f-]{36}$ ]] || exit 2
    mapfile -t rows < "$events"
    printf '{"seq":%s,"type":"comment.created","issue_key":"%s","actor":{"kind":"session","id":"%s","proven":true},"payload":{"body":"%s"}}\\n' \\
      "$((\${#rows[@]} + 1))" "$issue" "$OMP_SESSION_ID" "$body" >> "$events" ;;
  *)
    ${otherCommands || "cat >/dev/null"} ;;
esac
`,
    { mode: 0o700 }
  );
  writeFileSync(join(directory, "lifecycle-events.jsonl"), "");
}
