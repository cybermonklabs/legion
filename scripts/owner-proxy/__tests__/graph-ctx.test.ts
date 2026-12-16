import { afterAll, expect, test } from "bun:test";
import { chmodSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { spawnCtx } from "../graph/ctx.ts";

const dir = mkdtempSync(join(tmpdir(), "graph-ctx-"));
const bin = join(dir, "ctx");
writeFileSync(
  bin,
  `#!/bin/sh
if [ "$1" = sleep ]; then sleep 5; fi
printf '{"server":"%s","session":"%s","stdin":"%s"}' "$CTX_SERVER" "\${CTX_SESSION:-}" "$(cat)"
`
);
chmodSync(bin, 0o755);
afterAll(() => rmSync(dir, { recursive: true, force: true }));

test("spawnCtx passes CTX_SERVER and CTX_SESSION and its standard input", async () => {
  const run = spawnCtx("http://ctx.example-tailnet.ts.net", bin);
  const r = await run(["--json", "open"], {
    timeoutMs: 5_000,
    session: "owner-proxy.graph_items.e1",
    stdin: "body",
  });
  expect(r).toMatchObject({ code: 0, timedOut: false });
  expect(JSON.parse(r.stdout)).toEqual({
    server: "http://ctx.example-tailnet.ts.net",
    session: "owner-proxy.graph_items.e1",
    stdin: "body",
  });
});

test("spawnCtx leaves CTX_SESSION out when no session is given", async () => {
  const r = await spawnCtx("http://ctx.example-tailnet.ts.net", bin)(["--json", "open"], {
    timeoutMs: 5_000,
  });
  expect(JSON.parse(r.stdout)).toMatchObject({ session: "" });
});

test("spawnCtx kills at the limit", async () => {
  const started = Date.now();
  const r = await spawnCtx("http://ctx.example-tailnet.ts.net", bin)(["sleep"], { timeoutMs: 200 });
  expect(r.timedOut).toBe(true);
  expect(Date.now() - started).toBeLessThan(2_000);
});
