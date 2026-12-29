import { expect, test } from "bun:test";
import { join } from "node:path";

const cli = join(import.meta.dir, "../../../skills/owner-proxy/scripts/owner-proxy.ts");

async function run(...args: string[]) {
  const child = Bun.spawn([process.execPath, cli, ...args], { stdout: "pipe", stderr: "pipe" });
  const [status, out, err] = await Promise.all([
    child.exited,
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
  ]);
  return { status, out, err };
}

test("an unknown command exits unsuccessfully with a JSON error on stdout", async () => {
  const result = await run("missing-command");
  expect(result.status).toBe(1);
  expect(JSON.parse(result.out)).toEqual({ error: expect.stringContaining("missing-command") });
  expect(result.err).toBe("");
});

test("record requires entry JSON on stdin before attempting to load the config", async () => {
  const result = await run("record", "--config", "/nowhere/config.yaml", "--entry-json", "file");
  expect(result.status).toBe(1);
  expect(JSON.parse(result.out)).toEqual({ error: expect.stringContaining("--entry-json -") });
});

test("two config paths are rejected before dispatch", async () => {
  const result = await run("--config", "one.yaml", "record", "--config", "two.yaml");
  expect(result.status).toBe(1);
  expect(JSON.parse(result.out)).toEqual({ error: expect.stringContaining("--config") });
});
