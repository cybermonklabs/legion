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

// lib/live-daemon-proof.sh's require_nats_server, with lib/nats-server.sh's build_nats_server,
// over a stand-in `go` that answers for a packages/envoy whose go.mod requires nats-server
// v2.15.4, this file's nats_version, and records each build, writing a nats-server of that
// version, which prints its version. Nothing is fetched or compiled.
const proofLib = join(import.meta.dir, "live-daemon-proof.sh");
const natsLib = join(import.meta.dir, "nats-server.sh");
const fn = scriptFunctions(proofLib, natsLib);
const assignment = scriptAssignments(proofLib);
const helperGuard = nameMissingHelpers(proofLib);
const scratch = temporaryDirectories("require-nats-server-test");

/** Runs require_nats_server with `asks` as the caller's nats_version, or with this file's own
 *  nats_version where it is null. */
function requireNatsServer(asks: string | null) {
  const dir = scratch();
  const bin = join(dir, "bin");
  mkdirSync(bin);
  const builds = join(dir, "builds");
  // The go that build_nats_server asks for its GOROOT, the required version and the build: it
  // names its own directory as GOROOT's bin, answers the requirement of a packages/envoy whose
  // go.mod names v2.15.4, and writes a nats-server of that version where it is asked to build one.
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
  const call = asks === null ? "require_nats_server" : `nats_version=${asks} require_nats_server`;
  const run = Bun.spawnSync(
    [
      "bash",
      "-c",
      `set -euo pipefail
${helperGuard}
${fn("note")}
${fn("fail")}
${fn("build_nats_server")}
${fn("require_nats_server")}
${assignment("nats_version")}
${assignment("check")}
nats_envoy=${JSON.stringify(join(dir, "envoy"))}
work=${JSON.stringify(join(dir, "work"))}
${call}
echo "nats_bin=$nats_bin"`,
    ],
    {
      env: {
        ...process.env,
        LEGION_E2E_NATS_BIN: "",
        PATH: `${bin}:${process.env.PATH ?? ""}`,
      },
    }
  );
  const out = run.stdout.toString();
  const err = run.stderr.toString();
  expectNoMissingHelpers(out, err);
  return {
    code: run.exitCode,
    out: `${out}${err}`,
    builds: existsSync(builds) ? readFileSync(builds, "utf8").trimEnd().split("\n") : [],
    nats: join(dir, "work", "bin", "nats-server"),
  };
}

test("a caller that names no release gets the server packages/envoy links built there", () => {
  const run = requireNatsServer(null);
  expect(run.code).toBe(0);
  expect(run.builds).toHaveLength(1);
  expect(run.builds[0]).toContain(`build -o ${run.nats} github.com/nats-io/nats-server/v2`);
  expect(run.out).toContain(`nats_bin=${run.nats}`);
  expect(run.out).toContain("nats-server: v2.15.4");
});

// The build is the only way to a server: a caller that asks for a release packages/envoy does not
// require is refused by the build's own check, before anything is built.
test("a caller that asks for a release packages/envoy does not require is refused, with no server left", () => {
  const run = requireNatsServer("v2.15.3");
  expect(run.code).toBe(1);
  expect(run.out).toContain("go.mod pins nats-server v2.15.4, and this run asks for v2.15.3");
  expect(run.out).toContain("could not build nats-server v2.15.3");
  expect(run.builds).toEqual([]);
  expect(existsSync(run.nats)).toBe(false);
});
