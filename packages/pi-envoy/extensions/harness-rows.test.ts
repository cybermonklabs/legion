import { describe, expect, test } from "bun:test";
import { mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { deliverSubject } from "@legion/envoy-client/consumer-delivery";
import { DEFAULT_HEARTBEAT_MS } from "@legion/envoy-client/envoy-settings";
import { RelayHeader } from "@legion/envoy-client/relay-frame";
import {
  mockScheduledFileSystem,
  type Scheduler,
  VIRTUAL_EPOCH,
} from "@legion/envoy-client/test/harness-scheduler";
import {
  type Arrival,
  createListenerModel,
  type ListenerModel,
} from "@legion/envoy-client/test/listener-model";
import { TEST_STREAM_ID } from "@legion/envoy-client/test/subscribe-answer";
import { captureEnvironment } from "@legion/test-fixtures/environment";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { newestReplayState } from "../src/missed-messages";
import { useExtensionHarness } from "../test/extension-harness";
import {
  type PiBoot,
  type PiHost,
  type ProcessEntry,
  type SimProcess,
  type SimProcesses,
  useSimProcesses,
} from "../test/process-scope";

mockScheduledFileSystem();

useExtensionHarness();

const scratch = temporaryDirectories("harness-rows-pi-session");

const loadEntry = async (label: string): Promise<ProcessEntry> =>
  (await import(`./envoy.ts?harness-rows-${label}`)) as ProcessEntry;

const order = (clockMs: number): number => (VIRTUAL_EPOCH + clockMs) * 1_000;

const storedOrderOf = (body: unknown): unknown =>
  typeof body === "object" && body !== null && "stored_order" in body
    ? body.stored_order
    : undefined;

const writesOf = (log: readonly Arrival[]) =>
  log.filter(({ op }) => op === "subscribe" || op === "unsubscribe");

const naming = (log: readonly Arrival[], topic: string) =>
  writesOf(log)
    .filter(({ topics }) => topics.includes(topic))
    .map(({ process, op, order, status, body }) => [
      process,
      op,
      order,
      status,
      storedOrderOf(body),
    ]);

type Frame = Readonly<Record<string, unknown>>;

function relay(host: PiHost, label: string, seq: number, storedAt: number, frame: Frame): void {
  const sessionID = host.context.sessionManager.getSessionId();
  const subscription = host.process.nats.subscription(deliverSubject(sessionID));
  if (subscription === undefined) throw new Error(`${host.process.name} has no relay`);
  subscription.push(
    JSON.stringify({
      event_id: label,
      source_event_id: label,
      issued_at: 1,
      payload_summary: label,
      trace_id: `trace-${label}`,
      ...frame,
    }),
    `_INBOX.${label}`,
    {
      [RelayHeader.subject]: String(frame.topic),
      [RelayHeader.streamSeq]: String(seq),
      [RelayHeader.streamID]: TEST_STREAM_ID,
      [RelayHeader.delivered]: "1",
      [RelayHeader.storedAt]: new Date(storedAt).toISOString(),
    }
  );
}

function dispatchRemoval(
  host: PiHost,
  label: string,
  seq: number,
  storedAt: number,
  topics: readonly string[]
): void {
  const sessionID = host.context.sessionManager.getSessionId();
  const by = { kind: "user", id: "alice" };
  relay(host, label, seq, storedAt, {
    source: "dispatch",
    topic: `notifications.agent.${sessionID}`,
    dedupe_key: `dispatch-${label}`,
    payload: JSON.stringify({
      issue_key: `INFRA-${seq}`,
      type: "subscription.removed",
      actor: by,
      notify: true,
      payload: { session_id: sessionID, by, topics },
    }),
  });
}

function mail(host: PiHost, label: string, seq: number, storedAt: number, topic: string): void {
  relay(host, label, seq, storedAt, {
    source: "github",
    topic,
    dedupe_key: `github.${label}`,
  });
}

async function delivered(scheduler: Scheduler, host: PiHost): Promise<void> {
  const name = host.process.name;
  const frame = scheduler
    .choices()
    .find(({ kind, process }) => kind === "frame" && process === name);
  await scheduler.take(frame?.id ?? `no queued frame of ${name}`);
}

async function frameEnded(scheduler: Scheduler, host: PiHost, label: string): Promise<boolean> {
  const ack = `_INBOX.${label}`;
  const done = () =>
    host.process.nats.published.some(({ subject, data }) => subject === ack && data === "done");
  const card = () =>
    host.fixture.deliveries.find(
      ({ content, details }) =>
        content.includes(label) || JSON.stringify(details ?? null).includes(label)
    );
  await scheduler.settle();
  const shown = card();
  if (shown !== undefined && !done()) {
    const { options: _options, ...record } = shown;
    await scheduler.settled(
      `${label}'s message end`,
      host.handle("message_end", { message: { role: "custom", ...record } })
    );
  }
  if (!done()) throw new Error(`${label} ended in no done answer`);
  return shown !== undefined;
}

async function act<T>(
  scheduler: Scheduler,
  host: PiHost,
  what: string,
  body: () => Promise<T>
): Promise<{ readonly pending: Promise<T> }> {
  const { outcome } = await scheduler.inject(`${host.process.name}:${what}`, body);
  return { pending: outcome };
}

async function acted<T>(
  scheduler: Scheduler,
  host: PiHost,
  what: string,
  body: () => Promise<T>
): Promise<T> {
  const { pending } = await act(scheduler, host, what, body);
  return await scheduler.settled(`${host.process.name}'s ${what}`, pending);
}

async function booted(
  processes: SimProcesses,
  process: SimProcess,
  boot: PiBoot
): Promise<{ readonly host: PiHost; readonly started: Promise<unknown> }> {
  const host = await processes.boot(process, boot);
  const { pending } = await act(processes.scheduler, host, "session_start", () =>
    host.handle("session_start")
  );
  return { host, started: pending };
}

function heldCall(scheduler: Scheduler, process: string): string {
  const held = scheduler
    .choices()
    .find(({ id, process: owner }) => owner === process && id.endsWith(":release"));
  return held?.id ?? `no held call of ${process}`;
}

async function release(
  scheduler: Scheduler,
  listener: ListenerModel,
  match: (arrival: Arrival) => boolean
): Promise<Arrival> {
  const held = listener
    .log()
    .find(
      (arrival) => arrival.held !== undefined && arrival.holdEnd === undefined && match(arrival)
    );
  if (held === undefined) throw new Error("no held call matches");
  await scheduler.take(`call:${held.process}:${held.index}:release`);
  const answered = listener.log()[held.index];
  if (answered === undefined) throw new Error(`call ${held.index} left the log`);
  return answered;
}

async function startWriter(
  processes: SimProcesses,
  name: string,
  offset: number,
  boot: PiBoot
): Promise<PiHost> {
  const { scheduler } = processes;
  scheduler.hold(({ process, op }) => process === name && op === "read", "before-apply");
  scheduler.hold(({ process, op }) => process === name && op === "subscribe", "after-apply");
  const resumed = boot.entries.length === 0 && boot.branch === undefined ? { branch: [{}] } : {};
  return (await booted(processes, processes.start(name, { offset }), { ...boot, ...resumed })).host;
}

async function writeThenCrash(
  processes: SimProcesses,
  listener: ListenerModel,
  writer: PiHost
): Promise<Arrival> {
  const name = writer.process.name;
  for (;;) {
    const applied = listener
      .log()
      .find(
        ({ process, op, held }) => process === name && op === "subscribe" && held === "after-apply"
      );
    if (applied !== undefined) {
      processes.kill(writer.process);
      return applied;
    }
    await processes.scheduler.take(heldCall(processes.scheduler, name));
  }
}

function seededRow(
  listener: ListenerModel,
  sessionID: string,
  clockMs: number,
  topics: readonly string[]
): void {
  listener.seedRow(sessionID, {
    order: order(clockMs),
    topics: [`notifications.agent.${sessionID}`, ...topics],
  });
}

describe("required rows on the scheduler: Pi", () => {
  test.failing("finding 3, P4 (class B, an earlier life's stored order above the new process's clock): a resumed controller whose retirement the listener refuses settles the raw registry key that retirement sent, so its release of owed keys sends that key no second time", async () => {
    const sessionID = "ses_rows_p4";
    const issue = "notifications.github.acme.widgets.issue.91.>";
    const raw = "github.acme.widgets.issue.91.>";
    const listener = createListenerModel();
    seededRow(listener, sessionID, 2_000, [issue, raw]);
    const processes = useSimProcesses(listener, await loadEntry("p4"), { seed: 41 });
    const { scheduler } = processes;
    const p4 = processes.start("p4", { offset: 1_000 });
    const { host, started } = await booted(processes, p4, {
      sessionID,
      entries: [
        {
          type: "custom",
          customType: "envoy-replay-state",
          data: { topics: [], unreleasedShortKeys: [raw] },
        },
      ],
      controller: true,
      branch: [{}],
    });
    try {
      await scheduler.settled("p4's session start", started);
      const removals = writesOf(listener.log()).filter(({ op }) => op === "unsubscribe");

      expect(
        removals
          .slice(0, 1)
          .map(({ order, status, body, topics }) => [
            order,
            status,
            storedOrderOf(body),
            topics.includes(issue),
          ])
      ).toEqual([[order(1_000), 409, order(2_000), true]]);
      expect({
        sentByRetirement: removals[0]?.topics.includes(raw) ?? false,
        sends: removals.filter(({ topics }) => topics.includes(raw)).length,
      }).toEqual({ sentByRetirement: true, sends: 1 });
    } finally {
      await scheduler.settled("p4's shutdown", host.shutdown());
    }
  });

  test.failing("finding 2, P5 (class B, an earlier life's stored order above the resumed process's clock): a configured role topic the session followed itself, whose release after an ordinary unsubscribe failure the listener refuses at a resume, is not removed by the role cleanup of the restart after that", async () => {
    const sessionID = "ses_rows_p5";
    const topic = "notifications.team.rows-role-release-refused";
    const restore = captureEnvironment(["ENVOY_ROLE_TOPICS"]);
    process.env.ENVOY_ROLE_TOPICS = JSON.stringify({ "release-captain": [topic] });
    try {
      const listener = createListenerModel();
      const processes = useSimProcesses(listener, await loadEntry("p5"), { seed: 42 });
      const { scheduler } = processes;
      const entries: unknown[] = [];
      const life = async (name: string, offset: number): Promise<PiHost> => {
        const { host, started } = await booted(processes, processes.start(name, { offset }), {
          sessionID,
          entries,
        });
        await scheduler.settled(`${name}'s session start`, started);
        return host;
      };
      const first = await life("p1", 3_000);
      await acted(scheduler, first, "follow", () =>
        first.tool("envoy_subscribe", { topics: [topic] })
      );
      const failing = listener.holdNext(
        ({ process, op, topics }) =>
          process === "p1" && op === "unsubscribe" && topics.includes(topic),
        "before-apply"
      );
      const { pending: removing } = await act(scheduler, first, "unfollow", () =>
        first.tool("envoy_unsubscribe", { topics: [topic] })
      );
      await failing.reached;
      failing.fail(400);
      const failed = await scheduler.settled("p1's unfollow", removing);
      await scheduler.settled("p1's shutdown", first.shutdown());
      const second = await life("p2", 1_000);
      await scheduler.settled("p2's shutdown", second.shutdown());
      const atRestart = listener.log().length;
      const third = await life("p3", 4_000);
      try {
        const log = listener.log();

        expect({
          failed: String(failed.details.registrationError ?? ""),
          naming: naming(log.slice(0, atRestart), topic).filter(([, op]) => op === "unsubscribe"),
        }).toEqual({
          failed: expect.stringContaining("failed this call with status 400"),
          naming: [
            ["p1", "unsubscribe", order(3_000) + 2, 400, undefined],
            ["p2", "unsubscribe", order(1_000), 409, order(3_000) + 1],
          ],
        });
        expect({
          removedAtRestart: naming(log.slice(atRestart), topic).some(
            ([, op]) => op === "unsubscribe"
          ),
          registered: listener.row(sessionID)?.topics.includes(topic) ?? false,
        }).toEqual({ removedAtRestart: false, registered: true });
      } finally {
        await scheduler.settled("p3's shutdown", third.shutdown());
      }
    } finally {
      restore();
    }
  });

  const wildcardRow = async (variant: "P2a" | "P2b") => {
    const sessionID = `ses_rows_${variant.toLowerCase()}`;
    const base = "notifications.team.rows-wildcard-base";
    const wildcard = `${base}.>`;
    const listener = createListenerModel();
    seededRow(listener, sessionID, 0, [base, wildcard]);
    const processes = useSimProcesses(listener, await loadEntry(variant), { seed: 43 });
    const { scheduler } = processes;
    const followedAt = VIRTUAL_EPOCH + 1_000 - 10 * 60_000;
    const entries: unknown[] = [
      { type: "custom", customType: "envoy-replay-state", data: { topics: [base, wildcard] } },
      {
        type: "custom",
        customType: "envoy-consumer-state",
        data: { session_id: sessionID, follows: { [base]: followedAt, [wildcard]: followedAt } },
      },
    ];
    const p1 = processes.start("p1", { offset: 1_000 });
    const wildcardRemoval = ({ process, op, topics }: Arrival) =>
      process === "p1" && op === "unsubscribe" && topics.includes(wildcard);
    let writer: PiHost | undefined;
    if (variant === "P2b") {
      writer = await startWriter(processes, "p2", 2_000, { sessionID, entries });
      scheduler.hold(wildcardRemoval, "before-apply");
    }
    const { host, started } = await booted(processes, p1, { sessionID, entries });
    try {
      await scheduler.settled("p1's session start", started);
      const removedBase = await acted(scheduler, host, "unfollow-base", () =>
        host.tool("envoy_unsubscribe", { topics: [base] })
      );
      expect(removedBase.details).toMatchObject({ removed: [base] });
      if (variant === "P2a") {
        const again = await acted(scheduler, host, "follow-base", () =>
          host.tool("envoy_subscribe", { topics: [base] })
        );
        expect(again.details.registrationError).toBeUndefined();
      }
      const before = listener.log().length;
      const label = `${variant}-wildcard-removal`;
      await scheduler.inject(`p1:${label}`, () =>
        dispatchRemoval(
          host,
          label,
          9,
          variant === "P2a" ? followedAt + 60_000 : host.process.now(),
          [wildcard]
        )
      );
      await delivered(scheduler, host);
      if (writer !== undefined) {
        const write = await writeThenCrash(processes, listener, writer);
        const refused = await release(scheduler, listener, wildcardRemoval);
        expect({
          write: [write.order, write.status, write.topics.includes(base)],
          refused: [refused.status, storedOrderOf(refused.body), refused.order < write.order],
        }).toEqual({
          write: [order(2_000), 200, true],
          refused: [409, order(2_000), true],
        });
      }
      await frameEnded(scheduler, host, label);
      const followed = await scheduler.settled("p1's followed topics", host.followed());
      return {
        wildcardFollowed: followed.includes(wildcard),
        baseFollowed: followed.includes(base),
        baseSent: writesOf(listener.log().slice(before)).some(
          ({ process, op, topics }) =>
            process === "p1" && op === "unsubscribe" && topics.includes(base)
        ),
      };
    } finally {
      await scheduler.settled("p1's shutdown", host.shutdown());
    }
  };

  test.failing("finding 4, P2a (class A, one process, no 409): a subscription removal of a wildcard stored before its base was followed again closes, sends and restores only the subjects that pass its checks", async () => {
    expect(await wildcardRow("P2a")).toEqual({
      wildcardFollowed: false,
      baseFollowed: true,
      baseSent: false,
    });
  });

  test.failing("finding 4, P2b (class B, a second process's registration applied between the removal's draw and its judgment): a subscription removal of a wildcard refused after its base was removed closes, sends and restores only the subjects that pass its checks", async () => {
    expect(await wildcardRow("P2b")).toEqual({
      wildcardFollowed: true,
      baseFollowed: false,
      baseSent: false,
    });
  });

  test.failing("finding 6, P1 (class B, a second process's registration applied between the newer removal's draw and its judgment): a newer subscription removal the listener refuses, after the listener accepted an older unsubscribe of its topic that the topic was followed again behind, restores the topic's mail from that newer follow and not from its original one", async () => {
    const sessionID = "ses_rows_p1";
    const topic = "notifications.team.rows-follow-during-removal";
    const listener = createListenerModel();
    seededRow(listener, sessionID, 0, [topic]);
    const processes = useSimProcesses(listener, await loadEntry("p1"), { seed: 44 });
    const { scheduler } = processes;
    const followedAt = VIRTUAL_EPOCH + 1_000 - 10 * 60_000;
    const entries: unknown[] = [
      { type: "custom", customType: "envoy-replay-state", data: { topics: [topic] } },
      {
        type: "custom",
        customType: "envoy-consumer-state",
        data: { session_id: sessionID, follows: { [topic]: followedAt } },
      },
    ];
    const writer = await startWriter(processes, "p2", 2_000, { sessionID, entries });
    const p1Removal = ({ process, op, topics }: Arrival) =>
      process === "p1" && op === "unsubscribe" && topics.includes(topic);
    scheduler.hold(p1Removal, "before-apply");
    const { host, started } = await booted(processes, processes.start("p1", { offset: 1_000 }), {
      sessionID,
      entries,
    });
    try {
      await scheduler.settled("p1's session start", started);
      const { pending: removing } = await act(scheduler, host, "unfollow", () =>
        host.tool("envoy_unsubscribe", { topics: [topic] })
      );
      const { pending: following } = await act(scheduler, host, "follow-again", () =>
        host.tool("envoy_subscribe", { topics: [topic] })
      );
      await scheduler.advance(60_000);
      const label = "p1-newer-removal";
      await scheduler.inject(`p1:${label}`, () =>
        dispatchRemoval(host, label, 9, host.process.now(), [topic])
      );
      await delivered(scheduler, host);
      const endedByTheNewer = !(
        await scheduler.settled("p1's followed topics", host.followed())
      ).includes(topic);
      const accepted = await release(scheduler, listener, p1Removal);
      const write = await writeThenCrash(processes, listener, writer);
      const refused = await release(scheduler, listener, p1Removal);
      await scheduler.settled("p1's unfollow", removing);
      await scheduler.settled("p1's follow again", following);
      await frameEnded(scheduler, host, label);
      const followed = (await scheduler.settled("p1's followed topics", host.followed())).includes(
        topic
      );
      const mailLabel = "p1-mail-before-the-newer-follow";
      await scheduler.inject(`p1:${mailLabel}`, () =>
        mail(host, mailLabel, 10, followedAt + 60_000, topic)
      );
      await delivered(scheduler, host);
      const beforeTheNewerFollow = await frameEnded(scheduler, host, mailLabel);

      expect({
        endedByTheNewer,
        accepted: [accepted.status, accepted.applied],
        write: [write.order, write.topics.includes(topic)],
        refused: [refused.status, storedOrderOf(refused.body), refused.order < write.order],
      }).toEqual({
        endedByTheNewer: true,
        accepted: [200, true],
        write: [order(62_000), true],
        refused: [409, order(62_000), true],
      });
      expect({
        removals: writesOf(listener.log()).filter(p1Removal).length,
        followed,
        beforeTheNewerFollow,
      }).toEqual({ removals: 2, followed: true, beforeTheNewerFollow: false });
    } finally {
      await scheduler.settled("p1's shutdown", host.shutdown());
    }
  });

  const openingRow = async (variant: "P3a" | "P3b" | "W1") => {
    const sessionID = "ses_rows_opening";
    const topic = `notifications.github.acme.widgets.push.branch.rows-${variant.toLowerCase()}`;
    const unrelated = "notifications.team.rows-opening-unrelated";
    const transient = "notifications.team.rows-opening-transient";
    const listener = createListenerModel();
    seededRow(listener, sessionID, 0, [topic, unrelated]);
    const processes = useSimProcesses(listener, await loadEntry(variant), { seed: 45 });
    const { scheduler } = processes;
    const entries: unknown[] = [
      {
        type: "custom",
        customType: "envoy-replay-state",
        data: {
          topics: [unrelated],
          ...(variant === "W1" ? {} : { refusedRemovals: [topic] }),
        },
      },
    ];
    const writer = await startWriter(processes, "p2", 2_000, { sessionID, entries });
    const p1Removal = ({ process, op, topics }: Arrival) =>
      process === "p1" && op === "unsubscribe" && topics.includes(topic);
    scheduler.hold(({ process, op }) => process === "p1" && op === "read", "before-apply");
    scheduler.hold(p1Removal, "before-apply");
    const { host: first } = await booted(processes, processes.start("p1", { offset: 1_000 }), {
      sessionID,
      entries,
      controller: true,
    });
    const opening = listener.log().filter(({ process, op }) => process === "p1" && op === "read");
    await act(scheduler, first, "follow", () =>
      first.tool("envoy_subscribe", { topics: [topic, transient] })
    );
    let removing: Promise<unknown> | undefined;
    if (variant === "P3a") {
      removing = (
        await act(scheduler, first, "unfollow", () =>
          first.tool("envoy_unsubscribe", { topics: [topic] })
        )
      ).pending;
    } else {
      await scheduler.inject("p1:opening-removal", () =>
        dispatchRemoval(first, "opening-removal", 9, first.process.now(), [topic])
      );
      await delivered(scheduler, first);
    }
    const owedAtTheHold = newestReplayState(entries)?.unfollowed?.includes(topic) === true;
    const write = await writeThenCrash(processes, listener, writer);
    const refused = await release(scheduler, listener, p1Removal);
    if (removing !== undefined) await scheduler.settled("p1's unfollow", removing);
    const restoredLocally = (
      await scheduler.settled("p1's followed topics", first.followed())
    ).includes(topic);
    const crashed = [...entries];
    processes.kill(first.process);
    const atRestart = listener.log().length;
    const { host: restarted, started } = await booted(
      processes,
      processes.start("p3", { offset: 3_000 }),
      { sessionID, entries, controller: true }
    );
    try {
      await scheduler.settled("p3's session start", started);
      const followed = await scheduler.settled("p3's followed topics", restarted.followed());

      expect({
        openingHeld: opening.map(({ held }) => held),
        owedAtTheHold,
        write: [write.order, write.topics.includes(topic)],
        refused: [refused.status, storedOrderOf(refused.body), refused.order < write.order],
        restoredLocally,
      }).toEqual({
        openingHeld: ["before-apply"],
        owedAtTheHold: true,
        write: [order(2_000), variant === "W1"],
        refused: [409, order(2_000), true],
        restoredLocally: true,
      });
      return {
        retried: writesOf(listener.log().slice(atRestart)).some(
          ({ op, topics }) => op === "unsubscribe" && topics.includes(topic)
        ),
        registered: listener.row(sessionID)?.topics.includes(topic) ?? false,
        followed: followed.includes(topic),
        unrelatedSaved: newestReplayState(crashed)?.topics.includes(unrelated),
        unrelatedFollowed: followed.includes(unrelated),
        transientSaved: newestReplayState(crashed)?.topics.includes(transient) ?? false,
      };
    } finally {
      await scheduler.settled("p3's shutdown", restarted.shutdown());
    }
  };

  const keptAcrossTheCrash = {
    retried: false,
    registered: true,
    followed: false,
    unrelatedSaved: true,
    unrelatedFollowed: true,
    transientSaved: false,
  };

  test.failing("finding 1, P3a, the tester's witness 3 by the tool (class B, a second process that read the earlier refusal registers between the removal's draw and its judgment): an opening controller's removal of a topic it refused earlier, followed again and refused again while the visit opens, preserves the listener's topic across a crash", async () => {
    expect(await openingRow("P3a")).toEqual(keptAcrossTheCrash);
  });

  test.failing("finding 1, P3b, the tester's witness 3 by a Dispatch removal (class B, a second process that read the earlier refusal registers between the removal's draw and its judgment): an opening controller's removal of a topic it refused earlier, followed again and refused again while the visit opens, preserves the listener's topic across a crash", async () => {
    expect(await openingRow("P3b")).toEqual(keptAcrossTheCrash);
  });

  test("the tester's witness 1 (class B, a second process registers between the removal's draw and its judgment): an opening controller's Dispatch removal of a topic followed while the visit opens and never saved preserves the listener's topic across a crash", async () => {
    expect(await openingRow("W1")).toEqual(keptAcrossTheCrash);
  });

  const onItsClock = async <T>(
    scheduler: Scheduler,
    what: string,
    pending: Promise<T>,
    name: string
  ): Promise<T> => {
    for (;;) {
      try {
        return await scheduler.drive(
          what,
          pending,
          ({ kind, process }) => kind === "advance" || (kind === "timer" && process === name)
        );
      } catch (error) {
        if (!String(error).includes("is not an enabled action")) throw error;
      }
    }
  };

  const taskSubagentHost = async (
    processes: SimProcesses,
    label: string,
    parentEntries: unknown[]
  ) => {
    const directory = scratch();
    const parentFile = join(directory, "2026-09-23T00-00-00-000Z_ses_parent.jsonl");
    const childDirectory = parentFile.slice(0, -".jsonl".length);
    mkdirSync(childDirectory);
    writeFileSync(parentFile, "");
    const childFile = join(childDirectory, "Scout.jsonl");
    writeFileSync(childFile, "");
    const process = processes.start(label, { offset: 1_000 });
    const parent = await processes.boot(process, {
      sessionID: "ses_parent",
      sessionFile: parentFile,
      entries: parentEntries,
    });
    const child = await processes.boot(process, {
      sessionID: "ses_child",
      sessionFile: childFile,
      entries: [],
    });
    const { scheduler } = processes;
    await onItsClock(scheduler, `${label}'s parent start`, parent.handle("session_start"), label);
    const { pending } = await act(scheduler, child, "child-start", () =>
      child.handle("session_start")
    );
    await onItsClock(scheduler, `${label}'s child start`, pending, label);
    return { process, parent, child, parentFile };
  };

  test.each([
    ["stored between the two follows", 2 * 60_000, { removals: 2, followed: true }],
    ["stored after the newer follow", 11 * 60_000, { removals: 3, followed: false }],
  ] as const)(
    "the tester's witness 2 (class B, two second processes each registering between one refused removal's draw and its judgment): a second refused removal with no follow between keeps the newer follow's control time while a task subagent relays topics (%s)",
    async (_variant, storedAfterFollow, expected) => {
      const topic = "notifications.team.rows-second-refusal";
      const childTopic = "notifications.team.rows-second-refusal-child";
      const listener = createListenerModel();
      const processes = useSimProcesses(listener, await loadEntry(`w2-${storedAfterFollow}`), {
        seed: 46,
      });
      const { scheduler } = processes;
      const parentRemoval = ({ process, op, topics }: Arrival) =>
        process === "task" && op === "unsubscribe" && topics.includes(topic);
      scheduler.hold(parentRemoval, "before-apply");
      const transcript: unknown[] = [];
      const first = await startWriter(processes, "w2", 2_000, {
        sessionID: "ses_parent",
        entries: transcript,
      });
      const second = await startWriter(processes, "w3", 3_000, {
        sessionID: "ses_parent",
        entries: transcript,
      });
      const host = await taskSubagentHost(processes, "task", transcript);
      try {
        const childFollow = await acted(scheduler, host.child, "child-follow", () =>
          host.child.tool("envoy_subscribe", { topics: [childTopic] })
        );
        expect(childFollow.details.registrationError).toBeUndefined();
        const followedAt = host.process.now();
        const follow = await acted(scheduler, host.parent, "follow", () =>
          host.parent.tool("envoy_subscribe", { topics: [topic] })
        );
        expect(follow.details.registrationError).toBeUndefined();
        await scheduler.advance(10 * 60_000);
        const { pending: removing } = await act(scheduler, host.parent, "unfollow", () =>
          host.parent.tool("envoy_unsubscribe", { topics: [topic] })
        );
        const { pending: following } = await act(scheduler, host.parent, "follow-again", () =>
          host.parent.tool("envoy_subscribe", { topics: [topic] })
        );
        const firstWrite = await writeThenCrash(processes, listener, first);
        const firstRefusal = await release(scheduler, listener, parentRemoval);
        const refused = await scheduler.settled("the first refused removal", removing);
        expect(
          (await scheduler.settled("the follow again", following)).details.registrationError
        ).toBeUndefined();
        const { pending: removingAgain } = await act(scheduler, host.parent, "unfollow-again", () =>
          host.parent.tool("envoy_unsubscribe", { topics: [topic] })
        );
        const secondWrite = await writeThenCrash(processes, listener, second);
        const secondRefusal = await release(scheduler, listener, parentRemoval);
        const refusedAgain = await scheduler.settled("the second refused removal", removingAgain);
        await scheduler.inject("task:mail", () =>
          mail(host.parent, "w2-original-mail", 1, followedAt + 60_000, topic)
        );
        await delivered(scheduler, host.parent);
        const originalMail = await frameEnded(scheduler, host.parent, "w2-original-mail");
        await scheduler.inject("task:control", () =>
          dispatchRemoval(host.parent, "w2-control", 2, followedAt + storedAfterFollow, [topic])
        );
        await delivered(scheduler, host.parent);
        if (
          listener
            .log()
            .some(
              (call) => parentRemoval(call) && call.held !== undefined && call.holdEnd === undefined
            )
        ) {
          await release(scheduler, listener, parentRemoval);
        }
        await frameEnded(scheduler, host.parent, "w2-control");
        const followed = await scheduler.settled(
          "the parent's followed topics",
          host.parent.followed()
        );

        expect(
          [
            [firstWrite, firstRefusal],
            [secondWrite, secondRefusal],
          ].map(([write, refusal]) => [
            refusal?.status,
            storedOrderOf(refusal?.body) === write?.order,
            (refusal?.order ?? 0) < (write?.order ?? 0),
          ])
        ).toEqual([
          [409, true, true],
          [409, true, true],
        ]);
        expect({
          refused: refused.details,
          refusedAgain: refusedAgain.details,
          originalMail,
          removals: writesOf(listener.log()).filter(parentRemoval).length,
          followed: followed.includes(topic),
        }).toEqual({
          refused: expect.objectContaining({ removed: [], refused: [topic] }),
          refusedAgain: expect.objectContaining({ removed: [], refused: [topic] }),
          originalMail: true,
          ...expected,
        });
      } finally {
        await scheduler.settled("the child's shutdown", host.child.shutdown());
        await scheduler.settled("the parent's shutdown", host.parent.shutdown());
      }
    }
  );

  test.failing("finding 5, P6 (class B, a second process of the parent's session registers between the subagent's removal's draw and its judgment; each restart is a new process after a crash): a parent restarted after a task subagent's refused removal, whose legacy twin the parent follows, does not adopt the subagent's topic after an unrelated follow and a second restart, nor keep it once it unsubscribes the twin", async () => {
    const legacy = "notifications.dispatch.issue.INFRA-12.comment.created";
    const topic = "notifications.dispatch.issue.INFRA.INFRA-12.comment.created";
    const listener = createListenerModel();
    const processes = useSimProcesses(listener, await loadEntry("p6"), { seed: 47 });
    const { scheduler } = processes;
    const childRemoval = ({ process, op, topics }: Arrival) =>
      process === "task" && op === "unsubscribe" && topics.includes(topic);
    scheduler.hold(childRemoval, "before-apply");
    const transcript: unknown[] = [];
    const writer = await startWriter(processes, "p2", 2_000, {
      sessionID: "ses_parent",
      entries: transcript,
    });
    const host = await taskSubagentHost(processes, "task", transcript);
    const restart = async (name: string, offset: number): Promise<PiHost> => {
      const restarted = await processes.boot(processes.start(name, { offset }), {
        sessionID: "ses_parent",
        sessionFile: host.parentFile,
        entries: transcript,
      });
      await onItsClock(scheduler, `${name}'s start`, restarted.handle("session_start"), name);
      return restarted;
    };
    await acted(scheduler, host.child, "child-follow", () =>
      host.child.tool("envoy_subscribe", { topics: [topic] })
    );
    const { pending: removing } = await act(scheduler, host.child, "child-unfollow", () =>
      host.child.tool("envoy_unsubscribe", { topics: [topic] })
    );
    const write = await writeThenCrash(processes, listener, writer);
    const refusal = await release(scheduler, listener, childRemoval);
    const refused = await scheduler.settled("the child's refused removal", removing);
    await acted(scheduler, host.parent, "follow-legacy", () =>
      host.parent.tool("envoy_subscribe", { topics: [legacy] })
    );
    processes.kill(host.process);
    const resumed = await restart("resumed", 3_000);
    const unrelated = await acted(scheduler, resumed, "follow-unrelated", () =>
      resumed.tool("envoy_subscribe", { topics: ["notifications.team.rows-parent-unrelated"] })
    );
    processes.kill(resumed.process);
    const again = await restart("again", 4_000);
    try {
      const adopted = (
        await scheduler.settled("again's followed topics", again.followed())
      ).includes(topic);
      await acted(scheduler, again, "unfollow-legacy", () =>
        again.tool("envoy_unsubscribe", { topics: [legacy] })
      );
      const keptAfterTwinRemoval = (
        await scheduler.settled("again's followed topics after", again.followed())
      ).includes(topic);

      expect({
        refusal: [
          refusal.status,
          storedOrderOf(refusal.body) === write.order,
          refusal.order < write.order,
        ],
        refused: refused.details,
        unrelated: unrelated.details.registrationError,
      }).toEqual({
        refusal: [409, true, true],
        refused: expect.objectContaining({ removed: [], refused: [topic] }),
        unrelated: undefined,
      });
      expect({ adopted, keptAfterTwinRemoval }).toEqual({
        adopted: false,
        keptAfterTwinRemoval: false,
      });
    } finally {
      await scheduler.settled("again's shutdown", again.shutdown());
    }
  });

  const failNextRemoval = (listener: ListenerModel, process: string, topic: string) =>
    listener.holdNext(
      (arrival) =>
        arrival.process === process &&
        arrival.op === "unsubscribe" &&
        arrival.topics.includes(topic),
      "before-apply"
    );

  test.failing("slice 4's product search, restart-follows-user (no 409: one process, then its restart after a stop): a topic the user follows again after its unsubscribe failed ordinarily, whose follow's registration is reset before the stop, is not dropped by the restart that follows", async () => {
    const sessionID = "ses_rows_followed_again";
    const topic = "notifications.team.rows-followed-again-after-failure";
    const listener = createListenerModel();
    const processes = useSimProcesses(listener, await loadEntry("followed-again"), { seed: 48 });
    const { scheduler } = processes;
    const entries: unknown[] = [];
    const { host: first, started } = await booted(
      processes,
      processes.start("p1", { offset: 1_000 }),
      { sessionID, entries }
    );
    await scheduler.settled("p1's session start", started);
    await acted(scheduler, first, "follow", () =>
      first.tool("envoy_subscribe", { topics: [topic] })
    );
    const failing = failNextRemoval(listener, "p1", topic);
    const { pending: removing } = await act(scheduler, first, "unfollow", () =>
      first.tool("envoy_unsubscribe", { topics: [topic] })
    );
    await failing.reached;
    failing.fail(400);
    const failed = await scheduler.settled("p1's failed unfollow", removing);
    const reset = listener.holdNext(
      ({ process, op, topics }) => process === "p1" && op === "subscribe" && topics.includes(topic),
      "before-apply"
    );
    const atReset = listener.log().length;
    await act(scheduler, first, "follow-again", () =>
      first.tool("envoy_subscribe", { topics: [topic] })
    );
    await reset.reached;
    reset.drop();
    await scheduler.settle();
    const followedAtStop = (
      await scheduler.settled("p1's followed topics", first.followed())
    ).includes(topic);
    await onItsClock(scheduler, "p1's stop", first.shutdown(), "p1");
    const followAgainApplied = writesOf(listener.log().slice(atReset)).some(
      ({ op, topics, applied }) => op === "subscribe" && topics.includes(topic) && applied
    );
    const atRestart = listener.log().length;
    const { host: second, started: restarting } = await booted(
      processes,
      processes.start("p2", { offset: 2_000 }),
      { sessionID, entries }
    );
    try {
      await scheduler.settled("p2's session start", restarting);
      const followed = await scheduler.settled("p2's followed topics", second.followed());

      expect({
        failed: String(failed.details.registrationError ?? ""),
        followedAtStop,
        followAgainApplied,
      }).toEqual({
        failed: expect.stringContaining("failed this call with status 400"),
        followedAtStop: true,
        followAgainApplied: false,
      });
      expect({
        removedAtRestart: writesOf(listener.log().slice(atRestart)).some(
          ({ op, topics }) => op === "unsubscribe" && topics.includes(topic)
        ),
        followed: followed.includes(topic),
        registered: listener.row(sessionID)?.topics.includes(topic) ?? false,
      }).toEqual({ removedAtRestart: false, followed: true, registered: true });
    } finally {
      await scheduler.settled("p2's shutdown", second.shutdown());
    }
  });

  test.failing("slice 4's product search, debt-applied (no 409: one process): an unsubscribe that failed ordinarily is sent again at the next heartbeat the listener answers, so the listener's row loses the topic without waiting for a resume", async () => {
    const sessionID = "ses_rows_owed_at_heartbeat";
    const topic = "notifications.team.rows-owed-at-heartbeat";
    const listener = createListenerModel();
    const processes = useSimProcesses(listener, await loadEntry("owed-at-heartbeat"), {
      seed: 49,
    });
    const { scheduler } = processes;
    const entries: unknown[] = [];
    const { host, started } = await booted(processes, processes.start("p1", { offset: 1_000 }), {
      sessionID,
      entries,
    });
    try {
      await scheduler.settled("p1's session start", started);
      await acted(scheduler, host, "follow", () =>
        host.tool("envoy_subscribe", { topics: [topic] })
      );
      const failing = failNextRemoval(listener, "p1", topic);
      const { pending: removing } = await act(scheduler, host, "unfollow", () =>
        host.tool("envoy_unsubscribe", { topics: [topic] })
      );
      await failing.reached;
      failing.fail(400);
      const failed = await scheduler.settled("p1's failed unfollow", removing);
      const owed = newestReplayState(entries)?.unfollowed?.includes(topic) === true;
      const beforeHeartbeat = listener.log().length;
      await scheduler.advance(DEFAULT_HEARTBEAT_MS);
      const fired: string[] = [];
      for (;;) {
        const due = scheduler
          .choices()
          .find(({ kind, process }) => kind === "timer" && process === "p1");
        if (due === undefined) break;
        fired.push(due.what);
        await scheduler.take(due.id);
      }
      const atHeartbeat = writesOf(listener.log().slice(beforeHeartbeat));

      expect({
        failed: String(failed.details.registrationError ?? ""),
        owed,
        heartbeat: fired.some((what) => what.startsWith("context.setInterval")),
        registeredAgain: atHeartbeat.some(({ op, status }) => op === "subscribe" && status === 200),
      }).toEqual({
        failed: expect.stringContaining("failed this call with status 400"),
        owed: true,
        heartbeat: true,
        registeredAgain: true,
      });
      expect({
        sentAgain: atHeartbeat.some(
          ({ op, topics, status }) =>
            op === "unsubscribe" && topics.includes(topic) && status === 200
        ),
        registered: listener.row(sessionID)?.topics.includes(topic) ?? false,
      }).toEqual({ sentAgain: true, registered: false });
    } finally {
      await scheduler.settled("p1's shutdown", host.shutdown());
    }
  });
});
