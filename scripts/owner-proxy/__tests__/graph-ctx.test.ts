import { beforeAll, expect, test } from "bun:test";
import { chmodSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { spawnCtx } from "../../../skills/owner-proxy/scripts/kinds/graph-items/ctx.ts";

const dir = temporaryDirectory("graph-ctx");
const bin = join(dir, "ctx");
beforeAll(() => {
  writeFileSync(
    bin,
    `#!/bin/sh
if [ "$1" = hang ]; then exec sleep 60; fi
printf '{"server":"%s","session":"%s","stdin":"%s"}' "$CTX_SERVER" "\${CTX_SESSION:-}" "$(cat)"
`
  );
  chmodSync(bin, 0o755);
});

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

test("spawnCtx classifies a blocked subprocess as timed out", async () => {
  const result = await spawnCtx("http://ctx.example-tailnet.ts.net", bin)(["hang"], {
    timeoutMs: 200,
  });
  expect(result).toMatchObject({ code: null, timedOut: true });
});
