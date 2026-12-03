#!/usr/bin/env bash
# Boots a published Legion worker image's own daemon, by digest, on isolated non-empty state, and
# checks one case's expectation. The release workflow runs the cases named in the boot recipe.
# This script writes evidence. The release's result step writes the boot result.
#
#   LEGION_BOOT_IMAGE=<repository>@sha256:<64 hex> bash scripts/e2e/test-daemon-image-boot.sh <case>
#
# Cases, each with what it seeds and what it expects of the one process it starts:
#   released-image-serves-and-retires-task  held catch-ups; pass: Ready, operator auth, restored held
#                                           rows, and the controller's start task confirmed and retired
#   held-read-unblocked      the same rows behind a read gate that logs each held row a read-only
#                            transaction reads and waits on nothing; pass, the gate having seen them all
#   held-read-blocked        the same gate waiting on a lock the driver holds; the first process fails
#                            at `read held catch-ups`, with the blocked query read off pg_stat_activity
#   withheld-confirmation    the same rows; the scripted agent acknowledges the task and never starts
#                            its turn; fails at the task stage
#   empty-store              no seed; fails at the restoration stage
#   old-admission-blocked    held rows and a new issue whose insert into dispatch_issues sleeps 32 s;
#                            the first process fails at `list Dispatch issues for admission` (an
#                            image whose admission reconcile is bound by the 30 s boot budget)
#   admission-delayed-serves the same delay; pass (an image whose admission bound is wider)
#
# The subject is the image's /opt/legion/bin/legion, started once with --restart no as
# `legion start` in front of a shell prelude that links the image's own pi-legion and pi-envoy into
# its OMP profile (the tmux plugin gate's contract probe reads the manifest there). The run's tmux
# runtime is the image's own; the pane's agent is lib/image-boot-agent.py, named as LEGION_OMP_PATH,
# which registers and answers the worker stream as a scripted agent. Before the qualifying process,
# a setup process of the same image migrates the empty store with the image's own path and serves
# once; the script stops it, the driver seeds the case, and the qualifying process starts over that
# store. A process the container runtime restarted, or a second start, never passes.
#
# Isolation: every container is on one `docker network create --internal` network with no route out.
# PostgreSQL 18 and NATS 2.15.1 are the CI copies by digest; a holder container owns the network
# namespace the driver and both daemon processes share, and maps api.github.com and
# uploads.github.com to its loopback, where the driver serves GitHub's REST API over TLS from a
# certificate authority made for the run. The subject trusts that authority alone (SSL_CERT_FILE,
# and SSL_CERT_DIR at an empty directory). Dispatch and Envoy's listener are the driver's stand-ins on
# that loopback; the daemon's database role is no superuser, so the held-read gate's row-level
# security applies to it. No credential, store or queue of any deployment enters the run.
#
# The driver (packages/daemon/internal/daemon/image_boot_fixture_live_test.go) is built from a
# `git archive` of the revision the image's org.opencontainers.image.revision label names, and of no
# other, with that one file copied in, so the seed is written by the subject's own record package.
# The revision must be a commit of this checkout's git. LEGION_BOOT_SOURCE, when set, is only a check
# of the label: a value that differs refuses the run, since a seed of another revision is no seed of
# this image. The build is offline (GOPROXY=off, GOTOOLCHAIN=local): every module the revision's
# go.work and go.work.sum name must already be in the host's module cache, which
# `go -C <archive>/packages/daemon mod download` fills beforehand where it is not.
#
# Inputs: LEGION_BOOT_IMAGE (required); LEGION_BOOT_SOURCE (optional, must equal the image's label);
# LEGION_BOOT_HELD_ROWS (default 6); LEGION_BOOT_WAIT_SECONDS (each bounded wait, default 420);
# LEGION_BOOT_EVIDENCE_DIR (default a fresh directory under TMPDIR, kept and printed).
# Network: the host pulls the pinned images by digest; every container of the run is on the
# internal network or on none, and the driver's build reads no network.
# Needs docker, git, go, jq and tar. Exit 0: the case's expectation held. Exit 1: it did not, or
# the run failed. Exit 2: an input the run refuses.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
case_name=${1:-}
refuse() { echo "REFUSED: $*" >&2; exit 2; }
fail() { echo "FAIL: $*" >&2; exit 1; }
note() { echo "   $*"; }

case "$case_name" in
released-image-serves-and-retires-task | held-read-unblocked | admission-delayed-serves) expect=pass ;;
held-read-blocked) expect=fail:boot:held-restore ;;
old-admission-blocked) expect=fail:boot:admission ;;
withheld-confirmation) expect=fail:task ;;
empty-store) expect=fail:restoration ;;
*) refuse "name a case: released-image-serves-and-retires-task, held-read-unblocked, held-read-blocked, withheld-confirmation, empty-store, old-admission-blocked or admission-delayed-serves" ;;
esac
image=${LEGION_BOOT_IMAGE:-}
[[ "$image" =~ ^[a-z0-9][a-z0-9./_-]*@sha256:[0-9a-f]{64}$ ]] ||
  refuse "LEGION_BOOT_IMAGE must name the image by digest, <repository>@sha256:<64 hex>, not '$image'"
held_rows=${LEGION_BOOT_HELD_ROWS:-6}
wait_seconds=${LEGION_BOOT_WAIT_SECONDS:-420}
[[ "$held_rows" =~ ^[1-9][0-9]*$ ]] || refuse "LEGION_BOOT_HELD_ROWS must be a positive number"
[[ "$wait_seconds" =~ ^[1-9][0-9]*$ ]] || refuse "LEGION_BOOT_WAIT_SECONDS must be a positive number"
for tool in docker git go jq tar; do
  command -v "$tool" >/dev/null || fail "$tool is not on PATH"
done
docker version --format '{{.Server.Version}}' >/dev/null || fail "docker answers no server"

# The pinned images: PostgreSQL 18, debian:trixie-slim for the holder and the driver, and NATS
# (lib/nats-image.sh reads testnats.HubImage), each a CI copy by digest (.github/ci-images.yaml).
pg_image=ghcr.io/cybermonklabs/legion/ci@sha256:979bccfde35445db618c65107d27d08c6c21339d8dc3ad4c830c6633947be0e4
base_image=ghcr.io/cybermonklabs/legion/ci@sha256:f6b08b09a05725f9431502d3b5714f5c4576e82c1a84fa1debe0c24a7e0c3ec4
# shellcheck source-path=SCRIPTDIR source=lib/nats-image.sh
. "$root/scripts/e2e/lib/nats-image.sh"

run=${LEGION_BOOT_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/legion-image-boot.XXXXXXXX")}
mkdir -p "$run"
work=$(mktemp -d "${TMPDIR:-/tmp}/legion-image-boot-build.XXXXXXXX")
prefix="legion-imageboot-$$-$(od -An -N3 -tx1 /dev/urandom | tr -d ' \n')"
net=$prefix-net
pg=$prefix-pg
nats=$prefix-nats
holder=$prefix-ns
driver=$prefix-driver
setup=$prefix-setup
subject=$prefix-subject
state_volume=$prefix-state
project="IB$(od -An -N4 -tu4 /dev/urandom | tr -d ' ' | cut -c1-6)"

cleanup() {
  local name
  for name in "$subject" "$setup" "$driver" "$holder" "$nats" "$pg"; do
    docker rm -f "$name" >/dev/null 2>&1 || true
  done
  docker volume rm "$state_volume" >/dev/null 2>&1 || true
  docker network rm "$net" >/dev/null 2>&1 || true
  echo "evidence: $run (build tree: $work)"
}
trap cleanup EXIT

echo "== case $case_name (expect $expect), project $project"
mkdir -p "$run"/{config,tls/certdir,agent,agent-out,turn,control,out,driver}
chmod 0755 "$run" "$run"/{config,tls,tls/certdir,agent,turn,control,driver}
chmod 0777 "$run/agent-out" "$run/out"

echo "== identity"
docker pull --quiet "$image" >/dev/null || fail "could not pull $image"
docker image inspect "$image" >"$run/out/image-inspect.json"
revision=$(jq -r '.[0].Config.Labels["org.opencontainers.image.revision"] // ""' "$run/out/image-inspect.json")
[[ "$revision" =~ ^[0-9a-f]{40}$ ]] || refuse "the image's org.opencontainers.image.revision label names no 40-hex commit"
if [ -n "${LEGION_BOOT_SOURCE:-}" ] && [ "$LEGION_BOOT_SOURCE" != "$revision" ]; then
  refuse "LEGION_BOOT_SOURCE $LEGION_BOOT_SOURCE is not the image's own revision $revision; the seed is built from the label alone"
fi
source_revision=$revision
git -C "$root" cat-file -e "$source_revision^{commit}" 2>/dev/null ||
  refuse "the image's revision $source_revision is not a commit of $root; fetch it first"
note "image $image, id $(jq -r '.[0].Id' "$run/out/image-inspect.json"), revision $revision"

echo "== driver"
# The seed revision is read back from the archive the driver is built from (its pax commit id), so
# the verdict holds that archive, and not this script's variable, to the image's label.
git -C "$root" archive --format=tar "$source_revision" go.work go.work.sum packages/daemon packages/envoy >"$work/source.tar"
seed_revision=$(git get-tar-commit-id <"$work/source.tar") || fail "the driver's archive names no commit"
tar -x -C "$work" -f "$work/source.tar"
printf '%s\n' "$seed_revision" >"$run/out/seed-revision"
cp "$root/packages/daemon/internal/daemon/image_boot_fixture_live_test.go" "$work/packages/daemon/internal/daemon/"
CGO_ENABLED=0 GOPROXY=off GOTOOLCHAIN=local go -C "$work/packages/daemon" test -c -tags e2e -o "$run/driver/imageboot.test" ./internal/daemon ||
  fail "the driver did not build offline from $source_revision with the fixture file copied in; if a module is missing, run go -C $work/packages/daemon mod download and run again"
sha256sum "$root/packages/daemon/internal/daemon/image_boot_fixture_live_test.go" "$root/scripts/e2e/lib/image-boot-agent.py" \
  "$root/scripts/e2e/test-daemon-image-boot.sh" "$root/scripts/e2e/lib/image-boot-verdict.jq" >"$run/out/recipe.sha256"
note "built from $source_revision; recipe hashes in $run/out/recipe.sha256"

echo "== network and services"
admin_password=$(od -An -N16 -tx1 /dev/urandom | tr -d ' \n')
daemon_password=$(od -An -N16 -tx1 /dev/urandom | tr -d ' \n')
docker network create --internal "$net" >/dev/null
docker run -d --name "$pg" --network "$net" --network-alias postgres --cpus 2 --memory 2g \
  --mount type=tmpfs,destination=/var/lib/postgresql \
  -e POSTGRES_USER=fixture -e POSTGRES_PASSWORD="$admin_password" -e POSTGRES_DB=postgres \
  "$pg_image" -c log_lock_waits=on -c deadlock_timeout=1s >/dev/null
docker run -d --name "$nats" --network "$net" --network-alias nats "$nats_image" \
  nats-server -js -sd /tmp/jetstream -p 4222 >/dev/null
docker run -d --init --name "$holder" --network "$net" \
  --add-host api.github.com:127.0.0.1 --add-host uploads.github.com:127.0.0.1 "$base_image" sleep infinity >/dev/null
for i in $(seq 1 80); do
  docker exec "$pg" pg_isready -h 127.0.0.1 -p 5432 -U fixture -d postgres >/dev/null 2>&1 && break
  [ "$i" = 80 ] && fail "PostgreSQL never became ready"
  sleep 0.5
done
# The daemon's role owns its database and is no superuser: a superuser bypasses row-level security,
# and the held-read gate is a row-level policy.
docker exec -i "$pg" psql -v ON_ERROR_STOP=1 -q -U fixture -d postgres >/dev/null <<SQL
create role legion login password '$daemon_password' nosuperuser nobypassrls;
create database legion owner legion;
SQL
docker volume create "$state_volume" >/dev/null
docker run --rm --network none -v "$state_volume:/state" --entrypoint chown "$base_image" 1000:1000 /state

cp "$root/scripts/e2e/lib/image-boot-agent.py" "$run/agent/omp"
chmod 0755 "$run/agent/omp"
echo immediate >"$run/agent/mode"

docker run -d --name "$driver" --network "container:$holder" \
  -v "$run:/fixture" --entrypoint /fixture/driver/imageboot.test \
  -e LEGION_E2E_IMAGE_BOOT_DIR=/fixture -e LEGION_E2E_IMAGE_BOOT_CASE="$case_name" \
  -e LEGION_E2E_IMAGE_BOOT_PROJECT="$project" -e LEGION_E2E_IMAGE_BOOT_HELD_ROWS="$held_rows" \
  -e LEGION_E2E_IMAGE_BOOT_WAIT_SECONDS="$wait_seconds" \
  -e LEGION_E2E_IMAGE_BOOT_ADMIN_DSN="postgres://fixture:$admin_password@postgres:5432/legion?sslmode=disable" \
  -e LEGION_E2E_IMAGE_BOOT_DAEMON_DSN="postgres://legion:$daemon_password@postgres:5432/legion?sslmode=disable" \
  -e LEGION_E2E_NATS_URL=nats://nats:4222 \
  "$base_image" -test.run '^TestImageBootFixture$' -test.v -test.count=1 -test.timeout=90m >/dev/null

# await FILE WHAT: waits for out/FILE, failing when the driver exits first or the wait runs out.
await() {
  for _ in $(seq 1 $((wait_seconds * 2))); do
    [ -s "$run/out/$1" ] && return 0
    [ "$(docker inspect -f '{{.State.Running}}' "$driver")" = true ] || {
      docker logs "$driver" >"$run/out/driver.log" 2>&1 || true
      fail "the driver exited before $2; see $run/out/driver.log"
    }
    sleep 0.5
  done
  fail "the driver wrote no $1 within ${wait_seconds}s ($2)"
}
await fixtures-ready.json "its stand-ins served"

# The subject's container: the image by digest, its own user, the run's namespace, the run's
# authority alone, the real gh, git and jj the image carries for the daemon's own tool reads
# (/opt/legion/bin holds their pane wrappers), the scripted agent, and a prelude that links the
# image's own plugins into the OMP profile before it execs the image's daemon.
# shellcheck disable=SC2016 # the prelude expands $HOME and $profile in the subject's own shell
prelude='set -eu
for profile in "$HOME/.omp" "$HOME/.omp/profiles/legion"; do
  mkdir -p "$profile/plugins/node_modules/@sjawhar"
  ln -sfn /opt/legion/pi-legion "$profile/plugins/node_modules/@sjawhar/pi-legion"
  ln -sfn /opt/legion/pi-envoy "$profile/plugins/node_modules/@sjawhar/pi-envoy"
done
exec /opt/legion/bin/legion start --config /fixture/config/legion.yaml'
start_subject() {
  docker run -d --init --restart no --name "$1" --network "container:$holder" \
    -v "$state_volume:/home/legion/legion-state" \
    -v "$run/config:/fixture/config:ro" -v "$run/tls:/fixture/tls:ro" -v "$run/agent:/fixture/agent:ro" \
    -v "$run/agent-out:/fixture/agent-out" -v "$run/turn:/fixture/turn:ro" \
    -e LEGION_OMP_PATH=/fixture/agent/omp -e LEGION_GH_PATH=/usr/local/bin/gh \
    -e LEGION_GIT_PATH=/usr/bin/git -e LEGION_JJ_PATH=/usr/local/bin/jj \
    -e SSL_CERT_FILE=/fixture/tls/ca.pem -e SSL_CERT_DIR=/fixture/tls/certdir \
    --entrypoint /bin/sh "$image" -c "$prelude" >/dev/null
}
# watch NAME DONE EXITED: until the driver writes out/DONE, writes control/EXITED once the process
# NAME has stopped running.
watch() {
  # The driver's own waits after the start: readiness, then the task's delivery, each up to
  # LEGION_BOOT_WAIT_SECONDS, and three minutes of confirmation and retirement.
  for _ in $(seq 1 $((wait_seconds * 6 + 360))); do
    [ -s "$run/out/$2" ] && return 0
    if [ "$(docker inspect -f '{{.State.Running}}' "$1")" != true ] && [ ! -e "$run/control/$3" ]; then
      : >"$run/control/$3"
    fi
    [ "$(docker inspect -f '{{.State.Running}}' "$driver")" = true ] || break
    sleep 0.5
  done
  [ -s "$run/out/$2" ]
}

echo "== setup process (migrates the empty store; not the qualifying start)"
start_subject "$setup"
: >"$run/control/setup-started"
watch "$setup" setup.json setup-exited || true
docker logs "$setup" >"$run/out/setup.log" 2>&1 || true
jq -e '.ready == true' "$run/out/setup.json" >/dev/null 2>&1 ||
  fail "the setup process never served; see $run/out/setup.log"
docker stop -t 30 "$setup" >/dev/null
note "setup exited $(docker inspect -f '{{.State.ExitCode}}' "$setup") on its stop"
case "$case_name" in withheld-confirmation) echo withhold >"$run/agent/mode" ;; *) echo complete >"$run/agent/mode" ;; esac
: >"$run/control/setup-stopped"
await seeded.json "it seeded the case"
note "seed: $(jq -c '{heldRows, issues, obstruction}' "$run/out/seeded.json")"

echo "== qualifying process (started once)"
start_subject "$subject"
starts=1
: >"$run/control/boot-started"
watch "$subject" driver-done.json boot-exited || true
running=$(docker inspect -f '{{.State.Running}}' "$subject")
exit_code=null
[ "$running" = true ] || exit_code=$(docker inspect -f '{{.State.ExitCode}}' "$subject")
docker inspect "$subject" >"$run/out/subject-inspect.json"
docker logs "$subject" >"$run/out/subject.log" 2>&1 || true
docker top "$subject" -eo pid,args >"$run/out/subject-top.txt" 2>&1 || true
[ "$running" = true ] && docker stop -t 30 "$subject" >/dev/null
for _ in $(seq 1 120); do
  [ "$(docker inspect -f '{{.State.Running}}' "$driver")" = true ] || break
  sleep 0.5
done
docker logs "$driver" >"$run/out/driver.log" 2>&1 || true
docker logs "$pg" >"$run/out/postgres.log" 2>&1 || true
docker logs "$nats" >"$run/out/nats.log" 2>&1 || true
driver_exit=$(docker inspect -f '{{if .State.Running}}running{{else}}{{.State.ExitCode}}{{end}}' "$driver")
[ -s "$run/out/observed.json" ] || echo '{}' >"$run/out/observed.json"

# The database's own evidence: each held row the gate saw a read-only transaction read, and each
# delayed admission insert.
gate_reads=$( (grep -o 'fixture held read row [0-9]*' "$run/out/postgres.log" || true) | sort -u | wc -l | tr -d ' ')
admission_delays=$(grep -c 'fixture admission insert delayed' "$run/out/postgres.log" || true)
# The first process's own last word: the error `legion start` exits with, in whichever form the
# image prints it, or the last line naming one of the two stages this run obstructs.
exit_error=$( (grep -E 'legion start: |read held catch-ups|list Dispatch issues for admission' "$run/out/subject.log" || true) | tail -1)

jq -n \
  --arg case "$case_name" --arg expect "$expect" --arg ref "$image" --arg seedRevision "$seed_revision" \
  --slurpfile inspect "$run/out/image-inspect.json" --slurpfile container "$run/out/subject-inspect.json" \
  --slurpfile seeded "$run/out/seeded.json" --slurpfile observed "$run/out/observed.json" \
  --argjson starts "$starts" --argjson exitCode "$exit_code" --arg running "$running" --arg exitError "$exit_error" \
  --argjson gateReads "$gate_reads" --argjson admissionDelays "${admission_delays:-0}" --arg driverExit "$driver_exit" '
  ($inspect[0][0]) as $i | ($container[0][0]) as $c | ($observed[0]) as $o | ($seeded[0]) as $s
  | {
      case: $case, expect: $expect,
      image: {ref: $ref, digest: ($ref | sub("^.*@"; "")), repoDigests: ($i.RepoDigests // []), imageId: $i.Id,
              containerImageId: $c.Image, revision: ($i.Config.Labels["org.opencontainers.image.revision"] // ""),
              seedRevision: $seedRevision,
              platform: "\($i.Os)/\($i.Architecture)"},
      process: {starts: $starts, restartCount: $c.RestartCount, running: ($running == "true"), exitCode: $exitCode, exitError: $exitError},
      seed: {heldRows: $s.heldRows, issues: $s.issues, project: $s.project},
      obstruction: ($s.obstruction + ($o.obstruction // {}) + {evidence: (if $s.obstruction.kind == "admission-insert-delay" then $admissionDelays
                                                                          elif ($s.obstruction.kind | startswith("held-read")) then $gateReads else 0 end)}),
      ready: $o.ready,
      restoration: (if $o.restoration then $o.restoration + {gateReads: $gateReads} else null end),
      task: $o.task,
      fixture: (($o.fixture // {}) + {driverExit: ($driverExit | tonumber? // $driverExit)})
    }' >"$run/out/observations.json"

echo "== verdict"
jq -c -f "$root/scripts/e2e/lib/image-boot-verdict.jq" "$run/out/observations.json" | tee "$run/out/verdict.json"
if jq -e '.held' "$run/out/verdict.json" >/dev/null; then
  echo "image boot $case_name: HELD ($expect)"
  exit 0
fi
echo "image boot $case_name: NOT HELD (expected $expect); see $run/out/verdict.json" >&2
exit 1
