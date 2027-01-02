#!/usr/bin/env bash
set -euo pipefail

usage() {
  cat >&2 << 'EOF'
usage: release-pairs-fixture-control.sh <repository> <work directory> <previous image>@sha256:<digest> <previous release> <previous commit>

The check of the released-binary runner, release-pairs-bundle.sh, on two fixture images that it
builds from two fixture commits. The good commit is the repository's HEAD. The bad commit is HEAD
with one migration added that renames projects.name, which the previous release reads. Each image
holds the Dispatch server of its commit, built as the published image builds it, at
/usr/local/bin/envoy-dispatch, and the web app of the previous image at /srv/dispatch-web. It is
pushed to a registry on loopback (crane registry serve) as an OCI index with one linux/amd64
manifest, and its digests are written to <work directory>/fixture-images.json when it is built,
apart from the runner.

The runner then takes each role by digest: the previous role is the published <previous image>,
the candidate role is a fixture image. This script holds its own expected case list for each
direction, apart from the case manifest:
- the good image passes forward, starting the migration-overlap case alone;
- the good image passes rollback, starting the older-build restart case alone;
- the bad image fails forward at the older build's read, GET /api/v1/projects, after the case
  started, and not at its start.
Each record must name the digests that the build wrote. Any other result fails the check.

It needs go, crane, skopeo, jq, git and tar on PATH, and DISPATCH_TEST_DATABASE_URL, a PostgreSQL
server the two-build tests can make databases on. The records and the logs of each run go to
<work directory>/records.
EOF
  exit 2
}

(($# == 5)) || usage
repository=$(cd -- "$1" && pwd -P)
work=$2
previous_image=$3
previous_release=$4
previous_commit=$5

overlap_case=TestTheCandidatesStepMigratesBesideThePreviousBuildAndBothServe
restart_case=TestThePreviousBuildServesOverTheDatabaseTheCandidatesStepMigrated
expected_forward=("$overlap_case")
expected_rollback=("$restart_case")
planted=packages/envoy/internal/dispatch/store/migrations/20991231235959_twobuild_unreadable.up.sql
planted_sql='alter table projects rename column name to lane_project_name;'
older_read='GET /api/v1/projects: status 500'
contract_prefix='two-build transition case: '
fixture_release=legion-envoy-v0.0.0
platform=linux/amd64
scripts=$repository/packages/envoy/scripts
driver=$scripts/release-pairs-bundle.sh
generator=$scripts/release-pairs-bundle-manifest.sh
cases=$scripts/release-pairs-bundle-cases.tsv

fail() {
  echo "release-pairs-fixture-control: $*" >&2
  exit 1
}

say() {
  echo "release-pairs-fixture-control: $*"
}

for tool in go crane skopeo jq git tar sha256sum; do
  command -v "$tool" > /dev/null || fail "$tool is not on PATH"
done
[[ -n ${DISPATCH_TEST_DATABASE_URL:-} ]] || fail "DISPATCH_TEST_DATABASE_URL names no PostgreSQL server for the two-build tests"
[[ $previous_image =~ ^[^@]+@sha256:[0-9a-f]{64}$ ]] || fail "give the previous image as <image>@sha256:<64 hex>, not '$previous_image'"
[[ $previous_commit =~ ^[0-9a-f]{40}$ ]] || fail "give the previous commit as 40 lower-case hex characters, not '$previous_commit'"
[[ -z $(git -C "$repository" status --porcelain --untracked-files=no) ]] ||
  fail "$repository has changes, so its HEAD is not the tree this check builds"
git -C "$repository" cat-file -e "$previous_commit^{commit}" 2> /dev/null ||
  fail "$repository holds no commit $previous_commit, the previous release's, whose fixtures the bundle needs"

mkdir -p "$work"
work=$(cd -- "$work" && pwd -P)
[[ -z $(ls -A "$work") ]] || fail "$work is not empty"
mkdir -p "$work/records" "$work/bin" "$work/nogo"

good=$(git -C "$repository" rev-parse HEAD)
blob=$(printf '%s\n' "$planted_sql" | git -C "$repository" hash-object -w --stdin)
GIT_INDEX_FILE=$work/planted.index git -C "$repository" read-tree "$good"
GIT_INDEX_FILE=$work/planted.index git -C "$repository" update-index --add --cacheinfo "100644,$blob,$planted"
tree=$(GIT_INDEX_FILE=$work/planted.index git -C "$repository" write-tree)
date="$(git -C "$repository" show -s --format=%ct "$good") +0000"
bad=$(GIT_AUTHOR_NAME=fixture GIT_AUTHOR_EMAIL=fixture@invalid GIT_AUTHOR_DATE=$date \
  GIT_COMMITTER_NAME=fixture GIT_COMMITTER_EMAIL=fixture@invalid GIT_COMMITTER_DATE=$date \
  git -C "$repository" commit-tree "$tree" -p "$good" -m "fixture: a migration that the previous release cannot read")
say "fixture commits: good $good (HEAD), bad $bad (HEAD with $planted)"

for name in good bad; do
  commit=${!name}
  mkdir -p "$work/source-$name"
  git -C "$repository" archive "$commit" packages/envoy dispatch | tar -x -C "$work/source-$name"
  say "building the server of the $name commit $commit"
  (cd "$work/source-$name/packages/envoy" &&
    CGO_ENABLED=0 GOWORK=off go build -trimpath \
      -ldflags "-X main.buildCommit=$commit -X github.com/sjawhar/envoy/internal/buildversion.commit=$commit" \
      -o "$work/bin/$name-envoy-dispatch" ./cmd/dispatch)
done
say "building the two-build test binary of the good commit $good"
(cd "$work/source-good/packages/envoy" &&
  GOWORK=off go test -c -tags 'testhooks twobuild upkeepbuild' -o "$work/bin/dispatch_twobuild" ./cmd/dispatch)

registry_log=$work/registry.log
crane registry serve --address 127.0.0.1:0 2> "$registry_log" &
registry_pid=$!
trap 'kill "$registry_pid" 2> /dev/null || true' EXIT
for _ in $(seq 1 50); do
  port=$(sed -n 's/.*serving on port \([0-9][0-9]*\).*/\1/p' "$registry_log")
  [[ -z $port ]] || break
  sleep 0.2
done
[[ -n ${port:-} ]] || fail "crane registry serve printed no port: $(< "$registry_log")"
registry=127.0.0.1:$port
printf '[[registry]]\nlocation = "%s"\ninsecure = true\n' "$registry" > "$work/registries.conf"
export CONTAINERS_REGISTRIES_CONF=$work/registries.conf
real_skopeo=$(command -v skopeo)
mkdir "$work/skopeo-bin"
printf '#!/usr/bin/env bash\nexec %q --registries-conf %q "$@"\n' "$real_skopeo" "$CONTAINERS_REGISTRIES_CONF" > "$work/skopeo-bin/skopeo"
chmod +x "$work/skopeo-bin/skopeo"
PATH=$work/skopeo-bin:$PATH
say "registry on $registry"

say "preparing the previous role $previous_image"
bash "$driver" prepare previous "$previous_image" "$platform" "$work/previous"
[[ $(< "$work/previous/COMMIT") == "$previous_commit" ]] ||
  fail "$previous_image is the build of commit $(< "$work/previous/COMMIT"), not $previous_commit"

image=$registry/legion/envoy-fixture
: > "$work/fixture-images.jsonl"
for name in good bad; do
  commit=${!name}
  root=$work/image-$name
  mkdir -p "$root/usr/local/bin" "$root/srv"
  install -m 0755 "$work/bin/$name-envoy-dispatch" "$root/usr/local/bin/envoy-dispatch"
  cp -R "$work/previous/build/srv/dispatch-web" "$root/srv/dispatch-web"
  tar --numeric-owner --owner=0 --group=0 --mtime=@0 --sort=name -C "$root" -cf "$work/$name-layer.tar" usr srv
  crane append --insecure --oci-empty-base -f "$work/$name-layer.tar" -t "$image:$name-single" > /dev/null
  crane mutate --insecure "$image:$name-single" --label "org.opencontainers.image.revision=$commit" \
    --set-platform "$platform" -t "$image:$name-single" > /dev/null
  manifest=$(crane digest --insecure "$image:$name-single")
  crane index append --insecure -m "$image@$manifest" -t "$image:$name" > /dev/null
  index=$(crane digest --insecure "$image:$name")
  jq -cn --arg name "$name" --arg commit "$commit" --arg index "$index" --arg manifest "$manifest" \
    --arg executable "$(sha256sum "$work/bin/$name-envoy-dispatch" | cut -d' ' -f1)" \
    '{name: $name, commit: $commit, index_digest: $index, manifest_digest: $manifest, executable_sha256: $executable}' \
    >> "$work/fixture-images.jsonl"
done
jq -s . "$work/fixture-images.jsonl" > "$work/fixture-images.json"
say "fixture images, recorded when built: $(jq -c . "$work/fixture-images.json")"

recorded() {
  jq -r --arg name "$1" --arg field "$2" '.[] | select(.name == $name) | .[$field]' "$work/fixture-images.json"
}

for name in good bad; do
  commit=${!name}
  index=$(recorded "$name" index_digest)
  bash "$driver" prepare candidate "$image@$index" "$platform" "$work/candidate-$name"
  [[ $(< "$work/candidate-$name/MANIFEST_DIGEST") == "$(recorded "$name" manifest_digest)" ]] ||
    fail "the runner took the platform manifest $(< "$work/candidate-$name/MANIFEST_DIGEST") of the $name image, and the build recorded $(recorded "$name" manifest_digest)"
  [[ $(< "$work/candidate-$name/EXECUTABLE_SHA256") == "$(recorded "$name" executable_sha256)" ]] ||
    fail "the runner took a server of sha256 $(< "$work/candidate-$name/EXECUTABLE_SHA256") from the $name image, and the build recorded $(recorded "$name" executable_sha256)"
  bundle=$work/bundle-$name
  mkdir -p "$bundle/tests"
  cp "$work/bin/dispatch_twobuild" "$bundle/tests/dispatch_twobuild"
  bash "$driver" fixtures "$repository" "$bundle/fixtures" "$commit" "$previous_commit"
  { cat "$cases"; printf 'compatible\t%s\t%s\n' "$previous_release" "$previous_commit"; } |
    bash "$generator" "$fixture_release" "$commit" "$index" > "$bundle/manifest.json"
done

printf '#!/usr/bin/env bash\necho "go: a run of the released-binary runner builds nothing from source" >&2\nexit 97\n' > "$work/nogo/go"
chmod +x "$work/nogo/go"
driver_digest=sha256:$(sha256sum "$driver" | cut -d' ' -f1)

run() {
  local name=$1 direction=$2 record=$3 bundle
  shift 3
  bundle=$work/bundle-$name
  say "run: the $name image, $direction, expecting $*"
  RELEASE_PAIRS_BUNDLE_ROOT=$bundle RELEASE_PAIRS_PLATFORM=$platform RELEASE_PAIRS_DRIVER_DIGEST=$driver_digest \
    RELEASE_PAIRS_BUNDLE_DIGEST=sha256:$( (cd "$bundle" && find . -type f -print0 | sort -z | xargs -0 sha256sum) | sha256sum | cut -d' ' -f1) \
    PATH="$work/nogo:$PATH" bash "$driver" run transition "$direction" "$work/candidate-$name" "$work/previous" "$record" "$@"
}

check_record() {
  local name=$1 direction=$2 record=$3 conclusion=$4
  shift 4
  [[ -s $record ]] || fail "the $name $direction run wrote no record $record"
  jq -e --arg direction "$direction" --arg conclusion "$conclusion" --arg platform "$platform" \
    --arg candidate "$(recorded "$name" index_digest)" --arg candidate_manifest "$(recorded "$name" manifest_digest)" \
    --arg previous "${previous_image#*@}" --arg previous_manifest "$(< "$work/previous/MANIFEST_DIGEST")" \
    --arg driver "$driver_digest" --argjson expected "$(jq -cn '$ARGS.positional' --args "$@")" '
    .direction == $direction and .conclusion == $conclusion and .platform == $platform and .expected == $expected and
    .case_set.bundle == $expected and ([.cases[].case] == $expected) and
    any(.inputs[]; .role == "candidate" and .index_digest == $candidate and .manifest_digest == $candidate_manifest) and
    any(.inputs[]; .role == "previous" and .index_digest == $previous and .manifest_digest == $previous_manifest) and
    any(.inputs[]; .role == "driver" and .index_digest == $driver) and
    any(.inputs[]; .role == "bundle" and (.index_digest | test("^sha256:[0-9a-f]{64}$")))' "$record" > /dev/null ||
    fail "the $name $direction record does not hold direction $direction, conclusion $conclusion, the cases $* alone and the recorded digests: $(jq -c '{direction, conclusion, expected, bundle: .case_set.bundle, cases: [.cases[] | [.case, .status]], inputs}' "$record")"
}

record=$work/records/good-forward.json
run good forward "$record" "${expected_forward[@]}" || fail "the good image failed forward: $(jq -c .failures "$record" 2> /dev/null)"
check_record good forward "$record" success "${expected_forward[@]}"
grep -qF -- "$contract_prefix$overlap_case" "${record%.json}.logs/$overlap_case.log" ||
  fail "the good forward log of $overlap_case holds no contract line"
say "PASS: the good image passed forward, and the record names only $overlap_case and the recorded digests"

record=$work/records/good-rollback.json
run good rollback "$record" "${expected_rollback[@]}" || fail "the good image failed rollback: $(jq -c .failures "$record" 2> /dev/null)"
check_record good rollback "$record" success "${expected_rollback[@]}"
grep -qF -- "$contract_prefix$restart_case" "${record%.json}.logs/$restart_case.log" ||
  fail "the good rollback log of $restart_case holds no contract line"
[[ ! -e ${record%.json}.logs/$overlap_case.log ]] || fail "the rollback run started $overlap_case, which the manifest lists for forward alone"
say "PASS: the good image passed rollback, and the run started only $restart_case"

record=$work/records/bad-forward.json
if run bad forward "$record" "${expected_forward[@]}"; then
  fail "the bad image passed forward, but its migration renames projects.name, which the previous release reads"
fi
check_record bad forward "$record" failure "${expected_forward[@]}"
log=${record%.json}.logs/$overlap_case.log
jq -e --arg case "$overlap_case" '[.cases[] | select(.case == $case) | .status] == ["failed"]' "$record" > /dev/null ||
  fail "the bad forward run did not fail $overlap_case as a test that ran: $(jq -c '[.cases[] | [.case, .status]]' "$record")"
grep -qF -- "$contract_prefix$overlap_case" "$log" || fail "the bad forward case did not start: its log holds no contract line"
grep -qF -- "$older_read" "$log" || fail "the bad forward case did not fail at the older build's read ($older_read): $(grep -m3 -E -- '--- FAIL|_test.go:[0-9]+:' "$log" || true)"
say "PASS: the bad image failed forward at the older build's read: $(grep -m1 -F -- "$older_read" "$log" | sed 's/^ *//')"
