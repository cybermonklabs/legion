#!/usr/bin/env bash
set -euo pipefail

usage() {
  printf 'usage: %s <tag> <out-dir>\n' "$0" >&2
  exit 2
}

server_pid=
work=
server_log=
log_tail() {
  if [[ -n "$server_log" && -s "$server_log" ]]; then
    printf 'capture-stored-formats: the last lines of the server log:\n' >&2
    tail -n 40 -- "$server_log" >&2
  fi
}

fail() {
  printf 'capture-stored-formats: %s\n' "$*" >&2
  log_tail
  exit 1
}

note() {
  printf 'capture-stored-formats: %s\n' "$*" >&2
}

(($# == 2)) || usage
tag=$1
out=$2

for command in git tar go curl jq psql python3; do
  command -v "$command" >/dev/null || fail "the command $command is necessary. Install it and run this script again."
done
python=$(python3 -c 'import sys; print(sys.executable)') && [[ -n "$python" ]] ||
  fail "python3 did not name its interpreter's path. Select a Python, then run this script again."
readonly python
database_url=${CAPTURE_DATABASE_URL:-}
[[ -n "$database_url" ]] || fail "CAPTURE_DATABASE_URL must name an empty Postgres database on a loopback host for the server to migrate."

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd -P)
readonly root
# shellcheck source-path=SCRIPTDIR source=lib/pg-url.sh
. "$root/packages/envoy/scripts/lib/pg-url.sh"
sha=$(git -C "$root" rev-parse --verify --quiet "$tag^{commit}") ||
  fail "$tag is not a commit of this repository. Fetch the tags, then run this script again."

if [[ -e "$out" ]]; then
  [[ -d "$out" && -z "$(ls -A -- "$out")" ]] || fail "$out is not an empty directory."
fi
mkdir -p -- "$out"

tables=$(pg_url_run "$database_url" psql -X -q -A -t -v ON_ERROR_STOP=1 \
  -c "select count(*) from pg_catalog.pg_tables where schemaname not in ('pg_catalog', 'information_schema')") ||
  fail "could not read CAPTURE_DATABASE_URL's database."
[[ "$tables" == 0 ]] || fail "CAPTURE_DATABASE_URL's database holds $tables tables; give an empty database."

stop_server() {
  [[ -n "$server_pid" ]] || return 0
  kill -TERM "$server_pid" 2>/dev/null || true
  local waited=0
  while kill -0 "$server_pid" 2>/dev/null && ((waited < 30)); do
    sleep 1
    waited=$((waited + 1))
  done
  kill -KILL "$server_pid" 2>/dev/null || true
  wait "$server_pid" 2>/dev/null || true
  server_pid=
}

cleanup() {
  stop_server
  [[ -z "$work" ]] || rm -rf -- "$work"
}
trap cleanup EXIT

work=$(mktemp -d "${TMPDIR:-/tmp}/capture-stored-formats.XXXXXX")
readonly src=$work/src envoy=$work/src/packages/envoy
mkdir -- "$src" "$work/home" "$work/web"

note "building $tag ($sha)"
git -C "$root" archive "$sha" | tar -x -C "$src" || fail "the archive of $sha did not extract into $src."
[[ -f "$envoy/cmd/dispatch/main.go" ]] || fail "$tag ($sha) has no packages/envoy/cmd/dispatch/main.go."
(cd -- "$envoy" &&
  GOTOOLCHAIN=auto go build -ldflags "-X main.buildCommit=$sha" -o "$work/envoy-dispatch" ./cmd/dispatch) ||
  fail "go build ./cmd/dispatch of $tag ($sha) failed."

base_document() {
  cat <<'EOF'
# Stored formats

This synthetic document holds each element its release creates, so that a later build reads it back.

## Marks and links

A paragraph with **strong text**, *emphasis*, `inline code`, ~~struck text~~ and a [link](https://example.com/stored-formats).

## Lists

- The first item
- The second item
  - A nested item

1. The first step
2. The second step

## Table

| Element | Kind |
| --- | --- |
| heading | block |
| emphasis | mark |

## Code

```go
func stored() string { return "format" }
```

## Quote

> A quoted line of synthetic text.
EOF
}

listed_nodes() {
  local blocks=$1 section=
  local -A listed=()
  local name
  while IFS= read -r name; do
    listed[$name]=1
  done < <(jq -r '.nodes // [] | .[].name' "$blocks")
  [[ -n "${listed[hr]:-}" ]] && section+=$'Before the rule.\n\n---\n\nAfter the rule.\n\n'
  [[ -n "${listed[hardbreak]:-}" ]] && section+=$'A line that ends in a hard break\\\nand the line after it.\n\n'
  [[ -n "${listed[image]:-}" ]] && section+=$'![A synthetic image](https://example.com/stored-formats.png)\n\n'
  [[ -n "${listed[html]:-}" ]] && section+=$'Inline <kbd>HTML</kbd> stays as written.\n\n'
  if [[ -n "${listed[footnote_reference]:-}" && -n "${listed[footnote_definition]:-}" ]]; then
    section+=$'A claim with a footnote.[^note]\n\n[^note]: The footnote of the synthetic document.\n\n'
  fi
  [[ -z "$section" ]] || printf '## More elements\n\n%s' "$section"
}

typed_blocks() {
  jq -r --argjson bare "$2" '
    def ok($v): (.since // 1) <= $v and (.creatable_since // 1) <= $v;
    def colons($n): [range($n)] | map(":") | join("");
    def attributes($t; $v):
      ["#tb-" + $t.name] +
      [($t.attributes // {}) | to_entries | sort_by(.key)[]
        | select((.value.server // false) | not)
        | select(.value | has("default"))
        | select(.value | ok($v))
        | .key as $k | .value.default as $d
        | if ($d | type) == "string" then (if $d == "" and $bare then $k else "\($k)=\($d | tojson)" end)
          elif ($d | type) == "boolean" then "\($k)=\"\($d)\""
          else error("the capture writes no \($d | type) default, as \($t.name).\($k) has") end];
    def content($t):
      [($t.content // "") | splits("\\s+") | select(. != "") | sub("[+*?]+$"; "") as $token
        | if $token == "block" or $token == "paragraph" then "The \($t.name) block says one thing."
          elif $token == "bullet_list" then "- First: The first choice.\n- Second: The second choice."
          else error("the capture writes no \($token | tojson) content, as the \($t.name) block takes") end];
    def block($t; $v; $inside):
      [($inside[$t.name] // [])[] | block(.; $v; $inside)] as $children
      | ([3] + [$children[] | .fence + 1] | max) as $fence
      | colons($fence) as $c
      | {fence: $fence,
         count: (1 + ([$children[] | .count] | add // 0)),
         markdown: ($c + $t.name + "{" + (attributes($t; $v) | join(" ")) + "}\n"
           + ((content($t) + [$children[] | .markdown | rtrimstr("\n")]) | join("\n\n"))
           + "\n" + $c + "\n")};
    .version as $v
    | [(.types // [])[] | select(ok($v))] as $written
    | ($written | map({key: .name, value: true}) | from_entries) as $isWritten
    | (reduce ($written[] | select((.parents // []) | length > 0)) as $t ({};
        ([$t.parents[] | select($isWritten[.] // false)] | first
          // error("the \($t.name) block stands only at the end of a block of \($t.parents | join(", ")), none of which version \($v) creates and reads")) as $parent
        | .[$parent] += [$t])) as $inside
    | [$written[] | select((.parents // []) | length == 0) | block(.; $v; $inside)] as $own
    | if ([$own[] | .count] | add // 0) != ($written | length)
      then error("the document reaches \([$own[] | .count] | add // 0) of the \($written | length) typed blocks of version \($v)")
      else . end
    | (["# Every typed block\n"] + [$own[] | .markdown]) | join("\n")
  ' "$1"
}

readonly pmdoc=$envoy/internal/dispatch/pmdoc manifest=$envoy/internal/dispatch/pmdoc/schema/blocks.json
if [[ -f "$manifest" ]]; then
  frontmatter=
  if jq -e '.nodes // [] | any(.name == "frontmatter")' "$manifest" >/dev/null; then
    frontmatter=$'---\ntitle: Stored formats\n---\n\n'
  fi
  extra=$(listed_nodes "$manifest") || fail "could not read the nodes of $tag's block manifest."
  bare=false
  if grep -qsF 'attrs[name] = ""' -- "$pmdoc/directive.go"; then bare=true; fi
  typed=$(typed_blocks "$manifest" "$bare") || fail "could not build the typed blocks of $tag's block manifest."
  document="$frontmatter$(base_document)"$'\n\n'
  [[ -z "$extra" ]] || document+="$extra"$'\n\n'
  document+="$typed"$'\n'
  note "the document holds the base elements, the markdown of the nodes its block manifest lists ($(jq -r '[.nodes // [] | .[].name] | join(" ")' "$manifest")) and the typed blocks of manifest version $(jq -r .version "$manifest")"
elif [[ -d "$pmdoc" ]]; then
  document="$(base_document)"$'\n'
  note "the document holds the base elements: $tag has pmdoc and no block manifest"
else
  document="$(base_document)"$'\n'
  note "the document is stored as sent: $tag has no pmdoc"
fi
replacement="$document"$'\nThe replacement adds this paragraph.\n'

server_has() {
  grep -rqs --include='*.go' --exclude='*_test.go' -e "$1" -- "$envoy/cmd/dispatch"
}

free_port() {
  local port taken
  for _ in $(seq 200); do
    port=$((20000 + RANDOM % 40000))
    for taken; do
      [[ "$port" != "$taken" ]] || continue 2
    done
    if ! (exec 3<>"/dev/tcp/127.0.0.1/$port") 2>/dev/null; then
      printf '%s\n' "$port"
      return 0
    fi
  done
  return 1
}
port=$(free_port) || fail "found no free loopback port."
envoy_port=$(free_port "$port") || fail "found no free loopback port."
agent_token=$(od -An -N16 -tx1 /dev/urandom | tr -d ' \n')

environment=(
  HOME="$work/home"
  XDG_CONFIG_HOME="$work/home/.config"
  XDG_DATA_HOME="$work/home/.local/share"
  XDG_CACHE_HOME="$work/home/.cache"
  DATABASE_URL="$database_url"
  DISPATCH_AGENT_TOKEN="$agent_token"
  DISPATCH_LISTEN_HOST=127.0.0.1
  DISPATCH_NATS_DISABLED=1
  DISPATCH_WEB_DIST="$work/web"
  ENVOY_URL="http://127.0.0.1:$envoy_port"
  AWS_EC2_METADATA_DISABLED=true
)
dev_signin=
if server_has DISPATCH_DEV_SIGNIN; then
  dev_signin=1
  readonly login=capture@example.com
  environment+=(
    DISPATCH_IDENTITY=cookie
    DISPATCH_DEV_SIGNIN=1
    DISPATCH_INSECURE_COOKIE=1
  )
  note "signing in with the dev sign-in as $login"
else
  readonly login=capture
  identity=(-H "X-Dispatch-User: $login")
  environment+=(
    DISPATCH_IDENTITY=header:X-Dispatch-User
    DISPATCH_ALLOWED_LOGINS="$login"
  )
  if server_has 'DISPATCH_DEFAULT_PROJECT required'; then
    environment+=(DISPATCH_REPO_PROJECTS=capture/stored-formats=CAP)
  fi
  note "signing in with the trusted identity header as $login: $tag has no dev sign-in"
fi

readonly server_starts=5
note "booting $tag on 127.0.0.1:$port"
for ((attempt = 1; attempt <= server_starts; attempt++)); do
  base=http://127.0.0.1:$port
  port_environment=(DISPATCH_PORT="$port")
  if [[ -n "$dev_signin" ]]; then
    port_environment+=(DISPATCH_SERVER_URL="$base")
    identity=(-b "$work/cookies" -H "Origin: $base")
  fi
  server_log=$work/server-$attempt.log
  (
    names=PATH
    for assignment in "${environment[@]}" "${port_environment[@]}"; do
      export "${assignment?}"
      names+=" ${assignment%%=*}"
    done
    exec "$python" -I -c 'import os, sys; os.execvpe(sys.argv[2], sys.argv[2:], {name: os.environ[name] for name in sys.argv[1].split()})' \
      "$names" "$work/envoy-dispatch"
  ) >"$server_log" 2>&1 &
  server_pid=$!
  healthy=
  exited=
  deadline=$((SECONDS + 600))
  while :; do
    if ! kill -0 "$server_pid" 2>/dev/null; then
      exited=1
      break
    fi
    remaining=$((deadline - SECONDS))
    ((remaining > 0)) || break
    if [[ "$(printf 'Authorization: Bearer %s' "$agent_token-invalid" |
      curl -s --max-time "$((remaining < 2 ? remaining : 2))" -H @- \
      -o /dev/null -w '%{http_code}' "$base/api/v1/projects" || true)" == 401 ]]; then
      remaining=$((deadline - SECONDS))
      ((remaining > 0)) || break
      if [[ "$(printf 'Authorization: Bearer %s' "$agent_token" |
        curl -s --max-time "$((remaining < 2 ? remaining : 2))" -H @- \
        -o /dev/null -w '%{http_code}' "$base/api/v1/projects" || true)" == 200 ]] &&
        ((SECONDS < deadline)) && kill -0 "$server_pid" 2>/dev/null; then
        healthy=1
        break
      fi
    fi
    ((SECONDS >= deadline)) || sleep 1
  done
  [[ -z "$healthy" ]] || break
  [[ -n "$exited" ]] || fail "the server of $tag did not pass the authenticated readiness check within 600 seconds."
  grep -qF -- ":$port: bind: address already in use" "$server_log" ||
    fail "the server of $tag exited before it passed the authenticated readiness check."
  ((attempt < server_starts)) ||
    fail "the server of $tag lost its port before it bound it, in all $attempt starts."
  stop_server
  lost=$port
  port=$(free_port "$lost" "$envoy_port") || fail "found no free loopback port."
  note "start $attempt of $server_starts lost port $lost before the server bound it; starting it again on port $port"
done

call() {
  local method=$1 path=$2 body=$3 status
  shift 3
  local arguments=(-sS -X "$method" -o "$work/answer" -w '%{http_code}' -H 'Accept: application/json' "${identity[@]}")
  [[ -z "$body" ]] || arguments+=(-H 'Content-Type: application/json' --data-binary "@$body")
  status=$(curl "${arguments[@]}" "$base$path") || fail "$method $path reached no server."
  local want
  for want; do
    [[ "$status" != "$want" ]] || return 0
  done
  fail "$method $path answered $status, not $*: $(head -c 4000 -- "$work/answer")"
}

if [[ -n "$dev_signin" ]]; then
  status=$(curl -sS -o /dev/null -w '%{http_code}' -c "$work/cookies" \
    "$base/auth/_dev/signin?login=$(jq -rn --arg login "$login" '$login | @uri')&next=%2F") ||
    fail "the dev sign-in reached no server."
  [[ "$status" == 302 ]] || fail "the dev sign-in answered $status, not 302."
  grep -q dsession "$work/cookies" || fail "the dev sign-in set no dsession cookie."
fi

jq -n '{key: "CAP", name: "Stored formats"}' >"$work/project.json"
call POST /api/v1/projects "$work/project.json" 201
jq -n --arg spec "$document" '{project: "CAP", title: "Stored formats capture", spec: $spec}' >"$work/issue.json"
issues_route=/api/v1/issues
if grep -rqsF --include='*.go' --exclude='*_test.go' -e 'Method: http.MethodPost, Pattern: "/issues",' -- "$envoy/internal/dispatch/api"; then
  issues_route=/api/v2/issues
fi
call POST "$issues_route" "$work/issue.json" 201
issue=$(jq -er .key "$work/answer") || fail "the issue create answered no key: $(head -c 4000 -- "$work/answer")"
jq -n --arg content "$document" '{name: "stored-formats.md", content: $content}' >"$work/upload.json"
uploads_route="/api/v1/issues/$issue/artifacts"
documents_route=/api/v1/artifacts text_of=/text
if [[ -e "$envoy/internal/dispatch/api/documents/artifact_create.go" ]]; then
  uploads_route="/api/v2/artifacts?issue=$issue"
  documents_route=/api/v2/artifacts text_of='?include=text'
fi
call POST "$uploads_route" "$work/upload.json" 201
artifact=$(jq -er .artifact.id "$work/answer") || fail "the upload answered no artifact id: $(head -c 4000 -- "$work/answer")"
precondition=null
if grep -rqsF --include='*.go' --exclude='*_test.go' -e '"PRECONDITION_REQUIRED"' -- "$envoy/internal/dispatch/api"; then
  call GET "$documents_route/$artifact$text_of" '' 200
  precondition=$(jq -ce '{document: (.token | strings | select(. != ""))}' "$work/answer") ||
    fail "the text of $artifact answered no token: $(head -c 4000 -- "$work/answer")"
fi
jq -n --arg content "$replacement" --argjson precondition "$precondition" \
  '{name: "stored-formats.md", content: $content} + if $precondition == null then {} else {precondition: $precondition} end' \
  >"$work/replacement.json"
call POST "$uploads_route" "$work/replacement.json" 200 201
replaced=$(jq -er .artifact.id "$work/answer") || fail "the replacement answered no artifact id: $(head -c 4000 -- "$work/answer")"
[[ "$replaced" == "$artifact" ]] || fail "the replacement wrote artifact $replaced, not a version of $artifact."
jq -n '{summary: "Captured stored format"}' >"$work/version.json"
call POST "$documents_route/$artifact/versions" "$work/version.json" 201
note "wrote the spec of $issue, and document $artifact, replaced and named"

stop_server
pg_url_run "$database_url" psql -X -q -A -t -v ON_ERROR_STOP=1 \
  -c "select to_jsonb(v) - 'search' from artifact_versions v order by number" >"$out/rows.jsonl" ||
  fail "could not read artifact_versions."
rows=$(wc -l <"$out/rows.jsonl")
((rows >= 3)) || fail "artifact_versions holds $rows rows, not the three versions or more the capture writes."
without=$(jq -s '[.[] | select((.markdown // "") | contains("# Stored formats") | not)] | length' "$out/rows.jsonl")
[[ "$without" == 0 ]] || fail "$without of the $rows rows hold markdown without the document."
note "wrote $rows rows of $tag ($sha) to $out/rows.jsonl"
