import { expect, test } from "bun:test";
import { renderInbound } from "@legion/envoy-client/delivery";
import type { HandledIdentity } from "@legion/envoy-client/host/identity";
import { MAY_BE_A_REPEAT } from "@legion/envoy-client/host/identity";
import { createPullRequestMemory } from "@legion/envoy-client/pull-request-view";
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

test("a checks card becomes stale while the task inbox waits for an earlier save", async () => {
  const held = Promise.withResolvers<void>();
  const saving = Promise.withResolvers<void>();
  const host = fixture(() => {
    saving.resolve();
    return held.promise;
  });
  const base = "notifications.github.acme.widgets.pr.7";
  const firstHead = "1".repeat(40);
  const nextHead = "2".repeat(40);
  const options = { pullRequests: createPullRequestMemory(), follows: [`${base}.>`] };
  const offer = (topic: string, eventId: string, at: number, payload: object) =>
    renderInbound(
      JSON.stringify({
        source: "github",
        topic,
        event_id: eventId,
        source_event_id: eventId,
        dedupe_key: eventId,
        payload: JSON.stringify(payload),
        issued_at: at,
      }),
      identity.sessionId,
      topic,
      undefined,
      options
    );
  const first = host.inbox.deliver(identity, "earlier mail");
  await saving.promise;
  const check = offer(`${base}.checks`, "check-a", 1, {
    kind: "checks",
    sha: firstHead,
    check_run_details: [{ name: "test", id: 1, group: "passed", disposition: "current" }],
  });
  const waiting = host.inbox.deliver(
    { ...identity, source: "github", eventId: "check-a", publicationDigest: "check-a" },
    check.content,
    undefined,
    check.pullRequestCardAtHandoff
  );
  offer(base, "push-b", 2, {
    kind: "pr",
    action: "synchronize",
    before: firstHead,
    head_sha: nextHead,
    updated_at: "2026-12-20T08:00:00Z",
  });
  held.resolve();
  await Promise.all([first, waiting]);
  expect(host.sent).toEqual(["earlier mail"]);
  await host.inbox.close();
});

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
