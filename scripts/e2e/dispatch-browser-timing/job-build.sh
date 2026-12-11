#!/usr/bin/env bash
# The build Job: for each source it is given, the dashboard (`web/dist`) and the same dashboard with
# each card-stack pass timed, and, from one source, the server binaries the browser cases run.
# drive.sh runs it as `bash -c "$(cat common.sh job-build.sh)"`, so common.sh's helpers are defined.
#
# The manifest gives, besides common.sh's three:
#   SOURCES    "<name>:<object>:<generation>:<sha256>:<commit> ...", each a `git archive` of one
#              commit, names `fixed`, `base` and `specs`
#   BINS_FROM  the name of the source whose server binaries the cases run
#   TOOLS_OBJECT, TOOLS_GENERATION, TOOLS_SHA256   this directory, packed by drive.sh
# It writes, under $OUTPUT_PREFIX$POD_NAME/, `dist-<name>.tar.gz` and `dist-<name>-timed.tar.gz` for
# `fixed` and `base`, `sources-fixed.tar.gz` (the source of the two files whose function bodies
# placement-profile.mjs reads, since the dashboard's maps carry no source text) and
# `dispatch-bins.tar.gz`, each with a `.sha256` of the archive, a `.files.sha256` of every file in
# it and a `.commit.txt`; a log for each step; and `result.txt`, whose first word is `exit=0` only
# when every step passed.
# shellcheck disable=SC2164 # common.sh, which runs first in the same bash, sets -e
: "${SOURCES:?}" "${BINS_FROM:?}" "${TOOLS_OBJECT:?}" "${TOOLS_GENERATION:?}" "${TOOLS_SHA256:?}"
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

# install_go <checkout>: the Go that packages/envoy/go.mod names, checked against the digest go.dev
# publishes for that archive.
install_go() {
  local version want
  version=$(awk '$1 == "go" {print $2; exit}' "$1/packages/envoy/go.mod")
  # shellcheck disable=SC2016 # the single-quoted text is node's program, not the shell's
  want=$(curl -fsS 'https://go.dev/dl/?mode=json&include=all' | node -e '
    let s = ""; process.stdin.on("data", (d) => { s += d }).on("end", () => {
      const name = `go${process.argv[1]}.linux-amd64.tar.gz`;
      const file = JSON.parse(s).flatMap((r) => r.files).find((f) => f.filename === name);
      if (!file) { console.error(`go.dev lists no ${name}`); process.exit(1); }
      process.stdout.write(file.sha256);
    })' "$version")
  curl -fsSL -o "$W/go.tar.gz" "https://go.dev/dl/go$version.linux-amd64.tar.gz"
  printf '%s  %s\n' "$want" "$W/go.tar.gz" | sha256sum -c --quiet
  tar -C "$W" -xzf "$W/go.tar.gz"
  rm "$W/go.tar.gz"
  export PATH="$W/go/bin:$PATH" GOCACHE="$W/go-cache" GOPATH="$W/go-path" CGO_ENABLED=0
}

fetch "$TOOLS_OBJECT" "$TOOLS_GENERATION" "$TOOLS_SHA256" "$W/tools.tar.gz"
mkdir -p "$W/tools" && tar -C "$W/tools" -xzf "$W/tools.tar.gz" && rm "$W/tools.tar.gz"
CARD=packages/dispatch/web/src/features/margin/card-stack.ts
for entry in $SOURCES; do
  IFS=: read -r name object generation sha commit <<< "$entry"
  src="$W/src-$name"
  mkdir -p "$src"
  fetch "$object" "$generation" "$sha" "$W/$name.tar.gz"
  tar -C "$src" -xzf "$W/$name.tar.gz" && rm "$W/$name.tar.gz"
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
      for file in packages/dispatch/web/src/features/doc/marks.ts packages/dispatch/web/src/features/doc/ProofDocument.tsx; do
        install -D -m 644 "$file" "$W/sources/$file"
      done
      pack "$W/sources" sources-fixed "$commit"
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
    step go-dispatch go build -p 6 -ldflags='-s -w' -o "$W/bins/dispatch" ./cmd/dispatch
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
