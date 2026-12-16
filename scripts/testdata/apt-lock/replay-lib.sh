#!/usr/bin/env bash
# Sourced by the two APT harnesses. Only the container sees writable system paths.
# The image is the existing mirrored bookworm-slim input of listener-runtime.
apt_replay_run() (
  local script_dir=$1 work=$2 mode=$3 architecture=$4 container='' status=0
  local root cidfile
  root=$(cd "$script_dir/.." && pwd) || return
  cidfile="$work/$mode-$architecture.cid"
  cleanup_replay() {
    if [[ -f $cidfile ]]; then
      container=$(cat "$cidfile") || return
      docker rm -f -v "$container" >/dev/null || return
      rm -f -- "$cidfile"
    fi
  }
  trap cleanup_replay EXIT
  trap 'exit 129' HUP
  trap 'exit 130' INT
  trap 'exit 143' TERM
  # Bound replay to one core, 256 MiB and 81 MiB of tmpfs. No package download,
  # real package transaction or network is allowed inside the container. The
  # generator calls apt-helper by its path, so the stand-in is bound over it.
  docker create --cidfile "$cidfile" --cpus 1 --memory 256m --memory-swap 256m \
    --pids-limit 64 --network none --read-only \
    --tmpfs /scratch:rw,exec,nosuid,size=64m \
    --tmpfs /tmp:rw,noexec,nosuid,size=8m \
    --tmpfs /etc/apt:rw,noexec,nosuid,size=4m \
    --tmpfs /var/log:rw,noexec,nosuid,size=4m \
    --tmpfs /var/cache/ldconfig:rw,noexec,nosuid,size=1m \
    --mount "type=bind,source=$root,target=/src,readonly" \
    --mount "type=bind,source=$root/scripts/testdata/apt-lock/replay-command.sh,target=/usr/lib/apt/apt-helper,readonly" \
    --entrypoint /bin/bash \
    ghcr.io/cybermonklabs/legion/ci@sha256:99c0b25c46d0214d5a2091092e7908907dcaecd6a962cde0ac700acee222b6f3 \
    /src/scripts/testdata/apt-lock/replay-test.sh "$mode" "$architecture" >/dev/null || return
  container=$(cat "$cidfile") || return
  docker start --attach "$container" || status=$?
  if [[ $status -eq 0 ]]; then
    status=$(docker inspect --format '{{.State.ExitCode}}' "$container") || return
  fi
  cleanup_replay || return
  trap - EXIT
  return "$status"
)
