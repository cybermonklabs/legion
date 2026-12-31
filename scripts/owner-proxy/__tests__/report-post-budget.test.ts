import { expect, test } from "bun:test";
import { mkdtemp, readFile, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { captureKeyedDispatchCreate } from "../../../skills/owner-proxy/scripts/lib/commands.ts";
import { attestDispatchFixture } from "./fixtures/dispatch-attestation.ts";

test("attested keyed Dispatch commands have no shared five-minute report counter", async () => {
  const dir = await mkdtemp(join(tmpdir(), "owner-proxy-visible-write-"));
  const calls = join(dir, "calls.jsonl");
  const path = "/api/v1/issues/PROBE-1/comments";
  try {
    await writeFile(
      join(dir, "dispatch"),
      `#!${process.execPath}
import { appendFileSync } from "node:fs";
const args = Bun.argv.slice(2);
const key = args[args.indexOf("--idempotency-key") + 1];
const body = JSON.parse(await Bun.stdin.text());
appendFileSync(process.env.FIXTURE_CALLS, JSON.stringify({ key, body }) + "\\n");
console.log(JSON.stringify({ status: "created", receipt: { id: key } }));
`,
      { mode: 0o700 }
    );
    const env = {
      PATH: `${dir}:${process.env.PATH}`,
      XDG_STATE_HOME: dir,
      FIXTURE_CALLS: calls,
      ...attestDispatchFixture(dir, "http://127.0.0.1:32111"),
    };
    const refused = await captureKeyedDispatchCreate(
      path,
      "unattested",
      { body: "refused" },
      {
        env: { ...env, OWNER_PROXY_ISOLATED_DISPATCH_ATTESTATION: undefined },
        timeoutMs: 10_000,
        keyedOutcome: true,
      }
    );
    expect(refused).toMatchObject({ code: 77, dispatchRefusal: { destination: path } });
    expect(await Bun.file(calls).exists()).toBe(false);
    const requests = Array.from({ length: 4 }, (_, i) => ({
      key: `comment-${i}`,
      body: { body: `direct-${i}` },
    }));
    for (const { key, body } of requests) {
      const result = await captureKeyedDispatchCreate(path, key, body, {
        env,
        timeoutMs: 10_000,
        keyedOutcome: true,
      });
      expect(result.code, result.stderr).toBe(0);
    }
    const observed = (await readFile(calls, "utf8"))
      .trimEnd()
      .split("\n")
      .map((line) => JSON.parse(line));
    expect(observed).toEqual(requests);
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
}, 60_000);
