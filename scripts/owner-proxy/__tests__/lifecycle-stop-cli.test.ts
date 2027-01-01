import { expect, test } from "bun:test";
import { writeFileSync } from "node:fs";
import { newEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";
import { createHeartbeatFixture } from "./fixtures/heartbeat.ts";

test("the CLI retries a stop whose marker input failed, then retries its rejected publication", async () => {
  using fixture = createHeartbeatFixture();
  const { run, markers, trace, sourceReads, comments } = fixture;
  expect((await run("start")).exit).toBe(0);
  expect((await run("wake")).output.sources).toMatchObject({ questions: { ok: true, count: 0 } });
  const reads = sourceReads();
  expect(await run("stop", { markerFail: "stop" })).toMatchObject({
    exit: 1,
    output: { error: expect.stringContaining("Dispatch lifecycle marker exited 3") },
  });
  expect(markers().at(-1) ?? "").toMatch(/^owner-proxy example-owner start /);
  expect((await run("status")).output).toMatchObject({ active: false, stopped: true });
  const beforePendingStop = trace().length;
  const pendingStop = await run("wake", { markerFail: "stop" });
  expect(pendingStop.output).toMatchObject({ stopped: true, sources: {}, work: [] });
  expect(trace().slice(beforePendingStop)).toEqual(["marker-failed:stop", "heartbeat:0"]);
  expect(markers().at(-1) ?? "").toMatch(/^owner-proxy example-owner start /);
  expect(sourceReads()).toEqual(reads);
  expect(comments()).toBe("");

  const beforeUnproven = trace().length;
  expect((await run("wake", { hideMarker: "stop" })).output).toMatchObject({
    stopped: true,
    sources: {},
  });
  expect(trace().slice(beforeUnproven)).toEqual(["marker:stop:ALERTS-91", "heartbeat:0"]);
  const beforeRetry = trace().length;
  expect((await run("wake", { publishFail: "stop" })).output).toMatchObject({ stopped: true });
  expect(trace().slice(beforeRetry)).toEqual([expect.stringMatching(/^publish:stop:/)]);
  const publish = trace().at(-1) ?? "";
  const beforeReceipt = trace().length;
  expect((await run("wake")).output).toMatchObject({ stopped: true });
  expect((await run("wake")).output).toMatchObject({ stopped: true });
  expect(trace().slice(beforeReceipt)).toEqual([publish]);
  expect(markers().filter((row) => row.includes(" stop "))).toHaveLength(1);
  expect(sourceReads()).toEqual(reads);
  expect(comments()).toBe("");
});

test("a definite Dispatch refusal of a stop marker leaves no work and is never resent", async () => {
  using fixture = createHeartbeatFixture();
  expect((await fixture.run("start")).exit).toBe(0);
  expect(await fixture.run("stop", { refuseStop: true })).toMatchObject({
    exit: 1,
    output: { error: expect.stringContaining("INVALID_COMMENT") },
  });
  const attempts = () => fixture.markerAttempts().filter(({ body }) => body.includes(" stop "));
  expect(attempts()).toHaveLength(1);
  const before = fixture.trace().length;
  expect((await fixture.run("wake")).output).toMatchObject({
    stopped: true,
    sources: {},
    work: [],
  });
  expect(attempts()).toHaveLength(1);
  expect(fixture.trace().slice(before)).toEqual(["heartbeat:0"]);
  expect(fixture.comments()).toBe("");
});

test("the CLI retries a rejected stop publish even when the ledger already says stopped", async () => {
  using fixture = createHeartbeatFixture();
  const { run, markers, trace, comments } = fixture;
  expect((await run("start")).exit).toBe(0);
  expect(await run("stop", { publishFail: "stop" })).toMatchObject({
    exit: 1,
    output: { error: expect.stringContaining("publish returned HTTP 503") },
  });
  expect(markers().at(-1) ?? "").toMatch(/^owner-proxy example-owner stop /);
  const publish = trace().at(-1) ?? "";
  const beforeRetry = trace().length;
  expect((await run("wake")).output).toMatchObject({ stopped: true });
  expect(trace().slice(beforeRetry)).toEqual([publish]);
  expect(comments()).toBe("");
});

test.each([
  ["sending", "present"],
  ["sending", "missing"],
  ["receipt", "present"],
  ["receipt", "missing"],
  ["committed", "present"],
  ["committed", "missing"],
] as const)(
  "an expired stop in %s state recovers downtime with a %s marker",
  async (state, marker) => {
    const alreadyWritten = marker === "present";
    using fixture = createHeartbeatFixture();
    const nonce = "10000000-0000-4000-8000-000000000003";
    const identity = { kind: "proxy", session: fixture.session, actor: fixture.session };
    const old = fixture.expiredMarkerCheckpoint(
      "stop",
      nonce,
      alreadyWritten ? "ALERTS-91" : "ALERTS-93",
      state
    );
    const ledger = openLedger(fixture.config.ledger);
    await ledger.appendBatch([
      newEntry({ ...identity, type: "stop", state: "stopped", owner_requested: true }),
      newEntry({ ...identity, type: "report", stop_nonce: nonce }),
      old.entry,
    ]);
    if (alreadyWritten) fixture.seedMarker(old.body);

    expect((await fixture.run("wake")).output).toMatchObject({ stopped: true, work: [] });
    expect((await fixture.run("wake")).output).toMatchObject({ stopped: true, work: [] });
    const markers = fixture.markers().filter((body) => body.includes(" stop "));
    expect(markers).toHaveLength(1);
    const published = markers[0]?.split(" ")[3];
    expect(fixture.trace()).toEqual(
      alreadyWritten
        ? [`publish:stop:${nonce}`]
        : ["marker:stop:ALERTS-91", `publish:stop:${published}`]
    );
    const attempts = fixture.markerAttempts().filter(({ body }) => body.includes(" stop "));
    expect(attempts).toHaveLength(alreadyWritten ? 0 : 1);
    if (!alreadyWritten) expect(attempts[0]?.key).not.toBe(old.key);
    const proof = (await ledger.readDays()).findLast((row) => row.downtime_marker !== undefined);
    expect(proof?.downtime_marker).toMatchObject({
      nonce: published,
      state: "proven",
    });
  }
);

test("a failed heartbeat while stop proof is pending records and sends one notice", async () => {
  using fixture = createHeartbeatFixture();
  expect((await fixture.run("start")).exit).toBe(0);
  expect((await fixture.run("stop", { markerFail: "stop" })).exit).toBe(1);
  const fault = { markerFail: "stop", intakeStatus: 1 } as const;
  expect((await fixture.run("wake", fault)).output).toMatchObject({ stopped: true, work: [] });
  expect((await fixture.run("wake", fault)).output).toMatchObject({ stopped: true, work: [] });
  const reports = (await openLedger(fixture.config.ledger).readDays()).filter(
    (row) =>
      row.type === "report" && row.failure_type === "heartbeat_failed" && row.state !== "observed"
  );
  expect(reports).toHaveLength(1);
  expect(reports[0]?.owner_delivered).toBe(true);
  expect(fixture.comments().match(/Owner proxy reported heartbeat_failed/g) ?? []).toHaveLength(1);
  expect(fixture.comments()).toContain("dispatch://ALERTS-91");
  expect(fixture.markers().filter((body) => body.includes(" stop "))).toHaveLength(0);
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
    expect((await run("wake", { markerAt })).output).toMatchObject({ stopped: true });
    expect(trace()).toEqual(matching ? [`publish:stop:${nonce}`] : []);
    expect((await run("wake", { markerAt })).output).toMatchObject({ stopped: true });
    expect(trace()).toEqual(matching ? [`publish:stop:${nonce}`] : []);
  }
);

test("a malformed config stops the proxy without proving an owner-requested stop", async () => {
  using fixture = createHeartbeatFixture();
  const { run, configPath, saveConfig, markers, trace } = fixture;
  expect((await run("start")).exit).toBe(0);
  const expectedMarkers = markers();
  const expectedTrace = trace();
  writeFileSync(configPath, "[");
  expect((await run("wake")).output).toMatchObject({ stopped: true, error: expect.any(String) });
  saveConfig();
  expect((await run("wake")).output).toMatchObject({ stopped: true });
  expect(markers()).toEqual(expectedMarkers);
  expect(trace()).toEqual(expectedTrace);
});
