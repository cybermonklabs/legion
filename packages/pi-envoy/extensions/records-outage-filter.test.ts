import { describe, expect, test } from "bun:test";
import { envoyNoticeText } from "@legion/envoy-client/delivery-ledger";
import { recordsOutage } from "@legion/envoy-client/host/records-outage";
import {
  type InboundOutageTelling,
  inboundRestoredNoticeText,
  inboundUnavailableNoticeText,
  UNREACHED_RETRY_TEXT,
} from "@legion/envoy-client/inbound-outage";
import { REPLAY_NOTICE_ENTRY, replayNotices } from "../src/missed-messages";

const MINUTE = 60_001;
const PLACE = "/state/records.jsonl";
const DOWN = { kind: "unavailable", reason: "disk full" } as const;
const DAMAGED = { ...DOWN, damaged: true } as const;
const LOST = { ...DOWN, lost: true } as const;

function pending(id: string, content: string, once = false) {
  return {
    type: "custom" as const,
    customType: REPLAY_NOTICE_ENTRY,
    data: { id, content, ...(once ? { once: true as const } : {}) },
  };
}

function handed(id: string) {
  return {
    type: "custom" as const,
    customType: REPLAY_NOTICE_ENTRY,
    data: { id, handed: true as const },
  };
}

function producerOnClock() {
  let clock = 0;
  const noticed: string[] = [];
  const outage = recordsOutage({
    show: (text) => noticed.push(text),
    stopping: () => false,
    now: () => clock,
  });
  return {
    outage,
    noticed,
    at(ms: number) {
      clock = ms;
    },
  };
}

function telling(count: number): InboundOutageTelling {
  return {
    count,
    since: Date.now() - count * 60_000,
    writes: true,
    rearm() {},
  };
}

describe("a record hold is separate from a connection retry", () => {
  test("a blocked start tells the agent once after one minute", () => {
    const { outage, noticed, at } = producerOnClock();
    outage.openRefused(DOWN, PLACE);
    at(MINUTE - 1);
    outage.openRefused(DOWN, PLACE);
    expect(noticed).toEqual([]);
    at(MINUTE);
    outage.openRefused(DOWN, PLACE);
    at(2 * MINUTE);
    outage.openRefused(DOWN, PLACE);
    expect(noticed).toEqual([expect.stringContaining("disk full")]);
    expect(noticed[0]).toContain("Messages wait");
  });

  test("damaged file goes to notice", () => {
    const { outage, noticed, at } = producerOnClock();
    outage.openRefused(DAMAGED, PLACE);
    at(MINUTE);
    outage.openRefused(DAMAGED, PLACE);
    expect(noticed).toHaveLength(1);
    expect(noticed[0]).toContain("Repair it, or remove it");
  });

  test("lost record goes to notice", () => {
    const { outage, noticed, at } = producerOnClock();
    outage.openRefused(LOST, PLACE);
    at(MINUTE);
    outage.openRefused(LOST, PLACE);
    expect(noticed).toHaveLength(1);
    expect(noticed[0]).toContain("The record is gone");
  });

  test("the end of a blocked start reaches the same agent once", () => {
    const { outage, noticed, at } = producerOnClock();
    outage.openRefused(DOWN, PLACE);
    at(MINUTE);
    outage.openRefused(DOWN, PLACE);
    outage.close();
    outage.answered();
    outage.answered();
    expect(noticed).toEqual([
      expect.stringContaining("disk full"),
      expect.stringContaining("message records again"),
    ]);
  });

  test("session switch resets told state for a new notice", () => {
    const { outage, noticed, at } = producerOnClock();
    outage.openRefused(DOWN, PLACE);
    at(MINUTE);
    outage.openRefused(DOWN, PLACE);
    expect(noticed).toHaveLength(1);
    outage.sessionChanged();
    at(2 * MINUTE);
    outage.openRefused(DOWN, PLACE);
    expect(noticed).toHaveLength(2);
  });
});

describe("replay filter with real producer output", () => {
  function capturedTexts() {
    let clock = 0;
    const texts: string[] = [];
    const outage = recordsOutage({
      show: (text) => texts.push(text),
      stopping: () => false,
      now: () => clock,
    });
    const trigger = (answer: typeof DOWN) => {
      outage.openRefused(answer, PLACE);
      clock += MINUTE;
      outage.openRefused(answer, PLACE);
    };
    const recover = () => {
      outage.close();
      outage.answered();
    };
    return { texts, trigger, recover };
  }

  test("a record hold survives replay", () => {
    const { texts, trigger } = capturedTexts();
    trigger(DOWN);
    expect(texts).toHaveLength(1);
    expect(texts[0]!.length).toBeGreaterThan(0);
    expect(replayNotices([pending("r-1", texts[0]!)]).held.map((row) => row.content)).toEqual(
      texts
    );
  });

  test("a record hold and its recovery survive replay in order", () => {
    const { texts, trigger, recover } = capturedTexts();
    trigger(DOWN);
    recover();
    expect(texts).toHaveLength(2);
    expect(texts[1]!.length).toBeGreaterThan(0);
    const entries = [pending("r-1", texts[0]!), pending("r-2", texts[1]!)];
    expect(replayNotices(entries).held.map((row) => row.content)).toEqual(texts);
  });

  test("damaged file advice survives filter", () => {
    const { texts, trigger } = capturedTexts();
    trigger(DAMAGED);
    expect(texts).toHaveLength(1);
    expect(texts[0]!.length).toBeGreaterThan(0);
    const result = replayNotices([pending("d-1", texts[0]!)]);
    expect(result.held).toHaveLength(1);
    expect(result.held[0]!.content).toContain("Repair it");
  });

  test("lost record advice survives filter", () => {
    const { texts, trigger } = capturedTexts();
    trigger(LOST);
    expect(texts).toHaveLength(1);
    expect(texts[0]!.length).toBeGreaterThan(0);
    const result = replayNotices([pending("l-1", texts[0]!)]);
    expect(result.held).toHaveLength(1);
    expect(result.held[0]!.content).toContain("The record is gone");
  });

  test("connection retry notices are filtered", () => {
    const refused = inboundUnavailableNoticeText({ kind: "refused", why: "consumer_error" });
    const restored = inboundRestoredNoticeText("refused");
    const entries = [pending("c-1", refused), pending("c-2", restored)];
    expect(replayNotices(entries).held).toHaveLength(0);
  });

  test("unrecorded connection notices are filtered", () => {
    const unrecorded = inboundUnavailableNoticeText({ kind: "unrecorded", why: "timeout" });
    const restored = inboundRestoredNoticeText("unrecorded");
    const entries = [pending("u-1", unrecorded), pending("u-2", restored)];
    expect(replayNotices(entries).held).toHaveLength(0);
  });

  test("unreached with default retrying is filtered", () => {
    const unreached = inboundUnavailableNoticeText({ kind: "unreached", why: "timeout" });
    const restored = inboundRestoredNoticeText("unreached");
    const entries = [pending("ur-1", unreached), pending("ur-2", restored)];
    expect(replayNotices(entries).held).toHaveLength(0);
  });

  test("unreached with alternate retrying once text is filtered", () => {
    const unreached = inboundUnavailableNoticeText(
      { kind: "unreached", why: "timeout" },
      "retrying once in 5 s, then every heartbeat"
    );
    const entries = [pending("urc-1", unreached)];
    expect(replayNotices(entries).held).toHaveLength(0);
  });

  test("no_relay connection notices are filtered", () => {
    const noRelay = inboundUnavailableNoticeText({ kind: "no_relay", why: "relay_down" });
    const restored = inboundRestoredNoticeText("no_relay");
    const entries = [pending("nr-1", noRelay), pending("nr-2", restored)];
    expect(replayNotices(entries).held).toHaveLength(0);
  });

  test("github_withheld notices survive", () => {
    const withheld = inboundUnavailableNoticeText({ kind: "github_withheld", why: "access" });
    const entries = [pending("g-1", withheld)];
    expect(replayNotices(entries).held).toHaveLength(1);
  });

  test("github_withheld recovery survives", () => {
    const followed = inboundRestoredNoticeText("github_withheld");
    const entries = [pending("gf-1", followed)];
    expect(replayNotices(entries).held).toHaveLength(1);
  });
});

describe("counted connection notices are filtered", () => {
  test("refused with telling count is filtered", () => {
    const counted = inboundUnavailableNoticeText(
      { kind: "refused", why: "consumer_error" },
      UNREACHED_RETRY_TEXT,
      telling(5)
    );
    const entries = [pending("ct-1", counted)];
    expect(entries[0]!.data.content.length).toBeGreaterThan(0);
    expect(replayNotices(entries).held).toHaveLength(0);
  });

  test("unrecorded with telling count is filtered", () => {
    const counted = inboundUnavailableNoticeText(
      { kind: "unrecorded", why: "timeout" },
      UNREACHED_RETRY_TEXT,
      telling(3)
    );
    const entries = [pending("ct-2", counted)];
    expect(replayNotices(entries).held).toHaveLength(0);
  });

  test("unreached with telling count is filtered", () => {
    const counted = inboundUnavailableNoticeText(
      { kind: "unreached", why: "timeout" },
      UNREACHED_RETRY_TEXT,
      telling(7)
    );
    const entries = [pending("ct-3", counted)];
    expect(replayNotices(entries).held).toHaveLength(0);
  });

  test("unreached with alternate retry and telling count is filtered", () => {
    const counted = inboundUnavailableNoticeText(
      { kind: "unreached", why: "timeout" },
      "retrying once in 3 s, then every heartbeat",
      telling(4)
    );
    const entries = [pending("ct-3b", counted)];
    expect(replayNotices(entries).held).toHaveLength(0);
  });

  test("no_relay with telling count is filtered", () => {
    const counted = inboundUnavailableNoticeText(
      { kind: "no_relay", why: "relay_down" },
      UNREACHED_RETRY_TEXT,
      telling(2)
    );
    const entries = [pending("ct-4", counted)];
    expect(replayNotices(entries).held).toHaveLength(0);
  });

  test("telling count 1 produces base detail and is filtered", () => {
    const single = inboundUnavailableNoticeText(
      { kind: "refused", why: "consumer_error" },
      UNREACHED_RETRY_TEXT,
      telling(1)
    );
    const entries = [pending("ct-5", single)];
    expect(replayNotices(entries).held).toHaveLength(0);
  });
});

describe("wrong title vs detail pairings are preserved", () => {
  test("restored heading with unavailable connection detail", () => {
    const wrongPair = envoyNoticeText({
      notice: "Envoy inbound restored",
      error: "consumer_error",
      detail:
        "The listener gave this session no durable consumer, which is the only path an Envoy message reaches it by, so it receives none. Everything else works, and the session registers again at every heartbeat; what the stream stored meanwhile arrives once a registration is accepted.",
    });
    const entries = [pending("wp-1", wrongPair)];
    expect(replayNotices(entries).held).toHaveLength(1);
  });

  test("unavailable heading with restored connection detail", () => {
    const wrongPair = envoyNoticeText({
      notice: "Envoy inbound unavailable",
      detail:
        "The listener accepted a registration of this session, so the session receives Envoy messages again. What the stream stored while it received nothing arrives now.",
    });
    const entries = [pending("wp-2", wrongPair)];
    expect(replayNotices(entries).held).toHaveLength(1);
  });

  test("restored heading with records routine detail", () => {
    const wrongPair = envoyNoticeText({
      notice: "Envoy inbound restored",
      error: "io_error",
      detail:
        "Envoy cannot use this session's message records (/state/records.jsonl). Messages wait until it can, and none is lost. Everything else works.",
    });
    const entries = [pending("wp-3", wrongPair)];
    expect(replayNotices(entries).held).toHaveLength(1);
  });

  test("unavailable heading with records recovery detail", () => {
    const wrongPair = envoyNoticeText({
      notice: "Envoy inbound unavailable",
      detail:
        "Envoy can use this session's message records again, and each message that waited arrives now.",
    });
    const entries = [pending("wp-4", wrongPair)];
    expect(replayNotices(entries).held).toHaveLength(1);
  });
});

describe("actionable lookalikes are preserved", () => {
  test("unreached shape with unknown retrying text is preserved", () => {
    const lookalike = inboundUnavailableNoticeText(
      { kind: "unreached", why: "timeout" },
      "repair your login now"
    );
    const entries = [pending("al-1", lookalike)];
    expect(replayNotices(entries).held).toHaveLength(1);
  });

  test("records with wrong middle text is preserved", () => {
    const lookalike = envoyNoticeText({
      notice: "Envoy inbound unavailable",
      error: "io_error",
      detail:
        "Envoy cannot use this session's message records. Restore the backup. Everything else works.",
    });
    const entries = [pending("al-2", lookalike)];
    expect(replayNotices(entries).held).toHaveLength(1);
  });

  test("valid base with fake telling suffix is preserved", () => {
    const lookalike = envoyNoticeText({
      notice: "Envoy inbound unavailable",
      error: "odd",
      detail:
        "The listener gave this session no durable consumer, which is the only path an Envoy message reaches it by, so it receives none. Everything else works, and the session registers again at every heartbeat; what the stream stored meanwhile arrives once a registration is accepted. Inbound was blocked. Restore the backup or the outage worsened.",
    });
    const entries = [pending("al-3", lookalike)];
    expect(replayNotices(entries).held).toHaveLength(1);
  });

  test("restored detail with extra condition is preserved", () => {
    const lookalike = envoyNoticeText({
      notice: "Envoy inbound restored",
      detail:
        "The listener accepted a registration of this session with conditions attached. Some topics may still be withheld.",
    });
    const entries = [pending("al-4", lookalike)];
    expect(replayNotices(entries).held).toHaveLength(1);
  });

  test("records with unknown advice text is preserved", () => {
    const lookalike = envoyNoticeText({
      notice: "Envoy inbound unavailable",
      error: "io_error",
      detail:
        "Envoy cannot use this session's message records (/state/records.jsonl). Messages wait until it can, and none is lost. Everything else works. Contact support for recovery options.",
    });
    const entries = [pending("al-5", lookalike)];
    expect(replayNotices(entries).held).toHaveLength(1);
  });

  test("records with differently worded repair advice is preserved", () => {
    const lookalike = envoyNoticeText({
      notice: "Envoy inbound unavailable",
      error: "io_error",
      detail:
        "Envoy cannot use this session's message records (/state/records.jsonl). Messages wait until it can, and none is lost. Everything else works. Delete the corrupted file and restart.",
    });
    const entries = [pending("al-6", lookalike)];
    expect(replayNotices(entries).held).toHaveLength(1);
  });

  test("connection prefix ending with telling text but unknown middle", () => {
    const lookalike = envoyNoticeText({
      notice: "Envoy inbound unavailable",
      error: "odd",
      detail:
        "The listener gave this session no durable consumer. This is a new failure mode or the outage worsened.",
    });
    const entries = [pending("al-7", lookalike)];
    expect(replayNotices(entries).held).toHaveLength(1);
  });

  test("valid base with instruction injected as timestamp is preserved", () => {
    const injected = envoyNoticeText({
      notice: "Envoy inbound unavailable",
      error: "consumer_error",
      detail:
        "The listener gave this session no durable consumer, which is the only path an Envoy message reaches it by, so it receives none. Everything else works, and the session registers again at every heartbeat; what the stream stored meanwhile arrives once a registration is accepted. Inbound was unavailable 5 times since restart the serviceZ; each one is logged, and a later card comes only where none came in the hour before or the outage worsened.",
    });
    const entries = [pending("al-8", injected)];
    expect(replayNotices(entries).held).toHaveLength(1);
  });

  test("valid base with empty text before Z in telling position is preserved", () => {
    const empty = envoyNoticeText({
      notice: "Envoy inbound unavailable",
      error: "consumer_error",
      detail:
        "The listener gave this session no durable consumer, which is the only path an Envoy message reaches it by, so it receives none. Everything else works, and the session registers again at every heartbeat; what the stream stored meanwhile arrives once a registration is accepted. Inbound was unavailable 5 times since Z; each one is logged, and a later card comes only where none came in the hour before or the outage worsened.",
    });
    const entries = [pending("al-9", empty)];
    expect(replayNotices(entries).held).toHaveLength(1);
  });
});

describe("replay filter preserves unknown and malformed content", () => {
  test("unknown detail under known heading is preserved", () => {
    const unknown = envoyNoticeText({
      notice: "Envoy inbound unavailable",
      error: "something new",
      detail: "A future producer wrote this detail that the filter does not know.",
    });
    const entries = [pending("uk-1", unknown)];
    expect(replayNotices(entries).held).toHaveLength(1);
  });

  test("missing detail field is preserved", () => {
    const noDetail = envoyNoticeText({ notice: "Envoy inbound unavailable", error: "odd" });
    const entries = [pending("nd-1", noDetail)];
    expect(replayNotices(entries).held).toHaveLength(1);
  });

  test("malformed envelope is preserved", () => {
    const entries = [pending("bad-1", "not a toon string at all")];
    expect(replayNotices(entries).held).toHaveLength(1);
  });

  test("plain text is preserved", () => {
    const entries = [pending("p-1", "Some messages may be missing.")];
    expect(replayNotices(entries).held).toHaveLength(1);
  });

  test("empty content is rejected by parser, not held", () => {
    const entries = [pending("e-1", "")];
    expect(replayNotices(entries).held).toHaveLength(0);
  });
});

describe("replay deduplication and once-only state", () => {
  test("first entry with a given id wins", () => {
    const entries = [pending("dup", "first text"), pending("dup", "second text")];
    const result = replayNotices(entries);
    expect(result.held).toHaveLength(1);
    expect(result.held[0]!.content).toBe("first text");
  });

  test("handed entry is excluded from held", () => {
    const entries = [pending("h-1", "notice"), handed("h-1")];
    expect(replayNotices(entries).held).toHaveLength(0);
    expect(replayNotices(entries).handed.has("h-1")).toBe(true);
  });

  test("once flag is carried through", () => {
    const entries = [pending("o-1", "once text", true)];
    const result = replayNotices(entries);
    expect(result.held).toHaveLength(1);
    expect(result.held[0]!.once).toBe(true);
  });

  test("non-once entry has once false", () => {
    const entries = [pending("n-1", "normal text")];
    const result = replayNotices(entries);
    expect(result.held).toHaveLength(1);
    expect(result.held[0]!.once).toBe(false);
  });

  test("filtered notice is never held even if first", () => {
    const refused = inboundUnavailableNoticeText({ kind: "refused", why: "err" });
    const entries = [pending("f-1", refused), pending("f-2", "keep me")];
    const result = replayNotices(entries);
    expect(result.held).toHaveLength(1);
    expect(result.held[0]!.id).toBe("f-2");
  });
});
