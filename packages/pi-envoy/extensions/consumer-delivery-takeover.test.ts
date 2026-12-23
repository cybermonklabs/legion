import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { until } from "@legion/test-fixtures/wait";
import { REPLAY_DELIVERED_ENTRY } from "../src/missed-messages";
import { AGENT, bootConsumer } from "../test/consumer-delivery-session";
import { rowProbe, useExtensionHarness } from "../test/extension-harness";
import { inRow } from "../test/listener-stand-in";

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
// In stream order. A receipt keeps the dedupe key only of a frame whose key names its event: the
// main-form caller's minted key and Dispatch's, not the new-form caller's.
const frames = [
  { frame: callerMain, raw: fixture.caller_main_form, keyed: true },
  { frame: callerNew, raw: fixture.caller_new_form, keyed: false },
  { frame: takeover, raw: fixture.takeover, keyed: true },
] as const;

function receipts(entries: readonly unknown[], eventID: string): unknown[] {
  return entries.filter((entry) => {
    if (typeof entry !== "object" || entry === null) return false;
    if (Reflect.get(entry, "customType") !== REPLAY_DELIVERED_ENTRY) return false;
    const data: unknown = Reflect.get(entry, "data");
    return typeof data === "object" && data !== null && Reflect.get(data, "event_id") === eventID;
  });
}

async function bootTakeoverHost(query: string, entries?: readonly unknown[]) {
  const session = await bootConsumer(query, { entries });
  const written = (eventID: string) =>
    session.events.filter((event) => event === `written ${eventID}`).length;
  return {
    ...session,
    written,
    expectWrittenOnce(frame: Frame, keyed: boolean): void {
      expect(written(frame.event_id)).toBe(1);
      expect(receipts(session.entries(), frame.event_id)).toEqual([
        expect.objectContaining({
          data: keyed
            ? expect.objectContaining({ dedupe_key: frame.dedupe_key })
            : expect.not.objectContaining({ dedupe_key: expect.anything() }),
        }),
      ]);
    },
    async relayAndFinish(sequence: number, raw: string): Promise<string> {
      const inbox = session.relay(sequence, raw, { subject: fixture.subject });
      await until(
        `the host's done for takeover fixture frame ${sequence}`,
        rowProbe(() => session.replies(inbox).includes("done"))
      );
      expect(session.replies(inbox).filter((reply) => reply !== "progress")).toEqual([
        "received",
        "done",
      ]);
      return inbox;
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
  "the host writes both callers and the listener's Dispatch takeover copy once each before done, under the new-form caller's key too",
  inRow(async () => {
    expectFixtureScenario();
    const session = await bootTakeoverHost("takeover-host-positive");
    const inboxes: string[] = [];
    for (const [index, { raw }] of frames.entries()) {
      inboxes.push(await session.relayAndFinish(index + 1, raw));
    }

    for (const [index, { frame, keyed }] of frames.entries()) {
      session.expectWrittenOnce(frame, keyed);
      expect(session.events.indexOf(`written ${frame.event_id}`)).toBeLessThan(
        session.events.indexOf(`${inboxes[index]} done`)
      );
    }
  })
);

test(
  "control: a fresh host drops Dispatch's distinct event under the legacy key the caller minted",
  inRow(async () => {
    expectFixtureScenario();
    const session = await bootTakeoverHost("takeover-host-legacy-control");
    await session.relayAndFinish(1, fixture.caller_main_form);
    session.expectWrittenOnce(callerMain, true);
    const legacyTakeover = JSON.stringify({
      ...JSON.parse(fixture.takeover),
      dedupe_key: callerMain.dedupe_key,
    });

    await session.relayAndFinish(2, legacyTakeover);

    session.expectWrittenOnce(callerMain, true);
    expect(session.written(takeover.event_id)).toBe(0);
    expect(receipts(session.entries(), takeover.event_id)).toEqual([]);
  })
);

test(
  "a host restarted from the three stored deliveries answers Dispatch's redelivery done without writing it again",
  inRow(async () => {
    expectFixtureScenario();
    const first = await bootTakeoverHost("takeover-host-before-restart");
    for (const [index, { raw }] of frames.entries()) await first.relayAndFinish(index + 1, raw);
    for (const { frame, keyed } of frames) first.expectWrittenOnce(frame, keyed);
    const entries = first.entries();
    await first.stop();

    const restarted = await bootTakeoverHost("takeover-host-after-restart", entries);
    await restarted.relayAndFinish(frames.length, fixture.takeover);

    for (const { frame } of frames) {
      expect(restarted.written(frame.event_id)).toBe(0);
      expect(receipts(restarted.entries(), frame.event_id)).toHaveLength(1);
    }
    expect(receipts(restarted.fixture.entries, takeover.event_id)).toEqual([]);
  })
);
