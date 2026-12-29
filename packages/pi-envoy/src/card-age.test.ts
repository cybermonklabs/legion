import { describe, expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { renderInbound } from "@legion/envoy-client/delivery";
import { envoyNoticeText, failureNoticeFields } from "@legion/envoy-client/delivery-ledger";
import { mayHaveDropped } from "@legion/pi-shared/dropped-keys";
import { ENVOY_MESSAGE } from "@legion/pi-shared/envoy-notice";
import type { HostEntry, HostModel } from "@legion/pi-shared/pi-types";
import { generatedHistory } from "@legion/pi-shared/test/session-reducers";
import { FullHistoryCardAges as CardAges } from "../test/card-age-session";
import {
  CARD_DELIVERED_ENTRY,
  type CardTimesState,
  cardEventKey,
  cardTimes,
  cardTimesReducer,
  cardTimesRows,
  type Delivery,
  CardAges as HostCardAges,
  MATERIAL_WAIT_MS,
} from "./card-age";
import { REPLAY_DELIVERED_ENTRY } from "./missed-messages";
import { ServerClock } from "./server-clock";

const SESSION = "ses_reader";
const SENT = Date.parse("2026-10-31T06:27:17Z");
const LATE = Date.parse("2026-10-31T11:13:02Z");
const AHEAD = 4 * 3_600_000 + 45 * 60_000;

function card(eventID: string, sentAt: number, handedAt: number): Record<string, unknown> {
  const rendered = renderInbound(
    JSON.stringify({
      event_id: eventID,
      source: "agent",
      topic: `notifications.agent.${SESSION}`,
      source_session: "ses_sender",
      issued_at: sentAt,
      payload_summary: "Its log reports 06:27:17Z from date -u.",
      urgency: "high",
    }),
    SESSION
  );
  return {
    role: "custom",
    customType: "envoy-message",
    content: rendered.content,
    display: true,
    details: { event_id: eventID },
    timestamp: handedAt,
  };
}

function failureNotice(eventID: string, options: { btw?: boolean }): Record<string, unknown> {
  return {
    role: "custom",
    customType: "envoy-message",
    content: envoyNoticeText(
      failureNoticeFields({
        eventId: eventID,
        sender: "ses_sender",
        summary: "unread card",
        publishedAt: new Date(SENT).toISOString(),
        error: "host refused card",
        readWith: "envoy_inbox",
        envelope: { event_id: eventID, source: "agent" },
      })
    ),
    display: true,
    details: {
      event_id: eventID,
      ...(options.btw === true ? {} : { envoyCard: "c0ffee00-0000-4000-8000-000000000000" }),
    },
    timestamp: SENT,
  };
}

function textOf(messages: readonly unknown[] | undefined, eventID: string): string {
  for (const message of messages ?? []) {
    if (typeof message !== "object" || message === null) continue;
    if (!("details" in message) || !("content" in message)) continue;
    const { details, content } = message;
    if (typeof details !== "object" || details === null || !("event_id" in details)) continue;
    if (details.event_id !== eventID) continue;
    if (typeof content === "string") return content;
    const [first]: unknown[] = Array.isArray(content) ? content : [];
    if (typeof first === "object" && first !== null && "text" in first) return String(first.text);
  }
  return "";
}

function blocksOf(message: unknown): readonly unknown[] {
  if (typeof message !== "object" || message === null || !("content" in message)) return [];
  return Array.isArray(message.content) ? message.content : [];
}

const CARD_DELIVERED = "envoy-card-delivered";

function sessionFiles() {
  const files = new Map<string, Record<string, unknown>[]>();
  const entries = (sessionID: string): Record<string, unknown>[] => {
    const file = files.get(sessionID) ?? [];
    files.set(sessionID, file);
    return file;
  };
  return {
    entries,
    record: (sessionID: string, data: unknown): void => {
      entries(sessionID).push({ type: "custom", customType: CARD_DELIVERED, data });
    },
    recorded: (sessionID: string): unknown[] =>
      entries(sessionID).flatMap((entry) =>
        entry.customType === CARD_DELIVERED ? [entry.data] : []
      ),
  };
}

function cardEntry(message: Record<string, unknown>, at: number): Record<string, unknown> {
  return {
    type: "custom_message",
    customType: message.customType,
    timestamp: new Date(at).toISOString(),
    content: message.content,
    display: true,
    details: message.details,
  };
}

function ledgerRecord(eventID: string, at: number): Record<string, unknown> {
  return { type: "custom", customType: REPLAY_DELIVERED_ENTRY, data: { event_id: eventID, at } };
}

describe("a card in a model request", () => {
  test("written 4 h 45 min after it was sent, says when it was delivered and how long it waited", () => {
    let clock = SENT;
    const ages = new CardAges({ now: () => clock });
    const late = card("evt-late", SENT, SENT);
    clock = LATE;
    ages.written(late, SESSION, () => []);

    const text = textOf(
      ages.annotate([late], () => [], SESSION),
      "evt-late"
    );

    expect(text).toContain('\n  at: "2026-10-31T06:27:17Z"\n  delivered: "2026-10-31T11:13:02Z"\n');
    expect(text).toContain(
      "\n  waited: \"4 h 45 min between at and delivered; delivered is this machine's clock and at the sending server's, and at is when it was sent, not the present time\"\n"
    );
    expect(text).not.toContain("clocks:");
  });

  test("written at once says when it was delivered, and nothing about a wait", () => {
    const ages = new CardAges({ now: () => SENT + 2_000 });
    const fresh = card("evt-fresh", SENT, SENT + 1_000);
    ages.written(fresh, SESSION, () => []);

    const text = textOf(
      ages.annotate([fresh], () => [], SESSION),
      "evt-fresh"
    );

    expect(text).toContain('\n  delivered: "2026-10-31T06:27:19Z"\n');
    expect(text).not.toContain("waited:");
  });

  test("says nothing of a wait under the threshold, and states one at it", () => {
    let clock = SENT;
    const ages = new CardAges({ now: () => clock });
    const under = card("evt-under", SENT, SENT);
    const at = card("evt-at", SENT, SENT);
    clock = SENT + MATERIAL_WAIT_MS - 1_000;
    ages.written(under, SESSION, () => []);
    clock = SENT + MATERIAL_WAIT_MS;
    ages.written(at, SESSION, () => []);

    const annotated = ages.annotate([under, at], () => [], SESSION);

    expect(textOf(annotated, "evt-under")).not.toContain("waited:");
    expect(textOf(annotated, "evt-at")).toContain('waited: "15 min between at and delivered;');
  });

  // If this test fails because it is brittle, delete it.
  test("reads the same in every request, however much later the request is made", () => {
    let clock = SENT;
    const ages = new CardAges({ now: () => clock });
    const late = card("evt-late", SENT, SENT);
    clock = LATE;
    ages.written(late, SESSION, () => []);
    const first = ages.annotate([late], () => [], SESSION);
    clock = LATE + 3 * 3_600_000;
    const second = ages.annotate([late], () => [], SESSION);

    expect(JSON.stringify(second)).toBe(JSON.stringify(first));
  });

  test("whose message_end came after its first request takes that request's time, and keeps it", () => {
    let clock = SENT;
    const ages = new CardAges({ now: () => clock });
    const handed = card("evt-handed", SENT, SENT + 1_000);
    clock = LATE;
    const first = textOf(
      ages.annotate([handed], () => [], SESSION),
      "evt-handed"
    );
    clock = LATE + 60_000;
    ages.written(handed, SESSION, () => []);

    expect(first).toContain('delivered: "2026-10-31T11:13:02Z"');
    expect(
      textOf(
        ages.annotate([handed], () => [], SESSION),
        "evt-handed"
      )
    ).toBe(first);
  });

  test("written before this process started takes the time of its ledger record", () => {
    const old = card("evt-old", SENT, SENT);
    const ages = new CardAges({ now: () => LATE + 86_400_000 });
    const branch = [
      {
        type: "custom",
        customType: REPLAY_DELIVERED_ENTRY,
        data: { event_id: "evt-old", at: LATE },
      },
    ];

    const text = textOf(
      ages.annotate([old], () => branch, SESSION),
      "evt-old"
    );

    expect(text).toContain('delivered: "2026-10-31T11:13:02Z"');
    expect(text).toContain('waited: "4 h 45 min');
  });

  test("written before this process started, its ledger record lost, takes the newest message time up to its own entry", () => {
    const old = card("evt-old", SENT, SENT);
    const ages = new CardAges({ now: () => LATE + 86_400_000 });
    const branch = [
      { type: "message", timestamp: "2026-10-31T11:12:58.000Z", message: { role: "assistant" } },
      {
        type: "custom_message",
        customType: "envoy-message",
        timestamp: new Date(SENT).toISOString(),
        details: { event_id: "evt-old" },
        content: old.content,
      },
    ];

    const text = textOf(
      ages.annotate([old], () => branch, SESSION),
      "evt-old"
    );

    expect(text).toContain('delivered: "2026-10-31T11:12:58Z"');
    expect(text).toContain('waited: "4 h 45 min');
  });

  test("written before this process started, its ledger record lost, takes no time from a custom entry the host appended before the card's entry", () => {
    const old = card("evt-old", SENT, SENT);
    const ages = new CardAges({ now: () => LATE + 86_400_000 });
    const branch = [
      {
        type: "custom",
        customType: "date-cwd-reminder",
        timestamp: "2026-10-31T11:13:03.256Z",
        data: {},
      },
      {
        type: "custom_message",
        customType: "envoy-message",
        timestamp: "2026-10-31T11:13:02.910Z",
        details: { event_id: "evt-old" },
        content: old.content,
      },
      {
        type: "custom",
        customType: "system-prompt-digest",
        timestamp: "2026-10-31T11:13:03.357Z",
        data: {},
      },
    ];

    const text = textOf(
      ages.annotate([old], () => branch, SESSION),
      "evt-old"
    );

    expect(text).toContain('delivered: "2026-10-31T11:13:02Z"');
  });

  test("handed before this process started and never written into the session is left as it is", () => {
    const old = card("evt-old", SENT, SENT);
    const ages = new CardAges({ now: () => LATE });

    expect(ages.annotate([old], () => [], SESSION)).toBeUndefined();
  });

  test("that another copy already annotated is left as it is", () => {
    let clock = SENT;
    const ages = new CardAges({ now: () => clock });
    const late = card("evt-late", SENT, SENT);
    clock = LATE;
    ages.written(late, SESSION, () => []);
    const annotated = ages.annotate([late], () => [], SESSION);
    const other = new CardAges({ now: () => LATE + 60_000 });
    other.written(late, SESSION, () => []);

    expect(other.annotate(annotated ?? [], () => [], SESSION)).toBeUndefined();
  });

  test("with pictures is annotated in its text block, and its pictures kept", () => {
    let clock = SENT;
    const ages = new CardAges({ now: () => clock });
    const base = card("evt-pictures", SENT, SENT);
    const image = { type: "image", data: "AAAA", mimeType: "image/png" };
    const withPictures = { ...base, content: [{ type: "text", text: base.content }, image] };
    clock = LATE;
    ages.written(withPictures, SESSION, () => []);

    const annotated = ages.annotate([withPictures], () => [], SESSION);
    const blocks = blocksOf(annotated?.[0]);

    expect(textOf(annotated, "evt-pictures")).toContain('delivered: "2026-10-31T11:13:02Z"');
    expect(blocks[1]).toEqual(image);
    expect(withPictures.content[0]).toEqual({ type: "text", text: base.content });
  });

  test("leaves every other message alone, and changes nothing when no card is there", () => {
    const ages = new CardAges({ now: () => LATE });
    const user = {
      role: "user",
      content: [{ type: "text", text: "at: 06:27:17Z" }],
      timestamp: LATE,
    };
    const notice = {
      role: "custom",
      customType: "envoy-message",
      content: "envoy:\n  notice: session id changed",
      display: true,
      details: { local: true },
      timestamp: LATE,
    };

    expect(ages.annotate([user, notice], () => [], SESSION)).toBeUndefined();
  });

  test("replayed in a session switched to later takes that session's own delivery time", () => {
    let clock = SENT;
    const ages = new CardAges({ now: () => clock });
    const first = card("evt-shared", SENT, SENT);
    ages.written(first, SESSION, () => []);
    const early = textOf(
      ages.annotate([first], () => [], SESSION),
      "evt-shared"
    );

    clock = LATE;
    const second = card("evt-shared", SENT, SENT);
    ages.written(second, "ses_switched", () => []);
    const branch = [
      {
        type: "custom",
        customType: REPLAY_DELIVERED_ENTRY,
        data: { event_id: "evt-shared", at: LATE },
      },
    ];
    const late = textOf(
      ages.annotate([second], () => branch, "ses_switched"),
      "evt-shared"
    );

    expect(early).toContain('delivered: "2026-10-31T06:27:17Z"');
    expect(early).not.toContain("waited:");
    expect(late).toContain('delivered: "2026-10-31T11:13:02Z"');
    expect(late).toContain('waited: "4 h 45 min');
    expect(
      textOf(
        ages.annotate([first], () => branch, SESSION),
        "evt-shared"
      )
    ).toBe(early);
  });

  // If this test fails because it is brittle, delete it.
  test("that is a replay failure notice says when the notice was delivered, ordinary or inert", () => {
    let clock = SENT;
    const ages = new CardAges({ now: () => clock });
    const ordinary = failureNotice("evt-notice", {});
    const inert = failureNotice("evt-notice-inert", { btw: true });
    clock = LATE;
    ages.written(ordinary, SESSION, () => []);
    ages.written(inert, SESSION, () => []);

    const annotated = ages.annotate([ordinary, inert], () => [], SESSION);

    for (const eventID of ["evt-notice", "evt-notice-inert"]) {
      const text = textOf(annotated, eventID);
      expect(text).toContain(
        '\n  published_at: "2026-10-31T06:27:17.000Z"\n  delivered: "2026-10-31T11:13:02Z"\n'
      );
      expect(text).toContain(
        "\n  waited: \"4 h 45 min between published_at and delivered; delivered is this machine's clock and published_at the sending server's, and published_at is when it was sent, not the present time\"\n"
      );
    }
  });
});

describe("a card after a resume", () => {
  test("after a resume that replays an old card before the first request, the old card keeps its delivered line, and a new card carries its own time", () => {
    const files = sessionFiles();
    const file = files.entries(SESSION);
    let clock = LATE;
    const first = new CardAges({ now: () => clock, record: files.record });
    const old = card("evt-old", SENT, LATE);
    file.push(cardEntry(old, LATE));
    first.written(old, SESSION, () => file);
    const before = textOf(
      first.annotate([old], () => file, SESSION),
      "evt-old"
    );

    clock = LATE + 5 * 60_000;
    const resumed = new CardAges({ now: () => clock, record: files.record });
    const replayed = card("evt-old", SENT, clock);
    file.push(cardEntry(replayed, clock));
    resumed.written(replayed, SESSION, () => file);
    file.push(ledgerRecord("evt-old", clock + 1_000));
    const fresh = card("evt-new", clock - 1_000, clock);
    file.push(cardEntry(fresh, clock));
    resumed.written(fresh, SESSION, () => file);
    const after = resumed.annotate([old, replayed, fresh], () => file, SESSION);

    expect(before).toContain('\n  delivered: "2026-10-31T11:13:02Z"\n');
    expect(textOf(after, "evt-old")).toBe(before);
    expect(textOf(after?.slice(1), "evt-old")).toBe(before);
    expect(textOf(after, "evt-new")).toContain('\n  delivered: "2026-10-31T11:18:02Z"\n');
    expect(files.recorded(SESSION)).toEqual([
      { event_id: "evt-old", at: LATE },
      { event_id: "evt-new", at: LATE + 5 * 60_000 },
    ]);
  });

  test("after a resume, an old card whose ledger record is stamped after its write keeps its delivered line, and a new card that arrives before the first request carries its own time", () => {
    const files = sessionFiles();
    const file = files.entries(SESSION);
    let clock = LATE;
    const first = new CardAges({ now: () => clock, record: files.record });
    const old = card("evt-old", SENT, LATE);
    file.push(cardEntry(old, LATE));
    first.written(old, SESSION, () => file);
    file.push(ledgerRecord("evt-old", LATE + 2_000));
    const before = textOf(
      first.annotate([old], () => file, SESSION),
      "evt-old"
    );

    clock = LATE + 5 * 60_000;
    const resumed = new CardAges({ now: () => clock, record: files.record });
    const fresh = card("evt-new", clock - 1_000, clock);
    file.push(cardEntry(fresh, clock));
    resumed.written(fresh, SESSION, () => file);
    const after = resumed.annotate([old, fresh], () => file, SESSION);

    expect(before).toContain('\n  delivered: "2026-10-31T11:13:02Z"\n');
    expect(textOf(after, "evt-old")).toBe(before);
    expect(textOf(after, "evt-new")).toContain('\n  delivered: "2026-10-31T11:18:02Z"\n');
  });

  test("after a resume of a session that records no delivery, an old card the resumed process writes again before its first request takes its older entry's time, not the time of that write, and a new card carries its own time", () => {
    const files = sessionFiles();
    const file = files.entries(SESSION);
    let clock = LATE + 900;
    const first = new CardAges({ now: () => clock });
    const old = card("evt-old", SENT, LATE + 500);
    file.push(cardEntry(old, LATE + 500));
    first.written(old, SESSION, () => []);
    const before = textOf(
      first.annotate([old], () => file, SESSION),
      "evt-old"
    );

    clock = LATE + 3 * 3_600_000;
    const resumed = new CardAges({ now: () => clock, record: files.record });
    const replayed = card("evt-old", SENT, clock);
    file.push(cardEntry(replayed, clock));
    resumed.written(replayed, SESSION, () => file);
    clock += 2_000;
    const fresh = card("evt-new", clock - 1_000, clock);
    file.push(cardEntry(fresh, clock));
    resumed.written(fresh, SESSION, () => file);
    const after = resumed.annotate([old, replayed, fresh], () => file, SESSION);

    expect(before).toContain('\n  delivered: "2026-10-31T11:13:02Z"\n');
    expect(textOf(after, "evt-old")).toBe(before);
    expect(textOf(after?.slice(1), "evt-old")).toBe(before);
    expect(textOf(after, "evt-new")).toContain('\n  delivered: "2026-10-31T14:13:04Z"\n');
    expect(files.recorded(SESSION)).toEqual([
      { event_id: "evt-old", at: LATE + 500 },
      { event_id: "evt-new", at: LATE + 3 * 3_600_000 + 2_000 },
    ]);
  });
});

describe("a card's delivery, fixed at its write or at a request", () => {
  const NOW = LATE + 5 * 60_000;
  const RECORDED = LATE - 60_000;
  const LEDGER = LATE - 40_000;
  const PLACED = LATE - 20_000;
  const placed = (message: Record<string, unknown>) => [
    { type: "message", timestamp: new Date(PLACED).toISOString(), message: { role: "assistant" } },
    cardEntry(message, PLACED),
  ];
  const sources: {
    readonly name: string;
    readonly entries: (message: Record<string, unknown>) => Record<string, unknown>[];
    readonly delivered: string;
    readonly recorded: unknown[];
  }[] = [
    {
      name: "a recorded delivery, a ledger record and a place",
      entries: (message) => [
        { type: "custom", customType: CARD_DELIVERED, data: { event_id: "evt-old", at: RECORDED } },
        ...placed(message),
        ledgerRecord("evt-old", LEDGER),
      ],
      delivered: "2026-10-31T11:12:02Z",
      recorded: [{ event_id: "evt-old", at: RECORDED }],
    },
    {
      name: "a ledger record and a place",
      entries: (message) => [...placed(message), ledgerRecord("evt-old", LEDGER)],
      delivered: "2026-10-31T11:12:22Z",
      recorded: [{ event_id: "evt-old", at: LEDGER }],
    },
    {
      name: "a place alone",
      entries: placed,
      delivered: "2026-10-31T11:12:42Z",
      recorded: [{ event_id: "evt-old", at: PLACED }],
    },
    {
      name: "nothing",
      entries: () => [],
      delivered: "2026-10-31T11:18:02Z",
      recorded: [{ event_id: "evt-old", at: NOW }],
    },
  ];

  for (const source of sources) {
    test(`reads the same from ${source.name}, whichever of the two fixes it`, () => {
      const read = (fixAtWrite: boolean) => {
        const files = sessionFiles();
        const file = files.entries(SESSION);
        const old = card("evt-old", SENT, NOW);
        file.push(...source.entries(old));
        const ages = new CardAges({ now: () => NOW, record: files.record });
        if (fixAtWrite) ages.written(old, SESSION, () => file);
        const text = textOf(
          ages.annotate([old], () => file, SESSION),
          "evt-old"
        );
        return { text, recorded: files.recorded(SESSION) };
      };
      const atWrite = read(true);
      const atRequest = read(false);

      expect(atWrite.text).toBe(atRequest.text);
      expect(atWrite.text).toContain(`\n  delivered: "${source.delivered}"\n`);
      expect(atWrite.recorded).toEqual(atRequest.recorded);
      expect(atWrite.recorded).toEqual(source.recorded);
    });
  }
});

describe("a card's delivery the session records", () => {
  test("is used over the card's ledger record, and is not recorded again", () => {
    const files = sessionFiles();
    const file = files.entries(SESSION);
    const old = card("evt-old", SENT, SENT);
    file.push(
      { type: "custom", customType: CARD_DELIVERED, data: { event_id: "evt-old", at: LATE } },
      ledgerRecord("evt-old", LATE + 60_000)
    );
    const ages = new CardAges({ now: () => LATE + 86_400_000, record: files.record });

    const text = textOf(
      ages.annotate([old], () => file, SESSION),
      "evt-old"
    );

    expect(text).toContain('\n  delivered: "2026-10-31T11:13:02Z"\n');
    expect(files.recorded(SESSION)).toEqual([{ event_id: "evt-old", at: LATE }]);
  });

  test("that does not read as a delivery is passed over, and the ledger record's time is fixed and recorded", () => {
    const files = sessionFiles();
    const file = files.entries(SESSION);
    const old = card("evt-old", SENT, SENT);
    const unreadable: unknown[] = [
      { event_id: "", at: LATE - 60_000 },
      { event_id: 7, at: LATE - 60_000 },
      { at: LATE - 60_000 },
      { event_id: "evt-old", at: "2026-10-31T11:12:02Z" },
      { event_id: "evt-old", at: Number.NaN },
      { event_id: "evt-old", at: Number.POSITIVE_INFINITY },
      { event_id: "evt-old", at: LATE - 60_000, clock_offset: "4 h 45 min" },
      { event_id: "evt-old", at: LATE - 60_000, clock_offset: Number.NaN },
      { event_id: "evt-old", at: LATE - 60_000, clock_offset: null },
      null,
      "evt-old",
    ];
    for (const data of unreadable) file.push({ type: "custom", customType: CARD_DELIVERED, data });
    file.push(ledgerRecord("evt-old", LATE));
    const ages = new CardAges({ now: () => LATE + 86_400_000, record: files.record });

    const text = textOf(
      ages.annotate([old], () => file, SESSION),
      "evt-old"
    );

    expect(text).toContain('\n  delivered: "2026-10-31T11:13:02Z"\n');
    expect(files.recorded(SESSION).slice(unreadable.length)).toEqual([
      { event_id: "evt-old", at: LATE },
    ]);
  });

  // If this test fails because it is brittle, delete it.
  test("fixes and records the time the card's place in the session gives, or the time of the request it was handed for", () => {
    const files = sessionFiles();
    const file = files.entries(SESSION);
    const old = card("evt-old", SENT, SENT);
    file.push(
      { type: "message", timestamp: "2026-10-31T11:12:58.000Z", message: { role: "assistant" } },
      cardEntry(old, SENT)
    );
    let clock = LATE;
    const ages = new CardAges({ now: () => clock, record: files.record });
    const handed = card("evt-handed", SENT, LATE + 1_000);
    clock = LATE + 2_000;

    ages.annotate([old, handed], () => file, SESSION);

    expect(files.recorded(SESSION)).toEqual([
      { event_id: "evt-old", at: Date.parse("2026-10-31T11:12:58Z") },
      { event_id: "evt-handed", at: LATE + 2_000 },
    ]);
  });

  test("fixed with no clock difference is recorded again, with the same time, when one is first measured, and a later process reads the same text", () => {
    const files = sessionFiles();
    const file = files.entries(SESSION);
    let clock = SENT;
    let offset: number | undefined;
    const ages = new CardAges({
      now: () => clock,
      clockOffset: () => offset,
      record: files.record,
    });
    clock = SENT + 1_000 + AHEAD;
    const prompt = card("evt-measured-later", SENT, clock);
    file.push(cardEntry(prompt, clock));
    ages.written(prompt, SESSION, () => file);
    const unmeasured = textOf(
      ages.annotate([prompt], () => file, SESSION),
      "evt-measured-later"
    );
    offset = AHEAD;
    const measured = textOf(
      ages.annotate([prompt], () => file, SESSION),
      "evt-measured-later"
    );
    offset = 0;
    ages.annotate([prompt], () => file, SESSION);
    const later = new CardAges({
      now: () => clock + 3_600_000,
      clockOffset: () => 0,
      record: files.record,
    });
    const again = textOf(
      later.annotate([prompt], () => file, SESSION),
      "evt-measured-later"
    );

    expect(unmeasured).toContain('waited: "4 h 45 min between at and delivered; ');
    expect(measured).toContain("clocks: \"this machine's clock runs 4 h 45 min ahead of");
    expect(measured).not.toContain("waited:");
    expect(again).toBe(measured);
    expect(files.recorded(SESSION)).toEqual([
      { event_id: "evt-measured-later", at: SENT + 1_000 + AHEAD },
      { event_id: "evt-measured-later", at: SENT + 1_000 + AHEAD, clock_offset: AHEAD },
    ]);
  });

  test("read with no clock difference takes the first one measured, and records it with the same time", () => {
    const files = sessionFiles();
    const file = files.entries(SESSION);
    const prompt = card("evt-measured-later", SENT, SENT);
    const at = SENT + 1_000 + AHEAD;
    file.push({
      type: "custom",
      customType: CARD_DELIVERED,
      data: { event_id: "evt-measured-later", at },
    });
    const ages = new CardAges({
      now: () => at + 3_600_000,
      clockOffset: () => AHEAD,
      record: files.record,
    });

    const text = textOf(
      ages.annotate([prompt], () => file, SESSION),
      "evt-measured-later"
    );

    expect(text).toContain('\n  delivered: "2026-10-31T11:12:18Z"\n');
    expect(text).toContain("clocks: \"this machine's clock runs 4 h 45 min ahead of");
    expect(files.recorded(SESSION)).toEqual([
      { event_id: "evt-measured-later", at },
      { event_id: "evt-measured-later", at, clock_offset: AHEAD },
    ]);
  });

  test("is recorded under each session for the delivery that session was given", () => {
    const files = sessionFiles();
    let clock = SENT;
    const ages = new CardAges({ now: () => clock, record: files.record });
    const first = card("evt-shared", SENT, SENT);
    ages.written(first, SESSION, () => files.entries(SESSION));
    clock = LATE;
    const second = card("evt-shared", SENT, LATE);
    ages.written(second, "ses_switched", () => files.entries("ses_switched"));
    files.entries("ses_third").push(ledgerRecord("evt-shared", LATE + 60_000));
    ages.annotate([first], () => files.entries("ses_third"), "ses_third");

    expect(files.recorded(SESSION)).toEqual([{ event_id: "evt-shared", at: SENT }]);
    expect(files.recorded("ses_switched")).toEqual([{ event_id: "evt-shared", at: LATE }]);
    expect(files.recorded("ses_third")).toEqual([{ event_id: "evt-shared", at: LATE + 60_000 }]);
  });
});

describe("the card age on the request's model", () => {
  const responses = {
    id: "gpt-6.2",
    provider: "openai",
    api: "openai-responses",
    reasoning: true,
    thinking: { prefixBinding: true },
    compat: { supportsDeveloperRole: true },
  } as const;
  const opus = {
    id: "claude-opus-5-5",
    provider: "anthropic",
    api: "anthropic-messages",
    thinking: { prefixBinding: true },
  } as const;

  function setup() {
    const files = sessionFiles();
    const branch = () => files.entries(SESSION);
    let now = LATE;
    const process = () => {
      const listener = new ServerClock(() => now);
      const ages = new CardAges({
        now: () => now,
        clockOffset: () => listener.offset(),
        record: files.record,
      });
      return {
        ages,
        listenerReply: () => listener.observe(new Date(now - AHEAD).toUTCString()),
        request: (model: HostModel, ...messages: unknown[]) =>
          ages.annotate(messages, branch, SESSION, model),
      };
    };
    return {
      files,
      branch,
      process,
      resume: () => {
        now += 3_600_000;
        return process();
      },
    };
  }

  test("keeps the same text on append-only Responses after the first listener reply", () => {
    const session = setup();
    const first = session.process();
    const message = card("evt-live", SENT, LATE);
    session.branch().push(cardEntry(message, LATE));
    first.ages.written(message, SESSION, session.branch);

    const before = textOf(first.request(responses, message), "evt-live");
    expect(before).toContain('waited: "4 h 45 min between at and delivered;');
    first.listenerReply();
    expect(textOf(first.request(responses, message), "evt-live")).toBe(before);
    expect(session.files.recorded(SESSION)).toEqual([{ event_id: "evt-live", at: LATE }]);

    expect(textOf(first.request(opus, message), "evt-live")).toContain("clocks:");
    expect(textOf(first.request(responses, message), "evt-live")).toBe(before);
    expect(textOf(session.resume().request(responses, message), "evt-live")).toBe(before);
  });

  test("keeps a recorded card with no offset on append-only Responses after a resume", () => {
    const session = setup();
    const second = session.process();
    const message = card("evt-resume", SENT, LATE);
    session.branch().push(cardEntry(message, LATE), ledgerRecord("evt-resume", LATE + 2_000));
    const before = textOf(second.request(responses, message), "evt-resume");
    expect(before).toContain('delivered: "2026-10-31T11:13:04Z"');
    const recorded = [{ event_id: "evt-resume", at: LATE + 2_000 }];
    expect(session.files.recorded(SESSION)).toEqual(recorded);

    const resumed = session.resume();
    resumed.listenerReply();
    expect(textOf(resumed.request(responses, message), "evt-resume")).toBe(before);
    expect(session.files.recorded(SESSION)).toEqual(recorded);
  });

  test("keeps an offset known at write time on append-only Responses after a resume", () => {
    const session = setup();
    const first = session.process();
    first.listenerReply();
    const message = card("evt-known-offset", SENT, LATE);
    session.branch().push(cardEntry(message, LATE));
    first.ages.written(message, SESSION, session.branch);

    const before = textOf(first.request(responses, message), "evt-known-offset");
    expect(before).toContain("clocks:");
    const recorded = [{ event_id: "evt-known-offset", at: LATE, clock_offset: AHEAD }];
    expect(session.files.recorded(SESSION)).toEqual(recorded);

    expect(textOf(session.resume().request(responses, message), "evt-known-offset")).toBe(before);
    expect(session.files.recorded(SESSION)).toEqual(recorded);
  });

  test("on claude-opus-5-5, applies the first listener offset and changes the card once", () => {
    const session = setup();
    const later = session.process();
    const message = card("evt-opus", SENT, LATE);
    session.branch().push(cardEntry(message, LATE));
    later.ages.written(message, SESSION, session.branch);

    const before = textOf(later.request(opus, message), "evt-opus");
    expect(before).toContain('waited: "4 h 45 min between at and delivered;');
    later.listenerReply();
    const after = textOf(later.request(opus, message), "evt-opus");
    expect(after).not.toContain("waited:");
    expect(after).toContain("clocks: \"this machine's clock runs 4 h 45 min ahead of");
    expect(textOf(session.resume().request(opus, message), "evt-opus")).toBe(after);
    expect(session.files.recorded(SESSION)).toEqual([
      { event_id: "evt-opus", at: LATE },
      { event_id: "evt-opus", at: LATE, clock_offset: AHEAD },
    ]);
  });

  const oneConditionDropped: readonly (readonly [string, HostModel])[] = [
    ["an API other than openai-responses", { ...responses, api: "openai-codex-responses" }],
    ["no prefix binding", { ...responses, thinking: { prefixBinding: false } }],
    ["no reasoning", { ...responses, reasoning: false }],
    ["no developer role", { ...responses, compat: { supportsDeveloperRole: false } }],
  ];

  test.each(oneConditionDropped)("with %s, applies the first listener offset", (_, model) => {
    const session = setup();
    const later = session.process();
    const message = card("evt-not-append-only", SENT, LATE);
    session.branch().push(cardEntry(message, LATE));
    later.ages.written(message, SESSION, session.branch);

    expect(textOf(later.request(model, message), "evt-not-append-only")).toContain(
      'waited: "4 h 45 min between at and delivered;'
    );
    later.listenerReply();
    const after = textOf(later.request(model, message), "evt-not-append-only");
    expect(after).not.toContain("waited:");
    expect(after).toContain("clocks: \"this machine's clock runs 4 h 45 min ahead of");
  });

  // If this test fails because it is brittle, delete it.
  test("a card with no recorded age takes its ledger or branch time at the first resume and keeps it at the next", () => {
    const session = setup();
    const placed = card("evt-branch", SENT, LATE - 60_000);
    const logged = card("evt-ledger", SENT, LATE);
    session
      .branch()
      .push(
        cardEntry(placed, LATE - 60_000),
        cardEntry(logged, LATE),
        ledgerRecord("evt-ledger", LATE + 2_000)
      );
    const first = session.resume();
    const firstRequest = first.request(responses, placed, logged);
    const before = textOf(firstRequest, "evt-branch");
    const loggedBefore = textOf(firstRequest, "evt-ledger");
    expect(before).toContain('delivered: "2026-10-31T11:12:02Z"');
    expect(loggedBefore).toContain('delivered: "2026-10-31T11:13:04Z"');
    const recorded = [
      { event_id: "evt-branch", at: LATE - 60_000 },
      { event_id: "evt-ledger", at: LATE + 2_000 },
    ];
    expect(session.files.recorded(SESSION)).toEqual(recorded);

    const second = session.resume();
    second.listenerReply();
    const secondRequest = second.request(responses, placed, logged);
    expect(textOf(secondRequest, "evt-branch")).toBe(before);
    expect(textOf(secondRequest, "evt-ledger")).toBe(loggedBefore);
    expect(session.files.recorded(SESSION)).toEqual(recorded);
  });
});

describe("a card whose two clocks disagree", () => {
  test("on a machine whose clock runs ahead says so, and makes no wait of it", () => {
    let clock = SENT;
    const ages = new CardAges({ now: () => clock, clockOffset: () => AHEAD });
    const prompt = card("evt-ahead", SENT, SENT);
    clock = SENT + 1_000 + AHEAD;
    ages.written(prompt, SESSION, () => []);

    const text = textOf(
      ages.annotate([prompt], () => [], SESSION),
      "evt-ahead"
    );

    expect(text).toContain('\n  delivered: "2026-10-31T11:12:18Z"\n');
    expect(text).not.toContain("waited:");
    expect(text).toContain(
      "\n  clocks: \"this machine's clock runs 4 h 45 min ahead of the Envoy listener's, read from the listener's replies; delivered is this machine's clock and at the sending server's\"\n"
    );
  });

  test("on a machine whose clock runs behind says so, and states the wait it would hide", () => {
    let clock = SENT;
    const ages = new CardAges({ now: () => clock, clockOffset: () => -AHEAD });
    const stale = card("evt-behind", SENT, SENT);
    clock = SENT + 2 * 3_600_000 - AHEAD;
    ages.written(stale, SESSION, () => []);

    const text = textOf(
      ages.annotate([stale], () => [], SESSION),
      "evt-behind"
    );

    expect(text).toContain('\n  delivered: "2026-10-31T03:42:17Z"\n');
    expect(text).toContain(
      "\n  waited: \"2 h 0 min between at and delivered, less the difference in clocks; delivered is this machine's clock and at the sending server's, and at is when it was sent, not the present time\"\n"
    );
    expect(text).toContain(
      "\n  clocks: \"this machine's clock runs 4 h 45 min behind the Envoy listener's, read from the listener's replies; delivered is this machine's clock and at the sending server's\"\n"
    );
  });

  test("delivered well before its send with no difference measured says the clocks disagree by at least that", () => {
    let clock = SENT;
    const ages = new CardAges({ now: () => clock });
    const early = card("evt-before", SENT, SENT);
    clock = SENT - 20 * 60_000;
    ages.written(early, SESSION, () => []);

    const text = textOf(
      ages.annotate([early], () => [], SESSION),
      "evt-before"
    );

    expect(text).not.toContain("waited:");
    expect(text).toContain(
      "\n  clocks: \"delivered is 20 min before at, so this machine's clock runs at least 20 min behind the sending server's; delivered is this machine's clock and at the sending server's\"\n"
    );
  });

  test("delivered well before its send, less the difference measured, says the sending server's clock runs ahead", () => {
    let clock = SENT;
    const ages = new CardAges({ now: () => clock, clockOffset: () => 20 * 60_000 });
    const early = card("evt-third-clock", SENT, SENT);
    clock = SENT - 3 * 3_600_000;
    ages.written(early, SESSION, () => []);

    const text = textOf(
      ages.annotate([early], () => [], SESSION),
      "evt-third-clock"
    );

    expect(text).not.toContain("waited:");
    expect(text).toContain(
      "\n  clocks: \"this machine's clock runs 20 min ahead of the Envoy listener's, read from the listener's replies; delivered is still 3 h 20 min before at less that difference, so the sending server's clock runs at least 3 h 20 min ahead of the Envoy listener's; delivered is this machine's clock and at the sending server's\"\n"
    );
  });

  test("by less than the threshold adds to the wait it states, and says nothing of the clocks", () => {
    let clock = SENT;
    const ages = new CardAges({ now: () => clock, clockOffset: () => 10 * 60_000 });
    const late = card("evt-small-skew", SENT, SENT);
    clock = SENT + 2 * 3_600_000 + 10 * 60_000;
    ages.written(late, SESSION, () => []);

    const text = textOf(
      ages.annotate([late], () => [], SESSION),
      "evt-small-skew"
    );

    expect(text).toContain('waited: "2 h 10 min between at and delivered; ');
    expect(text).not.toContain("clocks:");
  });

  test("keeps the difference its time was fixed with, and takes the first one measured when there was none", () => {
    let clock = SENT;
    let offset: number | undefined;
    const ages = new CardAges({ now: () => clock, clockOffset: () => offset });
    const prompt = card("evt-measured-later", SENT, SENT);
    clock = SENT + 1_000 + AHEAD;
    ages.written(prompt, SESSION, () => []);
    const unmeasured = textOf(
      ages.annotate([prompt], () => [], SESSION),
      "evt-measured-later"
    );
    offset = AHEAD;
    const measured = textOf(
      ages.annotate([prompt], () => [], SESSION),
      "evt-measured-later"
    );
    offset = 0;
    const again = textOf(
      ages.annotate([prompt], () => [], SESSION),
      "evt-measured-later"
    );

    expect(unmeasured).toContain('waited: "4 h 45 min between at and delivered; ');
    expect(measured).not.toContain("waited:");
    expect(measured).toContain("clocks: \"this machine's clock runs 4 h 45 min ahead of");
    expect(again).toBe(measured);
  });
});

describe("card times a compaction stores", () => {
  const HOUR = 3_600_000;
  const START = Date.parse("2026-12-01T00:00:00.000Z");
  class Fence extends Error {}
  const reducer = cardTimesReducer((operation) => new Fence(operation));
  const stamp = (hours: number) => new Date(START + hours * HOUR).toISOString();
  const cardOf = (event: string) => ({
    type: "custom_message",
    customType: ENVOY_MESSAGE,
    content: `envoy:\n  id: ${event}\n---\ncard`,
    display: true,
    details: { event_id: event },
  });
  const ledgerOf = (event: string, at: number) => ({
    type: "custom",
    customType: REPLAY_DELIVERED_ENTRY,
    data: { event_id: event, at },
  });
  const deliveryOf = (event: string, at: number, clockOffset?: number) => ({
    type: "custom",
    customType: CARD_DELIVERED_ENTRY,
    data: {
      event_id: event,
      at,
      ...(clockOffset === undefined ? {} : { clock_offset: clockOffset }),
    },
  });
  const reply = { type: "message", message: { role: "assistant", content: "reply" } };

  const onOneBranch = (rows: readonly Record<string, unknown>[]): HostEntry[] =>
    rows.map((row, index) => ({
      id: `m${index}`,
      parentId: index === 0 ? null : `m${index - 1}`,
      ...row,
    }));
  const folded = (state: CardTimesState, entries: readonly HostEntry[]): CardTimesState => {
    for (const entry of entries) reducer.step(state, entry, { onPath: true });
    return state;
  };
  const stored = (state: CardTimesState): string =>
    JSON.stringify(reducer.bound?.(state, START) ?? state);
  const decoded = (text: string): CardTimesState => {
    const state: unknown = JSON.parse(text);
    if (!reducer.validate(state)) throw new Error("card times refused a record's state");
    return state;
  };

  test("an event named between each of 1,635 others is never displaced while 100 of them are, and its reads load no history", () => {
    const rows: Record<string, unknown>[] = [
      { ...cardOf("in-use"), timestamp: stamp(0) },
      { ...deliveryOf("in-use", START), timestamp: stamp(0) },
    ];
    for (let index = 0; index < 1_635; index++) {
      const timestamp = stamp(index / 30);
      const touch = [
        cardOf("in-use"),
        ledgerOf("in-use", START),
        deliveryOf("in-use", START, index),
      ][index % 3];
      rows.push({ ...cardOf(`other-${index}`), timestamp }, { ...touch, timestamp });
    }
    const entries = onOneBranch(rows);
    const expected = cardTimes(entries, ["in-use"]);
    expect(expected.recorded.get("in-use")?.lateOffset).toBe(true);
    let record = stored(reducer.init());
    let from = 0;
    for (let cut = 300; cut < entries.length; cut += 300) {
      record = stored(folded(decoded(record), entries.slice(from, cut)));
      from = cut;
      const kept = decoded(record);
      const inUse = cardEventKey("in-use");
      expect(
        cardTimesRows(kept.rows).some(([key, , , , , returned]) => key === inUse && !returned)
      ).toBe(true);
      expect(kept.slices.some(([, , filter]) => mayHaveDropped(filter, inUse))).toBe(false);
      expect(reducer.read(folded(kept, entries.slice(cut)), 0, ["in-use"])).toEqual(expected);
    }
    const last = folded(decoded(record), entries.slice(from));
    expect(last.slices.reduce((sum, [, count]) => sum + count, 0)).toBe(100);
    expect(
      last.slices.some(([, , filter]) => mayHaveDropped(filter, cardEventKey("other-0")))
    ).toBe(true);
  });

  test("an event of a quiet session under 1,024 rows, older than 72 hours by the newest message, keeps its row, and its reads load no history", () => {
    const entries = onOneBranch([
      { ...cardOf("quiet"), timestamp: stamp(0) },
      { ...ledgerOf("quiet", START), timestamp: stamp(0) },
      { ...deliveryOf("quiet", START + 1_000), timestamp: stamp(0) },
      { ...reply, timestamp: stamp(1) },
      { type: "custom", customType: "cut", timestamp: stamp(2) },
      { ...reply, timestamp: stamp(100) },
      { type: "custom", customType: "cut", timestamp: stamp(101) },
      { ...reply, timestamp: stamp(400) },
      { ...cardOf("later"), timestamp: stamp(401) },
      { type: "custom", customType: "cut", timestamp: stamp(402) },
    ]);
    const query = ["quiet", "later"];
    const expected = cardTimes(entries, query);
    expect(expected.recorded.get("quiet")?.at).toBe(START + 1_000);
    let record = stored(reducer.init());
    let from = 0;
    for (const cut of [4, 6, 9]) {
      record = stored(folded(decoded(record), entries.slice(from, cut)));
      from = cut;
      expect(reducer.read(folded(decoded(record), entries.slice(cut)), 0, query)).toEqual(expected);
    }
  });

  test("a busy session past 1,024 rows lets rows touched 72 hours before go, and keeps every younger row up to 1,536", () => {
    const rows: Record<string, unknown>[] = [];
    const name = (prefix: string, count: number, from: number, minutes: number) => {
      for (let index = 0; index < count; index++) {
        const hours = from + (index * minutes) / 60;
        const timestamp = stamp(hours);
        rows.push(
          { ...cardOf(`${prefix}-${index}`), timestamp },
          { ...deliveryOf(`${prefix}-${index}`, START + hours * HOUR), timestamp }
        );
      }
    };
    name("old", 1_200, 0, 0.5);
    rows.push({ ...reply, timestamp: stamp(100) });
    name("young", 1_600, 100, 0.25);
    const entries = onOneBranch(rows);
    const state = reducer.init();
    const live = () => cardTimesRows(state.rows);
    const youngKeys = new Set(
      Array.from({ length: 1_600 }, (_, index) => cardEventKey(`young-${index}`))
    );
    const keptYoung = () => live().filter(([key]) => youngKeys.has(key)).length;
    for (const [place, entry] of entries.entries()) {
      folded(state, [entry]);
      const young = (state.clock ?? 0) - 72 * HOUR;
      expect(live().length).toBeLessThanOrEqual(1_536);
      if (live().length > 1_024) {
        expect(
          live().every(([, , , , , , touched]) => touched !== null && touched * 60_000 > young)
        ).toBe(true);
      }
      if (place === 2_400) {
        expect(live()).toHaveLength(1_024);
        expect(live()[0]?.[0]).toBe(cardEventKey("old-176"));
      }
      if (place > 2_400) {
        const named = Math.floor((place - 2_401) / 2) + 1;
        expect(keptYoung()).toBe(Math.min(named, 1_536));
        expect(live()).toHaveLength(Math.max(1_024, Math.min(named, 1_536)));
      }
    }
    expect(keptYoung()).toBe(live().length);
    expect(live()[0]?.[0]).toBe(cardEventKey("young-64"));
    const record = decoded(stored(state));
    for (const event of ["young-64", "young-1599"]) {
      expect(reducer.read(record, 0, [event])).toEqual(cardTimes(entries, [event]));
    }
    for (const event of ["old-0", "old-1199", "young-63"]) {
      expect(() => reducer.read(record, 0, [event])).toThrow(Fence);
    }
  });

  test("deliveries recorded after an idle gap, before any message dated after it, keep their rows past 1,024", () => {
    const entries = onOneBranch([
      { ...reply, timestamp: stamp(0) },
      ...Array.from({ length: 1_100 }, (_, index) => ({
        ...deliveryOf(`event-${index}`, START + 100 * HOUR),
        timestamp: stamp(100),
      })),
      { ...reply, timestamp: stamp(100) },
    ]);
    const state = folded(reducer.init(), entries);
    expect(state.rows).toHaveLength(1_100);
    expect(state.slices).toEqual([]);
    const record = decoded(stored(state));
    for (const event of ["event-0", "event-1099"]) {
      expect(reducer.read(record, 0, [event])).toEqual(cardTimes(entries, [event]));
    }
  });

  test("a clock difference recorded after its delivery's event was forgotten fences its read, and a new event's first difference answers", () => {
    const rows: Record<string, unknown>[] = [
      { ...cardOf("event-0"), timestamp: stamp(0) },
      { ...deliveryOf("event-0", START), timestamp: stamp(0) },
      ...Array.from({ length: 1_099 }, (_, index) => ({
        ...cardOf(`event-${index + 1}`),
        timestamp: stamp(1),
      })),
      { ...reply, timestamp: stamp(100) },
      { type: "custom", customType: "cut", timestamp: stamp(100) },
      { ...reply, timestamp: stamp(200) },
      { ...deliveryOf("event-0", START, 1_234), timestamp: stamp(200) },
      { ...cardOf("fresh"), timestamp: stamp(200) },
      { ...deliveryOf("fresh", START + 200 * HOUR, 1_234), timestamp: stamp(200) },
      { ...deliveryOf("event-1099", START + HOUR), timestamp: stamp(200) },
      { ...deliveryOf("event-1099", START + HOUR, 1_234), timestamp: stamp(200) },
    ];
    const entries = onOneBranch(rows);
    const cut = entries.findIndex((entry) => entry.customType === "cut");
    const expected = cardTimes(entries, ["event-0", "fresh", "event-1099"]);
    expect(expected.recorded.get("event-0")?.lateOffset).toBe(true);
    expect(expected.recorded.get("event-1099")?.lateOffset).toBe(true);
    const record = decoded(stored(folded(reducer.init(), entries.slice(0, cut))));
    const forgotten = cardEventKey("event-0");
    expect(cardTimesRows(record.rows).some(([key]) => key === forgotten)).toBe(false);
    const resumed = folded(record, entries.slice(cut));
    expect(resumed.slices.some(([, , filter]) => mayHaveDropped(filter, forgotten))).toBe(false);
    expect(() => reducer.read(resumed, 0, ["event-0"])).toThrow(Fence);
    for (const event of ["fresh", "event-1099"]) {
      expect(reducer.read(resumed, 0, [event])).toEqual(cardTimes(entries, [event]));
    }
    expect(reducer.read(folded(reducer.init(), entries), 0, ["event-0"])).toEqual(
      cardTimes(entries, ["event-0"])
    );
  });

  test("a busy session's rows take under 64 KiB of a record, whatever its event ids hold", () => {
    const rows = Array.from({ length: 96 * 160 }, (_, index) => {
      const event = createHash("sha256").update(`event ${index}`).digest("hex").slice(0, 32);
      const spread = Number.parseInt(event.slice(0, 4), 16);
      const at = START + index * (HOUR / 160) + (spread % 20_000);
      const timestamp = new Date(at).toISOString();
      return [
        { ...ledgerOf(event, at), timestamp },
        { ...deliveryOf(event, at - (spread % 4_000), (spread % 400) - 200), timestamp },
        { ...cardOf(event), timestamp },
      ];
    }).flat();
    const record = stored(folded(reducer.init(), onOneBranch(rows)));
    expect(cardTimesRows(decoded(record).rows)).toHaveLength(1_536);
    expect(Bun.zstdCompressSync(record).toBase64().length).toBeLessThan(64 * 1024);
  });

  test("a card asked about after its slice was forgotten loads the history, from a record and in the live fold, and a younger card without a row has no time", () => {
    const rows = [
      { ...cardOf("old"), timestamp: stamp(0) },
      { ...deliveryOf("old", START + 1_000), timestamp: stamp(0) },
      ...Array.from({ length: 1_600 }, (_, index) => ({
        ...cardOf(`later-${index}`),
        timestamp: stamp(1 + index / 1_600),
      })),
      { type: "custom", customType: "cut", timestamp: stamp(2) },
      { ...reply, timestamp: stamp(100) },
    ];
    const entries = onOneBranch(rows);
    const cut = entries.findIndex((entry) => entry.customType === "cut");
    expect(cardTimes(entries, ["old"]).recorded.get("old")?.at).toBe(START + 1_000);
    const before = decoded(stored(folded(reducer.init(), entries.slice(0, cut))));
    expect(before.forgottenThrough).toBeNull();
    expect(reducer.read(before, 0, ["never-came"])).toEqual(cardTimes(entries, []));

    const live = folded(before, entries.slice(cut));
    const old = cardEventKey("old");
    expect(cardTimesRows(live.rows).some(([key]) => key === old)).toBe(false);
    expect(live.slices.some(([, , filter]) => mayHaveDropped(filter, old))).toBe(false);
    for (const state of [
      live,
      decoded(stored(live)),
      decoded(stored(folded(reducer.init(), entries))),
    ]) {
      for (const card of [{ event: "old", at: START }, { event: "old", at: undefined }, "old"]) {
        expect(() => reducer.read(state, 0, [card])).toThrow(Fence);
      }
      const young = { event: "being-written", at: START + 100 * HOUR };
      expect(reducer.read(state, 0, [young])).toEqual(cardTimes(entries, []));
    }
  });

  test("a card is asked about with its message's time, and one being written with the time it is now", () => {
    const ages = new HostCardAges({ now: () => LATE });
    const shown = { ...card("evt-shown", SENT, SENT), timestamp: SENT };
    const { timestamp: _time, ...untimed } = {
      ...card("evt-untimed", SENT, SENT),
      timestamp: SENT,
    };
    expect(ages.requestEvents([shown, untimed], SESSION)).toEqual([
      { event: "evt-shown", at: SENT },
      { event: "evt-untimed", at: undefined },
    ]);
    expect(ages.writtenEvents(shown, SESSION)).toEqual([{ event: "evt-shown", at: LATE }]);
  });

  test("a stored time reads back exactly, and one that is no whole millisecond fences its own event alone", () => {
    const entries = onOneBranch([
      ledgerOf("no-clock", START + 1),
      deliveryOf("no-clock-delivered", START + 2, -3),
      { ...reply, timestamp: stamp(0) },
      { ...cardOf("card"), timestamp: stamp(0) },
      { ...ledgerOf("before-epoch", -5), timestamp: stamp(1) },
      { ...deliveryOf("fraction", START + 0.1, 7), timestamp: stamp(1) },
      { ...ledgerOf("ledger-fraction", 1e300), timestamp: stamp(1) },
      { ...deliveryOf("late", START + 9), timestamp: stamp(2) },
      { ...deliveryOf("late", START + 9, 0.25), timestamp: stamp(2) },
    ]);
    const record = decoded(stored(folded(reducer.init(), entries)));
    for (const event of ["no-clock", "no-clock-delivered", "card", "before-epoch", "late"]) {
      const expected = cardTimes(entries, [event]);
      expect(expected.recorded.size + expected.times.size).toBe(1);
      expect(reducer.read(record, 0, [event])).toEqual(expected);
    }
    for (const event of ["fraction", "ledger-fraction"]) {
      expect(() => reducer.read(record, 0, [event])).toThrow(Fence);
    }
  });

  test("a stored state is refused unless every column holds one value for each row", () => {
    const entries = [1, 2, 3].map((index) => ({
      ...deliveryOf(`event-${index}`, START + index, index),
      timestamp: stamp(index),
    }));
    const state = JSON.parse(stored(folded(reducer.init(), onOneBranch(entries))));
    const { keys, marks, at, clockOffset, touched } = state.rows;
    expect(reducer.validate(reducer.init())).toBe(true);
    expect(reducer.validate(state)).toBe(true);
    expect(reducer.validate({ ...state, rows: cardTimesRows(state.rows) })).toBe(false);
    for (const rows of [
      { keys: Buffer.from(keys, "base64").subarray(1).toString("base64") },
      { marks: marks.slice(1) },
      { marks: `${marks.slice(1)}c` },
      { at: at.slice(1) },
      { at: [...at.slice(1), null] },
      { clockOffset: clockOffset.slice(1) },
      { touched: [...touched, 0] },
    ]) {
      expect(reducer.validate({ ...state, rows: { ...state.rows, ...rows } })).toBe(false);
    }
  });

  test("records built each on the one before, across both caps, equal those built from every entry byte for byte, and each read answers as the full read or fences", () => {
    expect(reducer.exact).toBeUndefined();
    let answered = 0;
    let fenced = 0;
    let returnedRows = 0;
    let atHardCap = 0;
    let atSoftCap = 0;
    const timeOf = (index: number) =>
      START +
      Math.min(index, 6_000) * 10_000 +
      Math.max(0, index - 6_000) * 5 * 60_000 +
      (index >= 7_000 ? 100 * HOUR : 0);
    for (let seed = 1; seed <= 3; seed++) {
      let events = 0;
      const first: number[] = [];
      let shownLately = 0;
      const delivered = new Map<string, number>();
      const unwritten: string[] = [];
      const generated = generatedHistory(seed, 9_000, START, 60_000, (index, random) => {
        const at = timeOf(index);
        while (shownLately < events && (first[shownLately] ?? at) <= at - 71 * HOUR) {
          shownLately += 1;
        }
        const recent = `e${Math.max(shownLately, events - 1 - random(20))}`;
        const lately = `e${shownLately + random(Math.max(1, events - shownLately))}`;
        const deliver = (event: string, time: number, clockOffset?: number) => {
          delivered.set(event, time);
          return deliveryOf(event, time, clockOffset);
        };
        const recordedFirst = () => {
          const event = `e${events++}`;
          first.push(at);
          unwritten.push(event);
          return random(2) === 0
            ? ledgerOf(event, at)
            : deliver(event, at, random(2) === 0 ? random(100) : undefined);
        };
        if (index >= 7_000 && index < 7_040) return recordedFirst();
        switch (random(22)) {
          case 0:
          case 1:
          case 2:
          case 3:
          case 4:
          case 16:
          case 17: {
            const event = unwritten.length > 0 && random(2) === 0 ? unwritten.shift() : undefined;
            if (event !== undefined) return cardOf(event);
            first.push(at);
            return cardOf(`e${events++}`);
          }
          case 5:
            return recordedFirst();
          case 6:
          case 7:
            return ledgerOf(recent, at - random(3) * 60_000);
          case 8:
            return ledgerOf(recent, random(40) === 0 ? Number.NaN : at);
          case 9:
          case 10:
            return deliver(
              recent,
              at - random(3) * 60_000,
              random(3) === 0 ? random(100) : undefined
            );
          case 11: {
            const event = random(2) === 0 ? recent : lately;
            return deliver(event, delivered.get(event) ?? at, random(100));
          }
          case 12:
          case 13:
            return cardOf(lately);
          case 14:
            return random(2) === 0
              ? ledgerOf(lately, at)
              : deliver(lately, delivered.get(lately) ?? at, random(2) === 0 ? 7 : undefined);
          case 15: {
            const event = `e${random(Math.max(1, shownLately))}`;
            return deliver(event, delivered.get(event) ?? at, random(100));
          }
          default:
            return reply;
        }
      });
      const retimed = new Map(
        generated.entries.map((entry, index): [unknown, HostEntry] => [
          entry.id,
          { ...entry, timestamp: new Date(timeOf(index)).toISOString() },
        ])
      );
      const branch = generated.branch.map((entry) => retimed.get(entry.id) ?? entry);
      const whole = reducer.init();
      let record: string | undefined;
      let from = 0;
      for (let cut = 250; cut < branch.length; cut += 250) {
        const prefix = branch.slice(0, cut);
        folded(whole, branch.slice(from, cut));
        const query = [
          ...new Set(
            branch.slice(Math.max(0, cut - 300), cut).flatMap((entry) => {
              const named = entry.details ?? entry.data;
              return typeof named === "object" && named !== null && "event_id" in named
                ? [String(named.event_id)]
                : [];
            })
          ),
        ];
        const expected = cardTimes(prefix, query);
        expect(reducer.read(whole, 0, query)).toEqual(expected);
        const onward =
          record === undefined ? undefined : folded(decoded(record), branch.slice(from, cut));
        if (onward !== undefined) {
          for (const event of query) {
            const recorded = new Map<string, Delivery>();
            const times = new Map<string, number>();
            const delivery = expected.recorded.get(event);
            const at = expected.times.get(event);
            if (delivery !== undefined) recorded.set(event, delivery);
            if (at !== undefined) times.set(event, at);
            try {
              expect(reducer.read(onward, 0, [event])).toEqual({ recorded, times });
              answered += 1;
            } catch (error) {
              if (!(error instanceof Fence)) throw error;
              fenced += 1;
            }
          }
          const rows = cardTimesRows(onward.rows);
          returnedRows += rows.filter(([, , , , , returned]) => returned).length;
          expect(stored(onward)).toBe(stored(whole));
          const touched = rows[0]?.[6];
          if (rows.length === 1_536) atHardCap += 1;
          if (
            rows.length === 1_024 &&
            touched !== undefined &&
            (touched === null || touched * 60_000 <= (onward.clock ?? 0) - 72 * HOUR)
          ) {
            atSoftCap += 1;
          }
        }
        record = stored(onward ?? whole);
        from = cut;
      }
    }
    expect(atHardCap).toBeGreaterThan(0);
    expect(atSoftCap).toBeGreaterThan(0);
    expect(answered).toBeGreaterThan(fenced);
    expect(fenced).toBeGreaterThan(0);
    expect(returnedRows).toBeGreaterThan(0);
  });
});
