# shellcheck shell=bash disable=SC2154 # root is the caller's

live_rig_repository=https://github.com/cybermonklabs/legion.git

live_rig_pin() {
  awk -F'"' -v name="$1" '$0 ~ "^\t" name " +=" {print $2; exit}' "$root/packages/daemon/internal/testenvoy/pinned.go"
}

live_rig_fetch_source() {
  if git -C "$1" cat-file -e "$2^{commit}" 2>/dev/null; then
    echo checkout
  else
    echo "$live_rig_repository"
  fi
}

live_rig_fetch() {
  local repo=$1 root=$2 sha=$3 dir=$4 source from
  source=$(live_rig_fetch_source "$root" "$sha")
  from=$source
  if [ "$source" = checkout ]; then
    from=$(git -C "$root" rev-parse --path-format=absolute --git-common-dir) || return 1
  fi
  GIT_TERMINAL_PROMPT=0 git -C "$repo" -c credential.helper= -c protocol.version=2 -c gc.auto=0 \
    -c maintenance.auto=false fetch --quiet --depth 1 --no-tags "$from" "+$sha:refs/live-rig/$sha" >&2 || return 1
  git -C "$repo" worktree add --quiet --detach "$dir" "$sha" >&2 || return 1
  printf '%s\n' "$source"
}

# live_rig_pinned_listener WORK LOG builds WORK/envoy-listener from the commit that pinned.go names, in
# WORK/pinned and WORK/listener-src, and prints where that commit came from. It calls no reporting
# function, because the scripts that source this file alone have their own.
live_rig_pinned_listener() {
  local work=$1 log=$2 revision from changed
  revision=$(live_rig_pin PinnedRevision) || return 1
  git init -q "$work/pinned" >>"$log" 2>&1 || return 1
  from=$(live_rig_fetch "$work/pinned" "$root" "$revision" "$work/listener-src" 2>>"$log") || return 1
  (cd "$work/listener-src" && bun install --frozen-lockfile --ignore-scripts --filter './' --filter './packages/contracts') \
    >>"$log" 2>&1 || return 1
  (cd "$work/listener-src/packages/contracts" && env -u GOWORK bun run gen:go) >>"$log" 2>&1 || return 1
  changed=$(git -C "$work/listener-src" status --porcelain --untracked-files=no) || return 1
  if [ -n "$changed" ]; then
    printf 'regenerating the Go contracts at %s changed its tracked files, so a listener built there is not that commit'"'"'s: %s\n' \
      "$revision" "$changed" | tee -a "$log" >&2
    return 1
  fi
  (cd "$work/listener-src/packages/envoy" &&
    env -u GOWORK CGO_ENABLED=0 go build -ldflags "$(live_rig_pinned_ldflags "$revision")" -o "$work/envoy-listener" ./cmd/listener) \
    >>"$log" 2>&1 || return 1
  printf '%s\n' "$from"
}

live_rig_pinned_ldflags() {
  printf '%s\n' "-X github.com/sjawhar/envoy/internal/buildversion.commit=$1"
}
