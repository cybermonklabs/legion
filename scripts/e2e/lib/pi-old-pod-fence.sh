#!/usr/bin/env bash
set -euo pipefail
exec python3 - "$@" <<'PY'
import hashlib
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile
import uuid


def fail(message):
    raise SystemExit(f'pi-old-pod-fence: {message}')


def run(args, *, data=None, env=None):
    result = subprocess.run(args, input=data, stdin=None if data is not None else subprocess.DEVNULL,
                            text=True, stdout=subprocess.PIPE, stderr=subprocess.PIPE, env=env)
    if result.returncode:
        fail(f'{" ".join(args[:5])}: exit {result.returncode}: {result.stderr.strip()}')
    return result.stdout


args = sys.argv[1:]
if len(args) != 5 or args[3] not in {'candidate', 'reclaims-control'}:
    fail('usage: pi-old-pod-fence.sh WORKSPACE PRODUCT_SHA QUALIFIED_DRIVER_SHA candidate|reclaims-control OUTPUT_DIRECTORY\nSet PUSH=1 only in the parent session to publish the unique scratch branch. Default: prepare only.')
workspace = str(Path(args[0]).resolve())
product, driver, selector = args[1:4]
output = Path(args[4]).resolve()
if output.exists():
    fail('OUTPUT_DIRECTORY must be new')
output.mkdir(parents=True, mode=0o700)


def git(*arguments, data=None, env=None):
    return run(['git', '-C', workspace, *arguments], data=data, env=env)


for value in [product, driver]:
    if not re.fullmatch('[0-9a-f]{40}', value):
        fail('product and driver must be full immutable lower-case commit SHAs')
    if git('rev-parse', '--verify', f'{value}^{{commit}}').strip() != value:
        fail('a supplied revision did not resolve to itself')
lib = 'scripts/e2e/lib'
owned = {'pi-old-pod-fence.sh', 'pi-old-pod-fence.Dockerfile', 'pi-old-pod-wire.py',
         'host-records-pi-old-pod-stage.ts', 'host-records-pi-old-pod-controller.ts'}
control_failure = 'An unsaved line of the old container entered SQL after its replacement took the session'
fixture_path = re.compile(r'(^|/)host-records[^/]*(/|$)')
removed = [f'0 {"0" * 40}\t{path}' for path in git('ls-tree', '-r', '--name-only', product, '--', 'scripts/e2e').splitlines()
           if fixture_path.search(path)]
entries = []
found = set()
for line in git('ls-tree', '-r', driver, '--', 'scripts/e2e').splitlines():
    path = line.split('\t')[1]
    if fixture_path.search(path) or (path.startswith(f'{lib}/') and Path(path).name in owned):
        entries.append(line)
        found.add(Path(path).name)
missing = owned - found
if missing:
    fail(f'qualified driver lacks owned source: {sorted(missing)}; integrate and qualify before preparing this workflow')
for revision, source, required in [(driver, 'host-records-pi-rows.ts', 'export function piEntries('),
                                   (driver, 'host-records-host.ts', 'export async function newRegistration('),
                                   (driver, 'host-records-relay-wire.ts', 'settled(session: string, words: string, floor = 0, ms'),
                                   (driver, 'host-records-stack.sh', '--host "$bind"'),
                                   (driver, 'host-records-pi-old-pod-stage.ts', 'dsnFile: /run/pi/sql-dsn'),
                                   (driver, 'host-records-pi-old-pod-controller.ts', control_failure),
                                   (product, 'rig.sh', 'start_held()'),
                                   (product, 'held-port.py', '"--host"')]:
    if required not in git('show', f'{revision}:{lib}/{source}'):
        fail(f'{revision[:10]} lacks required actual helper: {source}: {required}')
nonce = uuid.uuid4().hex[:12]
branch = f'scratch/INFRA-8612-tester-pi-old-pod-{selector}-{product[:10]}-{driver[:10]}-{nonce}'
session_id = os.environ.get('OMP_AGENT_ID')
if not session_id:
    fail('OMP_AGENT_ID must identify the parent tester session for scratch commit trailers')
trailers = f'\n\nLegion-Role: tester\nOmp-Session: {session_id}'
with tempfile.TemporaryDirectory(prefix='pi-old-pod-index.') as temporary:
    index = dict(os.environ, GIT_INDEX_FILE=f'{temporary}/index')
    git('read-tree', product, env=index)
    git('update-index', '--index-info', data=''.join(f'{line}\n' for line in removed + entries), env=index)
    fixture = git('commit-tree', git('write-tree', env=index).strip(), '-p', product, '-m',
                  f'scratch: actual isolated old/new Pi container proof{trailers}').strip()
    workflow = r'''name: Tester Pi whole-old-container fence
run-name: 'INFRA-8612 Pi old pod · @@SELECTOR@@ · @@PRODUCT@@'
on:
  push:
    branches: ['@@BRANCH@@']
permissions:
  contents: read
cache-mode: read
concurrency:
  group: ${{ github.workflow }}-${{ github.sha }}
  cancel-in-progress: false
jobs:
  proof:
    runs-on: ubuntu-24.04
    timeout-minutes: 45
    env:
      PRODUCT_SHA: '@@PRODUCT@@'
      DRIVER_SHA: '@@DRIVER@@'
      FIXTURE_SHA: '@@FIXTURE@@'
      SELECTOR: '@@SELECTOR@@'
      HOST_RECORDS_OLD_HOST_RECLAIMS: '@@RECLAIMS@@'
    steps:
      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1
        with:
          ref: '@@FIXTURE@@'
          fetch-depth: 0
          filter: blob:none
          persist-credentials: false
      - name: Record exact immutable inputs
        run: |
          mkdir -p "$RUNNER_TEMP/pi-old-pod"
          test "$GITHUB_REF" = 'refs/heads/@@BRANCH@@'
          test "$(git rev-parse HEAD)" = "$FIXTURE_SHA"
          git ls-tree -r HEAD > "$RUNNER_TEMP/pi-old-pod/source-tree.txt"
          git diff --raw --no-abbrev --no-renames "$PRODUCT_SHA" HEAD > "$RUNNER_TEMP/pi-old-pod/driver-entries.txt"
          python3 -c 'import os,pathlib,re; p=pathlib.Path(os.environ["RUNNER_TEMP"])/"pi-old-pod/driver-entries.txt"; assert all(re.match(r"scripts/e2e/(.*/)?(host-records|pi-old-pod)[^/]*(/|$)", x.split("\t",1)[1]) for x in p.read_text().splitlines())'
          printf '%s=%s\n' product "$PRODUCT_SHA" driver "$DRIVER_SHA" fixture "$FIXTURE_SHA" selector "$SELECTOR" workflow "$GITHUB_SHA" > "$RUNNER_TEMP/pi-old-pod/binding.txt"
      - uses: ./.github/actions/setup-bun
      - uses: actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e
        with:
          go-version-file: packages/daemon/go.mod
          go-download-base-url: https://go.dev/dl
          token: ''
          cache: false
      - name: Install runner prerequisites
        run: |
          sudo apt-get update >/dev/null
          sudo apt-get install -y --no-install-recommends tmux socat postgresql-client jq >/dev/null
          python3 -c 'import sys; assert sys.version_info >= (3,11)'
          docker version
      - run: bun install --frozen-lockfile --ignore-scripts
      - run: bun packages/contracts/scripts/gen-api.ts
      - name: Build exact fixture programs
        run: |
          b=$RUNNER_TEMP/bins; mkdir -p "$b"
          go -C packages/envoy build -o "$b/natsd" ./internal/testnats/cmd/natsd
          go -C packages/envoy build -o "$b/fixturebuckets" ./internal/testnats/cmd/fixturebuckets
          go -C packages/envoy build -o "$b/calloutd" ./internal/testnats/cmd/calloutd
          go -C packages/envoy build -ldflags '-X main.presenceIntervalBuild=2s' -o "$b/envoy-listener" ./cmd/listener
          go -C packages/envoy build -tags testhooks -o "$b/envoy-dispatch" ./cmd/dispatch
          go -C packages/envoy build -o "$b/dev-oidc-issuer" ./cmd/dev-oidc-issuer
          go -C packages/daemon build -o "$b/legion" ./cmd/legion
          sha256sum "$b"/* > "$RUNNER_TEMP/pi-old-pod/programs.sha256"
      - name: Prepare one pinned packed Pi image context
        run: |
          install=$RUNNER_TEMP/pi-install
          unset OMP_SESSION_SQL_DSN_FILE OMP_SESSION_SQL_DSN
          bash scripts/e2e/lib/host-records-pi-install.sh "$install"
          context=$RUNNER_TEMP/pi-image-context
          mkdir -p "$context/controller"
          cp -a "$install/omp" "$context/omp"
          cp -a "$install/head/plugin" "$context/plugin"
          cp "$(command -v bun)" "$context/bun"
          bun build --target=bun --outfile "$context/controller/stage.js" scripts/e2e/lib/host-records-pi-old-pod-stage.ts
          sha256sum "$context/controller/stage.js" "$context/bun" "$context/plugin/dist/envoy.js" > "$RUNNER_TEMP/pi-old-pod/image-inputs.sha256"
          cp "$install/pi-rig.json" "$RUNNER_TEMP/pi-old-pod/"
          cp "$install/head/plugin.sha256" "$RUNNER_TEMP/pi-old-pod/"
          printf 'HOST_RECORDS_PI_INSTALL_DIR=%s\n' "$install" >> "$GITHUB_ENV"
      - uses: docker/setup-buildx-action@f87e5991a6d7451dcb8d9637bfbc97413f497069
        with:
          driver-opts: |
            provenance-add-gha=false
            image=docker.io/moby/buildkit@sha256:cec9f139f45e93c5c69c60f8b07cfad9f43f4ef6b6a6cd917527fea5ff2e3dea
      - name: Build the no-volume Pi host image once
        id: image
        uses: docker/build-push-action@c3c9e263c25d99ce0380d002d59b67737d91b0dc
        env:
          BUILDX_METADATA_PROVENANCE: disabled
          DOCKER_BUILD_SUMMARY: 'false'
        with:
          context: ${{ runner.temp }}/pi-image-context
          file: scripts/e2e/lib/pi-old-pod-fence.Dockerfile
          platforms: linux/amd64
          load: true
          push: false
          provenance: false
          github-token: ''
          tags: host-records-pi-old-pod:${{ env.FIXTURE_SHA }}
          cache-from: type=gha,scope=pi-old-pod-host
      - name: Run the selected actual-container schedule
        env:
          HOST_RECORDS_PREBUILT_DIR: ${{ runner.temp }}/bins
        run: |
          set -euo pipefail
          pg=pi-old-pod-pg
          trap 'docker logs "$pg" > "$RUNNER_TEMP/pi-old-pod/postgres.log" 2>&1 || true; docker inspect "$pg" > "$RUNNER_TEMP/pi-old-pod/postgres-inspect.json" 2>&1 || true; docker rm -fv "$pg" >/dev/null 2>&1 || true' EXIT
          docker run -d --name "$pg" --cpus 2 --memory 2g --shm-size 1g -p 127.0.0.1::5432 -e POSTGRES_PASSWORD=host-records-private \
            ghcr.io/cybermonklabs/legion/ci@sha256:9521c4ab0b2ae31cd2bcd7463955935f0d0ed836af89895f74ecc708a3314442 postgres -c max_connections=400
          timeout 90s bash -c 'until docker exec pi-old-pod-pg pg_isready -h 127.0.0.1 -U postgres; do sleep 0.5; done'
          port=$(docker port "$pg" 5432/tcp)
          export LEGION_TEST_PG_DSN="postgres://postgres:host-records-private@127.0.0.1:${port##*:}/postgres?sslmode=disable"
          unset OMP_SESSION_SQL_DSN_FILE OMP_SESSION_SQL_DSN
          image=$(docker image inspect --format '{{.Id}}' "host-records-pi-old-pod:$FIXTURE_SHA")
          code=0
          timeout --kill-after=30s 20m bun scripts/e2e/lib/host-records-pi-old-pod-controller.ts \
            "$RUNNER_TEMP/pi-old-pod/run" "$pg" "$SELECTOR" "$image" || code=$?
          printf '%s\n' "$code" > "$RUNNER_TEMP/pi-old-pod/controller-exit.txt"
          if [ "$SELECTOR" = candidate ]; then
            test "$code" = 0
            jq -e '.verdict == "pass" and .complete == true and (.errors | length) == 0' "$RUNNER_TEMP/pi-old-pod/run/main.json"
          else
            test "$code" = 1
            jq -e '.verdict == "fail" and .complete == false and .observations.reclaims == true and (.errors | length) == 1 and .errors[0].phase == "proof" and .errors[0].message == "@@CONTROL_FAILURE@@"' "$RUNNER_TEMP/pi-old-pod/run/main.json"
            jq -e '(.leaked | length) > 0' "$RUNNER_TEMP/pi-old-pod/run/old-thawed-observation.json"
            jq -e '.first != null and .first.name != "SessionLeaseLostError"' "$RUNNER_TEMP/pi-old-pod/run/actual-no-old-save.json"
          fi
      - name: Preserve every outcome before cleanup
        if: always()
        run: |
          out=$RUNNER_TEMP/pi-old-pod
          mkdir -p "$out"
          if [ ! -f "$out/run/main.json" ]; then
            printf '{"verdict":"fail","complete":false,"errors":[{"phase":"workflow","error":"proof produced no main.json"}]}\n' > "$out/main.json"
          fi
          docker ps -a --no-trunc > "$out/remaining-containers.txt"
          docker ps -a --format '{{.ID}} {{.Names}}' | while read -r id name; do
            case $name in
              hr-pi-*) mkdir -p "$out/emergency-$id"; docker inspect "$id" > "$out/emergency-$id.json"; docker cp "$id:/evidence/." "$out/emergency-$id" || true; docker unpause "$id" >/dev/null 2>&1 || true; docker rm -fv "$id" >/dev/null || true ;;
            esac
          done
          tar --exclude='pi-old-pod/run/stack/bin' -czf "$RUNNER_TEMP/pi-old-pod.tgz" -C "$RUNNER_TEMP" pi-old-pod
          sha256sum "$RUNNER_TEMP/pi-old-pod.tgz"
      - if: always()
        uses: actions/upload-artifact@043fb46d1a93c77aae656e7c1c64a875d1fc6a0a
        with:
          name: tester-pi-old-pod-@@SELECTOR@@-@@PRODUCT@@
          path: ${{ runner.temp }}/pi-old-pod.tgz
          if-no-files-found: error
          retention-days: 7
  required:
    if: always()
    needs: [proof]
    runs-on: ubuntu-24.04
    timeout-minutes: 2
    steps:
      - env:
          RESULT: ${{ needs.proof.result }}
        run: test "$RESULT" = success
'''
    values = {'PRODUCT': product, 'DRIVER': driver, 'FIXTURE': fixture, 'SELECTOR': selector, 'CONTROL_FAILURE': control_failure,
              'RECLAIMS': '1' if selector == 'reclaims-control' else '0', 'BRANCH': branch}
    for key, value in values.items():
        workflow = workflow.replace(f'@@{key}@@', value)
    if '@@' in workflow:
        fail('workflow contains unfilled substitution marks')
    workflow_path = output / 'workflow.yaml'
    workflow_path.write_text(workflow)
    blob = git('hash-object', '-w', '--stdin', data=workflow).strip()
    git('update-index', '--add', '--cacheinfo', f'100644,{blob},.github/workflows/tester-pi-old-pod.yaml', env=index)
    head = git('commit-tree', git('write-tree', env=index).strip(), '-p', fixture, '-m',
               f'scratch: run {selector} Pi whole-container fencing proof{trailers}').strip()
preparation = {'state': 'prepared-not-pushed', 'product': product, 'driver': driver, 'fixture': fixture,
               'workflow': head, 'branch': branch, 'selector': selector,
               'workflowSHA256': hashlib.sha256(workflow.encode()).hexdigest(), 'driverFiles': len(entries)}
(output / 'preparation.json').write_text(json.dumps(preparation, indent=2) + '\n')
push = ['git', '-C', workspace, 'push', 'origin', f'{head}:refs/heads/{branch}']
if os.environ.get('PUSH') == '1':
    run(push)
    (output / 'manifest.json').write_text(json.dumps({**preparation, 'state': 'pushed'}, indent=2) + '\n')
    print(f'Pushed {branch}; manifest {output / "manifest.json"}')
else:
    print(f'Prepared only: {output / "preparation.json"}; no manifest until push succeeds. Parent launch command: ' + ' '.join(push))
PY
