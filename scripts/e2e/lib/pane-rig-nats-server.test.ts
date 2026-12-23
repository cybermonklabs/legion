import { expect, test } from "bun:test";
import { chmodSync, existsSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import {
  expectNoMissingHelpers,
  nameMissingHelpers,
  scriptAssignments,
  scriptFunctions,
} from "./script-functions";

// lib/pane-rig.sh's pane_rig_services, up to the start of its nats-server, with lib/nats-server.sh's
// build_nats_server, over a stand-in `go` that answers for a packages/envoy whose go.mod requires
// nats-server v2.15.4, pane_rig_nats_version, and records each build, writing a nats-server that
// prints that version. The stand-in start_process records the server it was handed and ends the
// run there. Nothing is fetched, compiled or started.
const paneRig = join(import.meta.dir, "pane-rig.sh");
const natsLib = join(import.meta.dir, "nats-server.sh");
const fn = scriptFunctions(paneRig, natsLib);
const assignment = scriptAssignments(paneRig);
const helperGuard = nameMissingHelpers(paneRig);
const scratch = temporaryDirectories("pane-rig-nats-server-test");

// A box can carry a nats-server of its own, on PATH or at /usr/local/bin, which may be the stock
// release, so the rig builds and starts the one packages/envoy links, the nats-server fork's
// release, wherever it runs. The run puts a nats-server stand-in first on PATH, which records any
// run of it, so a rig that takes its server from PATH fails here on any box; one that takes
// /usr/local/bin's fails on a box that has one, as the development boxes do.
test("pane_rig_services builds the nats-server packages/envoy links and starts that build", () => {
  const dir = scratch();
  const bin = join(dir, "bin");
  mkdirSync(bin);
  mkdirSync(join(dir, "root", "packages", "envoy"), { recursive: true });
  const builds = join(dir, "builds");
  const started = join(dir, "started");
  const pathRan = join(dir, "path-server-ran");
  writeFileSync(
    join(bin, "nats-server"),
    `#!/bin/sh
printf '%s\\n' "$0 $*" >>${JSON.stringify(pathRan)}
echo "nats-server: v2.15.4"
`,
    { mode: 0o755 }
  );
  writeFileSync(
    join(bin, "go"),
    `#!/bin/sh
case "$*" in
  *"env GOROOT"*) echo ${JSON.stringify(dir)} ;;
  *"list -m"*) echo v2.15.4 ;;
  *" build "*)
    printf '%s\\n' "$*" >>${JSON.stringify(builds)}
    out= prev=
    for a in "$@"; do [ "$prev" = -o ] && out=$a; prev=$a; done
    mkdir -p "$(dirname "$out")"
    printf '#!/bin/sh\\necho "nats-server: v2.15.4"\\n' >"$out"
    chmod +x "$out" ;;
  *) echo "go stand-in: $*" >&2; exit 1 ;;
esac
`
  );
  chmodSync(join(bin, "go"), 0o755);
  const work = join(dir, "work");
  const run = Bun.spawnSync(
    [
      "bash",
      "-c",
      `set -euo pipefail
${helperGuard}
begin() { :; }
note() { printf '%s\\n' "$*"; }
fail() { printf 'fail: %s\\n' "$*" >&2; exit 1; }
start_process() { printf '%s\\n' "$2" >${JSON.stringify(started)}; exit 0; }
${fn("build_nats_server")}
${fn("pane_rig_services")}
${assignment("pane_rig_nats_version")}
root=${JSON.stringify(join(dir, "root"))}
work=${JSON.stringify(work)}
evidence=${JSON.stringify(join(dir, "evidence"))}
pane_rig_services`,
    ],
    { env: { ...process.env, PATH: `${bin}:${process.env.PATH ?? ""}` } }
  );
  const out = run.stdout.toString();
  const err = run.stderr.toString();
  expectNoMissingHelpers(out, err);
  const server = join(work, "bin", "nats-server");
  expect({
    code: run.exitCode,
    err,
    builds: existsSync(builds) ? readFileSync(builds, "utf8") : "",
    started: existsSync(started) ? readFileSync(started, "utf8") : "",
    pathRan: existsSync(pathRan) ? readFileSync(pathRan, "utf8") : "",
  }).toEqual({
    code: 0,
    err: "",
    builds: `-C ${join(dir, "root", "packages", "envoy")} build -o ${server} github.com/nats-io/nats-server/v2\n`,
    started: `${server}\n`,
    pathRan: "",
  });
});
