import { beforeAll, describe, expect, setDefaultTimeout, test } from "bun:test";
import {
  mkdirSync,
  mkdtempSync,
  readdirSync,
  readFileSync,
  statSync,
  writeFileSync,
} from "node:fs";
import { join } from "node:path";
import { HANG_GUARD_MS } from "@legion/test-fixtures/hang-guard";
import { BUN_START_MS } from "@legion/test-fixtures/process-bounds";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { operatorDispatch } from "./operator-dispatch";

// The rows wait on files, processes or local servers, which a loaded machine slows. Their bound
// is a hang guard, not a verdict, for every row of this file that states none of its own.
setDefaultTimeout(HANG_GUARD_MS);

const dir = temporaryDirectory("operator-dispatch-test");

const home = join(dir, "home");
const profile = join(dir, "profile");
const cwd = join(dir, "cwd");
beforeAll(() => {
  for (const directory of [join(home, ".config", "legion"), profile, cwd]) {
    mkdirSync(directory, { recursive: true });
  }
  writeFileSync(
    join(home, ".config", "legion", "envoy.json"),
    JSON.stringify({
      dispatch: {
        enabled: true,
        serverUrl: "https://dispatch.internal.example/",
        token: "neutral-1",
      },
    })
  );
  writeFileSync(
    join(profile, "envoy.json"),
    JSON.stringify({
      dispatch: {
        enabled: true,
        serverUrl: "https://profile.internal.example",
        token: "profile-2",
      },
    })
  );
});

// A session whose Dispatch credential is the secrets broker's: DISPATCH_TOKEN_BROKER says this
// machine's own identity is the credential, so no bearer is read from any file or variable and
// what resolves is a DPoP-bound access token this command can hand on nothing of.
const brokerEnv = {
  HOME: home,
  DISPATCH_TOKEN_BROKER: "1",
  AGENT_SECRETS_URL: "http://broker.internal.example",
  AGENT_SECRETS_MACHINE_IDENTITY: "kubernetes",
  AGENT_SECRETS_MACHINE_TOKEN_FILE: "/var/run/secrets/exchange/token",
};

describe("operatorDispatch", () => {
  test("the neutral file's own server, with its own bearer", async () => {
    expect(await operatorDispatch({ HOME: home }, cwd)).toEqual({
      file: join(home, ".config", "legion", "envoy.json"),
      url: "https://dispatch.internal.example",
      token: "neutral-1",
    });
  });

  test("a named omp profile's file comes before the neutral one, as for every command", async () => {
    const env = { HOME: home, OMP_PROFILE: "work", PI_CODING_AGENT_DIR: profile };
    expect(await operatorDispatch(env, cwd)).toMatchObject({
      file: join(profile, "envoy.json"),
      token: "profile-2",
    });
  });

  test("a file's bearer never goes to the server DISPATCH_URL names instead", async () => {
    const env = { HOME: home, DISPATCH_URL: "https://other.internal.example" };
    await expect(operatorDispatch(env, cwd)).rejects.toThrow(
      "DISPATCH_URL names https://other.internal.example, but"
    );
    await expect(operatorDispatch(env, cwd)).rejects.not.toThrow(/neutral-1/);
  });

  test("nothing configured is off, saying why", async () => {
    expect(await operatorDispatch({ HOME: join(dir, "empty-home") }, cwd)).toEqual({
      file: join(dir, "empty-home", ".config", "legion", "envoy.json"),
      notice: `no envoy.json at ${join(dir, "empty-home", ".config", "legion", "envoy.json")}: Dispatch is off`,
    });
  });

  test("the secrets broker's credential is refused by name, the file's bearer being passed over", async () => {
    await expect(operatorDispatch(brokerEnv, cwd)).rejects.toThrow(
      "this machine's Dispatch credential is the access token it trades its own identity for at the secrets broker"
    );
    await expect(operatorDispatch(brokerEnv, cwd)).rejects.toThrow(
      `set DISPATCH_TOKEN, or write dispatch.token in ${join(home, ".config", "legion", "envoy.json")}, with DISPATCH_TOKEN_BROKER unset`
    );
    await expect(operatorDispatch(brokerEnv, cwd)).rejects.not.toThrow(/neutral-1/);
  });
});

/** The budget of a case, or a hook, that starts `bun` `starts` times, rather than Bun's 5 s per
 *  case (`BUN_START_MS`). */
const startsBudget = (starts: number): number => starts * BUN_START_MS;

// The bearer never reaches stdout, where an agent running the command would put it in its
// transcript: it goes to a 0600 file whose path the caller passes, and
// scripts/e2e/forward-count.sh's collect step reads it from there.
describe("bun lib/operator-dispatch.ts <bearer file>", () => {
  const cli = (args: readonly string[], env: Record<string, string>) =>
    Bun.spawnSync(["bun", join(import.meta.dir, "operator-dispatch.ts"), ...args], {
      cwd,
      env: { PATH: process.env.PATH ?? "", ...env },
    });

  test(
    "writes the bearer to the file, owner-only, and prints the file and the URL alone",
    () => {
      const held = mkdtempSync(join(dir, "held."));
      const bearer = join(held, "bearer");
      const run = cli([bearer], { HOME: home });
      expect(run.exitCode).toBe(0);
      expect(JSON.parse(run.stdout.toString())).toEqual({
        file: join(home, ".config", "legion", "envoy.json"),
        url: "https://dispatch.internal.example",
      });
      expect(run.stdout.toString()).not.toContain("neutral-1");
      expect(readFileSync(bearer, "utf-8")).toBe("neutral-1");
      expect(statSync(bearer).mode & 0o777).toBe(0o600);
    },
    startsBudget(1)
  );

  test(
    "writes no file when Dispatch is off or refused, and never over one that is there",
    () => {
      const held = mkdtempSync(join(dir, "held."));
      const off = cli([join(held, "off")], { HOME: join(dir, "empty-home") });
      expect(off.exitCode).toBe(0);
      expect(JSON.parse(off.stdout.toString())).toMatchObject({ notice: expect.any(String) });
      const refused = cli([join(held, "refused")], {
        HOME: home,
        DISPATCH_URL: "https://other.internal.example",
      });
      expect(refused.exitCode).toBe(1);
      expect(refused.stdout.toString()).not.toContain("neutral-1");
      expect(readdirSync(held)).toEqual([]);

      const planted = join(held, "planted");
      writeFileSync(planted, "", { mode: 0o644 });
      const over = cli([planted], { HOME: home });
      expect(over.exitCode).toBe(1);
      expect(JSON.parse(over.stdout.toString()).error).toContain(planted);
      expect(readFileSync(planted, "utf-8")).toBe("");
    },
    startsBudget(3)
  );

  test(
    "writes no file for the secrets broker's credential, naming it in the error",
    () => {
      const held = mkdtempSync(join(dir, "held."));
      const run = cli([join(held, "bearer")], brokerEnv);
      expect(run.exitCode).toBe(1);
      expect(JSON.parse(run.stdout.toString()).error).toContain("the secrets broker");
      expect(readdirSync(held)).toEqual([]);
    },
    startsBudget(1)
  );

  test(
    "refuses to run without the file's path",
    () => {
      const run = cli([], { HOME: home });
      expect(run.exitCode).toBe(2);
      expect(run.stdout.toString()).toBe("");
      expect(run.stderr.toString()).toContain("usage: bun scripts/e2e/lib/operator-dispatch.ts");
    },
    startsBudget(1)
  );
});
