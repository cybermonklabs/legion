import { beforeAll, expect } from "bun:test";
import { randomUUID } from "node:crypto";
import {
  copyFileSync,
  existsSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  realpathSync,
  statSync,
  writeFileSync,
} from "node:fs";
import { dirname, isAbsolute, join } from "node:path";
import { hostGate, hostTool } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled } from "@legion/test-fixtures/wait";

const envoy = join(import.meta.dir, "..", "..", "..", "packages", "envoy");
const bash = hostTool("bash");
const go = hostTool("go");
const gate = hostGate({ programs: ["bash", "go"] });
const scratch = temporaryDirectories("nats-host");
let goCache = "";
let goModCache = "";

beforeAll(() => {
  if (gate.missing) return;
  if (go === null) throw new Error("the host gate requires go");
  const caches = Bun.spawnSync([go, "env", "GOCACHE", "GOMODCACHE"], {
    cwd: envoy,
    stdout: "pipe",
    stderr: "pipe",
  });
  if (caches.exitCode !== 0) {
    throw new Error(
      `go env GOCACHE GOMODCACHE: ${caches.stdout.toString()}${caches.stderr.toString()}`
    );
  }
  [goCache = "", goModCache = ""] = caches.stdout.toString().trim().split("\n");
});

type Fixture = {
  dir: string;
  module: string;
  caller: string;
  library: string;
};

type ClaimResult = {
  status: number;
  out: string;
  err: string;
};

// Keep the library at its real location within the copied module: BASH_SOURCE, not this test's
// checkout, must select the sources that claim_nats_host builds. Copy build metadata verbatim.
function fixture(): Fixture {
  const dir = realpathSync(scratch());
  const module = join(dir, "checkout", "packages", "envoy");
  const caller = join(dir, "caller");
  const library = join(module, "scripts", "lib", "nats-host.sh");
  const files = [
    "go.mod",
    "go.sum",
    "go.work",
    "go.work.sum",
    "scripts/lib/nats-host.sh",
    "internal/testnats/cmd/loopbackhost/main.go",
    ...readdirSync(join(envoy, "internal", "testport"))
      .filter((name) => name.endsWith(".go") && !name.endsWith("_test.go"))
      .map((name) => join("internal", "testport", name)),
  ];
  for (const file of files) {
    const destination = join(module, file);
    mkdirSync(dirname(destination), { recursive: true });
    copyFileSync(join(envoy, file), destination);
  }
  mkdirSync(caller);
  mkdirSync(join(dir, "tmp"));
  return { dir, module, caller, library };
}

async function claim(from: Fixture, binDir: string): Promise<ClaimResult> {
  if (bash === null || go === null) throw new Error("the host gate requires bash and go");
  const child = Bun.spawn(
    [
      bash,
      "-c",
      `set -euo pipefail
. "$LIBRARY"
trap release_nats_host EXIT
trap 'exit 143' TERM
claim_nats_host "$BIN_DIR"
printf 'bin=%s\\nhost=%s\\nowner=%s\\n' "$nats_host_bin" "$nats_host" "$$"
if [[ -n "$CLAIM_DIR" ]]; then
  printf 'claim=%s\\n' "$(<"$CLAIM_DIR/$nats_host")"
fi
`,
    ],
    {
      cwd: from.caller,
      env: {
        PATH: `${dirname(go)}:${process.env.PATH ?? ""}`,
        HOME: process.env.HOME,
        LIBRARY: from.library,
        BIN_DIR: binDir,
        // ClaimDir is deliberately shared even when TMPDIR differs (testport/claim.go).
        CLAIM_DIR:
          process.platform === "linux" ? `/tmp/legion-loopback-hosts-${process.getuid?.()}` : "",
        GOWORK: join(from.module, "go.work"),
        GOCACHE: goCache,
        GOMODCACHE: goModCache,
        GOPATH: join(from.dir, "go-path"),
        TMPDIR: join(from.dir, "tmp"),
      },
      stdin: "ignore",
      stdout: "pipe",
      stderr: "pipe",
    }
  );
  try {
    const [status, out, err] = await settled(
      "the copied nats-host library to build, claim and release with the real helper",
      Promise.all([
        child.exited,
        new Response(child.stdout).text(),
        new Response(child.stderr).text(),
      ])
    );
    return { status, out, err };
  } finally {
    if (child.exitCode === null && child.signalCode === null) {
      child.kill("SIGTERM");
      await settled("the helper shell to release its claim and exit", child.exited);
    }
  }
}

function expectClaim(result: ClaimResult, executable: string, module: string) {
  expect(result.status, `claim_nats_host printed:\n${result.out}${result.err}`).toBe(0);
  const binary = /^bin=(.+)$/m.exec(result.out)?.[1] ?? "";
  const host = /^host=(.+)$/m.exec(result.out)?.[1] ?? "";
  const owner = /^owner=(\d+)$/m.exec(result.out)?.[1] ?? "";
  expect(isAbsolute(binary), `the helper executable must be absolute: ${binary}`).toBe(true);
  expect(binary).toBe(executable);
  expect(statSync(binary).mode & 0o111, "the rebuilt helper is executable").not.toBe(0);
  expect(host).toMatch(/^127\.\d+\.\d+\.\d+$/);
  expect(owner).not.toBe("");
  if (process.platform === "linux") {
    expect(host).not.toBe("127.0.0.1");
    expect(result.out, "the real claim record names the claiming shell while it runs").toContain(
      `claim=${owner}\n`
    );
  } else {
    expect(host).toBe("127.0.0.1");
  }
  expect(existsSync(join(module, "loopbackhost")), "no binary is written in the module root").toBe(
    false
  );
}

gate.test("a relative helper directory builds and runs from the caller directory", async () => {
  const from = fixture();
  const relative = join("helpers", "nested");
  const result = await claim(from, relative);
  expectClaim(result, join(from.caller, relative, "loopbackhost"), from.module);
  expect(
    existsSync(join(from.module, "helpers")),
    "go -C must not put the caller's relative helper directory in the module"
  ).toBe(false);
});

gate.test("an existing loopbackhost executable is rebuilt before a claim", async () => {
  const from = fixture();
  const binDir = join(from.caller, "helpers");
  mkdirSync(binDir);
  const binary = join(binDir, "loopbackhost");
  const marker = `stale-loopbackhost-${randomUUID()}`;
  const executed = join(from.dir, "stale-executed");
  const stale = `#!/bin/sh\nprintf '%s\\n' ${JSON.stringify(marker)} >${JSON.stringify(executed)}\nexit 97\n`;
  writeFileSync(binary, stale, { mode: 0o755 });
  const result = await claim(from, binDir);
  expect(
    existsSync(executed),
    `the existing executable ran instead of being rebuilt (${marker}):\n${result.out}${result.err}`
  ).toBe(false);
  expectClaim(result, binary, from.module);
  expect(readFileSync(binary).equals(Buffer.from(stale)), "the stale executable was replaced").toBe(
    false
  );
});
