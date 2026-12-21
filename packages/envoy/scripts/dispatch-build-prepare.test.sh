#!/usr/bin/env bash
# packages/envoy/scripts/dispatch-build-prepare.test.sh
#
# Exercises the real prepare and build scripts against fixture repositories: CI checkouts whose
# change base LEGION_BASE_SHA is pinned (whole, shallow, or with origin/main elsewhere), shallow
# checkouts, complete checkouts without refs, and complete checkouts with stale main or tags.
# Each checkout gets its own copy of the scripts and pins, and every remote is local.
# The checks cover exact changed-ref fetches, the previous-release selection, a current checkout
# needing no object fetch, a HEAD older than the floor, a shallow checkout whose floor is present,
# unpushed HEAD, a retried fetch, inaccessible origin, partial remote-query output, a local-only
# tag, an incomplete successful fetch, token-free errors and lock serialization.
# The release-one builds' rows cover their pins: one of main's history taken, an interim one
# refused unless DISPATCH_RELEASE_ONE_INTERIM admits it, and a pin line not written refused; a
# cache entry copied only for its own kind; and the CI cache of every build the script takes,
# read from the workflows and the restore action this target holds.
#
# A remote ref query is required even for a current checkout. The fixture's `file://` origin
# supplies that snapshot; an unreachable origin must fail rather than use potentially stale refs.
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
readonly here
# mktemp on a line of its own, so that set -e ends the script if it fails.
work="$(mktemp -d)"
work="$(cd "$work" && pwd -P)"
readonly work
trap 'rm -rf "$work"' EXIT

# The fixture's git and the scripts' read no repository and no configuration of the machine's.
unset "${!GIT_@}" TWO_BUILDS_PREVIOUS DISPATCH_BUILD_CACHE LEGION_BASE_SHA DISPATCH_RELEASE_BASE DISPATCH_RELEASE_ONE_INTERIM
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1
export GIT_AUTHOR_NAME=fixture GIT_AUTHOR_EMAIL=fixture@example.com
export GIT_COMMITTER_NAME=fixture GIT_COMMITTER_EMAIL=fixture@example.com

readonly tags_refspec='+refs/tags/legion-envoy-v*:refs/tags/legion-envoy-v*'

fail() {
  printf 'FAIL: %s\n' "$1" >&2
  if [[ -n "${2:-}" && -f "$work/$2.err" ]]; then
    sed 's/^/  stderr: /' "$work/$2.err" >&2
  fi
  exit 1
}

# --- The fixture origin: a commit, the floor release, two later releases, and main past them. ---
readonly origin="$work/origin"
git init -q -b main "$origin"
# GitHub serves a blob-less fetch and a fetch of a commit by its sha; a file:// origin does so only
# with these settings.
git -C "$origin" config uploadpack.allowFilter true
git -C "$origin" config uploadpack.allowReachableSHA1InWant true
commit() {
  printf '%s\n' "$1" >>"$origin/history.txt"
  git -C "$origin" add history.txt
  git -C "$origin" commit -q -m "$1"
  git -C "$origin" rev-parse HEAD
}
# The directories release 1's listener and daemon builds run go build in, so a build from the
# archive of any fixture commit finds them.
mkdir -p "$origin/packages/envoy/cmd/listener" "$origin/packages/daemon/cmd/legion"
printf 'package main\n' >"$origin/packages/envoy/cmd/listener/main.go"
printf 'package main\n' >"$origin/packages/daemon/cmd/legion/main.go"
git -C "$origin" add packages
before=$(commit before)
floor=$(commit floor)
git -C "$origin" tag legion-envoy-v30.11.0
first_rollout=$(commit first-rollout)
git -C "$origin" tag legion-envoy-v30.12.0
commit between >/dev/null
newest=$(commit newest)
git -C "$origin" tag legion-envoy-v30.13.0
tip=$(commit tip)
readonly before floor first_rollout newest tip

# place_scripts <clone>: the scripts under test and the fixture's pins, at the clone's
# packages/envoy/scripts/, untracked, as a checkout holds them.
place_scripts() {
  local scripts="$1/packages/envoy/scripts"
  mkdir -p "$scripts"
  cp "$here/dispatch-build-prepare.sh" "$here/build-dispatch-build.sh" "$here/build-release-one-binary.sh" "$scripts/"
  cat >"$scripts/dispatch-build-pins.txt" <<EOF
FIRST_ROLLOUT_COMMIT=$first_rollout
FIRST_ROLLOUT_TAG=legion-envoy-v30.12.0
BASE_COMMIT=$floor
RETRY_ROLLBACK_COMMIT=$floor
RANK_FIRST_COMMIT=$floor
EOF
}

# agent_clone <name>: an agent's shallow clone, main two commits deep, each release tag one deep.
agent_clone() {
  local clone="$work/$1"
  git clone -q --depth 2 --no-tags "file://$origin" "$clone"
  git -C "$clone" fetch -q --depth 1 --no-tags origin "$tags_refspec"
  place_scripts "$clone"
  [[ "$(git -C "$clone" rev-parse --is-shallow-repository)" == true ]] ||
    fail "the fixture clone $1 is not shallow, so its cases prove nothing"
  # The control the cases rest on: git itself reads the cut as no ancestry, here.
  ! git -C "$clone" merge-base --is-ancestor "$floor" "$newest" ||
    fail "git reads the floor release as an ancestor of the newest release in the shallow clone $1, so its cases prove nothing"
}

# by_sha_checkout <name> <depth argument>...: a checkout made as legion-remote-test.sh makes its
# pod's, by a fetch of HEAD's sha alone, detached at it: no tags and no origin/main. With --depth 1
# it is the ordinary mode's; with --filter=blob:none and no depth, the pull-request mode's.
by_sha_checkout() {
  local clone="$work/$1"
  shift
  git init -q "$clone"
  git -C "$clone" remote add origin "file://$origin"
  git -C "$clone" fetch -q "$@" origin "$tip"
  git -C "$clone" -c advice.detachedHead=false checkout -q --detach FETCH_HEAD
  place_scripts "$clone"
  ! git -C "$clone" rev-parse --verify --quiet refs/remotes/origin/main >/dev/null &&
    [[ -z "$(git -C "$clone" tag --list)" ]] ||
    fail "the fixture checkout $1 holds origin/main or a tag, so its cases prove nothing"
}

# holds_refs <clone>: a non-CI checkout holds the private main ref, release tags, and a whole history.
holds_refs() {
  git -C "$work/$1" rev-parse --verify --quiet refs/dispatch-build/main >/dev/null &&
    git -C "$work/$1" rev-parse --verify --quiet 'refs/tags/legion-envoy-v30.11.0^{commit}' >/dev/null &&
    git -C "$work/$1" rev-parse --verify --quiet 'refs/tags/legion-envoy-v30.12.0^{commit}' >/dev/null &&
    [[ "$(git -C "$work/$1" rev-parse --is-shallow-repository)" == false ]]
}

# resolve <name> <clone> <build>: run the clone's dispatch-build-prepare.sh resolve <build>; sets
# status, and leaves standard output and error in $work/<name>.out and .err.
resolve() {
  status=0
  "$work/$2/packages/envoy/scripts/dispatch-build-prepare.sh" resolve "$3" \
    >"$work/$1.out" 2>"$work/$1.err" || status=$?
}

# resolved <name> <sha>: the run exited 0 and printed exactly <sha>.
resolved() {
  [[ "$status" -eq 0 && "$(<"$work/$1.out")" == "$2" ]]
}

# want <build>: the commit a whole clone resolves the build to.
want() {
  case "$1" in
  previous) printf '%s\n' "$newest" ;;
  first-rollout) printf '%s\n' "$first_rollout" ;;
  esac
}

# refused <name> <text>: the run exited nonzero, printed no sha, and its final error is the
# prepare script's refusal, not an earlier progress note with similar words.
refused() {
  local last
  last=$(tail -n 1 "$work/$1.err")
  [[ "$status" -ne 0 && ! -s "$work/$1.out" && "$last" == "dispatch-build-prepare: "* && "$last" == *"$2"* ]]
}

# whole_clone <name> <with tags: yes|no> <with main refs: yes|no>: a whole clone of main. yes keeps
# origin/main and adds refs/dispatch-build/main at origin's tip; no deletes origin/main and adds no
# private main ref.
whole_clone() {
  local clone="$work/$1"
  git clone -q --no-tags "file://$origin" "$clone"
  [[ "$2" == no ]] || git -C "$clone" fetch -q --no-tags origin "$tags_refspec"
  [[ "$3" == no ]] || git -C "$clone" update-ref refs/dispatch-build/main "$tip"
  [[ "$3" == yes ]] || git -C "$clone" update-ref -d refs/remotes/origin/main
  place_scripts "$clone"
}

# CI pins origin/main to its comparison base. Updating a missing release tag must not move that
# ref or choose the newer release that appears on the remote main.
whole_clone ci-base yes yes
git -C "$work/ci-base" update-ref refs/remotes/origin/main "$first_rollout"
git -C "$work/ci-base" update-ref -d refs/dispatch-build/main
git -C "$work/ci-base" update-ref -d refs/tags/legion-envoy-v30.12.0
LEGION_BASE_SHA="$first_rollout" resolve ci-base ci-base previous
resolved ci-base "$first_rollout" || fail "CI's pinned base did not select its own previous release" ci-base
[[ "$(git -C "$work/ci-base" rev-parse refs/remotes/origin/main)" == "$first_rollout" ]] ||
  fail "the prepare step changed CI's pinned origin/main" ci-base
! git -C "$work/ci-base" rev-parse --verify --quiet refs/dispatch-build/main >/dev/null ||
  fail "the prepare step fetched main despite the CI base" ci-base
grep -Fq -- '+refs/tags/legion-envoy-v30.12.0:refs/tags/legion-envoy-v30.12.0' "$work/ci-base.err" ||
  fail "the CI run did not fetch its missing tag" ci-base
! grep -Fq -- ':refs/dispatch-build/main' "$work/ci-base.err" ||
  fail "the CI run fetched main" ci-base
printf 'PASS: CI uses its pinned base, fetches a missing tag and leaves origin/main unchanged\n'

# The selector takes LEGION_BASE_SHA itself, not merely the tracking ref that CI normally pins
# to that same value. Deliberately make the two disagree to prove which base it reads.
whole_clone ci-base-disagrees yes yes
git -C "$work/ci-base-disagrees" update-ref refs/remotes/origin/main "$floor"
LEGION_BASE_SHA="$first_rollout" resolve ci-base-disagrees ci-base-disagrees previous
resolved ci-base-disagrees "$first_rollout" ||
  fail "release selection read origin/main instead of LEGION_BASE_SHA" ci-base-disagrees
[[ "$(git -C "$work/ci-base-disagrees" rev-parse refs/remotes/origin/main)" == "$floor" ]] ||
  fail "the prepare step changed the independently pinned origin/main" ci-base-disagrees
printf 'PASS: LEGION_BASE_SHA, not origin/main, selects the CI release base\n'

# A pinned commit below a shallow cut cannot be validated until the tag-only unshallow fetch.
agent_clone ci-shallow
ci_shallow_main=$(git -C "$work/ci-shallow" rev-parse refs/remotes/origin/main)
! git -C "$work/ci-shallow" merge-base --is-ancestor "$first_rollout" HEAD ||
  fail "the pinned commit is visible above the shallow cut; this control is not valid"
LEGION_BASE_SHA="$first_rollout" resolve ci-shallow ci-shallow previous
resolved ci-shallow "$first_rollout" ||
  fail "a pinned base below the shallow cut did not resolve after unshallowing" ci-shallow
[[ "$(git -C "$work/ci-shallow" rev-parse --is-shallow-repository)" == false ]] ||
  fail "the tag-only unshallow left the checkout shallow" ci-shallow
[[ "$(git -C "$work/ci-shallow" rev-parse refs/remotes/origin/main)" == "$ci_shallow_main" ]] ||
  fail "the tag-only unshallow changed origin/main" ci-shallow
! grep -Fq -- ':refs/dispatch-build/main' "$work/ci-shallow.err" ||
  fail "the pinned shallow case fetched main" ci-shallow
printf 'PASS: a pinned base below the shallow cut resolves after a tag-only unshallow\n'

# A complete checkout can still have an out-of-date tracking ref or tag set. Each case starts
# with a real discrepancy against origin and checks both the selected release and the repaired ref.
whole_clone stale-main yes yes
git -C "$work/stale-main" update-ref refs/remotes/origin/main "$floor"
git -C "$work/stale-main" update-ref refs/dispatch-build/main "$floor"
[[ "$(git -C "$work/stale-main" rev-parse refs/dispatch-build/main)" != "$tip" ]] ||
  fail "the stale-main fixture's private main ref is not stale"
resolve stale-main stale-main previous
resolved stale-main "$newest" || fail "a stale private main ref did not resolve the newest release" stale-main
[[ "$(git -C "$work/stale-main" rev-parse refs/remotes/origin/main)" == "$floor" ]] ||
  fail "resolve changed origin/main" stale-main
[[ "$(git -C "$work/stale-main" rev-parse refs/dispatch-build/main)" == "$tip" ]] ||
  fail "resolve left its private main ref stale" stale-main
grep -Fq -- "+$tip:refs/dispatch-build/main" "$work/stale-main.err" ||
  fail "the stale-main fetch did not name its private main ref" stale-main
! grep -Fq -- '+refs/tags/' "$work/stale-main.err" ||
  fail "the stale-main fetch also fetched unchanged tags" stale-main
[[ -z "$(git -C "$work/stale-main" config --get remote.origin.promisor || true)" ]] ||
  fail "resolve made the whole clone a partial clone of origin" stale-main
printf 'PASS: a stale private main ref is refreshed without changing origin/main\n'

# A second process can update the private ref after the lock is released. The build must resolve
# the commit that was checked under the lock, rather than reread the mutable ref by name.
whole_clone snapshot yes yes
mv "$work/snapshot/packages/envoy/scripts/build-dispatch-build.sh" "$work/snapshot/packages/envoy/scripts/build-real.sh"
cat >"$work/snapshot/packages/envoy/scripts/build-dispatch-build.sh" <<EOF
#!/usr/bin/env bash
git -C "$work/snapshot" update-ref refs/dispatch-build/main "$floor"
exec bash "$work/snapshot/packages/envoy/scripts/build-real.sh" "\$@"
EOF
chmod +x "$work/snapshot/packages/envoy/scripts/build-dispatch-build.sh"
resolve snapshot snapshot previous
resolved snapshot "$newest" || fail "the private ref moved after the lock and changed the selected release" snapshot
printf 'PASS: release selection keeps the checked main snapshot when the private ref moves\n'

whole_clone stale-tags yes yes
git -C "$work/stale-tags" update-ref -d refs/tags/legion-envoy-v30.13.0
! git -C "$work/stale-tags" rev-parse --verify --quiet refs/tags/legion-envoy-v30.13.0 >/dev/null ||
  fail "the stale-tags fixture still has the newest tag"
resolve stale-tags stale-tags previous
resolved stale-tags "$newest" || fail "a missing newest release tag did not resolve the newest release" stale-tags
[[ "$(git -C "$work/stale-tags" rev-parse refs/tags/legion-envoy-v30.13.0)" == "$newest" ]] ||
  fail "resolve did not restore the newest release tag" stale-tags
grep -Fq -- '+refs/tags/legion-envoy-v30.13.0:refs/tags/legion-envoy-v30.13.0' "$work/stale-tags.err" ||
  fail "the stale-tags fetch did not name the missing tag" stale-tags
! grep -Fq -- ':refs/dispatch-build/main' "$work/stale-tags.err" ||
  fail "the stale-tags fetch also fetched unchanged main" stale-tags
printf 'PASS: a missing newest release tag is refreshed before choosing the previous release\n'

# A current whole checkout resolves without fetching. It still checks origin's refs for freshness.
whole_clone whole yes yes
for build in previous first-rollout; do
  resolve "whole-$build" whole "$build"
  resolved "whole-$build" "$(want "$build")" || fail "a whole clone did not resolve $build to $(want "$build")" "whole-$build"
  ! grep -q '^dispatch-build-prepare: fetched in ' "$work/whole-$build.err" ||
    fail "a current whole clone fetched objects" "whole-$build"
done
printf 'PASS: a current whole clone resolves without fetching objects\n'

# --- A whole clone whose HEAD is older than the floor: build-dispatch-build.sh's own answer. ---
whole_clone old yes yes
git -C "$work/old" -c advice.detachedHead=false checkout -q --detach "$before"
resolve old-first-rollout old first-rollout
{ [[ "$status" -ne 0 && ! -s "$work/old-first-rollout.out" ]] &&
  grep -q '^build-dispatch-build: legion-envoy-v30.12.0 .* is not an ancestor of HEAD' "$work/old-first-rollout.err"; } ||
  fail "resolve first-rollout at a HEAD older than the floor does not give build-dispatch-build.sh's own refusal" old-first-rollout
! grep -q '^dispatch-build-prepare: ' "$work/old-first-rollout.err" ||
  fail "resolve first-rollout at a HEAD older than the floor, in a whole clone, tried to fetch" old-first-rollout
# prepare reads resolve's answer through a command substitution: a refusal there ends prepare, with
# no second refusal after it.
status=0
"$work/old/packages/envoy/scripts/dispatch-build-prepare.sh" prepare first-rollout "$work/old-out" \
  >"$work/old-prepare.out" 2>"$work/old-prepare.err" || status=$?
{ [[ "$status" -ne 0 ]] &&
  grep -q '^build-dispatch-build: legion-envoy-v30.12.0 .* is not an ancestor of HEAD' "$work/old-prepare.err"; } ||
  fail "prepare first-rollout at a HEAD older than the floor does not end at build-dispatch-build.sh's refusal" old-prepare
! grep -qF 'names commit' "$work/old-prepare.err" ||
  fail "prepare first-rollout printed a second, false refusal after build-dispatch-build.sh's" old-prepare
printf 'PASS: a whole clone whose HEAD is older than the floor gets build-dispatch-build.sh'"'"'s own refusal from resolve and prepare, with no fetch and no second refusal\n'

# --- A shallow clone whose cut is below the floor, holding every ref: made whole too. ---
# Its history down to the floor is above the cut, but cybermonklabs/legion#10787's
# build-dispatch-build.sh refuses every shallow clone, so the history beneath the cut is a gap.
# The tags are fetched with no depth: a fetch at depth 1 of a tag whose commit the clone holds
# would move the cut up to that commit.
git clone -q --depth 5 --no-tags "file://$origin" "$work/deep"
git -C "$work/deep" fetch -q --no-tags origin "$tags_refspec"
place_scripts "$work/deep"
{ [[ "$(git -C "$work/deep" rev-parse --is-shallow-repository)" == true ]] &&
  git -C "$work/deep" merge-base --is-ancestor "$floor" "$newest"; } ||
  fail "the fixture clone deep is not shallow with the floor above its cut, so its case proves nothing"
resolve deep-previous deep previous
resolved deep-previous "$newest" || fail "a shallow clone with every ref did not resolve previous to $newest" deep-previous
holds_refs deep || fail "a shallow clone with every ref above its cut was left shallow" deep-previous
printf 'PASS: a shallow clone whose cut is below the floor and that holds every ref resolves previous and is made whole\n'

# --- Each shape that lacks part of the history: each build resolves as in the whole clone. ---
for shape in agent pod pull-request no-origin-main no-tags; do
  for build in previous first-rollout; do
    name="$shape-$build"
    case "$shape" in
    agent) agent_clone "$name" ;;
    pod) by_sha_checkout "$name" --depth 1 ;;
    pull-request) by_sha_checkout "$name" --filter=blob:none ;;
    no-origin-main) whole_clone "$name" yes no ;;
    no-tags) whole_clone "$name" no yes ;;
    esac
    resolve "$name" "$name" "$build"
    resolved "$name" "$(want "$build")" ||
      fail "resolve $build in the $shape shape exited $status, not 0 with $(want "$build")" "$name"
    holds_refs "$name" || fail "resolve $build in the $shape shape left the checkout without a ref, or shallow" "$name"
  done
  printf 'PASS: resolve previous and first-rollout in the %s shape print what a whole clone resolves, and leave the private main ref, the tags and a whole history\n' "$shape"
done

# --- An unpushed commit on HEAD, which origin lacks: the fetch leaves HEAD out. ---
agent_clone unpushed
git -C "$work/unpushed" commit -q --allow-empty -m unpushed
resolve unpushed-previous unpushed previous
resolved unpushed-previous "$newest" ||
  fail "resolve previous with an unpushed commit on HEAD exited $status, not 0 with $newest" unpushed-previous
printf 'PASS: with an unpushed commit on HEAD, a shallow clone resolves previous\n'

# --- A fetch whose first attempt fails: the second attempt fetches the refs. ---
# A git first on PATH fails the first fetch it is asked for and runs the real git for every other
# call, so the first attempt fails and the next one is a real fetch.
agent_clone retry
mkdir "$work/retry-bin"
cat >"$work/retry-bin/git" <<EOF
#!/usr/bin/env bash
for word in "\$@"; do
  if [[ "\$word" == fetch ]]; then
    if [[ ! -e "$work/retry-bin/failed" ]]; then
      : >"$work/retry-bin/failed"
      echo "stand-in git: this first fetch fails" >&2
      exit 1
    fi
    break
  fi
done
exec "$(command -v git)" "\$@"
EOF
chmod +x "$work/retry-bin/git"
status=0
PATH="$work/retry-bin:$PATH" "$work/retry/packages/envoy/scripts/dispatch-build-prepare.sh" resolve previous \
  >"$work/retry.out" 2>"$work/retry.err" || status=$?
resolved retry "$newest" || fail "resolve previous whose first fetch failed exited $status, not 0 with $newest" retry
{ grep -q '^dispatch-build-prepare: attempt 1 of 3 failed' "$work/retry.err" &&
  grep -q '^dispatch-build-prepare: fetched in [0-9]* s, attempt 2: ' "$work/retry.err"; } ||
  fail "resolve previous whose first fetch failed does not say attempt 1 failed and attempt 2 fetched" retry
holds_refs retry || fail "resolve previous whose first fetch failed left the checkout without a ref, or shallow" retry
printf 'PASS: a fetch whose first attempt fails is tried again, and the second attempt fetches the refs\n'

# --- A shallow clone whose origin is unreachable: dispatch-build-prepare's refusal, by name. ---
agent_clone offline
git -C "$work/offline" remote set-url origin "file://$work/no-origin"
resolve offline offline previous
refused offline "could not read main and release tags from origin" ||
  fail "resolve previous with no origin did not refuse the failed ref query" offline
printf 'PASS: a shallow clone whose origin is unreachable refuses the failed ref query\n'

# --- An origin that serves main and no release tag: the tag still missing is refused by name. ---
# origin's URL carries a token, which the refusal must not print; git reaches the tagless origin
# through url.<base>.insteadOf, so the configured URL is the one with the token.
git clone -q --bare --no-tags "file://$origin" "$work/tagless.git"
git -C "$work/tagless.git" config uploadpack.allowFilter true
by_sha_checkout tagless --filter=blob:none
readonly token_url=https://x-access-token:SECRET-TOKEN@example.invalid/legion.git
git -C "$work/tagless" remote set-url origin "$token_url"
git -C "$work/tagless" config "url.file://$work/tagless.git.insteadOf" "$token_url"
resolve tagless tagless previous
refused tagless "origin did not advertise any legion-envoy-v* release tags" ||
  fail "resolve previous with an origin that serves no release tag did not refuse by name" tagless
! grep -qF SECRET-TOKEN "$work/tagless.err" || fail "resolve previous printed the token in origin's URL" tagless
printf 'PASS: an origin without release tags is refused without exposing its token\n'

# A local-only release tag could win the version sort. Do not delete it or select from it.
whole_clone local-only yes yes
git -C "$work/local-only" tag legion-envoy-v99.0.0 "$tip"
resolve local-only local-only previous
refused local-only "local release tag refs/tags/legion-envoy-v99.0.0 is not advertised by origin" ||
  fail "a local-only release tag did not cause a refusal" local-only
[[ "$(git -C "$work/local-only" rev-parse refs/tags/legion-envoy-v99.0.0)" == "$tip" ]] ||
  fail "the local-only tag was changed" local-only
printf 'PASS: a local-only release tag is refused without being deleted\n'

# A failed ref query can emit partial output. It must not be accepted as a complete snapshot.
whole_clone partial yes yes
mkdir "$work/partial-bin"
cat >"$work/partial-bin/git" <<EOF
#!/usr/bin/env bash
for word in "\$@"; do
  if [[ "\$word" == ls-remote ]]; then
    printf '%s\\t%s\\n' "$tip" refs/heads/main
    printf '%s\n' 'fatal: SECRET-TOKEN' >&2
    exit 1
  fi
done
exec "$(command -v git)" "\$@"
EOF
chmod +x "$work/partial-bin/git"
status=0
PATH="$work/partial-bin:$PATH" "$work/partial/packages/envoy/scripts/dispatch-build-prepare.sh" resolve previous \
  >"$work/partial.out" 2>"$work/partial.err" || status=$?
refused partial "could not read main and release tags from origin" ||
  fail "a failed ref query's partial output was accepted" partial
! grep -qF SECRET-TOKEN "$work/partial.err" ||
  fail "a failed remote query exposed credentials from Git's error" partial
printf 'PASS: a ref query that fails after partial output is refused\n'

# Git's error may contain both a useful reason and an origin credential. Report the former only.
whole_clone dns yes yes
mkdir "$work/dns-bin"
cat >"$work/dns-bin/git" <<EOF
#!/usr/bin/env bash
for word in "\$@"; do
  if [[ "\$word" == ls-remote ]]; then
    echo "fatal: unable to access 'https://token:SECRET-TOKEN@example.invalid/': Could not resolve host: example.invalid" >&2
    exit 1
  fi
done
exec "$(command -v git)" "\$@"
EOF
chmod +x "$work/dns-bin/git"
status=0
PATH="$work/dns-bin:$PATH" "$work/dns/packages/envoy/scripts/dispatch-build-prepare.sh" resolve previous \
  >"$work/dns.out" 2>"$work/dns.err" || status=$?
refused dns "DNS lookup failed" || fail "a failed DNS lookup did not report its reason" dns
! grep -qF SECRET-TOKEN "$work/dns.err" || fail "a failed DNS lookup exposed its credential" dns
printf 'PASS: a failed DNS lookup reports its reason without exposing credentials\n'

# Git's authentication and lock failures are refused with their reason.
for diag_case in auth lock; do
  whole_clone "diag-$diag_case" yes yes
  mkdir "$work/diag-$diag_case-bin"
  case "$diag_case" in
  auth) err_line='git@github.com: Permission denied (publickey).' ;;
  lock) err_line="fatal: Unable to create '/work/src/.git/shallow.lock': File exists." ;;
  esac
  cat >"$work/diag-$diag_case-bin/git" <<DIAGEOF
#!/usr/bin/env bash
for word in "\$@"; do
  if [[ "\$word" == ls-remote ]]; then
    echo "$err_line" >&2
    exit 128
  fi
done
exec "$(command -v git)" "\$@"
DIAGEOF
  chmod +x "$work/diag-$diag_case-bin/git"
  status=0
  PATH="$work/diag-$diag_case-bin:$PATH" "$work/diag-$diag_case/packages/envoy/scripts/dispatch-build-prepare.sh" resolve previous \
    >"$work/diag-$diag_case.out" 2>"$work/diag-$diag_case.err" || status=$?
  case "$diag_case" in
  auth) refused "diag-$diag_case" "authentication or access was refused" ||
    fail "an authentication error was not classified" "diag-$diag_case" ;;
  lock) refused "diag-$diag_case" "Git reported a lock conflict" ||
    fail "a lock error was not classified" "diag-$diag_case" ;;
  esac
done
printf 'PASS: authentication and lock errors are classified by their diagnostic\n'

# A fetch that exits successfully can still leave a ref different from the advertised snapshot.
by_sha_checkout incomplete --filter=blob:none
mkdir "$work/incomplete-bin"
cat >"$work/incomplete-bin/git" <<EOF
#!/usr/bin/env bash
for word in "\$@"; do
  if [[ "\$word" == fetch ]]; then
    "$(command -v git)" "\$@" || exit \$?
    exec "$(command -v git)" -C "$work/incomplete" update-ref refs/dispatch-build/main "$floor"
  fi
done
exec "$(command -v git)" "\$@"
EOF
chmod +x "$work/incomplete-bin/git"
status=0
PATH="$work/incomplete-bin:$PATH" "$work/incomplete/packages/envoy/scripts/dispatch-build-prepare.sh" resolve previous \
  >"$work/incomplete.out" 2>"$work/incomplete.err" || status=$?
refused incomplete "the checkout still lacks the origin refs or complete history after the fetch" ||
  fail "a successful fetch that left a stale ref was not refused" incomplete
printf 'PASS: a successful fetch that leaves a stale ref is refused after the recheck\n'

# --- A resolve that starts while another holds the history lock waits for it. ---
# This test holds the lock as a first resolve would, and starts a resolve with a flock first on
# its PATH that marks the call before running the real flock. Once marked, the resolver cannot
# query origin until the test fetches the refs itself and releases the lock. It must then read
# origin's snapshot, find the checkout current and fetch nothing. A resolver that takes no lock
# never makes the mark, so the test refuses it without relying on a race or a lock table.
# Descriptor 8 is closed in the resolver so it cannot retain the test's lock.
agent_clone locked
lock="$(git -C "$work/locked" rev-parse --path-format=absolute --git-common-dir)/dispatch-build-history.lock"
mkdir "$work/flock-bin"
printf '#!/bin/sh\n: >"%s"\nexec "%s" "$@"\n' "$work/flock-called" "$(command -v flock)" >"$work/flock-bin/flock"
chmod +x "$work/flock-bin/flock"
exec 8>"$lock"
flock 8
PATH="$work/flock-bin:$PATH" "$work/locked/packages/envoy/scripts/dispatch-build-prepare.sh" resolve previous \
  >"$work/locked-waiter.out" 2>"$work/locked-waiter.err" 8>&- &
waiter=$!
# A bound against a hang, counted in polls of 50 ms (60 s at most). The PASS line prints the polls
# the mark took; PR #10958 gives the measured runs that set the bound.
marked=
polls=0
while ((polls < 1200)); do
  if [[ -e "$work/flock-called" ]]; then
    marked=1
    break
  fi
  kill -0 "$waiter" 2>/dev/null || break
  sleep 0.05
  polls=$((polls + 1))
done
if [[ -z "$marked" ]]; then
  exec 8>&-
  wait "$waiter" || true
  fail "a resolve that lacks refs did not wait for the history lock" locked-waiter
fi
git -C "$work/locked" fetch -q --no-tags --unshallow "file://$origin" \
  '+refs/heads/main:refs/dispatch-build/main' "$tags_refspec" 8>&-
exec 8>&-
status=0
wait "$waiter" || status=$?
[[ "$status" -eq 0 && "$(<"$work/locked-waiter.out")" == "$newest" ]] ||
  fail "a resolve that started while another held the history lock exited $status, not 0 with $newest" locked-waiter
! grep -qE '^dispatch-build-prepare: (attempt [0-9]|fetched in )' "$work/locked-waiter.err" ||
  fail "a resolve that waited for the history lock fetched, though the refs were there once it held the lock" locked-waiter
printf 'PASS: a resolve that starts while another holds the history lock waits, then finds the refs and fetches nothing (it reached the lock after %d polls of 50 ms)\n' "$polls"

# Origin's main can move between the ref read and the fetch, as a merge lands on a busy
# repository. The fetch must store the commit the read saw, not refuse the run.
whole_clone main-moves yes yes
git -C "$work/main-moves" update-ref refs/dispatch-build/main "$floor"
mkdir "$work/main-moves-bin"
real_git=$(command -v git)
cat >"$work/main-moves-bin/git" <<EOF
#!/usr/bin/env bash
for arg in "\$@"; do
  if [[ "\$arg" == --refmap= ]]; then
    "$real_git" -C "$origin" commit -q --allow-empty -m landed-in-the-window
    break
  fi
done
exec "$real_git" "\$@"
EOF
chmod +x "$work/main-moves-bin/git"
status=0
PATH="$work/main-moves-bin:$PATH" "$work/main-moves/packages/envoy/scripts/dispatch-build-prepare.sh" resolve previous \
  >"$work/main-moves.out" 2>"$work/main-moves.err" || status=$?
git -C "$origin" reset -q --hard "$tip"
resolved main-moves "$newest" || fail "a push to origin's main during the fetch refused the run" main-moves
[[ "$(git -C "$work/main-moves" rev-parse refs/dispatch-build/main)" == "$tip" ]] ||
  fail "the fetch stored a main other than the one the ref read saw" main-moves
printf 'PASS: a push to main between the ref read and the fetch stores the main the read saw\n'

# --- Release 1's builds: each pin names a commit of main's history. ---
# release_one_pins <clone> <base commit> <listener commit> [<daemon commit>]: the clone's pins file
# with release 1's lines; with no daemon commit it has no RELEASE_ONE_DAEMON_COMMIT line.
release_one_pins() {
  local pins="$work/$1/packages/envoy/scripts/dispatch-build-pins.txt"
  printf 'RELEASE_ONE_BASE_COMMIT=%s\nRELEASE_ONE_LISTENER_COMMIT=%s\n' "$2" "$3" >>"$pins"
  [[ -z "${4:-}" ]] || printf 'RELEASE_ONE_DAEMON_COMMIT=%s\n' "$4" >>"$pins"
}

whole_clone release-one yes yes
release_one_pins release-one "$newest" "$newest" "$first_rollout"
for build in release-one-base release-one-listener release-one-daemon; do
  want_commit=$newest
  [[ "$build" != release-one-daemon ]] || want_commit=$first_rollout
  resolve "release-one-$build" release-one "$build"
  resolved "release-one-$build" "$want_commit" ||
    fail "resolve $build of a pin in main's history exited $status, not 0 with $want_commit" "release-one-$build"
  LEGION_BASE_SHA="$tip" resolve "release-one-ci-$build" release-one "$build"
  resolved "release-one-ci-$build" "$want_commit" ||
    fail "resolve $build of a pin in the history of LEGION_BASE_SHA exited $status, not 0 with $want_commit" "release-one-ci-$build"
done
printf 'PASS: each release-one build resolves to its pin where the pin is in the history of origin'"'"'s main or of LEGION_BASE_SHA\n'

# A pin of HEAD's history that the release base lacks, as the commit of an open pull request: a
# development run admits it with DISPATCH_RELEASE_ONE_INTERIM, and every other run refuses it.
whole_clone interim yes yes
git -C "$work/interim" commit -q --allow-empty -m interim
interim=$(git -C "$work/interim" rev-parse HEAD)
release_one_pins interim "$interim" "$interim" "$interim"
for build in release-one-base release-one-listener release-one-daemon; do
  for base in main ci; do
    name="interim-$base-$build"
    base_sha=
    [[ "$base" == main ]] || base_sha=$tip
    LEGION_BASE_SHA="$base_sha" resolve "$name" interim "$build"
    refused "$name" "is not in the history of the release base" ||
      fail "resolve $build of an interim pin, release base $base, was not refused" "$name"
    LEGION_BASE_SHA="$base_sha" DISPATCH_RELEASE_ONE_INTERIM=1 resolve "$name-admitted" interim "$build"
    resolved "$name-admitted" "$interim" ||
      fail "resolve $build of an interim pin under DISPATCH_RELEASE_ONE_INTERIM, release base $base, exited $status, not 0 with $interim" "$name-admitted"
  done
done
printf 'PASS: an interim release-one pin is refused against origin'"'"'s main and against LEGION_BASE_SHA, and taken under DISPATCH_RELEASE_ONE_INTERIM\n'

# A pin line not yet written, as the daemon's before its commit is on main, is refused by name.
whole_clone no-daemon yes yes
release_one_pins no-daemon "$newest" "$newest"
resolve no-daemon no-daemon release-one-daemon
refused no-daemon "gives RELEASE_ONE_DAEMON_COMMIT no single value" ||
  fail "resolve release-one-daemon with no RELEASE_ONE_DAEMON_COMMIT line was not refused by name" no-daemon
printf 'PASS: a release-one build whose pin line is not written is refused, naming the pin\n'

# --- A cache entry serves only its own kind: the base and the listener share one pin. ---
whole_clone kind yes yes
release_one_pins kind "$newest" "$newest"
mkdir -p "$work/kind-bin" "$work/kind-cache/dispatch-release-one-base" "$work/kind-cache/dispatch-release-one-listener"
# The go the listener's builder runs: it records where it ran and with what, and writes the binary.
cat >"$work/kind-bin/go" <<'EOF'
#!/usr/bin/env bash
printf '%s %s\n' "$PWD" "$*" >>"$GO_LOG"
out=
while (($# > 0)); do
  [[ "$1" != -o ]] || out=$2
  shift
done
[[ -n "$out" ]] || exit 3
printf '#!/bin/sh\n' >"$out"
chmod +x "$out"
EOF
chmod +x "$work/kind-bin/go"
# The base's entry at the shared pin, as a leg restores it.
printf '%s\n' "$newest" >"$work/kind-cache/dispatch-release-one-base/COMMIT"
printf '#!/bin/sh\n' >"$work/kind-cache/dispatch-release-one-base/envoy-dispatch"
chmod +x "$work/kind-cache/dispatch-release-one-base/envoy-dispatch"
# prepare_kind <name> <build> <cache entries>: prepare <build> into $work/<name>-out with that
# DISPATCH_BUILD_CACHE and the recording go; sets status, and leaves the log in $work/<name>.err.
prepare_kind() {
  status=0
  : >"$work/$1.go"
  PATH="$work/kind-bin:$PATH" GO_LOG="$work/$1.go" DISPATCH_BUILD_CACHE="$3" \
    "$work/kind/packages/envoy/scripts/dispatch-build-prepare.sh" prepare "$2" "$work/$1-out" \
    >"$work/$1.out" 2>"$work/$1.err" || status=$?
}
prepare_kind kind-base-entry release-one-listener "$work/kind-cache/dispatch-release-one-base"
[[ "$status" -eq 0 && -x "$work/kind-base-entry-out/listener" && "$(<"$work/kind-base-entry-out/COMMIT")" == "$newest" ]] ||
  fail "prepare release-one-listener beside the base's entry exited $status without a listener build of $newest" kind-base-entry
! grep -qF 'copied the release-one-listener build' "$work/kind-base-entry.err" ||
  fail "prepare release-one-listener copied the base's cache entry" kind-base-entry
! grep -qF 'holds no complete build' "$work/kind-base-entry.err" ||
  fail "prepare release-one-listener copied the base's cache entry and then refused it" kind-base-entry
go_calls=$(<"$work/kind-base-entry.go")
[[ "$go_calls" != *$'\n'* && "$go_calls" == "$work/kind-base-entry-out/src/packages/envoy build "*" ./cmd/listener" ]] ||
  fail "prepare release-one-listener beside the base's entry did not build ./cmd/listener in packages/envoy once: $go_calls" kind-base-entry
# The listener's own entry at the pin is copied and builds nothing.
printf '%s\n' "$newest" >"$work/kind-cache/dispatch-release-one-listener/COMMIT"
printf '#!/bin/sh\n' >"$work/kind-cache/dispatch-release-one-listener/listener"
chmod +x "$work/kind-cache/dispatch-release-one-listener/listener"
prepare_kind kind-own-entry release-one-listener \
  "$work/kind-cache/dispatch-release-one-base:$work/kind-cache/dispatch-release-one-listener"
[[ "$status" -eq 0 && -x "$work/kind-own-entry-out/listener" ]] ||
  fail "prepare release-one-listener with its own cache entry exited $status without the listener" kind-own-entry
grep -qF "copied the release-one-listener build ($newest) from the cache entry $work/kind-cache/dispatch-release-one-listener" "$work/kind-own-entry.err" ||
  fail "prepare release-one-listener did not copy its own cache entry" kind-own-entry
[[ ! -s "$work/kind-own-entry.go" ]] || fail "prepare release-one-listener built though its own entry was copied" kind-own-entry
printf 'PASS: the base'"'"'s cache entry at the shared pin does not serve the listener, which builds; the listener'"'"'s own entry does\n'

# --- The CI cache of every build this script takes. ---
# The builds known_build takes: those its usage names, each of which resolve accepts as a build
# (past the usage refusal, exit 2, to the history check, which fails outside a checkout).
root=$(cd "$here/../../.." && pwd)
mkdir "$work/known"
cp "$here/dispatch-build-prepare.sh" "$work/known/"
status=0
"$work/known/dispatch-build-prepare.sh" 2>"$work/known.err" || status=$?
listed=$(sed -n 's/^  <build>: //p' "$work/known.err")
listed=${listed//, / }
read -r -a builds <<<"${listed// or / }"
[[ "$status" -eq 2 && ${#builds[@]} -ge 2 ]] || fail "the usage names no builds" known
for build in "${builds[@]}" not-a-build; do
  status=0
  GIT_CEILING_DIRECTORIES="$work" "$work/known/dispatch-build-prepare.sh" resolve "$build" >/dev/null 2>&1 || status=$?
  if [[ "$build" == not-a-build ]]; then
    [[ "$status" -eq 2 ]] || fail "resolve took $build as a build"
  else
    [[ "$status" -ne 2 ]] || fail "the usage names $build, which resolve refuses as no build"
  fi
done
# The two resolve loops, the restore action's and ci-caches.yaml's fill's, run in a tree whose
# dispatch-build-prepare.sh is a stand-in that resolves each build to a commit naming it.
ci_tree="$work/ci-tree"
mkdir -p "$ci_tree/packages/envoy/scripts" "$ci_tree/.github/actions/dispatch-builds-restore" "$work/ci-runner"
cp "$root/.github/actions/dispatch-builds-restore/resolve.sh" "$ci_tree/.github/actions/dispatch-builds-restore/"
printf '#!/usr/bin/env bash\n[ "$1" = resolve ] || exit 9\nprintf "commit-of-%%s\\n" "$2"\n' \
  >"$ci_tree/packages/envoy/scripts/dispatch-build-prepare.sh"
chmod +x "$ci_tree/packages/envoy/scripts/dispatch-build-prepare.sh"
: >"$work/action-output"
: >"$work/action-env"
GITHUB_OUTPUT="$work/action-output" GITHUB_ENV="$work/action-env" RUNNER_TEMP="$work/ci-runner" \
  bash "$ci_tree/.github/actions/dispatch-builds-restore/resolve.sh" >"$work/action-resolve.err" 2>&1 ||
  fail "the restore action's resolve.sh failed" action-resolve
cache_dirs=$(sed -n 's/^DISPATCH_BUILD_CACHE=//p' "$work/action-env")
# The workflow files and the action, read with PyYAML: the fill's resolve step, and each place a
# build must be named.
cat >"$work/ci-cache.py" <<'PY'
import sys

import yaml

mode, ci_path, caches_path, action_path, *builds = sys.argv[1:]


def load(path):
    with open(path, encoding="utf-8") as file:
        return yaml.safe_load(file)


caches = load(caches_path)
fill = caches["jobs"]["dispatch-builds"]
if mode == "fill-resolve":
    print(next(step["run"] for step in fill["steps"] if step.get("id") == "builds"))
    sys.exit(0)


def uses(step, action):
    return str(step.get("uses", "")).split("@")[0].rstrip("/") == action


def paths(step):
    return [line.strip() for line in str((step.get("with") or {}).get("path", "")).splitlines() if line.strip()]


problems = []
action_call = "./.github/actions/dispatch-builds-restore"
if not any(uses(step, action_call) for step in load(ci_path)["jobs"]["test-x86_64"]["steps"]):
    problems.append(f"{ci_path}: test-x86_64 has no step that uses {action_call}")
restores = [step for step in load(action_path)["runs"]["steps"] if uses(step, "actions/cache/restore")]
matrix = caches["jobs"]["dispatch-builds-superseded"]["strategy"]["matrix"]["build"]
for build in builds:
    directory = "${{ runner.temp }}/dispatch-" + build
    if not any(paths(step) == [directory] for step in restores):
        problems.append(f"{action_path}: no restore of the {build} build into {directory}")
    if not any(uses(step, "actions/cache/restore") and paths(step) == [directory]
               and (step.get("with") or {}).get("lookup-only") is True for step in fill["steps"]):
        problems.append(f"{caches_path}: dispatch-builds has no lookup of the {build} build in {directory}")
    if not any(uses(step, "actions/cache/save") and paths(step) == [directory] for step in fill["steps"]):
        problems.append(f"{caches_path}: dispatch-builds saves no {build} build from {directory}")
    if build not in (fill.get("outputs") or {}):
        problems.append(f"{caches_path}: dispatch-builds has no output of the {build} build's key")
    if build not in matrix:
        problems.append(f"{caches_path}: dispatch-builds-superseded's matrix lists no {build}")
print("\n".join(problems))
sys.exit(1 if problems else 0)
PY
ci_files=("$root/.github/workflows/ci.yaml" "$root/.github/workflows/ci-caches.yaml"
  "$root/.github/actions/dispatch-builds-restore/action.yml")
python3 "$work/ci-cache.py" fill-resolve "${ci_files[@]}" >"$work/fill-resolve.sh" ||
  fail "ci-caches.yaml's dispatch-builds job has no resolve step of id builds"
: >"$work/fill-output"
(cd "$ci_tree" && GITHUB_OUTPUT="$work/fill-output" GITHUB_ENV="$work/fill-env" RUNNER_TEMP="$work/ci-runner" \
  bash -eo pipefail "$work/fill-resolve.sh") >"$work/fill-resolve.err" 2>&1 ||
  fail "ci-caches.yaml's dispatch-builds resolve step failed" fill-resolve
for build in "${builds[@]}"; do
  grep -qx "$build=commit-of-$build" "$work/action-output" ||
    fail "the restore action's resolve.sh does not resolve the $build build"
  [[ ":$cache_dirs:" == *":$work/ci-runner/dispatch-$build:"* ]] ||
    fail "the restore action's DISPATCH_BUILD_CACHE ($cache_dirs) does not name the $build build's directory"
  grep -qx "$build=commit-of-$build" "$work/fill-output" ||
    fail "ci-caches.yaml's dispatch-builds resolve step does not resolve the $build build"
done
python3 "$work/ci-cache.py" check "${ci_files[@]}" "${builds[@]}" >"$work/ci-cache.err" 2>&1 ||
  fail "a build the script takes is missing from CI's cache of the builds" ci-cache
printf 'PASS: each build the script takes (%s) is resolved by the restore action and the fill, named in DISPATCH_BUILD_CACHE, restored in test-x86_64, filled and swept\n' "${builds[*]}"
