import { expect, test } from "bun:test";
import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import type { HandledIdentity } from "@legion/envoy-client/host/identity";
import { MAY_BE_A_REPEAT } from "@legion/envoy-client/host/identity";
import type { PiApi, SessionContext } from "@legion/pi-shared/pi-types";
import { onPassClock, settle } from "../test/extension-harness";
import { saveWholeCard } from "./card-room";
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
  } = {}
) {
  const entries: unknown[] = [];
  const sent: string[] = [];
  const handed: HandledIdentity[] = [];
  const notices: string[] = [];
  const logs: string[] = [];
  const queued: (() => void)[] = [];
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
      getEntries: () => entries,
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
      const show = () => {
        entries.push({ type: "custom_message", ...message });
        inbox.written(message);
      };
      if (host.queues === true) queued.push(show);
      else show();
      return host.sends === undefined ? Promise.resolve() : host.sends();
    },
    notice: (text) => notices.push(text),
    log: (text) => logs.push(text),
  });
  return {
    inbox,
    entries,
    sent,
    handed,
    notices,
    logs,
    showQueued: (count = queued.length) => {
      for (const show of queued.splice(0, count)) show();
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
  const people: HandledIdentity[] = ["dispatch", "human", "slack", "whatsapp", "ghostwispr"].map(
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

test("a lone oversized event has a stub, its original identity, and a complete saved card", async () => {
  const root = mkdtempSync(join(tmpdir(), "subagent-card-"));
  let saved = "";
  const child = fixture(async () => undefined, {
    queues: true,
    keepWhole: (identity, text) => {
      saved = saveWholeCard(root, identity.sessionId, identity.eventId ?? "event", text);
      return saved;
    },
  });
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
    expect(await delivery).toEqual([{ status: "fulfilled", value: undefined }]);
  } finally {
    await child.inbox.close();
    await delivery;
    rmSync(root, { recursive: true });
  }
});

test("a large notice is handed to a busy child as a stub", () => {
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
  expect(words).toContain("[envoy: card cut");
  expect(options).toEqual({ deliverAs: "aside", triggerTurn: false });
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
