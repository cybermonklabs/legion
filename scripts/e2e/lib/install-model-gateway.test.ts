import { beforeAll, describe, expect, test } from "bun:test";
import { existsSync, mkdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";

// The key command install-model-gateway.sh writes, against a fake hawk-token first on PATH. The
// fake appends its pid to FAKE_MINT_LOG (one line per mint), sleeps FAKE_MINT_SLEEP seconds, then
// by FAKE_MINT_MODE prints a JWT that expires in an hour (ok), fails the way the devbox wrapper
// does when its 9000 ms budget runs out (budget), fails at once on the login (refused), or is
// killed by a signal (killed).
const lib = import.meta.dir;
const dir = temporaryDirectory("install-model-gateway-test");
const bin = join(dir, "bin");
const operatorHome = join(dir, "operator-home");
beforeAll(() => {
  mkdirSync(bin);
  mkdirSync(operatorHome);
  writeFileSync(
    join(bin, "hawk-token"),
    `#!/usr/bin/env bash
printf '%s\\n' "$$" >>"$FAKE_MINT_LOG"
sleep "\${FAKE_MINT_SLEEP:-0}"
case "\${FAKE_MINT_MODE:-ok}" in
ok)
  payload=$(printf '{"exp":%s}' "$(($(date +%s) + 3600))" | base64 -w0 | tr '+/' '-_' | tr -d '=')
  printf 'eyJhbGciOiJub25lIn0.%s.c2ln\\n' "$payload"
  ;;
budget)
  echo "hawk-token: mint produced no token after 1 attempt(s) in 9021 ms of a 9000 ms budget; last stderr follows" >&2
  exit 1
  ;;
refused)
  echo "hawk-token: mint produced no token after 2 attempt(s) in 812 ms of a 9000 ms budget; last stderr follows" >&2
  echo "error: no usable hawk login: run hawk login" >&2
  exit 1
  ;;
killed) kill -KILL $$ ;;
esac
`,
    { mode: 0o755 }
  );
});

interface Fake {
  mode?: "ok" | "budget" | "refused" | "killed";
  sleep?: number;
  // A Legion pane's identity, as the Go tmux runtime sets it on the pane's environment.
  role?: string;
  generation?: string;
}
let installs = 0;
function env(mints: string, fake: Fake = {}) {
  return {
    PATH: `${bin}:${process.env.PATH}`,
    HOME: operatorHome,
    DBUS_SESSION_BUS_ADDRESS: "unix:path=/nonexistent/bus",
    LEGION_E2E_MODEL_GATEWAY_URL: "https://gateway.internal.example/anthropic",
    FAKE_MINT_LOG: mints,
    FAKE_MINT_MODE: fake.mode ?? "ok",
    FAKE_MINT_SLEEP: String(fake.sleep ?? 0),
    ...(fake.role === undefined ? {} : { LEGION_ROLE: fake.role }),
    ...(fake.generation === undefined ? {} : { LEGION_GENERATION: fake.generation }),
  };
}

// install writes a fresh profile's route, its preflight mint (with the given fake) included, and
// then removes the key that mint kept, so the next call finds the cache cold (the state the kept
// key's expiry leaves).
function install(fake: Fake = {}) {
  const run = join(dir, `install-${++installs}`);
  const home = join(run, "omp-home");
  mkdirSync(join(home, ".omp"), { recursive: true });
  const mints = join(run, "mints");
  const dest = join(run, "model-gateway");
  const cache = join(run, "model-gateway-cache");
  const result = Bun.spawnSync(
    [
      "bash",
      join(lib, "install-model-gateway.sh"),
      "--profile",
      "legion-e2e-test",
      "--home",
      home,
      "--dest",
      dest,
      "--cache-dir",
      cache,
    ],
    { env: env(mints, fake) }
  );
  expect(result.exitCode).toBe(0);
  rmSync(join(cache, "hawk-token.key"));
  writeFileSync(mints, "");
  return { run, dest, cache, mints, keyCommand: result.stdout.toString().trim() };
}

// call runs the key command as Oh My Pi does, in a pane's own working directory.
async function call(keyCommand: string, cwd: string, mints: string, fake: Fake = {}) {
  mkdirSync(cwd, { recursive: true });
  const started = performance.now();
  const child = Bun.spawn(["/bin/sh", "-c", `exec ${keyCommand}`], {
    cwd,
    env: env(mints, fake),
    stdout: "pipe",
    stderr: "pipe",
  });
  const [code, stdout] = await Promise.all([child.exited, new Response(child.stdout).text()]);
  return { code, stdout: stdout.trim(), ms: performance.now() - started };
}

const mintCount = (mints: string) => readFileSync(mints, "utf8").split("\n").filter(Boolean).length;

describe("the model gateway key command", () => {
  test("mints once for a wave of callers that finds the kept key expired, and serves them all", async () => {
    const { run, mints, keyCommand } = install();
    const calls = await Promise.all(
      [1, 2, 3, 4, 5].map((n) => call(keyCommand, join(run, `pane-${n}`), mints, { sleep: 1 }))
    );

    expect(mintCount(mints)).toBe(1);
    for (const c of calls) expect(c.code).toBe(0);
    expect(new Set(calls.map((c) => c.stdout)).size).toBe(1);
    expect(calls[0].stdout).toMatch(/^[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+$/);
  });

  test("records an agent that starved apart from one whose login was refused or whose mint was killed", async () => {
    const { run, dest, mints, keyCommand } = install();
    const outcome = async (name: string, fake: Fake) => {
      const c = await call(keyCommand, join(run, name), mints, fake);
      return [c.code, c.stdout];
    };

    // What Oh My Pi sees is the same for each, which is why the run itself cannot tell them apart.
    expect(await outcome("starved", { mode: "budget" })).toEqual([1, ""]);
    expect(await outcome("refused", { mode: "refused" })).toEqual([1, ""]);
    expect(await outcome("killed", { mode: "killed" })).toEqual([1, ""]);
    // The record does: one line a call, in the order the calls were made, split into its fields.
    const lines = readFileSync(join(dest, "hawk-token.calls"), "utf8").trimEnd().split("\n");
    expect(lines).toHaveLength(3);
    const [starved, refused, killed] = lines.map((line) => line.split("\t"));
    expect(starved?.[2]).toBe(join(run, "starved"));
    expect(starved?.[4]).toBe("timeout");
    expect(starved?.[5]).toContain("9021 ms of a 9000 ms budget");
    expect(refused?.[4]).toBe("failed");
    expect(refused?.[5]).toContain(
      "hawk-token exited 1 without a key: error: no usable hawk login"
    );
    // A signal is no login problem: it is recorded as killed, apart from a refused login.
    expect(killed?.[4]).toBe("killed");
  });

  test("records the agents of one issue, which share its workspace, by their Legion pane", async () => {
    const { run, dest, mints, keyCommand } = install();
    const workspace = join(run, "issue-workspace");
    // The tester's mint fails, and the architect's call in the same directory is served after it.
    await call(keyCommand, workspace, mints, { mode: "refused", role: "tester", generation: "1" });
    await call(keyCommand, workspace, mints, { role: "architect", generation: "2" });

    const record = readFileSync(join(dest, "hawk-token.calls"), "utf8");
    expect(record).toContain(
      `\t${workspace}\ttester/1\tfailed\thawk-token exited 1 without a key: error: no usable hawk login`
    );
    expect(record).toContain("\tarchitect/2\tserved\t");

    // `legion controller start` sets LEGION_ROLE=controller and no generation; a harness sets
    // neither.
    await call(keyCommand, join(run, "controller"), mints, { role: "controller" });
    await call(keyCommand, join(run, "harness"), mints);
    const fields = readFileSync(join(dest, "hawk-token.calls"), "utf8")
      .split("\n")
      .filter(Boolean)
      .map((l) => l.split("\t"));
    expect(fields.every((f) => f.length === 6 && f.every(Boolean))).toBe(true);
    expect(fields.at(-2)?.[3]).toBe("controller");
    expect(fields.at(-1)?.[3]).toBe("-");
  });

  test("gives up on a mint that outlasts the caller, and on the wait behind it, before Oh My Pi's ten seconds", async () => {
    const { run, dest, mints, keyCommand } = install();
    // Real time throughout: the deadline under test is the key command's own wall clock, in another
    // process, which no fake timer reaches. The second caller starts 300 ms after the first, so it
    // can take the lock the first releases when its mint is stopped with only a few hundred
    // milliseconds left: too little to mint.
    const calls = await Promise.all([
      call(keyCommand, join(run, "pane-1"), mints, { sleep: 12 }),
      Bun.sleep(300).then(() => call(keyCommand, join(run, "pane-2"), mints, { sleep: 12 })),
    ]);

    expect(mintCount(mints)).toBe(1);
    for (const c of calls) {
      expect([c.code, c.stdout]).toEqual([1, ""]);
      expect(c.ms).toBeLessThan(10_000);
    }
    const record = readFileSync(join(dest, "hawk-token.calls"), "utf8");
    expect(record).toContain("\ttimeout\tthe mint ran past the call's 9500 ms");
    expect(record).toContain("for another call's mint");
  }, 30_000);

  test("exempts the installer's preflight mint from the deadline, for hawk-token's first-run build", () => {
    // Real time: the deadline is the key command's own wall clock, in another process.
    const started = performance.now();
    install({ sleep: 11 });
    expect(performance.now() - started).toBeGreaterThan(11_000);
  }, 30_000);

  test("keeps the installer's preflight out of the record, and says why it got no key once", () => {
    const run = join(dir, "preflight-refused");
    mkdirSync(join(run, "omp-home", ".omp"), { recursive: true });
    const result = Bun.spawnSync(
      [
        "bash",
        join(lib, "install-model-gateway.sh"),
        "--profile",
        "legion-e2e-test",
        "--home",
        join(run, "omp-home"),
        "--dest",
        join(run, "model-gateway"),
        "--cache-dir",
        join(run, "model-gateway-cache"),
      ],
      { env: env(join(run, "mints"), { mode: "refused" }) }
    );

    expect(result.exitCode).toBe(1);
    expect(result.stderr.toString()).toContain(
      "the preflight got no gateway key: hawk-token key command: no key (failed): hawk-token exited 1 without a key: error: no usable hawk login"
    );
    // The preflight is no agent, so the record leaves it out.
    expect(existsSync(join(run, "model-gateway", "hawk-token.calls"))).toBe(false);
  });

  test("the profile's config.yml raises Oh My Pi's tool_call handler limit to 120 s, so AskGate's review fits inside it", () => {
    const { run } = install();
    const config = Bun.YAML.parse(
      readFileSync(join(run, "omp-home/.omp/profiles/legion-e2e-test/agent/config.yml"), "utf8")
    ) as { extensionHandlers?: { toolCallTimeoutMs?: unknown } };
    expect(config.extensionHandlers?.toolCallTimeoutMs).toBe(120_000);
  });

  test("the profile's config.yml shuts Oh My Pi's first-run setup wizard, which would hold an interactive session", () => {
    const { run } = install();
    const config = Bun.YAML.parse(
      readFileSync(join(run, "omp-home/.omp/profiles/legion-e2e-test/agent/config.yml"), "utf8")
    ) as { startup?: unknown };
    expect(config.startup).toEqual({ setupWizard: false });
  });
});
