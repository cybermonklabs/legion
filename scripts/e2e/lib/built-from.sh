#!/usr/bin/env bash
# Prints what a stage proof ran: the source revision its binaries were built from, what a changed
# working copy held, and each binary's sha256, so the run can be tied to a commit after its scratch
# directory is gone. One line each on stdout, for the caller to print with its own `note`.
#
#   bash scripts/e2e/lib/built-from.sh <root> [<binary>...]
#
# claude-backend-tmux.sh also accepts externally provisioned outputs, identified in three steps,
# none of which builds or installs anything:
#   <root> --prepare-inputs <manifest> <fixture-ref>  before the builds: records the prepared tree
#   <root> --record-inputs <manifest> <fixture-ref>   after them: records each output's identity
#   <root> --check-inputs <manifest> <fixture-ref>    before live work: refuses any mismatch
# The manifest's production revision must be this checkout's HEAD. Only its declared scripts/e2e/
# fixtures and the exact Dispatch test-fixture paths below may differ, each from fixture-ref.
# Each output carries the source_tree its builder recorded when it built it, from the prepared tree;
# recording and checking refuse an output whose tree is not that prepared tree, or a checkout that
# no longer holds it.
#
# The source is the working copy's commit and its parents under jj, or HEAD under git (CI's
# checkout). A working copy with changes also prints the sha256 of its diff and its diff --stat, so
# a run on one - a negative control built from a base with the new script copied in - says what it
# ran rather than only that something changed.
#
# Each binary is a Go binary, and the toolchain stamped it at build time with the commit its
# checkout's git HEAD named (jj keeps that at the working copy's first parent) and whether the tree
# differed from it (vcs.revision, vcs.modified). A binary whose stamp names a commit other than the
# source's, or whose modified flag disagrees with the tree now, was not built from this source, and
# the helper fails naming both. The stamp does not hash a changed tree, so an edit between the build
# and this call to a tree that was already changed stays unseen: callers call it right after the
# build. Under git both reads are `git status --porcelain`, so an untracked file that another
# process has in the checkout when go reads the status, and has removed before this call, fails it:
# such a file belongs outside the checkout (scripts/e2e/docs/lib/built-from.md).
set -euo pipefail

root=${1:?usage: built-from.sh <root> [<binary>...]}
shift

refuse() {
  echo "built-from: $*" >&2
  exit 1
}

case ${1:-} in
  --prepare-inputs | --record-inputs | --check-inputs) mode=$1 ;;
  *) mode= ;;
esac
if [ -n "$mode" ]; then
  [ "$#" = 3 ] || refuse "expected <root> $mode <manifest> <fixture-ref>"
  manifest=$(realpath -e -- "$2")
  fixture_revision=$(git -C "$root" rev-parse --verify "$3^{commit}")
  root=$(realpath -e -- "$root")
  record=$(cat "$manifest")
  output_names='["claude", "claude-envoy", "dependencies", "dev-oidc-issuer", "envoy-dispatch",
    "envoy-listener", "fixturebuckets", "legion", "loopbackhost", "nats-server", "omp", "omp-archive", "pi-envoy", "pi-legion"]'
  jq -e --argjson names "$output_names" --arg mode "$mode" '
    .schema == 1 and (.fixtures | type == "array") and
    (if $mode == "--prepare-inputs" then (.outputs // {} | type == "object")
     else (.outputs | type == "object" and keys == $names) end)' <<<"$record" >/dev/null ||
    refuse "$manifest has no schema 1 prebuilt-input contract with every output $mode needs"
  revision=$(git -C "$root" rev-parse HEAD)
  production_tree=$(git -C "$root" rev-parse "$revision^{tree}")
  jq -e --arg revision "$revision" --arg fixture "$fixture_revision" '
    .production_revision == $revision and .fixture_revision == $fixture and
    ([.fixtures[].path] | length == (unique | length))' <<<"$record" >/dev/null ||
    refuse "production_revision must be HEAD ($revision), and fixture_revision must be $fixture_revision, with no duplicate fixture path"

  # Build both trees in a temporary index, never the checkout's index. The expected tree starts
  # at the arm's production commit and takes only the explicitly declared HEAD harness copies.
  index=$(mktemp "${TMPDIR:-/tmp}/built-from-index.XXXXXXXX")
  rm -f -- "$index" # read-tree needs an absent index, not mktemp's empty file
  trap 'rm -f "$index"' EXIT
  export GIT_INDEX_FILE=$index
  git -C "$root" read-tree "$revision"
  git -C "$root" add --all
  source_tree=$(git -C "$root" write-tree)
  git -C "$root" read-tree "$revision"
  fixtures=$(jq -c '.fixtures' <<<"$record")
  while IFS= read -r fixture; do
    path=$(jq -er '.path | strings' <<<"$fixture") || refuse "a fixture has no path"
    case "$path" in
      scripts/e2e/*) ;;
      packages/dispatch/e2e/fake-github.ts | packages/dispatch/e2e/harness-ports.ts | \
        packages/dispatch/e2e/harness-embedder.ts | packages/dispatch/e2e/harness-processes.ts | \
        packages/dispatch/e2e/harness-real-broker.ts | packages/dispatch/e2e/harness-signin.ts | \
        packages/dispatch/e2e/harness-broker.ts) ;;
      *) refuse "$path is not an E2E harness/fixture; production files must stay at $revision" ;;
    esac
    entry=$(git -C "$root" ls-tree "$fixture_revision" -- "$path")
    read -r file_mode type blob _ <<<"$entry"
    [ "$type" = blob ] || refuse "$fixture_revision:$path is not a fixture file"
    if [ "$mode" != --prepare-inputs ]; then
      jq -e --arg blob "$blob" --arg mode "$file_mode" '.blob == $blob and .mode == $mode' <<<"$fixture" >/dev/null ||
        refuse "$path does not record the blob and mode at $fixture_revision"
    fi
    git -C "$root" update-index --add --cacheinfo "$file_mode,$blob,$path"
    fixtures=$(jq -c --arg path "$path" --arg blob "$blob" --arg mode "$file_mode" '
      map(if .path == $path then . + {blob: $blob, mode: $mode} else . end)' <<<"$fixtures")
  done < <(jq -c '.fixtures[]' <<<"$record")
  expected_tree=$(git -C "$root" write-tree)
  [ "$source_tree" = "$expected_tree" ] ||
    refuse "source tree $source_tree differs from production $revision plus the declared fixtures ($expected_tree)"
  unset GIT_INDEX_FILE
  echo "prebuilt source: production $revision tree $production_tree; fixture revision $fixture_revision; effective tree $source_tree"
  jq -r '.[] | "fixture: \(.path), blob \(.blob), mode \(.mode)"' <<<"$fixtures"
  if [ "$mode" = --prepare-inputs ]; then
    jq --arg production "$production_tree" --arg tree "$source_tree" --argjson fixtures "$fixtures" '
      .production_tree = $production | .source_tree = $tree | .fixtures = $fixtures' <<<"$record" >"$manifest"
    exit 0
  fi
  jq -e --arg production "$production_tree" --arg tree "$source_tree" '
    .production_tree == $production and .source_tree == $tree' <<<"$record" >/dev/null ||
    refuse "the tree prepared before the builds is not this arm's tree now ($source_tree), including its fixture copies"

  # A directory digest is a deterministic GNU tar stream: sorted names, fixed time and ownership,
  # original modes and symlink targets, no symlink dereferencing, and hard links stored as the
  # files they name, so a copy that splits or keeps them reads the same. The dependencies output is
  # the installed checkout, including root AND workspace node_modules; only VCS metadata is omitted.
  declare -A digests=()
  for name in legion envoy-listener envoy-dispatch dev-oidc-issuer loopbackhost fixturebuckets nats-server dependencies claude-envoy pi-envoy pi-legion claude omp-archive omp; do
    path=$(jq -er --arg name "$name" '.outputs[$name].path | strings | select(startswith("/"))' <<<"$record") ||
      refuse "$name needs an absolute output path"
    built_tree=$(jq -r --arg name "$name" '.outputs[$name].source_tree // empty' <<<"$record")
    [ "$built_tree" = "$source_tree" ] ||
      refuse "$name was built from source tree ${built_tree:-<none recorded>}, not this arm's prepared tree $source_tree"
    [ -e "$path" ] || refuse "$name output is missing: $path"
    case "$name" in
      dependencies)
        [ "$(realpath -e -- "$path")" = "$root" ] && [ -d "$root/node_modules" ] ||
          refuse "dependencies must name this installed checkout, with its frozen node_modules"
        ;;
      claude-envoy)
        [ -f "$path/dist/envoy-channel.js" ] && [ -d "$path/legion" ] ||
          refuse "claude-envoy needs its built dist/envoy-channel.js and legion/"
        ;;
      pi-envoy | pi-legion | omp-archive) [ -f "$path" ] || refuse "$name needs its file" ;;
      *) [ -f "$path" ] && [ -x "$path" ] || refuse "$name is not an executable output: $path" ;;
    esac
    if [ -d "$path" ]; then
      digest=$(tar --sort=name --mtime=@0 --owner=0 --group=0 --numeric-owner --format=gnu --hard-dereference \
        --exclude=./.git --exclude=./.jj -C "$path" -cf - . | sha256sum)
    else
      digest=$(sha256sum "$path")
    fi
    digest=${digest%% *}
    digests[$name]=$digest
    if [ "$mode" = --check-inputs ]; then
      [ "$digest" = "$(jq -r --arg name "$name" '.outputs[$name].sha256' <<<"$record")" ] ||
        refuse "$name output digest does not match its provisioned record"
    fi
    record=$(jq -c --arg name "$name" --arg digest "$digest" '.outputs[$name].sha256 = $digest' <<<"$record")
    echo "prebuilt $name: $path, sha256 $digest, source tree $source_tree"
  done

  binaries=()
  for name in legion envoy-listener envoy-dispatch dev-oidc-issuer loopbackhost fixturebuckets; do
    binaries+=("$(jq -r --arg name "$name" '.outputs[$name].path' <<<"$record")")
  done
  # Preserve the original Go VCS stamp/modified check as well as the recorded tree and digests.
  GOTOOLCHAIN=local bash "${BASH_SOURCE[0]}" "$root" "${binaries[@]}"
  nats_version=$(GOTOOLCHAIN=local go mod edit -json "$root/packages/envoy/go.mod" |
    jq -er '.Require[] | select(.Path == "github.com/nats-io/nats-server/v2") | .Version')
  nats=$(jq -r '.outputs["nats-server"].path' <<<"$record")
  info=$(GOTOOLCHAIN=local go version -m "$nats")
  module=$(awk '$1 == "mod" { print $2 "@" $3 }' <<<"$info")
  [ "$module" = "github.com/nats-io/nats-server/v2@$nats_version" ] ||
    refuse "nats-server carries $module, not the arm's go.mod pin $nats_version"
  bun_version=$(tr -d '[:space:]' <"$root/.bun-version")
  [ "$(bun --version)" = "$bun_version" ] || refuse "Bun must match this arm's .bun-version ($bun_version)"
  # Oh My Pi's pin authority is the one .github/actions/install-omp holds the release archive to:
  # .omp-pin names the release, and worker.Dockerfile's ARG OMP_SHA256 is its linux-x64 archive's
  # digest. The omp output must be that archive's own bin/omp, the file install-omp's
  # --strip-components=1 unpack runs. Its --version is recorded as observed: the fork's tag holds
  # more than the version the CLI prints.
  omp_pin=$(<"$root/.omp-pin")
  omp_digest=$(sed -n 's/^ARG OMP_SHA256=//p' "$root/packages/daemon/docker/worker.Dockerfile")
  [[ $omp_digest =~ ^[0-9a-f]{64}$ ]] ||
    refuse "packages/daemon/docker/worker.Dockerfile holds no ARG OMP_SHA256=<64 hex> for $omp_pin"
  [ "${digests[omp-archive]}" = "$omp_digest" ] ||
    refuse "the Oh My Pi archive has sha256 ${digests[omp-archive]}, and this arm's ARG OMP_SHA256 pins $omp_digest for $omp_pin"
  omp_archive=$(jq -r '.outputs["omp-archive"].path' <<<"$record")
  member=$(tar -tzf "$omp_archive" | awk -F/ 'NF == 3 && $2 == "bin" && $3 == "omp"')
  [ -n "$member" ] && [ "$member" = "${member%%$'\n'*}" ] || refuse "the Oh My Pi archive holds no single <dir>/bin/omp"
  member_digest=$(tar -xzOf "$omp_archive" "$member" | sha256sum)
  [ "${digests[omp]}" = "${member_digest%% *}" ] || refuse "the omp output is not $member of the pinned Oh My Pi archive"
  omp=$(jq -r '.outputs.omp.path' <<<"$record")
  omp_printed=$("$omp" --version)
  omp_printed=${omp_printed%%$'\n'*}
  claude_version=$(jq -er '.dependencies["@anthropic-ai/claude-code"]' "$root/packages/daemon/docker/claude-code/package.json")
  claude=$(jq -r '.outputs.claude.path' <<<"$record")
  claude_printed=$("$claude" --version)
  claude_printed=${claude_printed%%$'\n'*}
  read -r version _ <<<"$claude_printed"
  [ "$version" = "$claude_version" ] || refuse "Claude Code $claude_printed does not match this arm's pin $claude_version"
  pins=$(jq -cn --arg bun "$bun_version" --arg omp "$omp_pin" --arg omp_sha256 "$omp_digest" --arg nats "$nats_version" \
    --arg claude "$claude_version" '{bun: $bun, omp: $omp, omp_sha256: $omp_sha256, nats: $nats, claude: $claude}')
  observed=$(jq -cn --arg omp "$omp_printed" --arg claude "$claude_printed" '{omp: $omp, claude: $claude}')
  echo "prebuilt pins: $pins; observed versions: $observed"
  if [ "$mode" = --check-inputs ]; then
    jq -e --argjson pins "$pins" --argjson observed "$observed" '.pins == $pins and .observed == $observed' <<<"$record" >/dev/null ||
      refuse "recorded tool pins or observed versions differ from this arm's"
  else
    jq --argjson pins "$pins" --argjson observed "$observed" '.pins = $pins | .observed = $observed' <<<"$record" >"$manifest"
  fi
  exit 0
fi

if command -v jj >/dev/null && jj -R "$root" root >/dev/null 2>&1; then
  vcs=jj
  changed=$(jj -R "$root" log -r @ --no-graph -T 'if(empty, "", "yes")')
  parents=$(jj -R "$root" log -r @ --no-graph -T 'parents.map(|p| p.commit_id()).join(" ")')
  echo "source: $(jj -R "$root" log -r @ --no-graph -T 'commit_id')${changed:+ (working copy has changes)} on ${parents// / and }"
  if [ -n "$changed" ]; then
    echo "working-copy changes, sha256 $(jj -R "$root" diff --git | sha256sum | cut -d' ' -f1):"
    jj -R "$root" diff --stat | sed 's/^/  /'
  fi
else
  vcs=git
  parents=$(git -C "$root" rev-parse HEAD)
  echo "source: $parents"
  if [ -n "$(git -C "$root" status --porcelain)" ]; then
    # git diff leaves untracked files out, and a new script copied in is one: the diff is taken
    # against a copy of the index with every untracked file added as intent-to-add, so the checkout's
    # own index is never written.
    index=$(mktemp)
    trap 'rm -f "$index"' EXIT
    cp -- "$(git -C "$root" rev-parse --path-format=absolute --git-path index)" "$index"
    GIT_INDEX_FILE=$index git -C "$root" add --intent-to-add --all
    echo "working-tree changes, sha256 $(GIT_INDEX_FILE=$index git -C "$root" diff HEAD | sha256sum | cut -d' ' -f1):"
    GIT_INDEX_FILE=$index git -C "$root" diff HEAD --stat | sed 's/^/  /'
  fi
fi
for binary in "$@"; do
  info=$(go version -m "$binary" 2>&1) || refuse "$binary carries no Go build information: $info"
  revision=$(awk '$2 ~ /^vcs\.revision=/ { sub(/^vcs\.revision=/, "", $2); print $2 }' <<<"$info")
  modified=$(awk '$2 ~ /^vcs\.modified=/ { sub(/^vcs\.modified=/, "", $2); print $2 }' <<<"$info")
  [ -n "$revision" ] && [ -n "$modified" ] || refuse "$binary carries no vcs stamp (built with -buildvcs=false, or outside a checkout)"
  case " $parents " in *" $revision "*) ;; *) refuse "$binary was built from $revision, not from the source's $parents" ;; esac
  if [ "$vcs" = jj ]; then
    differs=$([ -n "$(jj -R "$root" diff --from "$revision" --to @ --name-only)" ] && echo true || echo false)
  else
    differs=$([ -n "$(git -C "$root" status --porcelain)" ] && echo true || echo false)
  fi
  [ "$modified" = "$differs" ] || refuse "$binary's stamp says vcs.modified=$modified at build time, and the tree now differs from $revision: $differs"
  echo "$(basename "$binary"): sha256 $(sha256sum "$binary" | cut -d' ' -f1), stamped $revision modified=$modified"
done
