import { expect, jest, setSystemTime, spyOn, test } from "bun:test";
import { setImmediate } from "node:timers/promises";
import { DELIVERY_DUPLICATE_WINDOW_MS } from "@legion/contracts";
import type { HandledIdentity } from "@legion/envoy-client/host/identity";
import { MAY_BE_A_REPEAT } from "@legion/envoy-client/host/identity";
import type { SessionContext } from "@legion/pi-shared/pi-types";
import { onPassClock, settle } from "../test/extension-harness";
import {
  CHILD_HAD_MAIL_TWICE,
  CHILD_STOPPED_UNANSWERED,
  ChildHoldsMailError,
} from "./ended-subagent-mail";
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

function fixture(
  save?: () => Promise<void>,
  host: { readonly queues?: boolean; readonly sends?: () => void | Promise<void> } = {}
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
      getEntries: () => entries,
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

test("drops a copy of a message it took for the duplicate window, and after it lets the message go to its conversation's own check", async () => {
  const clock = spyOn(performance, "now").mockReturnValue(0);
  try {
    const host = fixture();
    await host.inbox.deliver(identity, "first message");

    clock.mockReturnValue(DELIVERY_DUPLICATE_WINDOW_MS - 1);
    await host.inbox.deliver(identity, "first message");
    expect(host.sent).toEqual(["first message"]);

    clock.mockReturnValue(DELIVERY_DUPLICATE_WINDOW_MS);
    await host.inbox.deliver(identity, "first message");
    expect(host.sent).toEqual(["first message", `first message\n${MAY_BE_A_REPEAT}`]);
    await host.inbox.close();
  } finally {
    clock.mockRestore();
  }
});

test("lets a message it took go when the duplicate window ends, though no copy of it comes", async () => {
  jest.useFakeTimers();
  try {
    const host = fixture();
    const taken = await (async () => {
      const mail = { ...identity };
      await host.inbox.deliver(mail, "first message");
      return new WeakRef(mail);
    })();
    host.entries.length = 0;

    jest.advanceTimersByTime(DELIVERY_DUPLICATE_WINDOW_MS);
    jest.useRealTimers();
    await setImmediate();
    for (let pass = 0; pass < 3; pass += 1) Bun.gc(true);
    await setImmediate();

    expect(taken.deref()).toBeUndefined();
    await host.inbox.close();
  } finally {
    jest.useRealTimers();
  }
});

test("a wall-clock step cannot make a just-saved subagent message show twice", async () => {
  const at = Date.UTC(2026, 11, 30, 12);
  const clock = spyOn(performance, "now").mockReturnValue(0);
  setSystemTime(new Date(at));
  try {
    const host = fixture();
    await host.inbox.deliver(identity, "first message");
    setSystemTime(new Date(at + 2 * DELIVERY_DUPLICATE_WINDOW_MS));
    clock.mockReturnValue(1);
    await host.inbox.deliver(identity, "first message");
    expect(host.sent).toEqual(["first message"]);
    await host.inbox.close();
  } finally {
    clock.mockRestore();
    setSystemTime();
  }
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
  const delivery = host.inbox.deliver(identity, "first message", false).then(() => {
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
  await expect(host.inbox.deliver(identity, "first message", false)).rejects.toBeInstanceOf(
    ChildHoldsMailError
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
    const refusal = host.inbox.deliver(identity, "first message", false).then(
      () => "handled",
      (error: unknown) => (error instanceof Error ? error.message : error)
    );
    await settle();
    host.says("error");
    await host.inbox.close();
    refusals.push(await refusal);
    sent.push(...host.sent);
    lines.splice(0, lines.length, ...host.entries);
  }
  expect(refusals).toEqual([CHILD_STOPPED_UNANSWERED, CHILD_HAD_MAIL_TWICE, CHILD_HAD_MAIL_TWICE]);
  expect(sent).toEqual(["first message", `first message\n${MAY_BE_A_REPEAT}`]);
});

for (const [host, sends] of [
  ["refuses the send after it showed the line", () => Promise.reject(new Error("no turn"))],
  ["does not say when the send ends", () => undefined],
] as const) {
  test(`a direct message waits for its answer on a host that ${host}`, async () => {
    const child = fixture(undefined, { sends });
    let handled = false;
    const delivery = child.inbox.deliver(identity, "first message", false).then(() => {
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
