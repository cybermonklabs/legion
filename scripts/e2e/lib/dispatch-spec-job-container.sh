#!/usr/bin/env bash
# What the container of a Job of scripts/e2e/dispatch-spec-job.sh runs. A Job holds no checkout, so
# that script writes this file into the Job's manifest, from the line after the first blank line on:
# this header stays out. Every value comes from the container's environment (DSJ_*), which the
# manifest sets. `steps` runs the Job's steps up to and with Playwright, stopping at the first that
# fails (its own errexit), and records the stage it reached; whatever happened, the container then
# uploads the report directory with the Job's whole log and exits 0, so a failed row or a failed
# step does not make the Job run again. Only a failed upload exits non-zero: then nothing came back,
# and the Job's next attempt starts from the beginning. Kubernetes expands one of the container's
# variables named as $(DSJ_…) and reduces a doubled dollar sign to one in a container's arguments,
# so the lines below write neither.

set -uo pipefail
S=/scratch
OUT=$S/out
mkdir -p "$OUT"
printf '%s\n' "run=$DSJ_RUN" "pod=${HOSTNAME:-}" "mode=$DSJ_MODE" "commit=$DSJ_COMMIT" \
  "base=$DSJ_BASE" "spec=$DSJ_SPEC" > "$OUT/run.txt"
[ -z "$DSJ_GREP" ] || printf 'grep=%s\n' "$DSJ_GREP" >> "$OUT/run.txt"
[ -z "$DSJ_CLIENT" ] || printf 'client=%s\n' "$DSJ_CLIENT" >> "$OUT/run.txt"

steps() {
  set -euo pipefail
  export HOME=$S/home TMPDIR=$S/tmp
  export GOPATH=$S/gopath GOCACHE=$S/gocache GOTOOLCHAIN=local
  export BUN_INSTALL_CACHE_DIR=$S/bun-cache
  mkdir -p "$HOME" "$TMPDIR" "$S/tools/bin"
  export PATH="$S/tools/bin:$S/tools/go/bin:$PATH"
  # phase <stage> <text>: a heading in the log, and the stage the run has reached.
  phase() { echo "$1" > "$OUT/stage"; printf '\n=== %s %s\n' "$(date -u +%FT%TZ)" "$2"; }
  disk() { df -h "$S" | sed 's/^/disk: /'; }

  phase start "run $DSJ_RUN, pod ${HOSTNAME:-}: mode $DSJ_MODE, commit $DSJ_COMMIT${DSJ_BASE:+, base $DSJ_BASE}, spec $DSJ_SPEC${DSJ_GREP:+, grep $DSJ_GREP}${DSJ_CLIENT:+, client $DSJ_CLIENT}"
  id
  nproc
  free -g || true
  disk

  # 1. The tree, from GitHub.
  phase checkout "checkout ($DSJ_MODE)"
  git init -q "$S/src"
  cd "$S/src"
  git remote add origin "$DSJ_REPO_URL"
  git config advice.detachedHead false
  case "$DSJ_MODE" in
    commit)
      git fetch -q --depth 1 origin "$DSJ_COMMIT"
      git checkout -q --detach "$DSJ_COMMIT"
      ;;
    merge-main)
      # main's whole history, without its blobs, so the merge finds its base.
      git fetch -q --filter=blob:none origin "$DSJ_COMMIT" +refs/heads/main:refs/remotes/origin/main
      git checkout -q --detach "$DSJ_COMMIT"
      echo "tip of main: $(git rev-parse origin/main)"
      echo "main=$(git rev-parse origin/main)" >> "$OUT/run.txt"
      git -c user.name=dispatch-spec-job -c user.email=dispatch-spec-job@invalid merge --no-edit origin/main
      for parent in $(git log -1 --format=%P HEAD); do
        echo "--- git log -1 $parent (a parent of the merge)"
        git log -1 --format=fuller "$parent"
      done
      ;;
    base)
      git fetch -q --depth 1 origin "$DSJ_BASE" "$DSJ_COMMIT"
      git checkout -q --detach "$DSJ_BASE"
      deleted=$(git diff --no-renames --name-only --diff-filter=D "$DSJ_BASE" "$DSJ_COMMIT" -- packages/dispatch/e2e/)
      if [ -n "$deleted" ]; then
        echo "$DSJ_COMMIT deletes files under packages/dispatch/e2e/ that the copy would leave in place: $deleted"
        return 1
      fi
      mapfile -t copied < <(git diff --no-renames --name-only --diff-filter=AMT "$DSJ_BASE" "$DSJ_COMMIT" -- packages/dispatch/e2e/)
      if [ "${#copied[@]}" -eq 0 ]; then
        echo "$DSJ_COMMIT adds and changes no file under packages/dispatch/e2e/ against $DSJ_BASE"
        return 1
      fi
      git checkout "$DSJ_COMMIT" -- "${copied[@]}"
      echo "copied from $DSJ_COMMIT: ${copied[*]}"
      echo "copied=${copied[*]}" >> "$OUT/run.txt"
      echo "--- git log -1 $DSJ_COMMIT (the commit the e2e files are copied from)"
      git log -1 --format=fuller "$DSJ_COMMIT"
      ;;
    *)
      echo "DSJ_MODE is $DSJ_MODE, which is none of commit, merge-main and base"
      return 1
      ;;
  esac
  ran_at=$(git rev-parse HEAD)
  echo "--- git log -1 HEAD (the tree the spec runs at)"
  git log -1 --format=fuller HEAD
  echo "--- git status --short"
  git status --short
  echo "ran_at=$ran_at" >> "$OUT/run.txt"
  if [ ! -f "$DSJ_SPEC" ]; then
    echo "the tree at $ran_at holds no $DSJ_SPEC"
    return 1
  fi
  sha256sum "$DSJ_SPEC" | tee -a "$OUT/run.txt"

  # 2. Go and Bun, at the versions the tree pins, each held to the digest it pins beside it.
  phase tools "Go and Bun, as the tree pins them"
  dockerfile=packages/daemon/docker/worker.Dockerfile
  go_version=$(awk -F= '$1 == "ARG GO_VERSION" { print $2; exit }' "$dockerfile")
  go_sha256=$(awk -F= '$1 == "ARG GO_SHA256" { print $2; exit }' "$dockerfile")
  if ! [[ $go_version =~ ^[0-9]+\.[0-9]+(\.[0-9]+)?$ && $go_sha256 =~ ^[0-9a-f]{64}$ ]]; then
    echo "$dockerfile pins no ARG GO_VERSION and ARG GO_SHA256 this run reads: [$go_version] [$go_sha256]"
    return 1
  fi
  bun_version=$(tr -d '[:space:]' < .bun-version)
  # The tree's one reader of .github/ci-tools.yaml, as .github/actions/setup-bun reads it. It reads
  # the manifest with python3's yaml, which the image carries.
  . .github/scripts/ci-tools.sh
  bun_row_version=$(ci_tools_field bun-linux-x64 version)
  bun_sha256=$(ci_tools_digest bun-linux-x64)
  if [ "$bun_row_version" != "$bun_version" ]; then
    echo ".github/ci-tools.yaml's bun-linux-x64 row pins Bun [$bun_row_version], not .bun-version's $bun_version"
    return 1
  fi
  echo "go=$go_version sha256 $go_sha256 (the tarball)" | tee -a "$OUT/run.txt"
  echo "bun=$bun_version sha256 $bun_sha256 (the binary)" | tee -a "$OUT/run.txt"
  curl -fsSL --retry 3 -o "$S/tools/go.tgz" "https://go.dev/dl/go${go_version}.linux-amd64.tar.gz"
  echo "$go_sha256  $S/tools/go.tgz" | sha256sum -c -
  tar -C "$S/tools" -xzf "$S/tools/go.tgz"
  rm -f "$S/tools/go.tgz"
  go version
  curl -fsSL --retry 3 -o "$S/tools/bun.zip" "https://github.com/oven-sh/bun/releases/download/bun-v${bun_version}/bun-linux-x64.zip"
  unzip -q -o "$S/tools/bun.zip" -d "$S/tools"
  ci_tools_verify bun-linux-x64 "$S/tools/bun-linux-x64/bun" "$(ci_tools_source_name bun-linux-x64 primary)"
  mv "$S/tools/bun-linux-x64/bun" "$S/tools/bin/bun"
  ln -sf bun "$S/tools/bin/bunx"
  rm -rf "$S/tools/bun.zip" "$S/tools/bun-linux-x64"
  bun --version
  node --version
  ls /ms-playwright

  # 3. The builds the harness reads: the JavaScript workspace, the server, the contracts and the
  #    web app. run-server.sh builds ./dispatch-e2e again and the harness runs the connections
  #    command with `go run`; building both here first leaves their packages in the cache. The web
  #    app is the test build, spelled out because the checkout may predate build:web:test.
  phase install "bun install"
  bun install --frozen-lockfile --ignore-scripts
  phase server "go build (packages/envoy)"
  (cd packages/envoy && go build -tags testhooks -o ./dispatch-e2e ./cmd/dispatch && go build -o /dev/null ./internal/dispatch/store/cmd/connections)
  cd packages/dispatch
  phase contracts "build:contracts"
  bun run build:contracts
  phase web "build:web (test build)"
  DISPATCH_TEST_HOOKS=1 bun --bun run build:web
  disk

  # With --client, that commit's web client too, built in a tree of its own from that tree's own
  # install, which the harness then serves in place of this tree's: e2e/run-server.sh reads
  # DISPATCH_E2E_SERVER_WEB_DIST before DISPATCH_E2E_WEB_DIST.
  client_dist=""
  if [ -n "$DSJ_CLIENT" ]; then
    phase client-checkout "checkout of the client, $DSJ_CLIENT"
    git init -q "$S/client"
    git -C "$S/client" remote add origin "$DSJ_REPO_URL"
    git -C "$S/client" fetch -q --depth 1 origin "$DSJ_CLIENT"
    git -C "$S/client" checkout -q --detach "$DSJ_CLIENT"
    echo "--- git log -1 $DSJ_CLIENT (the commit whose web client the harness serves)"
    git -C "$S/client" log -1 --format=fuller HEAD
    phase client-install "bun install (the client's tree)"
    (cd "$S/client" && bun install --frozen-lockfile --ignore-scripts)
    phase client-contracts "build:contracts (the client's tree)"
    (cd "$S/client/packages/dispatch" && bun run build:contracts)
    phase client-web "build:web (the client's tree)"
    (cd "$S/client/packages/dispatch" && bun --bun run build:web)
    client_dist=$S/client/packages/dispatch/web/dist
    if [ ! -f "$client_dist/index.html" ]; then
      echo "the client's build:web wrote no $client_dist/index.html"
      return 1
    fi
    disk
  fi

  # 4. The spec, alone.
  phase playwright "playwright"
  export DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin
  export PLAYWRIGHT_JSON_OUTPUT_NAME="$OUT/report.json"
  export PLAYWRIGHT_HTML_OUTPUT_DIR="$OUT/playwright-report"
  export PLAYWRIGHT_HTML_OPEN=never
  [ -z "$client_dist" ] || export DISPATCH_E2E_SERVER_WEB_DIST=$client_dist
  # shellcheck disable=SC2054 # the commas separate the reporters of one --reporter option
  cmd=(bunx playwright test --config e2e/playwright.config.ts "--project=$DSJ_PROJECT" --workers=1
    --reporter=list,json,html,./e2e/failure-reporter.ts)
  [ -z "$DSJ_GREP" ] || cmd+=(--grep "$DSJ_GREP")
  cmd+=("${DSJ_SPEC#packages/dispatch/}")
  echo "cwd: $PWD"
  echo "command=DISPATCH_E2E_PG_BIN=$DISPATCH_E2E_PG_BIN ${client_dist:+DISPATCH_E2E_SERVER_WEB_DIST=$client_dist }${cmd[*]}" | tee -a "$OUT/run.txt"
  set +e
  "${cmd[@]}" 2>&1 | tee "$OUT/playwright-output.txt"
  status=${PIPESTATUS[0]}
  set -e
  echo "playwright_status=$status" >> "$OUT/run.txt"
  echo "PLAYWRIGHT EXIT STATUS: $status"
  mv e2e/test-results "$OUT/test-results" 2> /dev/null || true
  disk

  # 5. Each row, with its errors and every attachment, read from the JSON report.
  phase rows "rows"
  if [ ! -s "$OUT/report.json" ]; then
    echo "Playwright wrote no JSON report"
    return 0
  fi
  python3 - "$OUT/report.json" << 'PY' | tee "$OUT/rows.txt" || echo "the rows could not be read from report.json"
import base64, json, re, sys
report = json.load(open(sys.argv[1]))
ansi = re.compile(r"\x1b\[[0-9;?]*[A-Za-z]")
def walk(suite):
    for child in suite.get("suites", []) or []:
        yield from walk(child)
    for spec in suite.get("specs", []) or []:
        for test in spec.get("tests", []):
            yield spec, test
print("STATS", json.dumps(report.get("stats", {})))
for top in report.get("suites", []):
    for spec, test in walk(top):
        for result in test.get("results", []):
            print(f"\n##### ROW [{test.get('projectName')}] {spec['title']}")
            print(f"##### status={result.get('status')} outcome={test.get('status')} retry={result.get('retry')} duration_ms={result.get('duration')}")
            for error in result.get("errors", []) or []:
                print("##### ERROR:\n" + ansi.sub("", error.get("message") or error.get("value") or json.dumps(error)))
            for att in result.get("attachments", []) or []:
                body = att.get("body")
                text = base64.b64decode(body).decode("utf-8", "replace") if body is not None else f"(file {att.get('path')})"
                print(f"----- attachment: {att.get('name')} ({att.get('contentType')})")
                print(text)
for error in report.get("errors", []) or []:
    print("REPORT ERROR:\n" + ansi.sub("", error.get("message") or json.dumps(error)))
PY
}

steps 2>&1 | tee "$OUT/job.log"
worked=${PIPESTATUS[0]}
if [ "$worked" -ne 0 ]; then
  stage=$(cat "$OUT/stage" 2> /dev/null || echo start)
  echo "stopped=$stage, exit $worked" >> "$OUT/run.txt"
  echo "THE RUN STOPPED IN STAGE $stage, EXIT $worked"
fi

# 6. The report directory, as one tarball, with the pod's own credential, which no process's
#    arguments carry.
token() {
  curl -sS -H 'Metadata-Flavor: Google' \
    "http://${GCE_METADATA_HOST:-metadata.google.internal}/computeMetadata/v1/instance/service-accounts/default/token" |
    jq -r .access_token
}
object="$DSJ_OUT_PREFIX/$DSJ_RUN/report.tgz"
if tar -C "$OUT" -czf "$S/report.tgz" . &&
  name=$(jq -rn --arg n "$object" '$n|@uri') &&
  stored=$(curl -sS -f --retry 3 -X POST --data-binary @"$S/report.tgz" -H 'Content-Type: application/gzip' \
    -H @/dev/fd/3 "https://storage.googleapis.com/upload/storage/v1/b/$DSJ_OUT_BUCKET/o?uploadType=media&name=$name" \
    3< <(printf 'Authorization: Bearer %s\n' "$(token)")); then
  echo "UPLOADED: gs://$DSJ_OUT_BUCKET/$object#$(jq -r .generation <<< "$stored")"
  exit 0
fi
echo "the upload of gs://$DSJ_OUT_BUCKET/$object failed"
exit 1
