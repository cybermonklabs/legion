# shellcheck shell=bash
# Sourced by claude-backend-tmux.sh and the native Claude Code proofs of unreachable-claims.sh;
# no settings are read here.

# install_pinned_claude_code PIN DIR LOG installs the Claude Code PIN/package.json and
# PIN/package-lock.json pin into DIR as an issue pod's own Claude launch installs it
# (claudeCodeBlock and claudeCodeCheckScript, packages/daemon/internal/runtime/sandbox/plugins.go),
# writing npm's output to LOG, and prints the installed binary. `npm ci` runs no scripts, the
# lockfile's integrity hashes verifying every tarball, with a cache under DIR that is deleted once
# it succeeds. The binary is the platform package's own executable, never node_modules/.bin/claude,
# a placeholder only the skipped postinstall replaces, and its --version must name the release
# PIN/package.json pins. It answers 2 for a host it cannot install on and 1 for a failed install.
install_pinned_claude_code() {
  local pin=$1 dir=$2 log=$3 program platform want printed got binary
  for program in npm jq; do
    command -v "$program" >/dev/null || {
      printf '%s is not on PATH, and the pinned Claude Code install needs it\n' "$program" >&2
      return 2
    }
  done
  case $(uname -m) in
    x86_64) platform=linux-x64 ;;
    aarch64) platform=linux-arm64 ;;
    *)
      printf 'Claude Code has no Linux package for this machine, %s: the install takes linux-x64 on x86_64 and linux-arm64 on aarch64\n' "$(uname -m)" >&2
      return 2
      ;;
  esac
  want=$(jq -er '.dependencies["@anthropic-ai/claude-code"] | strings' "$pin/package.json") || {
    printf '%s/package.json pins no @anthropic-ai/claude-code to install\n' "$pin" >&2
    return 2
  }
  mkdir -p "$dir/npm-cache" || return 1
  cp -- "$pin/package.json" "$pin/package-lock.json" "$dir/" || {
    printf 'could not copy %s/package.json and package-lock.json into %s\n' "$pin" "$dir" >&2
    return 1
  }
  (cd "$dir" && npm ci --ignore-scripts --omit=dev --no-audit --no-fund --cache "$dir/npm-cache") >"$log" 2>&1 || {
    printf 'npm ci of the Claude Code %s/package-lock.json pins into %s failed; see %s\n' "$pin" "$dir" "$log" >&2
    return 1
  }
  rm -rf -- "$dir/npm-cache"
  binary=$dir/node_modules/@anthropic-ai/claude-code-$platform/claude
  printed=$("$binary" --version 2>&1) || {
    printf 'the installed Claude Code %s --version failed: %s\n' "$binary" "$printed" >&2
    return 1
  }
  read -r got _ <<<"$printed"
  [ "$got" = "$want" ] || {
    printf "the installed Claude Code %s --version printed '%s', and %s/package.json pins %s\n" "$binary" "$printed" "$pin" "$want" >&2
    return 1
  }
  printf '%s\n' "$binary"
}
