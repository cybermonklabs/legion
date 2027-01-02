import { expect, spyOn, test } from "bun:test";
import { readFile, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { deadlineFor, markRow } from "@legion/test-fixtures/deadline";
import { captureEnvironment } from "@legion/test-fixtures/environment";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { captureKeyedDispatchCreate } from "../../../skills/owner-proxy/scripts/lib/commands.ts";
import { attestDispatchFixture } from "./fixtures/dispatch-attestation.ts";

const dir = temporaryDirectory("owner-proxy-visible-write");

test("attested keyed Dispatch commands have no shared five-minute report counter", async () => {
  markRow();
  const started = performance.now();
  using _now = spyOn(Date, "now").mockReturnValue(Date.parse("2026-02-01T12:00:01.000Z"));
  const restore = captureEnvironment(["XDG_STATE_HOME"]);
  process.env.XDG_STATE_HOME = dir;
  const calls = join(dir, "calls.jsonl");
  const path = "/api/v2/comments";
  try {
    await writeFile(
      join(dir, "dispatch"),
      `#!/bin/sh
[ "$1" = api ] && [ "$2" = --path ] && [ "$3" = /api/v2/comments ] || exit 2
while [ "$#" -gt 0 ] && [ "$1" != --idempotency-key ]; do shift; done
[ "$#" -gt 1 ] || exit 2
key=$2
[ "$3" = --keyed-outcome ] && [ "$4" = --body-file ] && [ "$5" = - ] || exit 2
IFS= read -r body || [ -n "$body" ] || exit 2
printf '{"key":"%s","body":%s}\\n' "$key" "$body" >> "$FIXTURE_CALLS"
printf '{"status":"created","receipt":{"id":"%s"}}\\n' "$key"
`,
      { mode: 0o700 }
    );
    const env = {
      PATH: `${dir}:${process.env.PATH}`,
      XDG_STATE_HOME: dir,
      FIXTURE_CALLS: calls,
      ...attestDispatchFixture(dir, "http://127.0.0.1:32111"),
    };
    const timeLeft = () => {
      const { at } = deadlineFor(started, "the keyed Dispatch create");
      return Math.max(1, Math.floor(at - performance.now()));
    };
    const refused = await captureKeyedDispatchCreate(
      path,
      "unattested",
      { issue: "PROBE-1", body: "refused", mentions: [] },
      {
        env: { ...env, OWNER_PROXY_ISOLATED_DISPATCH_ATTESTATION: undefined },
        timeoutMs: timeLeft(),
        keyedOutcome: true,
      }
    );
    expect(refused).toMatchObject({
      code: 77,
      dispatchRefusal: { destination: "dispatch://PROBE-1" },
    });
    expect(await Bun.file(calls).exists()).toBe(false);
    const requests = Array.from({ length: 4 }, (_, i) => ({
      key: `comment-${i}`,
      body:
        i % 2 === 0
          ? { issue: "PROBE-1", body: `direct-${i}`, mentions: [] }
          : { ask: "843b4aec-2804-42a5-9459-c60603000001", body: `direct-${i}`, mentions: [] },
    }));
    for (const { key, body } of requests) {
      const result = await captureKeyedDispatchCreate(path, key, body, {
        env,
        timeoutMs: timeLeft(),
        keyedOutcome: true,
      });
      expect(result.code, result.stderr).toBe(0);
      expect(JSON.parse(result.stdout)).toEqual({ status: "created", receipt: { id: key } });
    }
    const observed = (await readFile(calls, "utf8"))
      .trimEnd()
      .split("\n")
      .map((line) => JSON.parse(line));
    expect(observed).toEqual(requests);
  } finally {
    restore();
  }
});
