import { expect, test } from "bun:test";
import { mkdirSync, writeFileSync } from "node:fs";
import path from "node:path";
import {
  calls,
  ENDED_AT_BOUND_S,
  refused,
  rigAssignment,
  rigFunctions,
  run,
  scenes,
} from "./rig-docker-harness";
import { scriptFunctions, shellQuote } from "./script-functions";

const scene = scenes("single-node-docker");
const singleNodeFunctions = scriptFunctions(
  path.join(import.meta.dir, "..", "single-node-acceptance.sh")
);

// single-node-acceptance.sh's own Docker calls, after it chose Docker: each ends at its bound and
// refuses when the daemon stops answering.
const singleNodeDaemon = `[ ! -e "$STATE/silent" ] || exec sleep 600
case "$1 $2" in
  "image inspect") case $3 in
      -f) echo c0ffee ;;
      *) [ -e "$STATE/built" ] || { echo "Error response from daemon: No such image: $3" >&2; exit 1; } ;;
    esac ;;
  "build "*) touch "$STATE/built" ;;
esac`;

function singleNodeScript(dir: string, body: string, wait: string, serviceWait = "300"): string {
  return `${rigAssignment("rig_docker_wait")}
rig_docker_wait=${wait} rig_service_wait=${serviceWait} rig_build_wait=600 rig_backend=docker
work=${shellQuote(path.join(dir, "work"))} evidence=$work/evidence source_root=$work
pg_container=pg-test rig_postgres_id=cid rig_postgres_creating= listener_container=listener-test
compose_project=legion-sna-test envoy_compose_file=$work/compose.yml
envoy_compose_started= envoy_compose_answered= dispatch_identity_listener_env=(ENVOY_OIDC_ISSUER=x)
port_nats= port_listener= review_app_id=1 run_word=test nats_host=127.0.0.2
fail() { printf 'fail: %s\\n' "$*" >>"$LOG"; exit 1; }
note() { :; }
sleep() { :; }
git() { case $* in *rev-parse*) echo c0ffee ;; esac; }
free_port() { local n=40000; [ ! -f "$STATE/port" ] || read -r n <"$STATE/port"; echo $((n + 1)) >"$STATE/port"; echo $((n + 1)); }
until_true() { shift 2; "$@"; }
listener_answers() { :; }
cat() { if [ $# = 0 ]; then command cat; else echo secret; fi; }
${["rig_on_docker", "rig_docker", "rig_psql"].map(rigFunctions).join("\n")}
${body}
echo end >>"$LOG"`;
}

test("single-node's teardown ends at its bound and reports what it could not remove when the daemon stops answering", () => {
  const dir = scene(singleNodeDaemon);
  writeFileSync(path.join(dir, "state/silent"), "");
  const ran = run(
    dir,
    singleNodeScript(
      dir,
      `${["remove_container", "remove_postgres", "envoy_compose", "remove_envoy"].map(singleNodeFunctions).join("\n")}
envoy_compose_started=1 envoy_compose_answered=1
remove_postgres; echo "remove_postgres $?" >>"$LOG"
remove_envoy; echo "remove_envoy $?" >>"$LOG"`,
      "0.1",
      "0.1"
    )
  );
  expect({
    withinBounds: ran.code !== null,
    results: ran.lines.filter((line) => line.startsWith("remove_")),
  }).toEqual({ withinBounds: true, results: ["remove_postgres 1", "remove_envoy 1"] });
});

test("build_envoy_image refuses an image inspect that does not answer, and builds only an image docker says it lacks", () => {
  const silent = scene(singleNodeDaemon);
  writeFileSync(path.join(silent, "state/silent"), "");
  const quiet = run(
    silent,
    singleNodeScript(
      silent,
      `${singleNodeFunctions("build_envoy_image")}\nbuild_envoy_image`,
      "0.5"
    )
  );
  const lacking = scene(singleNodeDaemon);
  const built = run(
    lacking,
    singleNodeScript(lacking, `${singleNodeFunctions("build_envoy_image")}\nbuild_envoy_image`, "5")
  );
  expect({
    quiet: {
      code: quiet.code,
      built: calls(quiet.lines).includes("docker build"),
      refused: refused(quiet),
    },
    lacking: { code: built.code, calls: calls(built.lines) },
  }).toEqual({
    quiet: { code: 1, built: false, refused: 1 },
    lacking: { code: 0, calls: ["docker image", "docker build", "docker image", "end"] },
  });
});

test("counter_db ends at its bound when the daemon stops answering", () => {
  const dir = scene(singleNodeDaemon);
  writeFileSync(path.join(dir, "state/silent"), "");
  const ran = run(
    dir,
    singleNodeScript(
      dir,
      `${singleNodeFunctions("counter_db")}\ncounter_db 'select 1' || echo "counter_db $?" >>"$LOG"`,
      "0.5"
    )
  );
  expect({ withinBound: ran.seconds < ENDED_AT_BOUND_S, lines: ran.lines.slice(-2) }).toEqual({
    withinBound: true,
    lines: ["counter_db 137", "end"],
  });
});

test("start_envoy's compose up ends at its bound and leaves whether compose answered unknown", () => {
  const dir = scene(singleNodeDaemon);
  const compose = path.join(dir, "work/packages/envoy/deploy/compose");
  mkdirSync(compose, { recursive: true });
  writeFileSync(path.join(compose, "single-node.compose.yml"), "");
  writeFileSync(path.join(dir, "state/silent"), "");
  const ran = run(
    dir,
    singleNodeScript(
      dir,
      `${["envoy_compose", "start_envoy"].map(singleNodeFunctions).join("\n")}
build_envoy_image() { :; }
trap 'echo "started=\${envoy_compose_started} answered=\${envoy_compose_answered}" >>"$LOG"' EXIT
start_envoy`,
      "1",
      "1"
    )
  );
  expect({
    withinBound: ran.code !== null && ran.seconds < ENDED_AT_BOUND_S,
    // started=1 says the run reached compose up, and an unset answered says its bound killed it
    // (137): neither needs the fake to start and log its call on a loaded host.
    refused: refused(ran),
    compose: ran.lines.at(-1),
  }).toEqual({
    withinBound: true,
    refused: 1,
    compose: "started=1 answered=",
  });
});
