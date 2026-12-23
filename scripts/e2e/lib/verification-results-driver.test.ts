import { expect, test } from "bun:test";
import { fileURLToPath } from "node:url";

test("the verification-results driver loads and answers a call with no arguments with its usage", () => {
  const driver = fileURLToPath(new URL("../verification-results.ts", import.meta.url));
  const env: Record<string, string> = {};
  for (const [name, value] of Object.entries(process.env)) {
    if (value !== undefined && !name.startsWith("VERIFICATION_RESULTS_E2E_")) env[name] = value;
  }
  const run = Bun.spawnSync([process.execPath, driver], { env, stdout: "pipe", stderr: "pipe" });
  const stderr = run.stderr.toString();
  expect(stderr, stderr).toStartWith("usage: ");
  expect(run.exitCode, stderr).toBe(2);
});
