import { expect, test } from "bun:test";
import { createHeartbeatFixture } from "./fixtures/heartbeat.ts";

test("the CLI resumes a start after intake and publication fail across all-kinds-off wakes", () => {
  using fixture = createHeartbeatFixture();
  const { run, config, saveConfig, markers, trace, sourceReads } = fixture;
  expect(run("start").exit).toBe(0);
  expect(run("stop").exit).toBe(0);
  const previousStop = markers().at(-1) ?? "";
  expect(previousStop).toMatch(/^owner-proxy example-owner stop /);
  config.kinds.questions = "off";
  config.report_to = "dispatch://ALERTS-93";
  saveConfig();
  const reads = sourceReads();
  expect(reads.length).toBeGreaterThan(0);
  fixture.advancePostWindow();
  expect(run("start", { intakeStatus: 1 })).toMatchObject({
    exit: 1,
    output: { error: expect.stringContaining("Datadog call exited 1") },
  });
  expect(
    markers()
      .filter((row) => !row.includes(" route "))
      .at(-1)
  ).toBe(previousStop);

  const beforeRetry = trace().length;
  expect(run("wake", { publishFail: "start" })).toMatchObject({
    exit: 0,
    output: { stopped: false, sources: {} },
  });
  expect(trace().slice(beforeRetry)).toEqual([
    "heartbeat:0",
    "marker:start:ALERTS-93",
    expect.stringMatching(/^publish:start:/),
  ]);
  const published = trace().at(-1) ?? "";
  const beforeReceipt = trace().length;
  expect(run("wake").exit).toBe(0);
  expect(run("wake").exit).toBe(0);
  expect(trace().slice(beforeReceipt)).toEqual([
    "heartbeat:0",
    published,
    "heartbeat:0",
    published,
  ]);
  expect(sourceReads()).toEqual(reads);
});

test("an ordinary wake republishes an accepted clear request that the sink never applied", () => {
  using fixture = createHeartbeatFixture();
  const { run, markers, trace } = fixture;
  const accepted = run("start");
  expect(accepted.exit).toBe(0);
  const startMarkers = markers();
  const clear = trace().at(-1) ?? "";
  expect(clear).toMatch(/^publish:start:/);

  const beforeWake = trace().length;
  expect(run("wake").exit).toBe(0);
  expect(trace().slice(beforeWake)).toEqual(["heartbeat:0", clear]);
  expect(markers()).toEqual(startMarkers);
});
