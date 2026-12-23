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

const proofLib = join(import.meta.dir, "live-daemon-proof.sh");
const natsLib = join(import.meta.dir, "nats-server.sh");
const fn = scriptFunctions(proofLib, natsLib);
const assignment = scriptAssignments(proofLib);
const helperGuard = nameMissingHelpers(proofLib);
const scratch = temporaryDirectories("require-nats-server-test");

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

test("a build whose module pins another release is refused, with no server left", () => {
  const run = requireNatsServer(null, "v2.15.9");
  expect(run.code).toBe(1);
  expect(run.out).toContain("go.mod pins nats-server v2.15.4, and this run asks for v2.15.9");
  expect(run.out).toContain("could not build nats-server v2.15.9");
  expect(run.builds).toEqual([]);
  expect(existsSync(run.nats)).toBe(false);
});
