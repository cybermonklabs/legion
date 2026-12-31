import { expect, test } from "bun:test";
import { writeFileSync } from "node:fs";
import { newEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";
import { createHeartbeatFixture } from "./fixtures/heartbeat.ts";

test("the CLI retries a stop whose marker input failed, then retries its rejected publication", () => {
  using fixture = createHeartbeatFixture();
  const { run, markers, trace, sourceReads, comments } = fixture;
  expect(run("start").exit).toBe(0);
  expect(run("wake").output.sources).toMatchObject({ questions: { ok: true, count: 0 } });
  const reads = sourceReads();
  expect(run("stop", { markerFail: "stop" })).toMatchObject({
    exit: 1,
    output: { error: expect.stringContaining("Dispatch lifecycle marker exited 3") },
  });
  expect(markers().at(-1) ?? "").toMatch(/^owner-proxy example-owner start /);
  expect(run("status").output).toMatchObject({ active: true, stopped: false });
  const beforeBudgetRefusal = trace().length;
  expect(run("wake").output).toMatchObject({ stopped: true, sources: {}, work: [] });
  expect(trace().slice(beforeBudgetRefusal)).toEqual(["heartbeat:0"]);
  expect(markers().at(-1) ?? "").toMatch(/^owner-proxy example-owner start /);
  expect(sourceReads()).toEqual(reads);
  expect(comments()).toBe("");

  fixture.advancePostWindow();
  const beforeUnproven = trace().length;
  expect(run("wake", { hideMarker: "stop" }).output).toMatchObject({ stopped: true, sources: {} });
  expect(trace().slice(beforeUnproven)).toEqual([
    "stop-before-ledger",
    "marker:stop:ALERTS-91",
    "heartbeat:0",
  ]);
  const beforeRetry = trace().length;
  expect(run("wake", { publishFail: "stop" }).output).toMatchObject({ stopped: true });
  expect(trace().slice(beforeRetry)).toEqual([expect.stringMatching(/^publish:stop:/)]);
  const publish = trace().at(-1) ?? "";
  const beforeReceipt = trace().length;
  expect(run("wake").output).toMatchObject({ stopped: true });
  expect(run("wake").output).toMatchObject({ stopped: true });
  expect(trace().slice(beforeReceipt)).toEqual([publish]);
  expect(markers().filter((row) => row.includes(" stop "))).toHaveLength(1);
  expect(sourceReads()).toEqual(reads);
  expect(comments()).not.toContain("Owner proxy reported");
});

test("the CLI retries a rejected stop publish even when the ledger already says stopped", () => {
  using fixture = createHeartbeatFixture();
  const { run, markers, trace, comments } = fixture;
  expect(run("start").exit).toBe(0);
  expect(run("stop", { publishFail: "stop" })).toMatchObject({
    exit: 1,
    output: { error: expect.stringContaining("publish returned HTTP 503") },
  });
  expect(markers().at(-1) ?? "").toMatch(/^owner-proxy example-owner stop /);
  const publish = trace().at(-1) ?? "";
  const beforeRetry = trace().length;
  expect(run("wake").output).toMatchObject({ stopped: true });
  expect(trace().slice(beforeRetry)).toEqual([publish]);
  expect(comments()).toBe("");
});

test.each([true, false])(
  "the CLI recovers only a matching legacy stop marker (matching: %s)",
  async (matching) => {
    using fixture = createHeartbeatFixture();
    const { config, run, seedMarker, session, trace } = fixture;
    const ledger = openLedger(config.ledger);
    const now = Date.now();
    const actor = { kind: "proxy", session, actor: session };
    await ledger.append(
      newEntry({
        ...actor,
        type: "start",
        state: "running",
        at: new Date(now - 4000).toISOString(),
      })
    );
    await ledger.append(
      newEntry({
        ...actor,
        type: "stop",
        state: "stopped",
        at: new Date(now - 3000).toISOString(),
        reason: matching ? "Owner requested stop" : "invalid YAML",
      })
    );
    const nonce = "10000000-0000-4000-8000-000000000001";
    seedMarker(`owner-proxy example-owner stop ${nonce} ALERTS-91`);
    const markerAt = new Date(now - (matching ? 2000 : 5000)).toISOString();
    expect(run("wake", { markerAt }).output).toMatchObject({ stopped: true });
    expect(trace()).toEqual(matching ? [`publish:stop:${nonce}`] : []);
    expect(run("wake", { markerAt }).output).toMatchObject({ stopped: true });
    expect(trace()).toEqual(matching ? [`publish:stop:${nonce}`] : []);
  }
);

test("a malformed config stops the proxy without proving an owner-requested stop", () => {
  using fixture = createHeartbeatFixture();
  const { run, configPath, saveConfig, markers, trace } = fixture;
  expect(run("start").exit).toBe(0);
  const expectedMarkers = markers();
  const expectedTrace = trace();
  writeFileSync(configPath, "[");
  expect(run("wake").output).toMatchObject({ stopped: true, error: expect.any(String) });
  saveConfig();
  expect(run("wake").output).toMatchObject({ stopped: true });
  expect(markers()).toEqual(expectedMarkers);
  expect(trace()).toEqual(expectedTrace);
});
