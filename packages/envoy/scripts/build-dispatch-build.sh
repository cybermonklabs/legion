#!/usr/bin/env bash
# Builds one Dispatch build from a commit of this repository into a directory: the server, its web
# app, its `dispatch` command, and the test data the two-build test (cmd/dispatch/twobuild_*_test.go,
# `go test -tags twobuild`) reads from it. It makes no worktree or branch. The server and the web
# app have two sources. A source build, in checkout mode and in archive mode where no image gives
# them, takes the steps the commit's image build takes (packages/envoy/docker/Dockerfile): the
# contracts' Go codegen, `bun run build:web` (stamped with the commit, DISPATCH_BUILD=<sha>, so one
# commit builds the same web app wherever it runs), and `go build` of ./cmd/dispatch with
# `-X main.buildCommit` (plus `bun install --frozen-lockfile --ignore-scripts` in archive mode).
# The install runs no lifecycle hook; the later commands generate and build their own inputs.
# The script adds `-buildvcs=false`, so a build in the checkout carries no VCS stamp either, as the
# archive copy's and the image's carry none: neither holds a .git. `go build` runs with
# `GOTOOLCHAIN=auto`, so a commit that needs another Go toolchain gets it. In archive mode, where
# Docker can pull the image the release published of the commit, the two are that image's
# published bytes instead, and its web app carries the image build's stamp, not DISPATCH_BUILD
# (the archive mode below). The image does not build the `dispatch` command: from either source,
# the script builds the contracts bundle, then runs the commit's own build-dispatch-cli.sh.
#
#   packages/envoy/scripts/build-dispatch-build.sh --commit <sha|tag> --out <dir> [--checkout]
#   packages/envoy/scripts/build-dispatch-build.sh --commit <sha|tag> --web-only [--repo <git-dir>] --out <dir>
#   packages/envoy/scripts/build-dispatch-build.sh --previous-release --out <dir> [--checkout]
#   packages/envoy/scripts/build-dispatch-build.sh --commit <sha|tag> --resolve [--checkout]
#   packages/envoy/scripts/build-dispatch-build.sh --previous-release --resolve [--checkout]
#
# --web-only builds only the web app (web/) and COMMIT in archive mode, without go, the server
# binary, the CLI bundle, an image lookup, or the server floor-release check. --repo <git-dir>
# requires --web-only and reads --commit from that repository instead of this checkout, bypassing
# the ancestor-of-HEAD check. A shallow scratch repository must fetch the requested commit first.
# --previous-release builds the newest legion-envoy-v* tag that is an ancestor of
# `git merge-base HEAD origin/main`: the release production ran before this branch. --commit HEAD
# builds the current branch. --checkout asks for checkout mode for a full build, which the script
# then takes only when the commit is HEAD and the checkout is clean and installed (the modes
# below); without it, every build runs in a directory of its own, HEAD's too. Only CI's
# dispatch-two-builds-same job passes it: its Go step reuses the compile of a build in its own
# checkout, and nothing else runs in that checkout while it builds. Each other caller with an
# installed checkout runs other work in it while it builds (dispatch-two-builds), or reads
# packages/dispatch/web/dist after it (dispatch-browser.yaml's multiprocess job), which a build in
# the checkout writes, so it builds in a directory of its own. Put <dir> under $TMPDIR. <dir> must
# be absent or empty, or hold a complete build of the same commit in the requested kind of build
# (full or web-only), which the script leaves as it is. A full build can supply --web-only, but
# web-only output cannot supply a full build. For a full build, it prints ORIGIN, or notes when an
# earlier version wrote a complete directory without ORIGIN: remove <dir>, or give an empty one, to
# record its origin.
# --resolve builds nothing: it makes the same full-build refusals, prints the mode note to
# standard error (the one thing --checkout changes then), and prints only the full sha on
# standard output, so a caller can key a cache of <dir> by it before the build
# (CI's dispatch-two-builds job).
#
# Two modes decide where the build runs, chosen after the refusals and reported in one note:
# - Checkout mode runs in the repository checkout itself, with no `git archive` and no second
#   `bun install`. The script takes it only for full builds with --checkout and when all three
#   hold: the resolved commit equals `HEAD`, `git status --porcelain` prints nothing (no staged,
#   unstaged, or untracked non-ignored file), and `node_modules` is a directory at the repository
#   root. An install with --ignore-scripts supplies node_modules; the build runs the contracts'
#   generators and builds explicitly, without relying on postinstall.
#   Building in the checkout avoids a second install and lets a later
#   `go test -tags twobuild ./cmd/dispatch` in the checkout reuse the compiled server packages from
#   Go's build cache: Go keys each compile made without -trimpath on its package's directory, so a
#   compile in the archive copy is not one `go test` in the checkout can reuse, and -trimpath would
#   not help, since it adds itself to each compile's key and `go test` compiles without it.
#   The script never mutates git state; after the build, `git status --porcelain` must still
#   print nothing, or the script fails, names each changed path with its status code, restores
#   nothing itself, and writes no COMMIT. Restore a tracked path with
#   `git checkout HEAD -- <path>`, and remove an untracked one (`??`).
# - Archive mode runs for web-only and in every other case (no --checkout, a commit other than
#   HEAD, a dirty working tree, or no `node_modules`; at HEAD the note names --checkout not given,
#   or else each condition that failed). For full builds, it first takes the server and the web
#   app from the image the release workflow published of the commit,
#   `<image>:<full sha>`, where <image> is what `.github/scripts/repo-paths.sh envoy_image` prints
#   and the Dockerfile put the server at /usr/local/bin/envoy-dispatch and the web app at
#   /srv/dispatch-web. Docker is optional, and no build needs it: on a linux machine with `docker`
#   and `timeout` on PATH, the script pulls the image for linux and `go env GOARCH`, reads the
#   digest its registry gave it (the RepoDigest in <image> that `docker image inspect` lists),
#   creates a container of it that it never starts, copies the two paths out with `docker cp` into
#   <dir>/image, and removes that container by its ID whichever step failed; the pulled image stays
#   in Docker's store. Docker checks each layer against its digest and applies the deletions a
#   later layer makes, which a reading of the layers by hand would have to redo. Each docker step
#   has a bound (the pull 120 s, every other step 60 s). An image whose server's
#   `-X main.buildCommit` names another commit is refused: the script removes what it copied, its
#   note names the refusal, and it builds the two from the archive. CI keys its cache of <dir> on
#   this script's hash (the dispatch-two-builds job), so every pull request that edits the script
#   builds both of that job's earlier builds, and the web build and `go build` are the slowest
#   steps of each, which the release already ran. The image's web app is the one the release
#   served: it carries the image build's stamp (the clock, since that build sets neither
#   DISPATCH_BUILD nor GITHUB_SHA), and it is the same bytes in every run that reads it. Without
#   Docker or `timeout`, on a system other than linux, when the registry holds no image of the
#   commit for this architecture (a commit no release published, such as one a dispatch names), or
#   when a docker step fails or passes its bound, the script builds the two from the archive. One
#   note says where the two came from: the image reference with its digest and platform, or the
#   archive and why. Then the script extracts `git archive` into <dir>/src, runs
#   `bun install --frozen-lockfile --ignore-scripts` there, runs the build steps for the requested
#   parts the image did not give, copies the parts out, and removes <dir>/src and <dir>/image
#   before writing ORIGIN (full builds) and COMMIT, so a cache of <dir> holds the build alone.
#
# A full <dir> then holds:
#   envoy-dispatch                    the server, with -X main.buildCommit=<sha>
#   web/                              the web app (packages/dispatch/web/dist, or the image's
#                                     /srv/dispatch-web), DISPATCH_WEB_DIST
#   dispatch.js                       the `dispatch` command bundle, run as `bun dispatch.js`
#   pmdoc/testdata/corpus/            the commit's document corpus
#   pmdoc/schema/blocks.json          the commit's block manifest (its schema version)
#   text/testdata/                    the commit's reference-form fixtures
#   ORIGIN                            where the server and the web app came from: `source <sha>`,
#                                     or `image <image>@sha256:<digest> linux/<arch>`; dispatch.js
#                                     and the test data come from the commit's tree either way.
#                                     Written before COMMIT, and printed when a run builds <dir>
#                                     and when it reuses it
#   COMMIT                            the full sha, written last for the requested kind of
#                                     build (full or web-only)
#
# Without --repo, builds refuse a commit that is not an ancestor of HEAD. Full builds also refuse
# a commit older than legion-envoy-v30.11.0, the oldest build the two-build harness can boot beside
# this tree. That release carries migration 0117, from which two builds share one database, and migration
# 20261111210103, after which a project must name a default assignee, which an older build does not
# write when it creates one (cmd/dispatch/README.md, "Database migrations"); it serves on a socket
# handed to it (DISPATCH_LISTEN_FD), which the browser suite's harness holds for it; and it knows
# DISPATCH_DEV_SIGNIN_SHARED_KEY, the one cookie key that run gives both of its servers
# (packages/dispatch/e2e/run-server.sh). A row that asserts a newer feature holds only beside a
# previous build that has the feature. The default previous build has it (--previous-release, the
# newest release in main's history), and so does release_publish's dispatch (the release before
# each tag). A dispatch that names an older build can fail such rows on a version gap.
set -euo pipefail

usage() {
  printf 'usage: %s (--commit <sha|tag> | --previous-release) (--out <dir> | --resolve) [--checkout]\n       %s --commit <sha|tag> --web-only [--repo <git-dir>] --out <dir>\n' "$0" "$0" >&2
  exit 2
}

fail() {
  printf 'build-dispatch-build: %s\n' "$*" >&2
  exit 1
}

note() {
  printf 'build-dispatch-build: %s\n' "$*" >&2
}

join_by() {
  local sep=$1
  shift
  local result=$1
  shift
  local item
  for item in "$@"; do
    result+="${sep}${item}"
  done
  printf '%s' "$result"
}

# dirty_paths [limit]: prints the paths `git status --porcelain` lists in the checkout, each with
# its status code, comma-joined, and nothing for a clean checkout. Given a limit, it prints that
# many and counts the rest as "(and N more)".
dirty_paths() {
  local limit=${1:-} status
  status=$(git -C "$root" status --porcelain) || return
  [[ -n "$status" ]] || return 0
  local -a lines
  mapfile -t lines <<<"$status"
  if [[ -n "$limit" ]] && ((${#lines[@]} > limit)); then
    printf '%s (and %d more)' "$(join_by ', ' "${lines[@]:0:limit}")" $((${#lines[@]} - limit))
  else
    join_by ', ' "${lines[@]}"
  fi
}

# check_build_commit <server>: succeeds when the `-X main.buildCommit` the server was linked with,
# which `go version -m` reads from its build information, names $sha. Otherwise it prints the
# commit the server names instead, or that `go version -m` could not read it, and fails.
# image_parts runs it on the server it copies out of the release image, which this script did not
# build.
check_build_commit() {
  local info named='' pattern='-X main\.buildCommit=([^ "]*)'
  info=$(go version -m "$1") || { printf 'go version -m could not read it'; return 1; }
  if [[ "$info" =~ $pattern ]]; then
    named=${BASH_REMATCH[1]}
  fi
  if [[ "$named" != "$sha" ]]; then
    printf 'it names the commit %s in -X main.buildCommit, not %s' "${named:-(none)}" "$sha"
    return 1
  fi
}

# build_server_and_web <tree>: builds the web app of $sha in <tree> as the commit's image build
# makes it, into $out/web, and, for a full build, the server into $out/envoy-dispatch.
build_server_and_web() {
  local tree=$1

  # The web app is stamped with the commit it builds from (`__DISPATCH_BUILD__` in
  # packages/dispatch/web/vite.config.ts, which reads DISPATCH_BUILD before GITHUB_SHA and the
  # clock), so a build of one commit has the same bytes wherever it runs, and no build of an earlier
  # commit carries the stamp of the run that builds it, which this tree's own dashboard carries too.
  (cd -- "$tree/packages/dispatch" && DISPATCH_BUILD="$sha" bun run build:web) || fail "the web build (bun run build:web) of $sha failed."
  [[ -f "$tree/packages/dispatch/web/dist/index.html" ]] || fail "the web build of $sha wrote no web/dist/index.html."
  cp -R -- "$tree/packages/dispatch/web/dist" "$out/web"

  if [[ -z "$web_only" ]]; then
    # -buildvcs=false: no VCS stamp, as the archive copy and the image hold no .git to stamp from.
    (cd -- "$tree/packages/envoy" &&
      GOTOOLCHAIN=auto go build -buildvcs=false -ldflags "-X main.buildCommit=$sha" -o "$out/envoy-dispatch" ./cmd/dispatch) ||
      fail "go build ./cmd/dispatch of $sha failed."
  fi
}

# build_parts <tree> (all | without-server-and-web): builds the parts of $sha in <tree> into $out:
# the contracts' Go codegen and bundle, then the web app and the server unless the release image
# gave them (without-server-and-web), then the `dispatch` command and the test data. Web-only
# requests omit the server and stop before the command and the test data.
build_parts() {
  local tree=$1 parts=$2

  (cd -- "$tree/packages/contracts" && bun run gen:go && bun run build) ||
    fail "the contracts build (gen:go, build) of $sha failed."
  if [[ "$parts" == all ]]; then
    build_server_and_web "$tree"
  fi
  [[ -z "$web_only" ]] || return 0
  local cli_script=$tree/packages/envoy-client/scripts/build-dispatch-cli.sh
  [[ -f "$cli_script" ]] ||
    fail "$sha has no packages/envoy-client/scripts/build-dispatch-cli.sh. This script builds the dispatch command only with that script."
  bash "$cli_script" "$out" || fail "the dispatch command bundle of $sha failed to build."

  local dispatch_dir=$tree/packages/envoy/internal/dispatch
  mkdir -p -- "$out/pmdoc/testdata" "$out/pmdoc/schema" "$out/text"
  cp -R -- "$dispatch_dir/pmdoc/testdata/corpus" "$out/pmdoc/testdata/corpus"
  cp -- "$dispatch_dir/pmdoc/schema/blocks.json" "$out/pmdoc/schema/blocks.json"
  cp -R -- "$dispatch_dir/text/testdata" "$out/text/testdata"
}

# docker_bounded <seconds> <docker argument>...: runs one docker command, stopped after <seconds>
# (and killed 10 s later if it still runs), with its standard error in $out/image/docker.err. It
# prints docker's standard output when docker succeeds. When docker fails it prints why instead, the
# bound or docker's last line of error, and fails.
docker_bounded() {
  local seconds=$1 output status=0
  shift
  output=$(timeout -k 10 "$seconds" docker "$@" 2>"$out/image/docker.err") || status=$?
  if ((status == 0)); then
    printf '%s' "$output"
    return 0
  fi
  if ((status == 124)); then
    printf 'it did not end within %d s' "$seconds"
  else
    local error
    error=$(<"$out/image/docker.err")
    error=${error##*$'\n'}
    printf '%s' "${error:-docker exited $status}"
  fi
  return 1
}

# image_miss <reason>: removes what image_parts copied out of the image, and prints the note that
# the server and the web app come from the archive, and why.
image_miss() {
  rm -rf -- "$out/image" || fail "could not remove $out/image, where the server and the web app of the image of $sha went."
  note "the server and the web app come from the archive: $1"
}

# image_parts: takes the server and the web app of $sha from the image the release published of it
# (the header's archive mode says how and why) into $out/envoy-dispatch and $out/web, sets origin to
# the image's digest and platform, and prints the note that names the image. Where it cannot (a
# system other than linux, no docker or timeout on PATH, no image of $sha for this architecture, a
# docker step that fails or passes its bound, or a server check_build_commit refuses), it returns
# 1, after image_miss has removed what it copied and named the reason. The caller runs it as an
# `if` condition, where bash ignores errexit, so each step checks its own status.
image_parts() {
  local image os arch
  image=$("$root/.github/scripts/repo-paths.sh" envoy_image) ||
    fail "$root/.github/scripts/repo-paths.sh envoy_image printed no image name."
  os=$(go env GOOS) || fail "go env GOOS failed."
  arch=$(go env GOARCH) || fail "go env GOARCH failed."
  local reference=$image:$sha platform=linux/$arch work=$out/image
  local server=/usr/local/bin/envoy-dispatch web=/srv/dispatch-web
  if [[ "$os" != linux ]]; then
    image_miss "the server in $reference is a linux program, and this system is $os"
    return 1
  fi
  local tool
  for tool in docker timeout; do
    command -v "$tool" >/dev/null || { image_miss "no $tool on PATH to read $reference with"; return 1; }
  done
  mkdir -- "$work" || fail "could not make $work, where the server and the web app of $reference go."

  # Each docker step has a bound, the pull 120 s and every other step 60 s, so a registry or a
  # daemon that stops answering costs a bounded wait before the archive builds the two.
  local answer
  answer=$(docker_bounded 120 pull --quiet --platform "$platform" "$reference") ||
    { image_miss "docker pull of $reference ($platform) failed: $answer"; return 1; }

  # The note and ORIGIN name the image by the digest its registry gave it, which names the same
  # bytes wherever they are pulled, rather than by the ID Docker's own store gave it. Docker lists
  # a digest for each repository it pulled the image from; this pull's is the one in $image.
  answer=$(docker_bounded 60 image inspect --format '{{range .RepoDigests}}{{println .}}{{end}}' "$reference") ||
    { image_miss "docker image inspect of $reference failed: $answer"; return 1; }
  local digest='' line
  while IFS= read -r line; do
    if [[ "$line" =~ ^"$image"@sha256:[0-9a-f]{64}$ ]]; then
      digest=$line
      break
    fi
  done <<<"$answer"
  if [[ -z "$digest" ]]; then
    answer=${answer//$'\n'/, }
    image_miss "docker image inspect of $reference lists no digest in $image (it lists ${answer:-none})"
    return 1
  fi

  # Scope the container's lifetime to this subshell. The EXIT trap also runs when create or a copy
  # fails, or the shell receives a signal. The cidfile records the exact container to remove even
  # when create stops after the daemon answered but before docker prints the ID. The subshell prints
  # only why it failed; the buildCommit check below reads the copied server once the container is
  # gone.
  if ! answer=$(
    trap '
      if [[ -s "$work/container" ]]; then
        container=$(<"$work/container")
        if ! answer=$(docker_bounded 60 rm "$container"); then
          printf "docker rm of the container %s failed: %s\n" "$container" "$answer"
          exit 1
        fi
      fi
    ' EXIT
    trap 'exit 130' INT
    trap 'exit 143' TERM
    answer=$(docker_bounded 60 create --cidfile "$work/container" --platform "$platform" "$digest") ||
      { printf 'docker create of %s (%s) failed: %s\n' "$reference" "$platform" "$answer"; exit 1; }
    [[ -s "$work/container" ]] ||
      { printf 'docker create of %s (%s) recorded no container ID\n' "$reference" "$platform"; exit 1; }
    container=$(<"$work/container")
    answer=$(docker_bounded 60 cp "$container:$server" "$work/envoy-dispatch") ||
      { printf 'docker cp of %s out of %s failed: %s\n' "$server" "$reference" "$answer"; exit 1; }
    answer=$(docker_bounded 60 cp "$container:$web" "$work/web") ||
      { printf 'docker cp of %s out of %s failed: %s\n' "$web" "$reference" "$answer"; exit 1; }
  ); then
    image_miss "$answer"
    return 1
  fi
  [[ -f "$work/envoy-dispatch" ]] || { image_miss "$server in $reference is no file"; return 1; }
  [[ -f "$work/web/index.html" ]] || { image_miss "$reference holds no $web/index.html"; return 1; }
  answer=$(check_build_commit "$work/envoy-dispatch") ||
    { image_miss "refused $server of $digest ($platform): $answer"; return 1; }
  { mv -- "$work/envoy-dispatch" "$out/envoy-dispatch" && mv -- "$work/web" "$out/web"; } ||
    fail "could not move the server and the web app of $reference out of $work."
  rm -rf -- "$work" || fail "could not remove $work, where the server and the web app of $reference went."
  origin="image $digest $platform"
  note "the server and the web app come from the image $reference ($digest, $platform)"
}

commit=
previous_release=
resolve=
checkout=
web_only=
repo=
out=
while (($# > 0)); do
  case "$1" in
  --commit)
    (($# >= 2)) || usage
    commit=$2
    shift 2
    ;;
  --previous-release)
    previous_release=1
    shift
    ;;
  --resolve)
    resolve=1
    shift
    ;;
  --checkout)
    checkout=1
    shift
    ;;
  --web-only)
    web_only=1
    shift
    ;;
  --repo)
    (($# >= 2)) || usage
    repo=$2
    shift 2
    ;;
  --out)
    (($# >= 2)) || usage
    out=$2
    shift 2
    ;;
  *) usage ;;
  esac
done
[[ -n "$out" && -z "$resolve" || -z "$out" && -n "$resolve" ]] || usage
[[ -n "$commit" && -z "$previous_release" || -z "$commit" && -n "$previous_release" ]] || usage
[[ -z "$previous_release" || -z "$repo" ]] || usage
[[ -z "$resolve" || -z "$web_only" ]] || usage
[[ -z "$repo" || -n "$web_only" ]] || usage

required=(git)
if [[ -z "$resolve" ]]; then
  required+=(tar bun)
  [[ -n "$web_only" ]] || required+=(go)
fi
for command in "${required[@]}"; do
  command -v "$command" >/dev/null || fail "the command $command is necessary. Install it and run this script again."
done

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd -P)
readonly root
readonly release_floor=legion-envoy-v30.11.0
source_repo=${repo:-$root}
readonly source_repo

if [[ -n "$previous_release" ]]; then
  git -C "$root" rev-parse --verify --quiet origin/main >/dev/null ||
    fail "this repository has no origin/main. Fetch origin/main and its tags, then run this script again."
  base=$(git -C "$root" merge-base HEAD origin/main) || fail "HEAD and origin/main have no merge base."
  mapfile -t tags < <(git -C "$root" tag --list 'legion-envoy-v*' --sort=-v:refname --merged "$base")
  ((${#tags[@]} > 0)) ||
    fail "no legion-envoy-v* tag is an ancestor of the merge base $base of HEAD and origin/main. Fetch the tags, then run this script again."
  commit=${tags[0]}
  note "the previous release is $commit (the newest legion-envoy-v* tag in the history of $base)"
fi

sha=$(git -C "$source_repo" rev-parse --verify --quiet "$commit^{commit}") ||
  fail "$commit is not a commit of $source_repo."
if [[ -z "$repo" ]]; then
  git -C "$root" merge-base --is-ancestor "$sha" HEAD ||
    fail "$commit ($sha) is not an ancestor of HEAD. Give a commit in the history of HEAD."
fi

if [[ -z "$web_only" ]]; then
  floor_sha=$(git -C "$root" rev-parse --verify --quiet "$release_floor^{commit}") ||
    fail "this repository has no tag $release_floor, the oldest release a build of this script may be. Fetch the tags, then run this script again."
  git -C "$root" merge-base --is-ancestor "$floor_sha" "$sha" ||
    fail "$commit ($sha) is older than the release $release_floor. The two-build tests need that release or later as the earlier build: it shares one database with this tree's build and writes the default assignee every project now requires (migration 20261111210103), serves on the socket the browser harness holds for it, and signs cookies with that run's shared dev sign-in key."
fi

head_sha=$(git -C "$root" rev-parse HEAD)
mode=archive
if [[ -n "$web_only" ]]; then
  note "mode: archive (web-only builds run in their own directory)"
elif [[ "$sha" != "$head_sha" ]]; then
  note "mode: archive ($commit ($sha) is not HEAD $head_sha)"
elif [[ -z "$checkout" ]]; then
  note "mode: archive ($sha matches HEAD, but checkout mode was not asked for (--checkout not given))"
else
  reasons=()
  dirty=$(dirty_paths 5)
  if [[ -n "$dirty" ]]; then
    reasons+=("working tree is not clean ($dirty)")
  fi
  if [[ ! -d "$root/node_modules" ]]; then
    reasons+=("$root/node_modules is absent")
  fi
  if ((${#reasons[@]} == 0)); then
    mode=checkout
    note "mode: checkout ($sha matches HEAD, working tree is clean, node_modules is present)"
  else
    reason_text=$(join_by '; ' "${reasons[@]}")
    note "mode: archive ($sha matches HEAD, but $reason_text)"
  fi
fi

if [[ -n "$resolve" ]]; then
  printf '%s\n' "$sha"
  exit 0
fi

mkdir -p -- "$out"
out=$(cd -- "$out" && pwd -P)
readonly out
# ORIGIN, which full builds write before COMMIT, names the source of the server and the web app:
# `source <sha>`, or `image <image>@sha256:<digest> linux/<arch>` (image_parts). A complete full
# build with COMMIT and no ORIGIN comes from an earlier version of this script.
if [[ -f "$out/COMMIT" && "$(<"$out/COMMIT")" == "$sha" &&
  -f "$out/web/index.html" && -d "$out/web/assets" ]] &&
  { [[ -n "$web_only" ]] ||
    [[ -x "$out/envoy-dispatch" && -f "$out/dispatch.js" &&
      -d "$out/pmdoc/testdata/corpus" && -f "$out/pmdoc/schema/blocks.json" &&
      -d "$out/text/testdata" ]]; }; then
  note "$out already holds the build of $sha. It stays as it is."
  if [[ -s "$out/ORIGIN" ]]; then
    origin=$(<"$out/ORIGIN")
    note "ORIGIN $out: $origin"
  elif [[ -z "$web_only" ]]; then
    note "$out holds no ORIGIN: an earlier version of this script built it, so nothing records where its server and web app came from. For a build that records its ORIGIN, remove $out, or give an empty directory."
  fi
  exit 0
fi
[[ -z "$(ls -A -- "$out")" ]] ||
  fail "$out is not empty and holds no complete build of $sha. Remove it, or give an empty directory."

# The server and the web app come from the commit's source unless image_parts takes them from the
# image, which then sets origin to that image. dispatch.js and the test data come from the
# commit's source either way.
origin="source $sha"

if [[ "$mode" == checkout ]]; then
  note "building $commit ($sha) in checkout $root"
  build_parts "$root" all
  post_dirty=$(dirty_paths)
  if [[ -n "$post_dirty" ]]; then
    fail "building $sha in checkout $root left changes in the working tree: $post_dirty. This script restores nothing itself: restore each tracked path with git checkout HEAD -- <path>, and remove each untracked (??) one."
  fi
else
  # Full builds take the server and the web app from the release image where the registry holds
  # one (the header says why), and the archive then builds only the other parts. Web-only builds
  # always use source and never enter image_parts, which needs Go to select and verify an image.
  parts=all
  if [[ -z "$web_only" ]] && image_parts; then
    parts=without-server-and-web
  fi
  note "building $commit ($sha) in $out/src"
  mkdir -- "$out/src"
  git -C "$source_repo" archive "$sha" | tar -x -C "$out/src" || fail "the archive of $sha did not extract into $out/src."
  readonly src=$out/src

  # The JavaScript parts: the install, the Go contracts (regenerated, never the copy in the tree)
  # and the contracts bundle, then the requested parts the image did not give. The install, the
  # codegen and the web app are in the order the commit's image build makes them.
  (cd -- "$src" && bun install --frozen-lockfile --ignore-scripts) || fail "bun install --frozen-lockfile --ignore-scripts failed in the archive of $sha."
  build_parts "$src" "$parts"

  # The archive was only where the parts were built, and bun's install fills most of it. Every part
  # above is a copy out of it, so it goes before COMMIT marks the directory complete, and a cache of
  # <dir> carries the parts alone.
  rm -rf -- "$src" || fail "could not remove $src, the archive the parts of $sha were built in."
fi

if [[ -z "$web_only" ]]; then
  # ORIGIN before COMMIT, so a full build names where its server and web app came from.
  printf '%s\n' "$origin" >"$out/ORIGIN"
fi
printf '%s\n' "$sha" >"$out/COMMIT"
if [[ -z "$web_only" ]]; then
  note "ORIGIN $out: $origin"
fi
note "built $commit ($sha) in $out"
