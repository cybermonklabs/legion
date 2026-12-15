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

// lib/live-daemon-proof.sh's require_nats_server, with lib/nats-server.sh's builds, over stand-ins:
// go-build-module.sh records what it was asked to build and writes a nats-server that prints its
// version, and `go` answers for a packages/envoy whose go.mod pins nats-server v2.15.1. Nothing is
// fetched or compiled.
const proofLib = join(import.meta.dir, "live-daemon-proof.sh");
const natsLib = join(import.meta.dir, "nats-server.sh");
const fn = scriptFunctions(proofLib, natsLib);
const assignment = scriptAssignments(proofLib);
const helperGuard = nameMissingHelpers(proofLib);
const scratch = temporaryDirectories("require-nats-server-test");

/** Runs require_nats_server with `asks` as the caller's nats_version, or with none. */
function requireNatsServer(asks: string | null) {
  const dir = scratch();
  const bin = join(dir, "bin");
  mkdirSync(bin);
  const builds = join(dir, "builds");
  const module = join(dir, "go-build-module.sh");
  writeFileSync(
    module,
    `#!/bin/sh
printf '%s\\n' "$*" >>${JSON.stringify(builds)}
mkdir -p "$(dirname "$4")"
printf '#!/bin/sh\\necho "nats-server: %s"\\n' "$2" >"$4"
chmod +x "$4"
`
  );
  chmodSync(module, 0o755);
  // The go that build_nats_server asks for its GOROOT and the pin: it names its own directory as
  // GOROOT's bin, and answers the pin of a packages/envoy whose go.mod names v2.15.1.
  writeFileSync(
    join(bin, "go"),
    `#!/bin/sh
case "$*" in
  *"env GOROOT"*) echo ${JSON.stringify(dir)} ;;
  *"list -m"*) echo v2.15.1 ;;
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
${fn("build_nats_version")}
${fn("build_nats_server")}
${fn("require_nats_server")}
nats_server_build_module=${JSON.stringify(module)}
${assignment("nats_version")}
${assignment("nats_pin")}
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

test("a caller that asks for a release other than envoy's pin gets that release built", () => {
  const run = requireNatsServer("v2.15.3");
  expect({ code: run.code, builds: run.builds, out: run.out }).toMatchObject({
    code: 0,
    builds: [
      `github.com/nats-io/nats-server/v2 v2.15.3 github.com/nats-io/nats-server/v2 ${run.nats}`,
    ],
  });
  expect(run.out).toContain(`nats_bin=${run.nats}`);
  expect(run.out).toContain("nats-server: v2.15.3");
});

test("a caller that names no release gets envoy's pin, held to packages/envoy's go.mod", () => {
  const run = requireNatsServer(null);
  expect({ code: run.code, builds: run.builds, out: run.out }).toMatchObject({
    code: 0,
    builds: [
      `github.com/nats-io/nats-server/v2 v2.15.1 github.com/nats-io/nats-server/v2 ${run.nats}`,
    ],
  });
  expect(run.out).toContain("nats-server: v2.15.1");
});
