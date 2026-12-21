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

// lib/live-daemon-proof.sh's require_nats_server, with lib/nats-server.sh's two ways to a server,
// over stand-ins: fetch-ci-tool.sh records what it was asked for and writes a nats-server of
// v2.15.3, standing for a nats-server row that pins another release than packages/envoy's, and
// `go` answers for a packages/envoy whose go.mod pins nats-server v2.15.4, this file's nats_pin,
// and records each build, writing a nats-server of that version. Each written nats-server prints
// its version. Nothing is fetched or compiled. build_nats_server runs go through the log guard,
// which nats-server.sh sources when it is sourced, so the harness sources the real guard first.
const proofLib = join(import.meta.dir, "live-daemon-proof.sh");
const natsLib = join(import.meta.dir, "nats-server.sh");
const logGuard = join(import.meta.dir, "..", "..", "..", ".github", "scripts", "ci-log-guard.sh");
const fn = scriptFunctions(proofLib, natsLib);
const assignment = scriptAssignments(proofLib);
const helperGuard = nameMissingHelpers(proofLib);
const scratch = temporaryDirectories("require-nats-server-test");

/** Runs require_nats_server with `asks` as the caller's nats_version, or with none, and with
 *  `pin` in place of this file's own nats_pin and nats_version where it is given. */
function requireNatsServer(asks: string | null, pin?: string) {
  const dir = scratch();
  const bin = join(dir, "bin");
  mkdirSync(bin);
  const builds = join(dir, "builds");
  const fetches = join(dir, "fetches");
  const fetch = join(dir, "fetch-ci-tool.sh");
  writeFileSync(
    fetch,
    `#!/bin/sh
printf '%s\\n' "$*" >>${JSON.stringify(fetches)}
mkdir -p "$(dirname "$2")"
printf '#!/bin/sh\\necho "nats-server: v2.15.3"\\n' >"$2"
chmod +x "$2"
`
  );
  chmodSync(fetch, 0o755);
  // The go that build_nats_server asks for its GOROOT, the pin and the build: it names its own
  // directory as GOROOT's bin, answers the pin of a packages/envoy whose go.mod names v2.15.4, and
  // writes a nats-server of that version where it is asked to build one.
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
. ${JSON.stringify(logGuard)}
${fn("note")}
${fn("fail")}
${fn("fetch_nats_release")}
${fn("build_nats_server")}
${fn("require_nats_server")}
nats_server_fetch=${JSON.stringify(fetch)}
${pin === undefined ? assignment("nats_version") : `nats_version=${pin}`}
${pin === undefined ? assignment("nats_pin") : `nats_pin=${pin}`}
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
    fetches: existsSync(fetches) ? readFileSync(fetches, "utf8").trimEnd().split("\n") : [],
    nats: join(dir, "work", "bin", "nats-server"),
  };
}

test("a caller that asks for the release the row pins gets that release fetched", () => {
  const run = requireNatsServer("v2.15.3");
  expect({ code: run.code, builds: run.builds, fetches: run.fetches, out: run.out }).toMatchObject({
    code: 0,
    builds: [],
    fetches: [`nats-server ${run.nats}`],
  });
  expect(run.out).toContain(`nats_bin=${run.nats}`);
  expect(run.out).toContain("nats-server: v2.15.3");
});

test("a caller that asks for a release the row does not pin is refused, with no server left", () => {
  const run = requireNatsServer("v2.15.2");
  expect(run.code).toBe(1);
  expect(run.out).toContain(
    "the nats-server row of .github/ci-tools.yaml gives nats-server: v2.15.3, and this run asks for v2.15.2"
  );
  expect(run.out).toContain("could not fetch nats-server v2.15.2");
  expect(existsSync(run.nats)).toBe(false);
});

test("a caller that names no release gets envoy's pin built in packages/envoy, held to its go.mod", () => {
  const run = requireNatsServer(null);
  expect({ code: run.code, fetches: run.fetches, out: run.out }).toMatchObject({
    code: 0,
    fetches: [],
  });
  expect(run.builds).toHaveLength(1);
  expect(run.builds[0]).toContain(`build -o ${run.nats} github.com/nats-io/nats-server/v2`);
  expect(run.out).toContain("nats-server: v2.15.4");
});

// require_nats_server builds only where the caller's release is this file's nats_pin, so the
// build's own refusal of a module that pins another release is driven here: a run whose nats_pin
// is a release the stand-in go does not answer for packages/envoy.
test("a build whose module pins another release is refused, with no server left", () => {
  const run = requireNatsServer(null, "v2.15.9");
  expect(run.code).toBe(1);
  expect(run.out).toContain("go.mod pins nats-server v2.15.4, and this run asks for v2.15.9");
  expect(run.out).toContain("could not build nats-server v2.15.9");
  expect(run.builds).toEqual([]);
  expect(existsSync(run.nats)).toBe(false);
});
