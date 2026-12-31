import { describe, expect, test } from "bun:test";
import { mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { relayPosition } from "@legion/envoy-client/host/saved-follows";
import {
  mockScheduledFileSystem,
  mockScheduledTimers,
  VIRTUAL_EPOCH,
} from "@legion/envoy-client/test/harness-scheduler";
import { type Arrival, createListenerModel } from "@legion/envoy-client/test/listener-model";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import type { EnvoyModule } from "../test/envoy-module";
import { useExtensionHarness } from "../test/extension-harness";
import {
  act,
  acted,
  dispatchRemoval,
  opened,
  type PiHost,
  takeFrame,
  useSimProcesses,
} from "../test/process-scope";
import { recordEntry } from "../test/stored-records";

mockScheduledFileSystem();
mockScheduledTimers();
const entry: EnvoyModule = await import("./envoy.ts?tester-rows");

useExtensionHarness();

const scratch = temporaryDirectories("tester-rows");

const LEGACY = "notifications.dispatch.issue.INFRA-77";
const QUALIFIED = "notifications.dispatch.issue.INFRA.INFRA-77";

describe("a session's own order, with a subagent and with a topic in two spellings", () => {
  test.each([
    ["the row holds it in the saved spelling", [LEGACY], LEGACY, -60_000, true],
    ["the row holds it in both spellings", [LEGACY, QUALIFIED], LEGACY, -60_000, true],
    ["the row holds it in the other spelling", [QUALIFIED], LEGACY, -60_000, true],
    [
      "the row holds it in both spellings, and the removal names the other one",
      [LEGACY, QUALIFIED],
      QUALIFIED,
      -60_000,
      true,
    ],
    ["a newer removal, both spellings", [LEGACY, QUALIFIED], LEGACY, 60_000, false],
    [
      "control: a list with the mark, both spellings",
      [LEGACY, QUALIFIED],
      LEGACY,
      -60_000,
      true,
      true,
    ],
  ] as const)("a person's removal that is older than the restored follow leaves it: %s", async (_, row, named, after, stays, marked = false) => {
    const sessionID = "ses_tester_twin";
    const listener = createListenerModel();
    const processes = useSimProcesses(listener, entry, { seed: 301 });
    const { scheduler } = processes;
    const followedAt = VIRTUAL_EPOCH - 10 * 60_000;
    listener.seedRow(sessionID, [`notifications.agent.${sessionID}`, ...row]);
    const host = await opened(processes, processes.start("p1", { offset: 1_000 }), {
      sessionID,
      entries: [
        recordEntry(sessionID, "follow-change", {
          operation: "replace",
          topics: [LEGACY],
          ...(marked ? { rowTaken: true } : {}),
        }),
        recordEntry(
          sessionID,
          "relay-position",
          relayPosition({ follows: { [LEGACY]: followedAt } })
        ),
      ],
    });
    try {
      await scheduler.inject("p1:removal", () =>
        dispatchRemoval(host, "tester-old-removal", 9, followedAt + after, [named])
      );
      await takeFrame(scheduler, host);
      await scheduler.settle();
      const followed = await scheduler.settled("p1's followed topics", host.followed());
      const held = (topics: readonly string[] = []) =>
        topics.some((topic) => topic === LEGACY || topic === QUALIFIED);

      expect({ followed: held(followed), row: held(listener.row(sessionID)?.topics) }).toEqual({
        followed: stays,
        row: stays,
      });
    } finally {
      await scheduler.settled("p1's shutdown", host.shutdown());
    }
  });

  test.each([
    ["older", -60_000, true],
    ["newer", 180_000, false],
  ] as const)("a crash between the row's write and the save of a follow in the other spelling: a removal %s than the first follow", async (_, after, stays) => {
    const sessionID = "ses_tester_twin_crash";
    const listener = createListenerModel();
    const processes = useSimProcesses(listener, entry, { seed: 303 });
    const { scheduler } = processes;
    const entries: unknown[] = [];
    const host = await opened(processes, processes.start("p1", { offset: 1_000 }), { sessionID, entries });
    await acted(scheduler, host, "follow", () => host.tool("envoy_subscribe", { topics: [LEGACY] }));
    const followedAt = host.process.now();
    await scheduler.advance(120_000);
    const answer = listener.holdNext(
      ({ op, topics }) => op === "subscribe" && topics.includes(QUALIFIED),
      "after-apply"
    );
    const { pending } = await act(scheduler, host, "the follow in the other spelling", () =>
      host.tool("envoy_subscribe", { topics: [QUALIFIED] })
    );
    void pending.catch(() => undefined);
    await answer.reached;
    const row = [...(listener.row(sessionID)?.topics ?? [])];
    processes.kill(host.process);
    for (const entry of entries) {
      const text = JSON.stringify(entry);
      if (text.includes("rowTaken")) entries[entries.indexOf(entry)] = JSON.parse(text.replaceAll(/,?"rowTaken":true/g, ""));
    }
    const restarted = await opened(processes, processes.start("p2", { offset: 300_000 }), { sessionID, entries });
    try {
      await scheduler.inject("p2:removal", () =>
        dispatchRemoval(restarted, "tester-old-removal", 9, followedAt + after, [LEGACY])
      );
      await takeFrame(scheduler, restarted);
      await scheduler.settle();
      const followed = await scheduler.settled("p2's topics", restarted.followed());
      const held = (topics: readonly string[] = []) =>
        topics.some((topic) => topic === LEGACY || topic === QUALIFIED);

      expect({
        both: row.includes(LEGACY) && row.includes(QUALIFIED),
        followed: held(followed),
        row: held(listener.row(sessionID)?.topics),
      }).toEqual({ both: true, followed: stays, row: stays });
    } finally {
      await scheduler.settled("p2's shutdown", restarted.shutdown());
    }
  });

  test.each(["follow", "unfollow"] as const)(
    "a subagent's %s is not sent while a call of its parent is on its way, and goes out after it",
    async (kind) => {
      const listener = createListenerModel();
      const processes = useSimProcesses(listener, entry, { seed: 302 });
      const { scheduler } = processes;
      const process = processes.start("parent");
      const parentFile = join(scratch(), "2026-09-23T00-00-00-000Z_ses_parent.jsonl");
      const childDirectory = parentFile.slice(0, -".jsonl".length);
      const childFile = join(childDirectory, "Scout.jsonl");
      mkdirSync(childDirectory);
      writeFileSync(parentFile, "");
      writeFileSync(childFile, "");
      const boot = (sessionID: string, sessionFile: string) =>
        processes.boot(process, { sessionID, sessionFile, entries: [] });
      const parent = await boot("ses_parent", parentFile);
      const child = await boot("ses_child", childFile);
      const childs = "notifications.team.tester-child";
      const parents = "notifications.team.tester-parent";
      const onTheClock = async (what: string, host: PiHost, body: () => Promise<unknown>) => {
        const { pending } = await act(scheduler, host, what, body);
        await scheduler.drive(what, pending, ({ kind: of }) => of === "timer" || of === "advance");
      };
      const calls = () =>
        listener
          .log()
          .filter(({ op }) => op === "subscribe" || op === "unsubscribe")
          .map(({ op, topics }: Arrival) => [op, topics.includes(childs), topics.includes(parents)]);
      try {
        await onTheClock("the parent's start", parent, () => parent.handle("session_start"));
        await onTheClock("the child's start", child, () => child.handle("session_start"));
        if (kind === "unfollow") {
          await onTheClock("the child's first follow", child, () =>
            child.tool("envoy_subscribe", { topics: [childs] })
          );
        }
        const before = calls().length;
        const held = listener.holdNext(
          ({ op, topics }) => op === "subscribe" && topics.includes(parents),
          "before-apply"
        );
        const { pending: first } = await act(scheduler, parent, "the parent's follow", () =>
          parent.tool("envoy_subscribe", { topics: [parents] })
        );
        await held.reached;
        const { pending: second } = await act(scheduler, child, "the child's call", () =>
          child.tool(kind === "follow" ? "envoy_subscribe" : "envoy_unsubscribe", {
            topics: [childs],
          })
        );
        await scheduler.settle();
        const whileHeld = calls().slice(before).length;
        held.release();
        await scheduler.drive(
          "both calls",
          Promise.all([first, second]),
          ({ kind: of }) => of === "timer" || of === "advance"
        );
        const row = listener.row("ses_parent")?.topics ?? [];

        expect({
          whileHeld,
          later: calls().length > before + 1,
          childs: row.includes(childs),
          parents: row.includes(parents),
        }).toEqual({ whileHeld: 1, later: true, childs: kind === "follow", parents: true });
      } finally {
        await scheduler.settled("the child's shutdown", child.shutdown());
        await scheduler.settled("the parent's shutdown", parent.shutdown());
      }
    }
  );
});
