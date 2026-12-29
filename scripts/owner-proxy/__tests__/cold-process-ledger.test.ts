import { expect, test } from "bun:test";

const skill = new URL("../../../skills/owner-proxy", import.meta.url);
const probe = new URL("./fixtures/cold-process-ledger.ts", import.meta.url);

test("a fresh judge accepts the mixed ledger and diagnoses each corrupted row", () => {
  const result = Bun.spawnSync([process.execPath, probe.pathname, skill.pathname, "--judge-only"], {
    stderr: "pipe",
    stdout: "pipe",
    timeout: 20_000,
  });
  expect(result.exitCode, `${result.stdout.toString()}\n${result.stderr.toString()}`).toBe(0);
}, 25_000);
