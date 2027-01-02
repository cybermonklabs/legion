import { expect, jest, test } from "bun:test";
import { mkdtempSync, rmSync, truncateSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { renderInbound } from "@legion/envoy-client/delivery";
import type { HandledIdentity } from "@legion/envoy-client/host/identity";
import { MAY_BE_A_REPEAT } from "@legion/envoy-client/host/identity";
import { identityFromCard } from "@legion/envoy-client/host/legacy-takeover";
import { LOOP_SLICE_MS } from "@legion/pi-shared/loop-slice";
import type { PiApi, SessionContext } from "@legion/pi-shared/pi-types";
import { captureEnvironment } from "@legion/test-fixtures/environment";
import { decode } from "@toon-format/toon";
import { onPassClock, settle } from "../test/extension-harness";
import { cardStoreRoot, saveWholeCard } from "./card-room";
import { ChildRefusedError, childRefusalOf } from "./ended-subagent-mail";
import { SubagentInbox, showSubagentNotice } from "./subagent-inbox";

const identity: HandledIdentity = {
  sessionId: "ses_parent",
  source: "agent",
  sessionMail: true,
  eventId: "mail-a",
  sender: "ses_peer",
  wordsDigest: "words-a",
  publicationDigest: "publication-a",
};

const FIRST = { mayBeRepeat: false };

function fixture(
  save?: () => Promise<void>,
  host: {
    readonly queues?: boolean;
    readonly sends?: () => void | Promise<void>;
    readonly keepWhole?: (identity: HandledIdentity, text: string) => string | undefined;
    readonly reading?: () => void;
  } = {}
) {
  const entries: unknown[] = [];
  const sent: string[] = [];
  const handed: HandledIdentity[] = [];
  const notices: string[] = [];
  const logs: string[] = [];
  const queued: ((announce: boolean) => void)[] = [];
  let inbox: SubagentInbox;
  const context = {
    cwd: "/tmp",
    hasUI: false,
    setInterval: () => undefined,
    setTimeout: () => undefined,
    ui: { notify: () => undefined },
    sessionManager: {
      getSessionId: () => "ses_child",
      getSessionFile: () => undefined,
      ensureOnDisk: async () => undefined,
      getEntries: () => {
        host.reading?.();
        return entries;
      },
      ...(save === undefined ? {} : { flushSyncThenConfirm: save }),
    },
  } satisfies SessionContext;
  inbox = new SubagentInbox({
    context: () => context,
    open: () => true,
    keepWhole: host.keepWhole ?? (() => "saved-card.txt"),
    send(content, details) {
      const words = typeof content === "string" ? content : JSON.stringify(content);
      sent.push(words);
      handed.push(details.subagentIdentity);
      const message = { customType: "envoy-message", content, details };
      const show = (announce: boolean) => {
        entries.push({ type: "custom_message", ...message });
        if (announce) inbox.written(message);
      };
      if (host.queues === true) queued.push(show);
      else show(true);
      return host.sends === undefined ? Promise.resolve() : host.sends();
    },
    notice: (text) => notices.push(text),
    log: (text) => logs.push(text),
  });
  return {
    inbox,
    context,
    entries,
    sent,
    handed,
    notices,
    logs,
    showQueued: (count = queued.length, { announce = true } = {}) => {
      for (const show of queued.splice(0, count)) show(announce);
    },
    says: (stopReason: string) => {
      const message = { role: "assistant", stopReason };
      entries.push({ type: "message", message });
      inbox.written(message);
    },
  };
}

const event = (index: number): HandledIdentity => ({
  sessionId: "ses_child",
  source: ["github", "program", "dispatch-repair"][index % 3] ?? "github",
  eventId: `event-${index}`,
});

const eventCard = (index: number): string => `${index}\n`.padEnd(60_000, "a");

function deliverBurst(inbox: SubagentInbox) {
  return Promise.allSettled(
    Array.from({ length: 100 }, (_, index) =>
      inbox.deliver(event(index), eventCard(index), undefined, "notifications.github.checks")
    )
  );
}

test("a busy child receives at most 131072 bytes from 100 event cards before its first save", async () => {
  const child = fixture(async () => undefined, { queues: true });
  const deliveries = deliverBurst(child.inbox);
  try {
    await settle();
    expect(
      child.sent.reduce((bytes, text) => bytes + Buffer.byteLength(text), 0)
    ).toBeLessThanOrEqual(131_072);
    expect(child.sent[0]).toBe(eventCard(0));
    expect(child.sent[1]).toContain("id: event-1");
    expect(child.sent[1]).toContain("topic: notifications.github.checks");
    expect(child.sent[1]).toContain("saved-card.txt");
    expect(Buffer.byteLength(child.sent[1] ?? "")).toBeLessThanOrEqual(2_048);
    expect(child.sent.length).toBeLessThan(100);
  } finally {
    await child.inbox.close();
    await deliveries;
  }
});

test("a legacy child that gives no receipt still reserves room until it writes", async () => {
  const child = fixture(undefined, { queues: true, sends: () => undefined });
  let settled = false;
  const deliveries = deliverBurst(child.inbox).then((results) => {
    settled = true;
    return results;
  });
  try {
    await settle();
    expect(child.sent.length).toBeLessThan(100);
    expect(settled).toBe(false);
    const handedBeforeWrite = child.sent.length;
    child.showQueued();
    await settle();
    expect(child.sent.length).toBeGreaterThan(handedBeforeWrite);
    for (let index = 0; index < 100 && child.entries.length < 100; index += 1) {
      child.showQueued();
      await settle();
    }
    expect(child.sent).toHaveLength(100);
    expect((await deliveries).every((delivery) => delivery.status === "fulfilled")).toBe(true);
  } finally {
    await child.inbox.close();
    await deliveries;
  }
});

test("each event card is handed in order once as the child saves its backlog", async () => {
  const confirmed = Promise.withResolvers<void>();
  const child = fixture(() => confirmed.promise, { queues: true });
  const deliveries = deliverBurst(child.inbox);
  try {
    await settle();
    const handedBeforeSave = child.sent.length;
    expect(handedBeforeSave).toBeLessThan(100);
    child.showQueued(1);
    await settle();
    expect(child.sent).toHaveLength(handedBeforeSave);
    confirmed.resolve();
    await settle();
    expect(child.sent.length).toBeGreaterThan(handedBeforeSave);
    for (let index = 0; index < 100; index += 1) {
      child.showQueued();
      await settle();
    }
    expect(child.handed.map(({ eventId }) => eventId)).toEqual(
      Array.from({ length: 100 }, (_, index) => `event-${index}`)
    );
    expect(await deliveries).toEqual(
      Array.from({ length: 100 }, () => ({ status: "fulfilled", value: undefined }))
    );
  } finally {
    confirmed.resolve();
    await child.inbox.close();
    await deliveries;
  }
});

test("an event delivery stays pending while it waits for child inbox room", async () => {
  const child = fixture(async () => undefined, { queues: true });
  const blocker = { ...identity, source: "human" };
  const occupying = child.inbox.deliver(blocker, "p".repeat(131_072));
  const waiting = child.inbox.deliver(event(0), "waiting event");
  const deliveries = Promise.allSettled([occupying, waiting]);
  try {
    await settle();
    expect(child.handed).toEqual([blocker]);
    expect(await Promise.race([waiting, "pending"])).toBe("pending");
    child.showQueued(1);
    await settle();
    expect(child.handed).toEqual([blocker, event(0)]);
    expect(await Promise.race([waiting, "pending"])).toBe("pending");
    child.showQueued(1);
    expect(await waiting).toBeUndefined();
  } finally {
    await child.inbox.close();
    await deliveries;
  }
});

test("a waiting event finds a new child journal line without a message_end notification", () =>
  onPassClock(async (clock) => {
    const idleTimers = jest.getTimerCount();
    const confirmed = Promise.withResolvers<void>();
    let saves = 0;
    const child = fixture(
      () => {
        saves += 1;
        return confirmed.promise;
      },
      { queues: true }
    );
    const blocker = { ...identity, source: "human" };
    child.entries.push({
      type: "custom_message",
      customType: "envoy-message",
      content: "an earlier copy of the card",
      details: { subagentIdentity: blocker },
    });
    const occupying = child.inbox.deliver(blocker, "p".repeat(131_072));
    const waiting = child.inbox.deliver(event(0), "waiting event");
    const deliveries = Promise.allSettled([occupying, waiting]);
    try {
      await clock.steps(750, 250);
      expect(child.handed).toEqual([blocker]);
      expect(saves).toBe(0);
      expect(jest.getTimerCount()).toBe(idleTimers + 1);

      child.showQueued(1, { announce: false });
      expect(child.entries).toHaveLength(2);
      await clock.steps(750, 250);
      expect(saves).toBe(1);
      expect(child.handed).toEqual([blocker]);
      expect(await Promise.race([occupying, "pending"])).toBe("pending");

      confirmed.resolve();
      await settle();
      expect(child.handed).toEqual([blocker, event(0)]);
      expect(jest.getTimerCount()).toBe(idleTimers + 1);
      child.showQueued();
      await expect(deliveries).resolves.toEqual([
        { status: "fulfilled", value: undefined },
        { status: "fulfilled", value: undefined },
      ]);
      expect(jest.getTimerCount()).toBe(idleTimers);
    } finally {
      confirmed.resolve();
      await child.inbox.close();
      await deliveries;
    }
  }));

test("polling a full inbox leaves detail reads flat while the child journal is unchanged", () =>
  onPassClock(async (clock) => {
    const child = fixture(async () => undefined, { queues: true });
    const deliveries = deliverBurst(child.inbox);
    let historyReads = 0;
    try {
      await settle();
      expect(child.handed.length).toBeGreaterThan(1);
      expect(child.handed.length).toBeLessThan(100);
      for (let index = 0; index < 128; index += 1) {
        const details = { subagentIdentity: event(1_000 + index) };
        child.entries.push({
          type: "custom_message",
          customType: "envoy-message",
          get details() {
            historyReads += 1;
            return details;
          },
        });
      }
      await clock.advance(250);
      const firstRead = historyReads;
      expect(firstRead).toBeGreaterThan(0);
      await clock.steps(750, 250);
      expect(historyReads).toBe(firstRead);
    } finally {
      child.entries.length = 0;
      await child.inbox.close();
      await deliveries;
    }
  }));

test("a lone child card without message_end gets a receipt after its journal save", () =>
  onPassClock(async (clock) => {
    const idleTimers = jest.getTimerCount();
    const confirmed = Promise.withResolvers<void>();
    let saves = 0;
    const child = fixture(
      () => {
        saves += 1;
        return confirmed.promise;
      },
      { queues: true }
    );
    const lone = child.inbox.deliver(event(0), "lone child event");
    const outcome = Promise.allSettled([lone]);
    try {
      await settle();
      expect(child.handed).toEqual([event(0)]);
      child.showQueued(1, { announce: false });
      expect(child.entries).toHaveLength(1);
      await clock.steps(750, 250);
      expect(saves).toBe(1);
      expect(await Promise.race([lone, "pending"])).toBe("pending");
      confirmed.resolve();
      await expect(outcome).resolves.toEqual([{ status: "fulfilled", value: undefined }]);
      expect(jest.getTimerCount()).toBe(idleTimers);
    } finally {
      confirmed.resolve();
      await child.inbox.close();
      await outcome;
    }
  }));

test("child shutdown rejects deliveries of events waiting for inbox room", () =>
  onPassClock(async () => {
    const idleTimers = jest.getTimerCount();
    const child = fixture(async () => undefined, { queues: true });
    const blocker = { ...identity, source: "human" };
    const occupying = Promise.allSettled([child.inbox.deliver(blocker, "p".repeat(131_072))]);
    const waiting = Promise.allSettled([
      child.inbox.deliver(event(0), "first waiting event"),
      child.inbox.deliver(event(1), "second waiting event"),
    ]);
    try {
      await settle();
      expect(child.handed).toEqual([blocker]);
      expect(await Promise.race([waiting, "pending"])).toBe("pending");
      expect(jest.getTimerCount()).toBe(idleTimers + 1);
    } finally {
      await child.inbox.close();
      await occupying;
    }
    expect((await waiting).map(({ status }) => status)).toEqual(["rejected", "rejected"]);
    expect(child.handed).toEqual([blocker]);
    expect(jest.getTimerCount()).toBe(idleTimers);
  }));

test("agent mail and a direct reply bypass an event burst and use the child's remaining room", async () => {
  const child = fixture(async () => undefined, { queues: true });
  const burst = deliverBurst(child.inbox);
  await settle();
  const agentMail = "m".repeat(65_536);
  const reply = "direct reply";
  const later = "later event";
  const deliveries = Promise.allSettled([
    child.inbox.deliver(identity, agentMail),
    child.inbox.deliver(event(100), reply, FIRST),
    child.inbox.deliver(event(101), later),
  ]);
  try {
    await settle();
    expect(child.sent).toContain(agentMail);
    expect(child.sent).toContain(reply);
    expect(child.sent.includes(later)).toBe(false);
    const handed = child.sent.length;
    child.showQueued(1);
    await settle();
    expect(child.sent).toHaveLength(handed);
  } finally {
    await child.inbox.close();
    await Promise.all([burst, deliveries]);
  }
});

test("large cards from people go whole while event cards wait for room", async () => {
  const child = fixture(async () => undefined, { queues: true });
  const burst = deliverBurst(child.inbox);
  await settle();
  const people: HandledIdentity[] = ["human", "slack", "whatsapp", "ghostwispr"].map(
    (source, index) => ({ ...event(100 + index), source })
  );
  people.push({
    ...event(105),
    person: { resource: "message", id: "person", target: "ses_child", attempt: 1, mode: "aside" },
  });
  const cards = people.map((person) => ({
    person,
    words: `${person.source} card\n`.padEnd(65_537, "p"),
  }));
  const deliveries = Promise.allSettled(
    cards.map(({ person, words }) => child.inbox.deliver(person, words))
  );
  try {
    await settle();
    const cutOrWaiting = cards
      .filter(({ words }) => !child.sent.includes(words))
      .map(({ person }) => person.source);
    expect(cutOrWaiting).toEqual([]);
  } finally {
    await child.inbox.close();
    await Promise.all([burst, deliveries]);
  }
});

test("a person's Dispatch card goes whole while an agent's Dispatch event waits and gets a stub", async () => {
  const child = fixture(async () => undefined, { queues: true });
  const blocker = { ...identity, source: "human" };
  const agent = { ...event(0), source: "dispatch" };
  const person = { ...event(1), source: "dispatch" };
  const topic = "notifications.dispatch.record.CARDS";
  const humanCard = "person's card\n".padEnd(65_537, "p");
  const deliveries = Promise.allSettled([
    child.inbox.deliver(blocker, "b".repeat(131_072)),
    child.inbox.deliver(agent, "agent's event\n".padEnd(60_000, "a"), undefined, topic, false),
    child.inbox.deliver(person, humanCard, undefined, topic, true),
  ]);
  try {
    await settle();
    expect(child.handed).toEqual([blocker, person]);
    expect(child.sent[1]).toBe(humanCard);
    child.showQueued(1);
    await settle();
    expect(child.handed).toEqual([blocker, person, agent]);
    const stub = child.sent[2] ?? "";
    expect(Buffer.byteLength(stub)).toBeLessThanOrEqual(2_048);
    expect(decode(stub)).toMatchObject({ envoy: { id: "event-0", topic } });
    child.showQueued();
    expect((await deliveries).map(({ status }) => status)).toEqual([
      "fulfilled",
      "fulfilled",
      "fulfilled",
    ]);
  } finally {
    await child.inbox.close();
    await deliveries;
  }
});

test("a lone oversized event has a stub, its original identity, and a complete saved card", async () => {
  const root = mkdtempSync(join(tmpdir(), "subagent-card-"));
  let saved = "";
  const saveStarted = Promise.withResolvers<void>();
  const confirmed = Promise.withResolvers<void>();
  const child = fixture(
    () => {
      saveStarted.resolve();
      return confirmed.promise;
    },
    {
      queues: true,
      keepWhole: (identity, text) => {
        saved = saveWholeCard(root, identity.sessionId, identity.eventId ?? "event", text);
        return saved;
      },
    }
  );
  const key = { ...event(0), sourceEventId: "upstream-check", publicationDigest: "check-1" };
  const original = "Check report ✅\n".padEnd(65_537, "x");
  const delivery = Promise.allSettled([
    child.inbox.deliver(key, original, undefined, "notifications.github.checks"),
  ]);
  try {
    await settle();
    expect(child.sent).toHaveLength(1);
    const stub = child.sent[0] ?? "";
    expect(Buffer.byteLength(stub)).toBeLessThanOrEqual(2_048);
    expect(stub).toContain(`the whole card is in ${saved}`);
    expect(child.handed).toEqual([key]);
    expect(await Bun.file(saved).text()).toBe(original);
    expect(await Promise.race([delivery, "pending"])).toBe("pending");
    child.showQueued();
    await saveStarted.promise;
    await settle();
    expect(await Promise.race([delivery, "pending"])).toBe("pending");
    confirmed.resolve();
    expect(await delivery).toEqual([{ status: "fulfilled", value: undefined }]);
  } finally {
    confirmed.resolve();
    await child.inbox.close();
    await delivery;
    rmSync(root, { recursive: true });
  }
});

test("a large notice is handed to a busy child as a decodable TOON stub", () => {
  const sent: Parameters<PiApi["sendMessage"]>[] = [];
  const sendMessage: PiApi["sendMessage"] = (...args) => {
    sent.push(args);
  };
  const original = "Envoy notice\n".padEnd(65_537, "n");
  showSubagentNotice({ sendMessage }, { isIdle: () => false }, original);
  expect(sent).toHaveLength(1);
  const [message, options] = sent[0] ?? [];
  const words = message !== undefined && "content" in message ? String(message.content) : "";
  expect(Buffer.byteLength(words)).toBeLessThanOrEqual(2_048);
  expect(words).toStartWith("envoy:\n");
  expect(decode(words)).toMatchObject({
    envoy: {
      id: expect.stringMatching(/^[0-9a-f-]{36}$/),
      topic: "envoy notice",
      note: expect.stringContaining("[envoy: card cut"),
    },
  });
  expect(options).toEqual({ deliverAs: "aside", triggerTurn: false });
});

test("an oversized child notice names the full Envoy card store in its stub", () => {
  const root = mkdtempSync(join(tmpdir(), "subagent-full-card-store-"));
  const restore = captureEnvironment(["TMPDIR"]);
  try {
    process.env.TMPDIR = root;
    expect(tmpdir()).toBe(root);
    const { context } = fixture();
    const stored = saveWholeCard(
      cardStoreRoot(),
      context.sessionManager.getSessionId(),
      "existing",
      "a fresh card"
    );
    truncateSync(stored, 256 * 1024 * 1024);
    const sent: string[] = [];
    showSubagentNotice(
      {
        sendMessage(message) {
          if ("content" in message && typeof message.content === "string") {
            sent.push(message.content);
          }
        },
      },
      context,
      "Large Envoy notice\n".padEnd(65_537, "n")
    );
    expect(sent).toHaveLength(1);
    expect(decode(sent[0] ?? "")).toMatchObject({
      envoy: {
        note: expect.stringMatching(
          /the whole card of event [0-9a-f-]{36} was not saved because the Envoy card store of this session is full/
        ),
      },
    });
  } finally {
    restore();
    rmSync(root, { recursive: true });
  }
});

for (const failure of ["refused", "hung"] as const) {
  test(`one subagent hold stops later mail and tells only that conversation (${failure})`, () =>
    onPassClock(async (clock) => {
      let saving = false;
      const held = Promise.withResolvers<void>();
      const host = fixture(async () => {
        if (saving) return;
        if (failure === "hung") await held.promise;
        else throw new Error("the child's journal is unavailable");
      });
      const first = host.inbox.deliver(identity, "first message");
      await clock.steps(1_000, 100);
      const second = host.inbox.deliver(
        {
          ...identity,
          eventId: "mail-b",
          publicationDigest: "publication-b",
          wordsDigest: "words-b",
        },
        "second message"
      );
      await clock.steps(60_500, 500);
      expect(host.sent).toEqual(["first message"]);
      expect(
        host.notices.filter((text) => text.includes("Envoy inbound unavailable"))
      ).toHaveLength(1);
      await clock.steps(5_000, 500);
      expect(host.notices).toHaveLength(1);
      saving = true;
      held.resolve();
      await clock.steps(2_000, 100);
      await Promise.all([first, second]);
      expect(host.sent).toEqual(["first message", "second message"]);
      expect(host.notices.filter((text) => text.includes("Envoy inbound restored"))).toHaveLength(
        1
      );
      await host.inbox.close();
    }));
}

test("a host without save confirmation logs once for its subagent session", async () => {
  const host = fixture();
  await host.inbox.deliver(identity, "first message");
  await host.inbox.deliver(
    { ...identity, eventId: "mail-b", publicationDigest: "publication-b" },
    "second message"
  );
  expect(host.sent).toEqual(["first message", "second message"]);
  expect(host.logs).toHaveLength(1);
  expect(host.logs[0]).toContain("counts as saved once it is written");
  await host.inbox.close();
});

for (const answer of [true, false]) {
  test(`saved child mail is compared by identity and an unanswered copy has R10 (${answer})`, async () => {
    const host = fixture(async () => undefined);
    await host.inbox.deliver(identity, "first message");
    const entries = [...host.entries];
    if (answer)
      entries.push({ type: "message", message: { role: "assistant", stopReason: "stop" } });
    const back = fixture(async () => undefined);
    back.entries.push(...entries);
    await back.inbox.deliver(identity, "first message");
    expect(back.sent).toEqual(answer ? [] : [`first message\n${MAY_BE_A_REPEAT}`]);
    await back.inbox.deliver(
      {
        ...identity,
        eventId: "mail-b",
        publicationDigest: "publication-b",
        wordsDigest: "words-b",
      },
      "second message"
    );
    expect(back.sent.at(-1)).toBe("second message");
    await host.inbox.close();
    await back.inbox.close();
  });
}

test("a direct message is handled at the first good answer after its line, and a copy waits until then", async () => {
  const host = fixture(async () => undefined, { queues: true });
  let handled = false;
  const delivery = host.inbox.deliver(identity, "first message", FIRST).then(() => {
    handled = true;
  });
  await settle();
  host.says("toolUse");
  host.showQueued();
  await settle();
  for (const stopReason of ["aborted", "error"]) {
    expect(handled).toBe(false);
    host.says(stopReason);
    await settle();
  }
  expect(handled).toBe(false);
  await expect(host.inbox.deliver(identity, "first message", FIRST)).rejects.toEqual(
    new ChildRefusedError("at-work")
  );
  expect(host.sent).toEqual(["first message"]);
  host.says("stop");
  await delivery;
  await host.inbox.close();
});

test("a subagent that closes without an answer refuses its direct message, and takes no third copy", async () => {
  const lines: unknown[] = [];
  const refusals: unknown[] = [];
  const sent: string[] = [];
  for (let copy = 1; copy <= 3; copy += 1) {
    const host = fixture(async () => undefined);
    host.entries.push(...lines);
    const refusal = host.inbox.deliver(identity, "first message", FIRST).then(
      () => "handled",
      (error: unknown) => childRefusalOf(error) ?? error
    );
    await settle();
    host.says("error");
    await host.inbox.close();
    refusals.push(await refusal);
    sent.push(...host.sent);
    lines.splice(0, lines.length, ...host.entries);
  }
  expect(refusals).toEqual(["stopped-unanswered", "had-twice", "had-twice"]);
  expect(sent).toEqual(["first message", `first message\n${MAY_BE_A_REPEAT}`]);
});

for (const [host, sends] of [
  ["refuses the send after it showed the line", () => Promise.reject(new Error("no turn"))],
  ["does not say when the send ends", () => undefined],
] as const) {
  test(`a direct message waits for its answer on a host that ${host}`, async () => {
    const child = fixture(undefined, { sends });
    let handled = false;
    const delivery = child.inbox.deliver(identity, "first message", FIRST).then(() => {
      handled = true;
    });
    await settle();
    expect(handled).toBe(false);
    child.says("stop");
    await delivery;
    expect(child.sent).toEqual(["first message"]);
    await child.inbox.close();
  });
}

test("a clear gives back each card the child dropped unwritten and keeps a card whose save runs", async () => {
  const save = Promise.withResolvers<void>();
  const child = fixture(() => save.promise, { queues: true });
  const kept = child.inbox.deliver(
    event(0),
    "kept words",
    undefined,
    "notifications.github.checks"
  );
  const dropped = child.inbox.deliver(event(3), "dropped words", undefined, "notifications.x");
  const ends: string[] = [];
  void kept.then(() => ends.push("kept"));
  const refused = dropped.then(
    () => "written",
    (error: unknown) => childRefusalOf(error)
  );
  await settle();
  expect(child.sent).toEqual(["kept words", "dropped words"]);
  child.showQueued(1);
  await settle();
  child.entries.push({ type: "reset_boundary", id: "reset-1" });

  child.inbox.contextCleared();
  expect(await refused).toBe("at-work");
  await settle();
  expect(ends).toEqual([]);
  save.resolve();
  await kept;
  expect(ends).toEqual(["kept"]);
  await child.inbox.close();
});

test("a clear keeps a card the child was handed after its reset boundary", async () => {
  const child = fixture(async () => undefined, { queues: true });
  child.entries.push({ type: "reset_boundary", id: "reset-1" });
  let end: string | undefined = "pending";
  const survivor = child.inbox
    .deliver(event(0), "survivor words", undefined, "notifications.github.checks")
    .then(
      () => {
        end = "written";
      },
      (error: unknown) => {
        end = childRefusalOf(error);
      }
    );
  await settle();
  expect(child.sent).toEqual(["survivor words"]);

  child.inbox.contextCleared();
  await settle();
  expect(end).toBe("pending");
  child.showQueued();
  await survivor;
  expect(end).toBe("written");
  expect(child.sent).toEqual(["survivor words"]);
  await child.inbox.close();
});

test("a clear gives back the cards handed before a journal rollback that its reset boundary follows", async () => {
  const child = fixture(async () => undefined, { queues: true });
  for (let row = 0; row < 13; row += 1) child.entries.push({ type: "message", id: `row-${row}` });
  const ends: (string | undefined)[] = [];
  const deliveries = Array.from({ length: 33 }, (_, index) =>
    child.inbox.deliver(event(index), "a".repeat(65_536), undefined, "notifications.x").then(
      () => {
        ends[index] = "written";
      },
      (error: unknown) => {
        ends[index] = childRefusalOf(error);
      }
    )
  );
  try {
    await settle();
    expect(child.sent).toHaveLength(33);
    child.entries.splice(5);
    child.entries.push({ type: "reset_boundary", id: "reset-after-rollback" });

    child.inbox.contextCleared();
    await settle();
    expect(ends).toEqual(Array(33).fill("at-work"));
    deliveries.push(
      child.inbox
        .deliver(event(99), "b".repeat(65_536), undefined, "notifications.x")
        .catch(() => undefined)
    );
    await settle();
    expect(child.sent).toHaveLength(34);
    expect(Buffer.byteLength(child.sent.at(-1) ?? "")).toBe(65_536);
  } finally {
    await child.inbox.close();
    await Promise.all(deliveries);
  }
});

function storedLine(
  fields: Record<string, unknown>,
  reads: Map<string, number>,
  name: string,
  firstRead: () => void = () => undefined
) {
  const entry = { type: "custom_message", customType: "envoy-message" };
  for (const [field, value] of Object.entries(fields)) {
    Object.defineProperty(entry, field, {
      enumerable: true,
      get: () => {
        const read = `${name}.${field}`;
        if (!reads.has(read)) firstRead();
        reads.set(read, (reads.get(read) ?? 0) + 1);
        return value;
      },
    });
  }
  return entry;
}

function olderCard(eventId: string, words: string): string {
  const raw = JSON.stringify({
    event_id: eventId,
    source: "agent",
    source_session: "ses_peer",
    topic: `notifications.agent.${identity.sessionId}`,
    payload: words,
  });
  const { content } = renderInbound(
    raw,
    identity.sessionId,
    `notifications.agent.${identity.sessionId}`
  );
  if (typeof content !== "string") throw new Error("an older card is text");
  return content;
}

function currentLine(eventId: string, reads: Map<string, number>, firstRead?: () => void) {
  const given = { ...identity, eventId, publicationDigest: eventId, wordsDigest: eventId };
  return storedLine(
    {
      content: `envoy:\n  message: ${eventId}`,
      details: { subagentDelivery: `stream:${eventId}`, subagentIdentity: given },
    },
    reads,
    eventId,
    firstRead
  );
}

const spendSlice = () => {
  const end = performance.now() + LOOP_SLICE_MS + 1;
  while (performance.now() < end) {}
};

const mail = (eventId: string) => ({
  ...identity,
  eventId,
  publicationDigest: eventId,
  wordsDigest: eventId,
});

test("a subagent reads each stored line once per process, however many mails it takes", async () => {
  const older = olderCard("mail-old", "are you there?");
  const again = identityFromCard(
    { sessionId: identity.sessionId, journalId: identity.sessionId },
    older
  );
  if (again === undefined) throw new Error("the older release's card names no message");
  const reads = new Map<string, number>();
  const host = fixture(async () => undefined);
  host.entries.push(
    storedLine({ content: older, details: { subagentDelivery: "stream:1" } }, reads, "older"),
    currentLine("mail-later", reads)
  );

  await host.inbox.deliver(again, "are you there?");
  const first = new Map(reads);
  for (const eventId of ["mail-b", "mail-c"]) await host.inbox.deliver(mail(eventId), eventId);

  expect(host.sent).toEqual([`are you there?\n${MAY_BE_A_REPEAT}`, "mail-b", "mail-c"]);
  expect(first).toEqual(
    new Map([
      ["older.details", 1],
      ["older.content", 1],
      ["mail-later.details", 1],
    ])
  );
  expect(reads).toEqual(first);
  await host.inbox.close();
});

test("mail reaches a subagent in the order it came while the first reads a long conversation", async () => {
  const reads = new Map<string, number>();
  const host = fixture(async () => undefined);
  host.entries.push(currentLine("slow", reads, spendSlice), currentLine("next", reads));

  const first = host.inbox.deliver(mail("mail-a"), "mail-a");
  const second = host.inbox.deliver(mail("mail-b"), "mail-b");
  await Promise.all([first, second]);

  expect(host.sent).toEqual(["mail-a", "mail-b"]);
  await host.inbox.close();
});

test("a closed subagent reads no more of its conversation", async () => {
  const reads = new Map<string, number>();
  const host = fixture(async () => undefined);
  host.entries.push(
    currentLine("slow", reads, spendSlice),
    ...["one", "two", "three"].map((eventId) => currentLine(eventId, reads))
  );

  const delivery = host.inbox.deliver(mail("mail-a"), "mail-a").catch((error: unknown) => error);
  await host.inbox.close();
  await settle();

  expect(await delivery).toBeInstanceOf(Error);
  expect([...reads.keys()]).toEqual([]);
  expect(host.sent).toEqual([]);
});

test("a message that comes while the one before it reads waits for that one's save", async () => {
  const reads = new Map<string, number>();
  const saved = Promise.withResolvers<void>();
  const host = fixture(() => saved.promise);
  let second: Promise<void> | undefined;
  host.entries.push(
    currentLine("slow", reads, () => {
      second = host.inbox.deliver(mail("mail-b"), "mail-b");
    }),
    currentLine("next", reads)
  );

  const first = host.inbox.deliver(mail("mail-a"), "mail-a");
  await settle();
  if (second === undefined) throw new Error("the second message never came");
  expect(host.sent).toEqual(["mail-a"]);

  saved.resolve();
  await Promise.all([first, second]);
  expect(host.sent).toEqual(["mail-a", "mail-b"]);
  await host.inbox.close();
});

test("a message that fails leaves the one after it behind the one before it", async () => {
  const reads = new Map<string, number>();
  let fails = false;
  const host = fixture(async () => undefined, {
    reading: () => {
      if (fails) throw new Error("the child's conversation cannot be read");
    },
  });
  host.entries.push(currentLine("slow", reads, spendSlice), currentLine("next", reads));

  const first = host.inbox.deliver(mail("mail-a"), "mail-a");
  const second = host.inbox.deliver(mail("mail-b"), "mail-b");
  fails = true;
  const failed = host.inbox.deliver(mail("mail-c"), "mail-c").catch((error: unknown) => error);
  fails = false;
  const third = host.inbox.deliver(mail("mail-d"), "mail-d");

  expect(await failed).toBeInstanceOf(Error);
  await Promise.all([first, second, third]);
  expect(host.sent).toEqual(["mail-a", "mail-b", "mail-d"]);
  await host.inbox.close();
});

test("the subagents of a session read their conversations one after another", async () => {
  const order: string[] = [];
  const reads = new Map<string, number>();
  const lines = (name: string, count: number, firstRead?: () => void) =>
    Array.from({ length: count }, (_, index) =>
      currentLine(`${name}-${index}`, reads, () => {
        if (index === 0) firstRead?.();
        order.push(`${name}-${index}`);
      })
    );
  const first = fixture(async () => undefined);
  const second = fixture(async () => undefined);
  first.entries.push(...lines("first", 3, spendSlice));
  second.entries.push(...lines("second", 3));

  await Promise.all([
    first.inbox.deliver(mail("mail-a"), "mail-a"),
    second.inbox.deliver(mail("mail-b"), "mail-b"),
  ]);

  expect(order).toEqual(["first-0", "first-1", "first-2", "second-0", "second-1", "second-2"]);
  await Promise.all([first.inbox.close(), second.inbox.close()]);
});

test("a message whose subagent moved to another session before it decided is refused and not handed", async () => {
  const host = fixture(async () => undefined);
  const delivery = host.inbox.deliver(mail("mail-a"), "mail-a").catch((error: unknown) => error);
  host.context.sessionManager.getSessionId = () => "ses_other";

  await settle();
  expect(host.sent).toEqual([]);
  const refused = await delivery;
  expect(refused).toBeInstanceOf(Error);
  expect(String(refused)).toContain("session changed");
  await host.inbox.close();
});

test("a message decides only after the sliced read of its subagent's stored lines lets the event loop run", async () => {
  const order: string[] = [];
  const reads = new Map<string, number>();
  const host = fixture(async () => undefined, {
    sends: () => {
      order.push("handed");
    },
  });
  host.entries.push(
    ...["one", "two", "three"].map((eventId) => currentLine(eventId, reads, spendSlice))
  );
  setTimeout(() => order.push("timer"), 0);

  await host.inbox.deliver(mail("mail-a"), "mail-a");

  expect(order).toEqual(["timer", "handed"]);
  await host.inbox.close();
});
