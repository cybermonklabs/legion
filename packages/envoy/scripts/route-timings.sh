#!/usr/bin/env bash
set -euo pipefail

requests=50
body_bytes=8192
label=""
url=""
issue=""
artifact=""
large_artifact=""
summarise=""
user="${DISPATCH_USER:-bench}"

usage() {
  cat >&2 <<'USAGE'
usage: route-timings.sh --url <base url> --issue <issue key> [options]
       route-timings.sh --summarise <file written by the runs above>

  --url <base url>        the running Dispatch to measure, without a trailing path
  --issue <key>           the issue every route writes to
  --label <name>          names the run in the output; "base-1", "head-1", and so on
  --requests <n>          requests to each route (default 50, which is what A9 asks for)
  --body-bytes <n>        size of each comment, message and small upload, 1024 to 20480
                          (default 8192); an ask takes the smaller of this and its own
                          2,000-character cap
  --artifact <name>       the existing document the small upload writes a version of
                          (default: the issue's first document that is not its primary one)
  --large-artifact <name> the 100-660 KB document the large upload writes a version of
                          (default: the issue's primary document)
  --summarise <file>      print each route's medians by run instead of measuring

DISPATCH_USER names the caller (default "bench"); the server must take it as a human identity.
USAGE
  exit 2
}

while (($#)); do
  case "$1" in
    --url) url="${2:?--url needs a value}"; shift 2 ;;
    --issue) issue="${2:?--issue needs a value}"; shift 2 ;;
    --label) label="${2:?--label needs a value}"; shift 2 ;;
    --requests) requests="${2:?--requests needs a value}"; shift 2 ;;
    --body-bytes) body_bytes="${2:?--body-bytes needs a value}"; shift 2 ;;
    --artifact) artifact="${2:?--artifact needs a value}"; shift 2 ;;
    --large-artifact) large_artifact="${2:?--large-artifact needs a value}"; shift 2 ;;
    --summarise) summarise="${2:?--summarise needs a value}"; shift 2 ;;
    -h | --help) usage ;;
    *) printf 'unknown argument: %s\n' "$1" >&2; usage ;;
  esac
done

for tool in curl jq awk; do
  command -v "$tool" >/dev/null || { printf '%s is required\n' "$tool" >&2; exit 1; }
done

if [[ -n "$summarise" ]]; then
  [[ -f "$summarise" ]] || { printf 'no such file: %s\n' "$summarise" >&2; exit 1; }
  awk -F'\t' '
    # A line that is no measurement is skipped: a caller who kept the runs and the warnings of
    # this script in one file would otherwise be told about a route named by a warning.
    NF < 4 { next }
    {
      route = $2
      if (!(route in seen)) { order[++routes] = route; seen[route] = 1 }
      runs[route] = runs[route] sprintf("  %-10s %8.1f ms\n", $1, $3)
      if ($1 ~ /^base/) { bases[route]++; if ($3 > high[route]) high[route] = $3 }
      if ($1 ~ /^head/) { heads[route]++; headruns[route] = headruns[route] $1 " " $3 "\n" }
    }
    END {
      for (i = 1; i <= routes; i++) {
        route = order[i]
        printf "%s\n%s", route, runs[route]
        if (bases[route] == 0) { printf "  no base run\n\n"; continue }
        printf "  highest base run %.1f ms over %d base runs\n", high[route], bases[route]
        count = split(headruns[route], lines, "\n")
        for (j = 1; j <= count; j++) {
          if (lines[j] == "") continue
          split(lines[j], field, " ")
          printf "  %-10s %8.1f ms, %+.1f%% against the highest base run\n",
            field[1], field[2], (field[2] / high[route] - 1) * 100
        }
        if (bases[route] < 3 || heads[route] < 3) {
          printf "  %d base runs and %d head runs: the plan asks for at least three pairs\n",
            bases[route], heads[route]
        }
        printf "\n"
      }
    }
  ' "$summarise"
  exit 0
fi

[[ -n "$url" && -n "$issue" ]] || usage
url="${url%/}"
[[ -n "$label" ]] || label="run"
((body_bytes >= 1024 && body_bytes <= 20480)) || {
  printf -- '--body-bytes is %s; A9 measures a body of 1 to 20 KB (1024 to 20480)\n' "$body_bytes" >&2
  exit 2
}
ask_bytes=$((body_bytes < 2000 ? body_bytes : 2000))

workdir="$(mktemp -d)"
trap 'rm -rf "$workdir"' EXIT

request() {
  curl -sS -H "X-Dispatch-User: ${user}" -H 'Content-Type: application/json' "$@"
}

documents="$(request "${url}/api/v2/issues/${issue}/artifacts?limit=200" | jq '.items')"
if [[ -z "$large_artifact" ]]; then
  large_artifact="$(jq -r 'map(select(.kind == "doc" and .primary)) | .[0].name // empty' <<<"$documents")"
fi
[[ -n "$large_artifact" ]] || {
  printf '%s has no primary document; name one with --large-artifact\n' "$issue" >&2
  exit 1
}
if [[ -z "$artifact" ]]; then
  artifact="$(jq -r --arg large "$large_artifact" \
    'map(select(.kind == "doc" and .name != $large)) | .[0].name // empty' <<<"$documents")"
fi
[[ -n "$artifact" ]] || {
  printf '%s carries no document besides %s; name one with --artifact, since the small upload must not write over the large one\n' \
    "$issue" "$large_artifact" >&2
  exit 1
}
large_slug="$(jq -r --arg name "$large_artifact" \
  'map(select(.name == $name)) | .[0].slug // empty' <<<"$documents")"
[[ -n "$large_slug" ]] || { printf '%s carries no document named %s\n' "$issue" "$large_artifact" >&2; exit 1; }
slug="$(jq -r --arg name "$artifact" \
  'map(select(.name == $name)) | .[0].slug // empty' <<<"$documents")"
[[ -n "$slug" ]] || { printf '%s carries no document named %s\n' "$issue" "$artifact" >&2; exit 1; }

request "${url}/api/v2/issues/${issue}/artifacts?slug=${large_slug}&include=text" \
  | jq -r '.items[0].markdown' >"${workdir}/large.md"
large_bytes="$(wc -c <"${workdir}/large.md")"
if ((large_bytes < 100000)); then
  printf 'warning: %s is %d bytes, under the 100 KB the large-upload case is about\n' \
    "$large_artifact" "$large_bytes" >&2
fi

body() {
  awk -v bytes="${2:-$body_bytes}" -v round="$1" 'BEGIN {
    split("alidade astrolabe quadrant rete plateau survey azimuth meridian ecliptic limb " \
          "gnomon vernier sextant horizon parallax zenith nadir ephemeris theodolite transit", words, " ")
    text = "Bench round " round ": "
    index_ = 0
    while (length(text) < bytes) { index_++; text = text words[(index_ % 20) + 1] " " }
    printf "%s", substr(text, 1, bytes)
  }'
}

time_request() {
  local method="$1" path="$2" payload="$3" answer code seconds
  answer="$(request -o /dev/null -w '%{http_code} %{time_total}' \
    -X "$method" --data-binary "@${payload}" "${url}${path}")"
  read -r code seconds <<<"$answer"
  [[ "$code" == 2* ]] || {
    printf '%s %s answered %s\n' "$method" "$path" "$code" >&2
    exit 1
  }
  awk -v seconds="$seconds" 'BEGIN { printf "%.3f", seconds * 1000 }'
}

measure() {
  local route="$1" method="$2" path="$3" kind="$4" readings=() round median
  for ((round = 1; round <= requests; round++)); do
    payload "$kind" "$round" >"${workdir}/payload.json"
    readings+=("$(time_request "$method" "$path" "${workdir}/payload.json")")
  done
  median="$(printf '%s\n' "${readings[@]}" | sort -g | awk -v count="${#readings[@]}" \
    'NR == int(count / 2) + 1 { printf "%.3f", $1 }')"
  printf '%s\t%s\t%s\t%s\n' "$label" "$route" "$median" "$(IFS=,; printf '%s' "${readings[*]}")"
}

payload() {
  local kind="$1" round="$2" base
  case "$kind" in
    comment) jq -nc --arg body "$(body "$round")" '{body: $body}' ;;
    ask) jq -nc --arg question "$(body "$round" "$ask_bytes")" '{question: $question}' ;;
    message) jq -nc --arg body "$(body "$round")" '{body: $body}' ;;
    upload)
      base="$(document_token "$slug")" || exit 1
      jq -nc --arg name "$artifact" --arg content "$(body "$round")" --arg base "$base" \
        '{name: $name, content: $content, precondition: {document: $base}}'
      ;;
    title) jq -nc --arg title "Bench round ${round} survey" '{title: $title}' ;;
    large-upload)
      printf '\nBench round %s of the survey.\n' "$round" >>"${workdir}/large.md"
      base="$(document_token "$large_slug")" || exit 1
      jq -nc --arg name "$large_artifact" --rawfile content "${workdir}/large.md" --arg base "$base" \
        '{name: $name, content: $content, precondition: {document: $base}}'
      ;;
    *) printf 'no such body: %s\n' "$kind" >&2; exit 1 ;;
  esac
}

document_token() {
  local document="$1" token
  token="$(request "${url}/api/v2/issues/${issue}/artifacts?slug=${document}&include=text" | jq -r '.items[0].token // empty')"
  [[ -n "$token" ]] || {
    printf '%s carries no document token for %s; the upload has no version to name\n' "$issue" "$document" >&2
    return 1
  }
  printf '%s' "$token"
}

printf 'route timings: %s requests each against %s, issue %s, body %s bytes, documents %s and %s (%s bytes)\n' \
  "$requests" "$url" "$issue" "$body_bytes" "$artifact" "$large_artifact" "$large_bytes" >&2

measure "POST /issues/{key}/comments" POST "/api/v1/issues/${issue}/comments" comment
measure "POST /issues/{key}/asks" POST "/api/v1/issues/${issue}/asks" ask
measure "POST /issues/{key}/messages" POST "/api/v1/issues/${issue}/messages" message
measure "POST /issues/{key}/artifacts" POST "/api/v2/issues/${issue}/artifacts" upload
measure "POST /issues/{key}/artifacts, large document" POST "/api/v2/issues/${issue}/artifacts" large-upload
measure "PATCH /issues/{key}" PATCH "/api/v1/issues/${issue}" title
