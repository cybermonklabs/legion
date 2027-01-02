import { expect, test } from "bun:test";
import { renderInbound } from "@legion/envoy-client/delivery";
import type { HandledIdentity } from "@legion/envoy-client/host/identity";
import { MAY_BE_A_REPEAT } from "@legion/envoy-client/host/identity";
import { identityFromCard } from "@legion/envoy-client/host/legacy-takeover";
import { LOOP_SLICE_MS } from "@legion/pi-shared/loop-slice";
import type { SessionContext } from "@legion/pi-shared/pi-types";
import { onPassClock, settle } from "../test/extension-harness";
import { ChildRefusedError, childRefusalOf } from "./ended-subagent-mail";
import { SubagentInbox } from "./subagent-inbox";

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
    readonly reading?: () => void;
  } = {}
) {
  const entries: unknown[] = [];
  const sent: string[] = [];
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
    send(content, details) {
      const words = typeof content === "string" ? content : JSON.stringify(content);
      sent.push(words);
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
    notices,
    logs,
    showQueued: () => {
      for (const show of queued.splice(0)) show();
    },
    says: (stopReason: string) => {
      const message = { role: "assistant", stopReason };
      entries.push({ type: "message", message });
      inbox.written(message);
    },
  };
}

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
