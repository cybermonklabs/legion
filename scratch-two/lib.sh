# Shared by c-past-time.sh, c-kept.sh and c-stale-delete.sh. Each takes:
#   <server address> <base command> <new command>
# A command is a built dispatch.js or an executable. Environment:
#   DISPATCH_TOKEN  the server's agent token (required)
#   ACCESS_LOG      the file that holds the server's log (required for the route check)
#   PERSON          the person that the server trusts from X-Dispatch-User (default ada@example.com)
#   DATABASE_URL    the server's database, to write a document that was deleted and restored
#   OUT             a directory for each output (default: a new directory beside the script)
set -uo pipefail
[ $# -ge 3 ] || { echo "usage: $0 <server address> <base command> <new command>" >&2; exit 2; }
server=${1%/} base_command=$2 new_command=$3
: "${DISPATCH_TOKEN:?the agent token of the server}"
person=${PERSON:-ada@example.com}
name=$(basename "$0" .sh)
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
out=${OUT:-$here/$name-$(date -u +%Y%m%dT%H%M%SZ)}
mkdir -p "$out"
state=$(mktemp -d)
trap 'rm -rf -- "$state"' EXIT
command -v jq >/dev/null || { echo "$name needs jq" >&2; exit 2; }
stamp=$(printf '%c%c%c%c' $(printf '%04x' $(($(date +%s) % 65536)) | tr '0-9a-f' 'A-P' | sed 's/./& /g'))
failed=0

ok() { echo "PASS  $*"; }
bad() { echo "FAIL  $*"; failed=1; }
holds() { if grep -qF -- "$2" "$1"; then ok "$3"; else bad "$3: no '$2' in $1"; fi; }
lacks() { if grep -qF -- "$2" "$1"; then bad "$3: '$2' in $1"; else ok "$3"; fi; }
status_is() { local got; got=$(cat "$1.status"); if [ "$got" = "$2" ]; then ok "$3"; else bad "$3: exit $got, want $2 ($1)"; fi; }

# person <method> <path> [<json body>]: the answer's body; a refusal ends the script.
person() {
  local answer code
  answer=$(curl -sS -X "$1" -H "X-Dispatch-User: $person" -H 'Content-Type: application/json' \
    -w '\n%{http_code}' ${3:+--data-binary "$3"} "$server$2") || { echo "$1 $2: no answer" >&2; kill $$; }
  code=${answer##*$'\n'} answer=${answer%$'\n'*}
  case $code in 2*) printf '%s' "$answer" ;; *) echo "$1 $2: $code $answer" >&2; kill $$ ;; esac
}

# send <output file> <curl arguments>: a form upload; a refusal ends the script.
send() {
  local file=$1 code; shift
  code=$(curl -sS -o "$file" -w '%{http_code}' "$@")
  case $code in 2*) ;; *) echo "upload ${*: -1}: $code $(cat "$file")" >&2; exit 1 ;; esac
}

# run <base|new> <session> <output name> <command and arguments>: keeps stdout, stderr and status.
run() {
  local which=$1 session=$2 file=$out/$3.$1 command; shift 3
  if [ "$which" = base ]; then command=$base_command; else command=$new_command; fi
  local program=("$command"); case $command in *.js|*.ts) program=(bun "$command") ;; esac
  printf '%s\n' "dispatch $*" >"$file.argv"
  env -i PATH="$PATH" HOME="$state" DISPATCH_STATE_DIR="$state/$which" DISPATCH_HOST=omp \
    DISPATCH_SESSION_ID="$session" DISPATCH_URL="$server" DISPATCH_TOKEN="${RUN_TOKEN:-$DISPATCH_TOKEN}" \
    "${program[@]}" "$@" >"$file" 2>"$file.stderr"
  echo $? >"$file.status"
  sed -i "s#$state/$which#STATE#g" "$file" "$file.stderr"
}

# restored <document>: writes that the document was deleted once and restored, as the server's test
# hook writes it. This Dispatch refuses each restore, so no command makes such a document.
restored() {
  psql -v ON_ERROR_STOP=1 -q "$DATABASE_URL" -c "insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count)
    values ('$1', now(), '{\"kind\":\"user\",\"id\":\"$person\"}', 1)" \
    -c "update artifact_deletions set deleted_at = null, deleted_by = null where artifact_id = '$1'" || kill $$
}

# deleted <document>: writes that the document is deleted, as an older Dispatch's delete left it.
deleted() {
  psql -v ON_ERROR_STOP=1 -q "$DATABASE_URL" -c "insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count)
    values ('$1', now(), '{\"kind\":\"user\",\"id\":\"$person\"}', 1)" || kill $$
}

# same <output name> <what>: both commands printed the same bytes with the same status.
same() {
  local b=$out/$1.base n=$out/$1.new
  if cmp -s "$b" "$n" && cmp -s "$b.stderr" "$n.stderr" && cmp -s "$b.status" "$n.status"; then ok "$2"
  else
    bad "$2: the two outputs differ"
    diff "$b" "$n" | sed 's/^/      /' | sed -n 1,20p
    diff "$b.stderr" "$n.stderr" | sed 's/^/      /' | sed -n 1,6p
  fi
}

old_routes='^GET /api/(v1/(issues|projects|agents)/[^/]+/artifacts(/.*)?|v2/projects/[^/]+/artifacts)$'
log_mark() { [ -z "${ACCESS_LOG:-}" ] || wc -c <"$ACCESS_LOG"; }
# routes_after <mark> <output name>: every request that the server logged since the mark.
routes_after() {
  if [ -z "${ACCESS_LOG:-}" ]; then echo "NOT RUN  the route check: ACCESS_LOG names no file"; return 1; fi
  sleep 1
  tail -c "+$(($1 + 1))" "$ACCESS_LOG" |
    jq -Rr 'fromjson? | (.jsonPayload? // .) | select(.path? and .method?) | "\(.status) \(.method) \(.path)"' >"$out/$2.routes"
}
# no_old_route <output name> <what>: stays names a route that stays at /api/v1.
no_old_route() {
  if [ ! -s "$out/$1.routes" ]; then bad "$2: the server logged no request ($out/$1.routes)"; return; fi
  local old; old=$(awk '{print $2, $3}' "$out/$1.routes" | grep -E "$old_routes" | grep -vE "${stays:-^$}" | sort -u)
  if [ -z "$old" ]; then ok "$2"; else bad "$2: $old"; fi
}
create() { person POST /api/v2/issues "$(jq -n --arg project "${2:-$project}" --arg title "$1" --arg spec "${3:-Lead.}" --arg parent "${4:-}" '{project: $project, title: $title, spec: $spec, force: true} + (if $parent == "" then {} else {parent: $parent} end)')"; }
upload() { person POST "/api/v2/$1/artifacts" "$(jq -n --arg name "$2" --arg content "$3" '{name: $name, content: $content}')" | jq -r .artifact.id; }
finish() { echo "outputs: $out"; [ "$failed" = 0 ] && echo "$name: PASS" || echo "$name: FAIL"; exit "$failed"; }
