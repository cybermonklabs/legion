import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { until } from "@legion/test-fixtures/wait";
import { AGENT, bootSession } from "../test/consumer-delivery-session";
import { rowProbe, useExtensionHarness } from "../test/extension-harness";
import { inRow } from "../test/listener-stand-in";
import { completionsIn } from "../test/stored-records";

useExtensionHarness();

const fixture = JSON.parse(
  readFileSync(
    new URL("../../contracts/fixtures/takeover-host-frames.json", import.meta.url),
    "utf8"
  )
) as {
  readonly subject: string;
  readonly caller_main_form: string;
  readonly caller_new_form: string;
  readonly takeover: string;
};
type Frame = {
  readonly event_id: string;
  readonly source: string;
  readonly dedupe_key: string;
};
const callerMain = JSON.parse(fixture.caller_main_form) as Frame;
const callerNew = JSON.parse(fixture.caller_new_form) as Frame;
const takeover = JSON.parse(fixture.takeover) as Frame;
const frames = [
  { frame: callerMain, raw: fixture.caller_main_form, keyed: true },
  { frame: callerNew, raw: fixture.caller_new_form, keyed: false },
  { frame: takeover, raw: fixture.takeover, keyed: true },
] as const;

const recorded = (entries: readonly unknown[], eventID: string) =>
  completionsIn(entries).filter(({ identity }) => identity.eventId === eventID);

const detailsOf = (entries: readonly unknown[], eventID: string): unknown[] =>
  entries.flatMap((entry) => {
    if (typeof entry !== "object" || entry === null) return [];
    if (Reflect.get(entry, "type") !== "custom_message") return [];
    const details: unknown = Reflect.get(entry, "details");
    return typeof details === "object" &&
      details !== null &&
      Reflect.get(details, "event_id") === eventID
      ? [details]
      : [];
  });

async function bootTakeoverHost(query: string, entries?: readonly unknown[]) {
  const session = await bootSession(query, { entries });
  const written = (eventID: string) =>
    session.events.filter((event) => event === `written ${eventID}`).length;
  return {
    ...session,
    written,
    expectWrittenOnce(frame: Frame, keyed: boolean): void {
      expect(written(frame.event_id)).toBe(1);
      expect(recorded(session.entries(), frame.event_id)).toEqual([
        expect.objectContaining({ outcome: expect.objectContaining({ shown: true }) }),
      ]);
      expect(detailsOf(session.entries(), frame.event_id)).toEqual([
        keyed
          ? expect.objectContaining({ dedupe_key: frame.dedupe_key })
          : expect.not.objectContaining({ dedupe_key: expect.anything() }),
      ]);
    },
    async giveAndFinish(sequence: number, raw: string, word = "handled"): Promise<void> {
      const given = session.give(sequence, raw, { subject: fixture.subject });
      await until(
        `the host's word on takeover fixture frame ${sequence}`,
        rowProbe(() => given.word !== undefined)
      );
      expect(given.word).toBe(word);
    },
  };
}

function expectFixtureScenario(): void {
  expect(fixture.subject).toBe(AGENT);
  expect(frames.map(({ frame }) => frame.source)).toEqual(["agent", "agent", "dispatch"]);
  expect(new Set(frames.map(({ frame }) => frame.event_id)).size).toBe(3);
  expect(takeover.dedupe_key).toBe(callerNew.dedupe_key);
  expect(takeover.dedupe_key).not.toBe(callerMain.dedupe_key);
}

test(
  "the host writes both callers and the listener's Dispatch takeover copy once each before it says so, under the new-form caller's key too",
  inRow(async () => {
    expectFixtureScenario();
    const session = await bootTakeoverHost("takeover-host-positive");
    for (const [index, { raw }] of frames.entries()) await session.giveAndFinish(index + 1, raw);

    for (const [index, { frame, keyed }] of frames.entries()) {
      session.expectWrittenOnce(frame, keyed);
      expect(session.events.indexOf(`written ${frame.event_id}`)).toBeLessThan(
        session.events.indexOf(`handled ${index + 1}`)
      );
    }
  })
);

test(
  "a caller's message does not hide Dispatch's own event under the same key, and each shows once",
  inRow(async () => {
    expectFixtureScenario();
    const session = await bootTakeoverHost("takeover-host-shared-key");
    await session.giveAndFinish(1, fixture.caller_main_form);
    session.expectWrittenOnce(callerMain, true);
    const sharedKey = JSON.stringify({
      ...JSON.parse(fixture.takeover),
      dedupe_key: callerMain.dedupe_key,
    });

    await session.giveAndFinish(2, sharedKey);

    session.expectWrittenOnce(callerMain, true);
    expect(session.written(takeover.event_id)).toBe(1);
    expect(recorded(session.entries(), takeover.event_id)).toHaveLength(1);
  })
);

test(
  "a host restarted from the three stored deliveries answers Dispatch's redelivery as handled before without writing it again",
  inRow(async () => {
    expectFixtureScenario();
    const first = await bootTakeoverHost("takeover-host-before-restart");
    for (const [index, { raw }] of frames.entries()) await first.giveAndFinish(index + 1, raw);
    for (const { frame, keyed } of frames) first.expectWrittenOnce(frame, keyed);
    const entries = first.entries();
    await first.stop();

    const restarted = await bootTakeoverHost("takeover-host-after-restart", entries);
    await restarted.giveAndFinish(frames.length, fixture.takeover, "handled-before");

    for (const { frame } of frames) {
      expect(restarted.written(frame.event_id)).toBe(0);
      expect(recorded(restarted.entries(), frame.event_id)).toHaveLength(1);
    }
    expect(recorded(restarted.fixture.entries, takeover.event_id)).toEqual([]);
  })
);
