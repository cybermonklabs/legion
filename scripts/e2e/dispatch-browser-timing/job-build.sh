#!/usr/bin/env bash
# The build Job: for `fixed` and `base`, the dashboard (`web/dist`) and the same dashboard with each
# card-stack pass timed, and, from one source, the server binaries the browser cases run. drive.sh
# runs it as `bash -c "$(cat gcs.sh common.sh job-build.sh)"`, so their helpers are defined.
#
# The manifest gives, besides common.sh's four:
#   SOURCES    "<name>:<object>:<generation>:<sha256>:<commit> ...", each a `git archive` of one
#              commit, names `fixed`, `base` and `specs`
#   BINS_FROM  the name of the source whose server binaries the cases run
# It writes, under $OUTPUT_PREFIX$POD_NAME/, `dist-<name>.tar.gz` and `dist-<name>-timed.tar.gz` for
# `fixed` and `base`, `sources-fixed.tar.gz` (the fixed commit's `packages/dispatch/web/src` and
# `packages/proof-editor/src` at their repository paths, whose function bodies placement-profile.mjs
# reads, since the dashboard's maps carry no source text) and
# `dispatch-bins.tar.gz`, each with a `.sha256` of the archive, a `.files.sha256` of every file in
# it and a `.commit.txt`; a log for each step; and `result.txt`, whose first word is `exit=0` only
# when every step passed.
# shellcheck disable=SC2164 # common.sh, which runs before this file in the same bash, sets -e
: "${SOURCES:?}" "${BINS_FROM:?}"
cd "$W"

finish() {
  local rc=$?
  trap - EXIT
  printf 'exit=%s pod=%s time=%s\n' "$rc" "$POD_NAME" "$(date -u +%FT%TZ)" | tee "$W/out/result.txt"
  { echo "memory.peak $(cat /sys/fs/cgroup/memory.peak 2> /dev/null)"; echo "seconds $SECONDS"; } > "$W/out/usage.txt" || true
  for f in "$W"/logs/* "$W"/out/*; do [ -f "$f" ] && { put "$f" || rc=1; }; done
  exit "$rc"
}
trap finish EXIT

# step <name> <command...>: runs the command, keeps its output as logs/<name>.log, and answers its
# exit status, which `set -e` turns into the Job's failure.
step() {
  local name=$1 rc=0
  shift
  printf '== %s %s\n' "$(date -u +%FT%TZ)" "$name"
  "$@" > "$W/logs/$name.log" 2>&1 || rc=$?
  printf '%s exit=%s\n' "$name" "$rc" | tee -a "$W/logs/$name.log"
  [ "$rc" = 0 ] || tail -n 30 "$W/logs/$name.log"
  return "$rc"
}

# pack <directory> <name> <commit>: the archive, written to the bucket at once so that a later
# failure keeps what was built before it, then removed; its digests and commit stay in out/, which
# finish writes to the bucket.
pack() {
  local dir=$1 name=$2 commit=$3
  (cd "$dir" && find . -type f -print0 | sort -z | xargs -0 sha256sum) > "$W/out/$name.files.sha256"
  tar -C "$dir" -czf "$W/out/$name.tar.gz" .
  (cd "$W/out" && sha256sum "$name.tar.gz") > "$W/out/$name.tar.gz.sha256"
  printf '%s\n' "$commit" > "$W/out/$name.commit.txt"
  put "$W/out/$name.tar.gz"
  rm "$W/out/$name.tar.gz"
}

# install_go <checkout>: the Go the checkout's packages/envoy/go.mod names, installed by the
# checkout's own .github/scripts/go-install-archive.sh, read back as tools/models/internal/buildjob
# reads it. It runs outside `step`, whose `||` would turn off `set -e` inside a function.
install_go() {
  local path
  mkdir -p "$W/go-install"
  GITHUB_ENV="$W/go-install/env" GITHUB_PATH="$W/go-install/path" RUNNER_TEMP="$W/go-install" \
    bash "$1/.github/scripts/go-install-archive.sh" "$1/packages/envoy/go.mod" > "$W/logs/go-install.log" 2>&1
  set -a
  # shellcheck source=/dev/null # written by go-install-archive.sh
  . "$W/go-install/env"
  set +a
  path=$(cat "$W/go-install/path")
  export PATH="$path:$PATH" GOCACHE="$W/go-cache" GOPATH="$W/go-path" CGO_ENABLED=0
}

unpack "$TOOLS" "$W/tools"
CARD=packages/dispatch/web/src/features/margin/card-stack.ts
for entry in $SOURCES; do
  name=${entry%%:*}
  commit=${entry##*:}
  src="$W/src-$name"
  unpack "$(cut -d: -f2-4 <<< "$entry")" "$src"
  cd "$src"
  install_bun "$src"
  { date -u +%FT%TZ; echo "source $name $commit"; node --version; bun --version; } | tee -a "$W/out/versions.txt"
  # Every source installs and builds its contracts, the state each measured run built its server
  # binaries in.
  step "$name-install" bun install --frozen-lockfile
  step "$name-contracts" bun run --cwd packages/dispatch build:contracts
  # A `specs` source that is neither build compared gives the server binaries alone.
  if [ "$name" != specs ]; then
    step "$name-web" env NODE_OPTIONS=--max-old-space-size=6144 bun run --cwd packages/dispatch build:web
    pack packages/dispatch/web/dist "dist-$name" "$commit"
    if [ "$name" = fixed ]; then
      mkdir -p "$W/sources"
      tar -cf - packages/dispatch/web/src packages/proof-editor/src | tar -C "$W/sources" -xf -
      pack "$W/sources" sources-fixed "$commit"
      rm -rf "$W/sources"
    fi
    # The timed dashboard, built for this measurement alone: time-card-stack.cjs rewrites this
    # checkout's card-stack.ts so that each card-stack pass records its time. Nothing built later
    # from this checkout reads that file, and the checkout is deleted after this source.
    step "$name-time-card-stack" node "$W/tools/time-card-stack.cjs" "$CARD"
    step "$name-web-timed" env NODE_OPTIONS=--max-old-space-size=6144 bun run --cwd packages/dispatch build:web
    pack packages/dispatch/web/dist "dist-$name-timed" "$commit+time-card-stack.cjs"
  fi
  if [ "$name" = "$BINS_FROM" ]; then
    install_go "$src"
    go version | tee -a "$W/out/versions.txt"
    mkdir -p "$W/bins"
    cd "$src/packages/envoy"
    step go-dispatch go build -p 6 -tags testhooks -ldflags='-s -w' -o "$W/bins/dispatch" ./cmd/dispatch
    step go-issuer go build -p 6 -ldflags='-s -w' -o "$W/bins/dev-oidc-issuer" ./cmd/dev-oidc-issuer
    step go-requestseed go build -p 6 -ldflags='-s -w' -o "$W/bins/requestseed" ./internal/cipher/ciphertest/requestseed
    step go-natsd go build -p 6 -ldflags='-s -w' -o "$W/bins/natsd" ./internal/testnats/cmd/natsd
    step go-broker go build -p 6 -ldflags='-s -w' -o "$W/bins/broker" ./cmd/cipherd
    pack "$W/bins" dispatch-bins "$commit"
    rm -rf "$W/go-cache"
  fi
  cd "$W"
  rm -rf "$src"
done
du -sh "$W" | tee "$W/out/disk.txt"
