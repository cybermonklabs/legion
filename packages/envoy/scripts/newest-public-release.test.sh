#!/usr/bin/env bash
set -euo pipefail

if (($# > 1)); then
  printf 'usage: newest-public-release.test.sh [repository-root]\n' >&2
  exit 2
fi
if (($# == 1)); then
  root=$(cd -- "$1" && pwd -P)
else
  root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../../.." && pwd -P)
fi
work=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/newest-public-release-test.XXXXXXXX")
work=$(cd -- "$work" && pwd -P)
trap 'rm -rf -- "$work"' EXIT

unset "${!GIT_@}" "${!GH_@}" "${!GITHUB_@}" "${!LEGION_@}" "${!LIVE_STOP_@}"
mkdir -p "$work/bin" "$work/live-bin" "$work/home" "$work/tmp" "$work/airlock"
export HOME="$work/home" TMPDIR="$work/tmp" PATH="$work/bin:$PATH"
export GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null GIT_ALLOW_PROTOCOL=file
export GIT_AUTHOR_NAME=Release GIT_AUTHOR_EMAIL=release@example.invalid
export GIT_COMMITTER_NAME=Release GIT_COMMITTER_EMAIL=release@example.invalid
export BUN_RUNTIME_TRANSPILER_CACHE_PATH=0
export RELEASES="$work/releases" GH_CALLS="$work/gh-calls" GO_CALLS="$work/go-calls" BUILDER_CALLS="$work/builder-calls"
export AIRLOCK_FIXTURE="$work/airlock"

cat >"$work/bin/gh" <<'SH'
#!/usr/bin/env bash
if [[ $# -eq 4 && "$1 $3" == 'api --jq' && $2 == "repos/${RELEASE_REPOSITORY:-cybermonklabs/legion}/releases/tags/"* ]]; then
  cat >/dev/null
  tag=${2##*/}
  printf 'rest %s\n' "$tag" >>"$GH_CALLS"
  if [[ ${GH_REFUSE:-} == forbidden-rest ]]; then
    echo '{"message":"Resource not accessible by integration","status":"403"}'
    echo 'gh: Resource not accessible by integration (HTTP 403)' >&2
    exit 1
  fi
  case $(awk -v tag="$tag" '$1 == tag { print $2 }' "$RELEASES") in
    public | draft-over-public) release='{"draft":false,"prerelease":false}' ;;
    prerelease | draft-over-prerelease) release='{"draft":false,"prerelease":true}' ;;
    *)
      echo '{"message":"Not Found","status":"404"}'
      echo 'gh: Not Found (HTTP 404)' >&2
      exit 1
      ;;
  esac
  jq -r "$4" <<<"$release"
  exit
fi
if [[ "${1-} ${2-}" != 'api graphql' ]]; then
  printf 'not a GraphQL request: %s\n' "$*" >&2
  exit 2
fi
shift 2
owner='' name='' query=''
while (($#)); do
  case "$1 ${2-}" in
    '-f owner='*) owner=${2#owner=} ;;
    '-f name='*) name=${2#name=} ;;
    '-f query='*) query=${2#query=} ;;
    *)
      printf 'unexpected gh argument: %s\n' "$1" >&2
      exit 2
      ;;
  esac
  shift 2
done
cat >/dev/null
repository=${RELEASE_REPOSITORY:-cybermonklabs/legion}
if [[ $owner/$name != "$repository" ]]; then
  printf 'not a query of %s: %s/%s\n' "$repository" "$owner" "$name" >&2
  exit 2
fi
query=$(tr -s '[:space:]' ' ' <<<"$query")
head='query($owner: String!, $name: String!) { repository(owner: $owner, name: $name) {'
if [[ $query != "$head"*'} } ' ]]; then
  printf 'not a query of releases: %s\n' "$query" >&2
  exit 2
fi
fields=${query#"$head"}
fields=${fields%'} } '}
lookup='^ (r[0-9]+): release\(tagName: "([^"]*)"\) \{ isDraft isPrerelease \}(.*)$'
pairs='' tags=''
while [[ $fields =~ $lookup ]]; do
  pairs+="${BASH_REMATCH[1]} ${BASH_REMATCH[2]}"$'\n'
  tags+=" ${BASH_REMATCH[2]}"
  fields=${BASH_REMATCH[3]}
done
if [[ $fields != ' ' || -z $tags ]]; then
  printf 'not release lookups alone: %s\n' "$query" >&2
  exit 2
fi
printf 'graphql%s\n' "$tags" >>"$GH_CALLS"
refusal=${GH_REFUSE:-}
if [[ $refusal == *@* ]]; then
  (($(wc -l <"$GH_CALLS") >= ${refusal##*@})) || refusal=''
  refusal=${refusal%@*}
fi
case $refusal in
  '' | forbidden-rest) ;;
  wrong-shape)
    echo '{"data":{"viewer":{"login":"release"}}}'
    exit 0
    ;;
  rate-limited)
    echo '{"data":null,"errors":[{"type":"RATE_LIMITED","message":"API rate limit already exceeded for installation ID 1."}]}'
    echo 'gh: API rate limit already exceeded for installation ID 1.' >&2
    exit 1
    ;;
  forbidden)
    echo '{"message":"Resource not accessible by integration","status":"403"}'
    echo 'gh: Resource not accessible by integration (HTTP 403)' >&2
    exit 1
    ;;
  bad-gateway)
    echo '<html>Bad Gateway</html>'
    echo 'gh: HTTP 502' >&2
    exit 1
    ;;
  no-repository)
    printf '{"data":{"repository":null},"errors":[{"type":"NOT_FOUND","path":["repository"],"message":"Could not resolve to a Repository with the name '\''%s'\''."}]}\n' "$repository"
    printf "gh: Could not resolve to a Repository with the name '%s'.\n" "$repository" >&2
    exit 1
    ;;
  unreachable)
    printf 'error connecting to api.github.com\ncheck your internet connection or https://githubstatus.com\n' >&2
    exit 1
    ;;
  *)
    printf 'unknown GH_REFUSE %s\n' "$GH_REFUSE" >&2
    exit 2
    ;;
esac
rows=$(awk -v releases="$RELEASES" '
  BEGIN { while ((getline line < releases) > 0) { split(line, word, " "); state[word[1]] = word[2] } }
  NF { print $1 "\t" $2 "\t" ($2 in state ? state[$2] : "none") }' <<<"$pairs")
answer=$(jq -Rnc '
  [inputs | select(length > 0) | split("\t") | {alias: .[0], tag: .[1], state: .[2]}] as $rows
  | ($rows | map(select(.state | IN("unreadable", "not-found-error", "404-message"))
      | {path: ["repository", .alias], locations: [{line: 1, column: 1}]}
        + if .state == "unreadable" then {message: "Something went wrong while executing your query."}
          elif .state == "not-found-error" then {type: "NOT_FOUND", message: "Could not resolve to a Release with the tag name \(.tag)."}
          else {message: "upstream answered Not Found (HTTP 404)"} end)) as $errors
  | {data: {repository: ($rows | map(select(.state != "omitted") | {key: .alias, value: (
      if .state == "public" then {isDraft: false, isPrerelease: false}
      elif .state == "prerelease" then {isDraft: false, isPrerelease: true}
      elif .state | IN("draft", "draft-over-public", "draft-over-prerelease") then {isDraft: true, isPrerelease: false}
      elif .state == "invalid" then {isDraft: "unknown", isPrerelease: false}
      elif .state | IN("none", "unreadable", "not-found-error", "404-message") then null
      else error("unknown release state \(.state) of \(.tag)") end)}) | from_entries)}}
  + if $errors == [] then {} else {errors: $errors} end' <<<"$rows") || exit 2
printf '%s\n' "$answer"
if jq -e 'has("errors")' <<<"$answer" >/dev/null; then
  printf 'gh: %s\n' "$(jq -r '[.errors[].message] | join("\n")' <<<"$answer")" >&2
  exit 1
fi
SH
cat >"$work/bin/go" <<'SH'
#!/usr/bin/env bash
if [[ $1 == -C ]]; then
  module=$2
  until [[ -f $module/go.mod || $module == / ]]; do module=$(dirname "$module"); done
  case "${*:3}" in
    'env GOMOD') [[ -f $module/go.mod ]] && echo "$module/go.mod" || echo /dev/null ;;
    'list -m -f {{.Path}}') sed -n 's/^module //p' "$module/go.mod" | grep . ;;
    *) exit 1 ;;
  esac
  exit
fi
printf '%s %s\n' "${*: -1}" "$(cat release.txt)" >>"$GO_CALLS"
[[ ${*: -1} == ./cmd/released-scalar-client-probe ]] || exit 1
while [[ $1 != -o ]]; do shift; done
: >"$2"
SH
cat >"$work/bin/builder" <<'SH'
#!/usr/bin/env bash
[[ $# == 4 && $1 == --commit && $3 == --out ]] || exit 2
printf '%s\n' "$2" >>"$BUILDER_CALLS"
mkdir -p "$4/web/assets"
printf '<script type="module" crossorigin src="/assets/index.js"></script>\n' >"$4/web/index.html"
printf 'entry\n' >"$4/web/assets/index.js"
printf '%s\n' "$2" >"$4/web/assets/lazy.js"
SH
chmod +x "$work/bin/gh" "$work/bin/go" "$work/bin/builder"
for tool in bun bunx python3; do ln -s "$(type -P true)" "$work/live-bin/$tool"; done

cat >"$work/observe-setup" <<'SH'
mkdir() {
  if [[ -n ${LEGION_E2E_RUN:-} && $HOME = "$LEGION_E2E_RUN/home" ]]; then
    printf '%s token=%s\n' "${claude_release-}" "${GH_TOKEN-unset}"
    exit 0
  fi
  command mkdir "$@"
}
SH

repo="$work/repo"
git init -q -b main "$repo"
git init -q --bare "$work/origin.git"
cd "$repo"
git remote add origin "$work/origin.git"
mkdir -p packages/envoy/{cmd/cipherd/testdata/released-scalar-client,scripts/lib} \
  packages/dispatch/e2e/tools scripts/e2e/lib
cp "$root/packages/envoy/scripts/"{build-dispatch-build,build-released-scalar-client,newest-public-release,proxy-chain-check}.sh \
  packages/envoy/scripts/
cp "$root/packages/envoy/scripts/lib/"{await,check-stack,exec-env,rig-banner}.sh \
  packages/envoy/scripts/lib/
cp "$root/packages/dispatch/e2e/"{harness-processes,two-builds-pair}.ts packages/dispatch/e2e/
cp "$root/packages/dispatch/e2e/tools/retention-pair.ts" packages/dispatch/e2e/tools/
cp "$root/scripts/e2e/dispatch-live-stop.sh" scripts/e2e/
cp "$root/scripts/e2e/lib/"{host-tools,omp-home}.sh scripts/e2e/lib/
printf 'package main\n' >packages/envoy/cmd/cipherd/testdata/released-scalar-client/main.go
printf '{"secrets":[]}\n' >"$AIRLOCK_FIXTURE/secrets.json"
cat >packages/envoy/scripts/dev-airlock.sh <<'SH'
#!/usr/bin/env bash
echo 'dev-broker: ready.'
printf '  export DEV_BROKER_DIR=%q\n' "$AIRLOCK_FIXTURE"
echo '  drives both through dispatch api, as its header says.'
echo 'dev-airlock: ready.'
printf '  export AIRLOCK_DIR=%q\n' "$AIRLOCK_FIXTURE"
printf '  export AIRLOCK_MEMORY_SECRETS_FILE=%q\n' "$AIRLOCK_FIXTURE/secrets.json"
echo "  broker 1: api 127.0.0.1:1, proxy 127.0.0.1:2, pid $$, log /dev/null"
echo "  airlock's stack and the one to export."
exec sleep 300
SH

printf 'module github.com/sjawhar/envoy\n\ngo 1.24\n' >packages/envoy/go.mod
git add packages/envoy/go.mod

commit() {
  printf '%s\n' "$1" >packages/envoy/release.txt
  printf 'keep\n' >packages/envoy/cmd/keep
  git add packages/envoy/release.txt packages/envoy/cmd/keep
  git commit -qm "$1"
}
commit floor
git tag legion-envoy-v56.2.3
commit published
git tag -a -m 'published release' legion-envoy-v57.0.0
git tag legion-envoy-v57.0.1
git tag -a -m 'published release' claude-envoy-v1.0.0
published=$(git rev-parse HEAD)
commit prerelease
git tag legion-envoy-v58.0.0
git tag claude-envoy-v1.1.0
commit draft
git tag legion-envoy-v59.0.0
git tag claude-envoy-v1.2.0
commit reserved
git tag legion-envoy-v60.0.0
git tag claude-envoy-v1.3.0
git tag claude-envoy-v2.0.0-rc.1
reserved=$(git rev-parse HEAD)
git push -q origin main --tags
git checkout -q -b unmerged legion-envoy-v56.2.3
commit unmerged
git tag legion-envoy-v61.0.0
git checkout -q -b feature main
commit feature

web_dist() {
  mkdir -p "$1/assets"
  printf '<script type="module" crossorigin src="/assets/index.js"></script>\n' >"$1/index.html"
  printf 'entry\n' >"$1/assets/index.js"
  printf 'this tree\n' >"$1/assets/lazy.js"
}
web_dist "$work/a/web"
web_dist "$work/b/web"
printf '%s\n' "$reserved" >"$work/b/COMMIT"

releases() {
  : >"$GH_CALLS"
  : >"$GO_CALLS"
  : >"$BUILDER_CALLS"
  rm -rf -- "$TMPDIR/scalar" "$work/retention"
  cat >"$RELEASES"
}
run() {
  status=0
  out=$("$@" 2>"$work/stderr") || status=$?
}
envoy_script() { bash "$repo/packages/envoy/scripts/$1" "${@:2}"; }
retention() {
  (cd "$repo/packages/dispatch" && bun e2e/tools/retention-pair.ts \
    --a "$work/a/web" --b "$work/b/web" --out "$work/retention" --builder "$work/bin/builder")
}
live_stop() {
  GH_TOKEN=fixture GITHUB_REPOSITORY=example/fork LIVE_STOP_ONLY=$1 BASH_ENV="$work/observe-setup" \
    PATH="$work/live-bin:$PATH" bash "$repo/scripts/e2e/dispatch-live-stop.sh"
}

failed=0
expect() {
  if [[ $2 == "$3" ]]; then
    printf 'PASS: %s\n' "$1"
  else
    printf 'FAIL: %s: got %q, want %q\n' "$1" "$2" "$3" >&2
    sed 's/^/  stderr: /' "$work/stderr" >&2
    failed=1
  fi
}
refuses() {
  local label=$1
  shift
  run "$@"
  expect "$label: fails" "$([[ $status != 0 ]] && echo yes)" yes
}

releases <<'EOF'
legion-envoy-v56.2.3 public
legion-envoy-v57.0.0 public
legion-envoy-v58.0.0 prerelease
legion-envoy-v59.0.0 draft
legion-envoy-v61.0.0 public
claude-envoy-v1.0.0 public
claude-envoy-v1.1.0 prerelease
claude-envoy-v1.2.0 draft
claude-envoy-v2.0.0-rc.1 public
envoy-infra-aws-v1.2.3-infra8591.1 public
EOF
run envoy_script build-dispatch-build.sh --previous-release --resolve
expect 'previous build: the newest public release in the merge base history' "$status $out" "0 $published"
run envoy_script build-dispatch-build.sh --previous-release --resolve-tag
expect 'previous build: the chosen tag, not the bare tag at its commit' "$status $out" '0 legion-envoy-v57.0.0'
run envoy_script build-released-scalar-client.sh --previous-release --resolve
expect 'previous scalar client: the chosen commit' "$status $out" "0 $published"
run envoy_script build-released-scalar-client.sh --previous-release --out "$TMPDIR/scalar"
expect 'previous scalar client: builds' "$status" 0
expect 'previous scalar client: keeps the chosen tag' "$(cat "$TMPDIR/scalar/RELEASE" 2>/dev/null)" legion-envoy-v57.0.0
expect 'previous scalar client: builds the chosen source' "$(cat "$GO_CALLS")" './cmd/released-scalar-client-probe published'
run retention
expect 'retention pair: finds a release' "$status" 0
expect 'retention pair: builds only the first public release' "$(cat "$BUILDER_CALLS")" legion-envoy-v57.0.0
expect 'retention pair: names the build it chose' "$(readlink "$work/retention/retention")" "$published"
run live_stop claude-released-plugin
expect 'live stop: the newest public stable release and its peeled commit' "$status $out" "0 claude-envoy-v1.0.0 $published token=unset"
run bash -c 'printf "%s\n" envoy-infra-aws-v1.2.3-infra8591.1 | bash "$1"' _ "$repo/packages/envoy/scripts/newest-public-release.sh"
expect 'provider tag: accepted as a valid full release version tag' "$status $out" '0 envoy-infra-aws-v1.2.3-infra8591.1'

: >"$GO_CALLS"
run envoy_script proxy-chain-check.sh compat
expect 'proxy chain: the newest public tag, merged or not' "$(cat "$GO_CALLS")" './cmd/cipher unmerged'
releases <<'EOF'
legion-envoy-v57.0.0 public
legion-envoy-v58.0.0 prerelease
legion-envoy-v59.0.0 draft
legion-envoy-v61.0.0 draft
EOF
run envoy_script proxy-chain-check.sh compat
expect 'proxy chain: passes over unpublished tags' "$(cat "$GO_CALLS")" './cmd/cipher published'

releases </dev/null
refuses 'previous build with no public release' envoy_script build-dispatch-build.sh --previous-release --resolve
expect 'previous build with no public release: names none' "$out" ''
refuses 'previous scalar client with no public release' envoy_script build-released-scalar-client.sh --previous-release --resolve
refuses 'retention pair with no public release' retention
expect 'retention pair with no public release: builds none' "$(cat "$BUILDER_CALLS")" ''
refuses 'proxy chain with no public release' envoy_script proxy-chain-check.sh compat
expect 'proxy chain with no public release: builds none' "$(cat "$GO_CALLS")" ''
refuses 'live stop with no public release' live_stop claude-released-plugin

every_reader_refuses() {
  refuses "previous build, $1" envoy_script build-dispatch-build.sh --previous-release --resolve
  expect "previous build, $1: names none" "$out" ''
  refuses "previous scalar client, $1" envoy_script build-released-scalar-client.sh --previous-release --out "$TMPDIR/scalar"
  refuses "retention pair, $1" retention
  refuses "proxy chain, $1" envoy_script proxy-chain-check.sh compat
  refuses "live stop, $1" live_stop claude-released-plugin
  expect "$1: no older release is built" "$(cat "$GO_CALLS" "$BUILDER_CALLS")" ''
}
for state in invalid unreadable not-found-error 404-message; do
  releases <<EOF
legion-envoy-v57.0.0 public
legion-envoy-v60.0.0 $state
legion-envoy-v61.0.0 $state
legion-envoy-v59.0.0 $state
claude-envoy-v1.0.0 public
claude-envoy-v1.3.0 $state
EOF
  every_reader_refuses "$state read"
done
for refusal in forbidden bad-gateway unreachable; do
  releases <<'EOF'
legion-envoy-v57.0.0 public
legion-envoy-v60.0.0 public
legion-envoy-v61.0.0 public
legion-envoy-v59.0.0 public
claude-envoy-v1.0.0 public
claude-envoy-v1.3.0 public
EOF
  GH_REFUSE=$refusal every_reader_refuses "$refusal request"
done

for bad_tag in 'legion-envoy-v66.0.0#x' '../foo' 'legion-envoy-v66.0.0?x=1' 'legion-envoy-v01.0.0' \
  'claude-envoy-v2.0.0-rc.1' 'envoy-infra-aws-v1.0.0-infra8591.0' 'widget-v1.0.0'; do
  releases <<'EOF'
legion-envoy-v66.0.0 public
legion-envoy-v57.0.0 public
EOF
  refuses "malformed tag $bad_tag" bash -c 'printf "%s\n%s\n" "$2" legion-envoy-v57.0.0 | bash "$1"' _ \
    "$repo/packages/envoy/scripts/newest-public-release.sh" "$bad_tag"
  expect "malformed tag $bad_tag: prints nothing" "$out" ''
  expect "malformed tag $bad_tag: calls no gh api" "$(cat "$GH_CALLS")" ''
done

walk() {
  printf '%s\n' "$@" >"$work/tags"
  : >"$GH_CALLS"
  run bash "$repo/packages/envoy/scripts/newest-public-release.sh" <"$work/tags"
}
says() { grep -Fxq -- "$1" "$work/stderr" && echo yes; }

releases <<'EOF'
legion-envoy-v61.0.0 public
legion-envoy-v60.0.0 public
legion-envoy-v57.0.0 public
EOF
walk legion-envoy-v61.0.0 legion-envoy-v60.0.0 legion-envoy-v57.0.0
expect 'a public newest tag: is the answer' "$status $out" '0 legion-envoy-v61.0.0'
expect 'a public newest tag: one request' "$(cat "$GH_CALLS")" 'graphql legion-envoy-v61.0.0 legion-envoy-v60.0.0 legion-envoy-v57.0.0'

releases <<'EOF'
legion-envoy-v57.0.0 public
EOF
walk legion-envoy-v60.0.0 legion-envoy-v57.0.0
expect 'a bare newest tag: the public tag after it is the answer' "$status $out" '0 legion-envoy-v57.0.0'
expect 'a bare newest tag: one request for both tags' "$(cat "$GH_CALLS")" 'graphql legion-envoy-v60.0.0 legion-envoy-v57.0.0'

releases <<'EOF'
legion-envoy-v59.0.0 draft
legion-envoy-v58.0.0 prerelease
EOF
walk legion-envoy-v60.0.0 legion-envoy-v59.0.0 legion-envoy-v58.0.0
expect 'no public release: prints nothing and succeeds' "$status $out" '0 '
expect 'no public release: says nothing' "$(cat "$work/stderr")" ''
expect 'no public release: one request, then the draft tag alone by tag' "$(cat "$GH_CALLS")" \
  'graphql legion-envoy-v60.0.0 legion-envoy-v59.0.0 legion-envoy-v58.0.0'$'\n''rest legion-envoy-v59.0.0'

releases <<'EOF'
legion-envoy-v60.0.0 draft-over-public
legion-envoy-v57.0.0 public
EOF
walk legion-envoy-v60.0.0 legion-envoy-v57.0.0
expect 'a draft beside a published release: the published release is the answer' "$status $out" '0 legion-envoy-v60.0.0'
expect 'a draft beside a published release: asks for that tag alone by tag' "$(cat "$GH_CALLS")" \
  'graphql legion-envoy-v60.0.0 legion-envoy-v57.0.0'$'\n''rest legion-envoy-v60.0.0'
releases <<'EOF'
legion-envoy-v60.0.0 draft-over-prerelease
legion-envoy-v57.0.0 public
EOF
walk legion-envoy-v60.0.0 legion-envoy-v57.0.0
expect 'a draft beside a prerelease: passed over' "$status $out" '0 legion-envoy-v57.0.0'
releases <<'EOF'
legion-envoy-v60.0.0 draft
legion-envoy-v57.0.0 public
EOF
GH_REFUSE=forbidden-rest walk legion-envoy-v60.0.0 legion-envoy-v57.0.0
expect 'a refused request for a draft tag: fails, printing nothing' "$status $out" '1 '
expect "a refused request for a draft tag: names the tag and gives gh's words" "$(cat "$work/stderr")" \
  'newest-public-release: could not read the release of legion-envoy-v60.0.0:'$'\n''gh: Resource not accessible by integration (HTTP 403)'

mkdir "$work/no-jq"
ln -s "$(type -P git)" "$work/no-jq/git"
ln -s "$work/bin/gh" "$work/no-jq/gh"
printf '%s\n' legion-envoy-v57.0.0 >"$work/tags"
: >"$GH_CALLS"
run env PATH="$work/no-jq" "$BASH" "$repo/packages/envoy/scripts/newest-public-release.sh" <"$work/tags"
expect 'no jq: fails, printing nothing' "$status $out" '1 '
expect 'no jq: names jq' "$(cat "$work/stderr")" \
  'newest-public-release: the command jq is necessary. Install it and run this script again.'
expect 'no jq: asks nothing' "$(cat "$GH_CALLS")" ''
run env PATH="$work/no-jq" "$BASH" "$repo/packages/envoy/scripts/build-dispatch-build.sh" --previous-release --resolve
expect 'previous build without jq: fails, naming jq' "$status $(cat "$work/stderr")" \
  '1 build-dispatch-build: the command jq is necessary. Install it and run this script again.'

: >"$GH_CALLS"
run bash "$repo/packages/envoy/scripts/newest-public-release.sh" </dev/null
expect 'no tags: prints nothing and succeeds' "$status $out" '0 '
expect 'no tags: asks nothing' "$(cat "$GH_CALLS")" ''

releases <<'EOF'
legion-envoy-v57.0.0 public
EOF
: >"$GH_CALLS"
run bash -c 'printf "\n%s\n\n%s" legion-envoy-v60.0.0 legion-envoy-v57.0.0 | bash "$1"' _ \
  "$repo/packages/envoy/scripts/newest-public-release.sh"
expect 'blank lines and a last tag without a newline: the last tag is read' "$status $out" '0 legion-envoy-v57.0.0'
expect 'blank lines and a last tag without a newline: one request' "$(cat "$GH_CALLS")" 'graphql legion-envoy-v60.0.0 legion-envoy-v57.0.0'

GITHUB_REPOSITORY=example/fork RELEASE_REPOSITORY=example/fork walk legion-envoy-v57.0.0
expect 'GITHUB_REPOSITORY: names the repository asked' "$status $out" '0 legion-envoy-v57.0.0'

long=() first=graphql second=graphql
for ((minor = 119; minor >= 0; minor--)); do long+=("legion-envoy-v60.$minor.0"); done
for ((minor = 119; minor >= 20; minor--)); do first+=" legion-envoy-v60.$minor.0"; done
for ((minor = 19; minor >= 0; minor--)); do second+=" legion-envoy-v60.$minor.0"; done
second+=' legion-envoy-v57.0.0'
{
  for ((minor = 118; minor >= 0; minor -= 3)); do printf 'legion-envoy-v60.%s.0 prerelease\n' "$minor"; done
  printf 'legion-envoy-v57.0.0 public\n'
} | releases
walk "${long[@]}" legion-envoy-v57.0.0
expect '120 tags without a public release: the public tag after them is the answer' "$status $out" '0 legion-envoy-v57.0.0'
expect '120 tags without a public release: 100 tags a request' "$(cat "$GH_CALLS")" "$first"$'\n'"$second"
GH_REFUSE=rate-limited@2 walk "${long[@]}" legion-envoy-v57.0.0
expect 'a refused second request: fails, printing nothing' "$status $out" '1 '
expect "a refused second request: gives gh's words" "$(says 'gh: API rate limit already exceeded for installation ID 1.')" yes
expect 'a refused second request: asks nothing more' "$(cat "$GH_CALLS")" "$first"$'\n'"$second"

releases <<'EOF'
legion-envoy-v57.0.0 public
EOF
while IFS='|' read -r refusal words; do
  GH_REFUSE=$refusal walk legion-envoy-v60.0.0 legion-envoy-v57.0.0
  expect "$refusal request: fails, printing nothing" "$status $out" '1 '
  expect "$refusal request: gives gh's words" "$(says "$words")" yes
  expect "$refusal request: asks once" "$(cat "$GH_CALLS")" 'graphql legion-envoy-v60.0.0 legion-envoy-v57.0.0'
done <<'EOF'
rate-limited|gh: API rate limit already exceeded for installation ID 1.
forbidden|gh: Resource not accessible by integration (HTTP 403)
bad-gateway|gh: HTTP 502
no-repository|gh: Could not resolve to a Repository with the name 'cybermonklabs/legion'.
unreachable|error connecting to api.github.com
EOF

GH_REFUSE=wrong-shape walk legion-envoy-v60.0.0 legion-envoy-v57.0.0
expect 'an answer to other questions: fails, printing nothing' "$status $out" '1 '
expect 'an answer to other questions: says why' "$(cat "$work/stderr")" \
  'newest-public-release: could not read the release of legion-envoy-v60.0.0:'$'\n''The answer from GitHub does not answer these release lookups.'

for state in unreadable not-found-error 404-message invalid omitted; do
  case $state in
  unreadable) why='Something went wrong while executing your query.' ;;
  not-found-error) why='Could not resolve to a Release with the tag name legion-envoy-v60.0.0.' ;;
  404-message) why='upstream answered Not Found (HTTP 404)' ;;
  *) why='' ;;
  esac
  if [[ -n $why ]]; then
    why="newest-public-release: could not read the release of legion-envoy-v60.0.0:"$'\n'"$why"
  else
    why='newest-public-release: could not determine whether legion-envoy-v60.0.0 is a public release.'
  fi
  releases <<EOF
legion-envoy-v60.0.0 $state
legion-envoy-v59.0.0 not-found-error
legion-envoy-v57.0.0 public
EOF
  walk legion-envoy-v60.0.0 legion-envoy-v59.0.0 legion-envoy-v57.0.0
  expect "$state release the walk reaches: fails, printing nothing" "$status $out" '1 '
  expect "$state release the walk reaches: says why, of that tag alone" "$(cat "$work/stderr")" "$why"
  expect "$state release the walk reaches: one request" "$(cat "$GH_CALLS")" 'graphql legion-envoy-v60.0.0 legion-envoy-v59.0.0 legion-envoy-v57.0.0'

  releases <<EOF
legion-envoy-v57.0.0 public
legion-envoy-v56.2.3 $state
EOF
  walk legion-envoy-v57.0.0 legion-envoy-v56.2.3
  expect "$state release past the public one: changes nothing" "$status $out" '0 legion-envoy-v57.0.0'
  expect "$state release past the public one: one request" "$(cat "$GH_CALLS")" 'graphql legion-envoy-v57.0.0 legion-envoy-v56.2.3'
done

releases <<'EOF'
legion-envoy-v57.0.0 public
EOF
walk legion-envoy-v57.0.0 ../foo legion-envoy-v56.2.3
expect 'malformed tag past the public one: changes nothing' "$status $out" '0 legion-envoy-v57.0.0'
expect 'malformed tag past the public one: no request names it' "$(cat "$GH_CALLS")" 'graphql legion-envoy-v57.0.0'
releases <<'EOF'
legion-envoy-v59.0.0 draft
legion-envoy-v57.0.0 public
EOF
walk legion-envoy-v60.0.0 legion-envoy-v59.0.0 'legion-envoy-v66.0.0#x' legion-envoy-v57.0.0
expect 'malformed tag the walk reaches: fails, printing nothing' "$status $out" '1 '
expect 'malformed tag the walk reaches: names it' "$(cat "$work/stderr")" 'newest-public-release: malformed release tag: legion-envoy-v66.0.0#x'
expect 'malformed tag the walk reaches: no request names it or a tag after it' "$(cat "$GH_CALLS")" \
  'graphql legion-envoy-v60.0.0 legion-envoy-v59.0.0'$'\n''rest legion-envoy-v59.0.0'

releases </dev/null
export GH_REFUSE=forbidden
run envoy_script build-dispatch-build.sh --commit legion-envoy-v60.0.0 --resolve
expect 'explicit build ref: a bare tag resolves' "$status $out" "0 $reserved"
run envoy_script build-released-scalar-client.sh --commit legion-envoy-v60.0.0 --resolve
expect 'explicit scalar ref: a bare tag resolves' "$status $out" "0 $reserved"
run envoy_script build-released-scalar-client.sh --commit "$reserved" --out "$TMPDIR/scalar"
expect 'explicit scalar commit: takes its tag' "$status $(cat "$TMPDIR/scalar/RELEASE" 2>/dev/null)" '0 legion-envoy-v60.0.0'
: >"$GO_CALLS"
run envoy_script proxy-chain-check.sh compat --old-client-ref legion-envoy-v60.0.0
expect 'explicit old client ref: builds that ref' "$(cat "$GO_CALLS")" './cmd/cipher reserved'
run live_stop claude-bridge-live
expect 'live stop without the released plugin check: selects none' "$status $out" '0  token=unset'
expect 'explicit refs: no release is looked up' "$(cat "$GH_CALLS")" ''
exit "$failed"
