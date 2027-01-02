import { appendFileSync } from "node:fs";
import { expect, test } from "bun:test";
import { DEFAULT_HEARTBEAT_MS } from "@legion/envoy-client/envoy-settings";
import { mockScheduledFileSystem, mockScheduledTimers } from "@legion/envoy-client/test/harness-scheduler";
import { createListenerModel } from "@legion/envoy-client/test/listener-model";
import type { EnvoyModule } from "../test/envoy-module";
import { useExtensionHarness, useListenerRetryDelay } from "../test/extension-harness";
import { act, dispatchRemoval, opened, type PiHost, savedIn, takeDueTimers, takeEveryFrame, useSimProcesses } from "../test/process-scope";

mockScheduledFileSystem();
mockScheduledTimers();
const entry: EnvoyModule = await import("./envoy.ts?one-queue-orders");
useExtensionHarness();
useListenerRetryDelay(0);

const X = "notifications.dispatch.issue.INFRA-90";
const W = `${X}.>`;
const T = "notifications.dispatch.issue.INFRA.INFRA-90";
const TEAM = "notifications.team.orders";
const OPEN = "notifications.team.orders-before";
export const REQUESTS = ["f:X", "f:W", "f:T", "f:X+team", "fs:W", "u:X", "u:W", "u:T", "u:all", "us:W", "p:X", "p:W", "old:W"];
const ENDS = ["runs", "fails", "moves", "stops", "dies"];
const NAMED: Record<string, readonly string[]> = { X: [X], W: [W], T: [T], "X+team": [X, TEAM] };
const short = (text: string): string =>
  text.replaceAll("notifications.dispatch.issue.INFRA.INFRA-90", "T").replaceAll("notifications.dispatch.issue.INFRA-90", "X").replaceAll(TEAM, "team").replaceAll(OPEN, "before");

const told = (result: unknown): unknown => {
  const { details, isError, content } = result as { details?: Record<string, unknown>; isError?: boolean; content?: { text?: string }[] };
  if (isError === true) return `error: ${content?.[0]?.text}`;
  const { added, already, refused, removed, kept, registration_error, saved, warnings } = details ?? {};
  return { added, already, refused, removed, kept, error: registration_error, saved, warnings: Array.isArray(warnings) ? warnings.length : undefined };
};

async function play(run: number, order: readonly string[], end: string, begin: string) {
  const sessionID = `ses_order_${run}`;
  const listener = createListenerModel();
  const processes = useSimProcesses(listener, entry, { seed: 7 });
  const { scheduler } = processes;
  const entries: unknown[] = [];
  const saved = { sessionID, entries };
  try {
    let host: PiHost = await opened(processes, processes.start("p1", { offset: 1_000 }), saved);
    const first = host;
    const tool = (name: string, topics: readonly string[] | undefined, signal?: AbortSignal) =>
      host.tool(name, topics === undefined ? {} : { topics: [...topics] }, signal);
    if (begin === "W") {
      const { pending } = await act(scheduler, host, "begin", () => tool("envoy_subscribe", [W]));
      await scheduler.settled("the begin", pending);
    }
    await scheduler.advance(5_000);
    const beganAt = host.process.now();
    await scheduler.advance(5_000);
    let isArmed = true;
    const held = listener.holdNext(({ op }) => isArmed && (op === "subscribe" || op === "unsubscribe"), "before-apply");
    let isOpen = false;
    void held.reached.then(() => (isOpen = true), () => undefined);
    const answers: unknown[] = order.map(() => "open");
    const calls: Promise<unknown>[] = [];
    for (const [index, request] of order.entries()) {
      const [verb = "", which = ""] = request.split(":");
      if (verb === "p" || verb === "old") {
        answers[index] = "asked";
        const at = verb === "old" ? beganAt : host.process.now();
        await scheduler.inject(`p1:person-${index}`, () => dispatchRemoval(host, `orders-${run}-${index}`, 10 + index, at, NAMED[which] ?? []));
        await takeEveryFrame(scheduler, host);
      } else {
        const stop = new AbortController();
        const { pending } = await act(scheduler, host, `call-${index}`, () =>
          tool(verb.startsWith("f") ? "envoy_subscribe" : "envoy_unsubscribe", NAMED[which], stop.signal)
        );
        calls.push(pending.then(
          (result) => void (answers[index] = told(result)),
          (error: unknown) => void (answers[index] = `thrown: ${String(error)}`)
        ));
        if (verb.endsWith("s") && verb.length === 2) stop.abort(new Error("stopped by the person"));
      }
      await scheduler.settle();
      await scheduler.advance(3_000);
    }
    const wasOpen = isOpen;
    isArmed = isOpen;
    const release = () => (isOpen ? held.release() : undefined);
    const drive = async (what: string, pending: Promise<unknown>) =>
      await scheduler.drive(what, pending, (choice) => choice.kind !== "kill" && choice.kind !== "event");
    if (end === "runs" || end === "fails") {
      if (end === "fails" && isOpen) held.fail(400);
      else release();
      await drive("the calls", Promise.allSettled(calls));
    }
    if (end === "moves") {
      const { pending } = await act(scheduler, host, "leave", () => host.visit(`${sessionID}_other`, "new"));
      release();
      await drive("the move", Promise.allSettled([pending, ...calls]));
      const back = await act(scheduler, host, "return", () => host.visit(sessionID, "resume"));
      await drive("the return", back.pending);
    }
    if (end === "stops") {
      const { pending } = await act(scheduler, host, "stop", () => host.shutdown());
      release();
      await drive("the stop", Promise.allSettled([pending, ...calls]));
    }
    if (end === "dies") processes.kill(first.process);
    if (end === "stops" || end === "dies") {
      host = await opened(processes, processes.start("p2", { offset: 2_000 }), saved);
    }
    for (let beat = 0; beat < 2; beat += 1) {
      await scheduler.settle();
      await scheduler.advance(DEFAULT_HEARTBEAT_MS);
      await takeDueTimers(scheduler, host.process.name);
    }
    await takeEveryFrame(scheduler, host);
    await scheduler.settle();
    const topics = (list: Iterable<string>) => [...list].filter((topic) => !topic.includes("notifications.agent.")).map(short).sort();
    const followed = topics(await scheduler.settled("the followed topics", host.followed()));
    return {
      order, end, begin, wasOpen,
      answers: JSON.parse(short(JSON.stringify(answers))),
      followed,
      saved: topics(savedIn(entries).state?.topics ?? []),
      row: topics(listener.row(sessionID)?.topics ?? []),
    };
  } catch (error) {
    return { order, end, begin, failed: short(String(error)).slice(0, 600) };
  } finally {
    scheduler.uninstall();
  }
}

test("each order of the requests ends", async () => {
  const [shard = 0, of = 1] = (process.env.ORDERS_SHARD ?? "0/1").split("/").map(Number);
  const length = Number(process.env.ORDERS_LENGTH ?? "2");
  const most = Number(process.env.ORDERS_MOST ?? "0");
  const out = process.env.ORDERS_OUT ?? "/dev/stdout";
  let orders: string[][] = [[]];
  for (let at = 0; at < length; at += 1) orders = orders.flatMap((order) => REQUESTS.map((request) => [...order, request]));
  const plays = orders.flatMap((order) => (length === 3 ? ["W"] : ["W", "none"]).flatMap((begin) => ENDS.map((end) => ({ order, end, begin }))));
  let played = 0;
  for (const [run, { order, end, begin }] of plays.entries()) {
    if (run % of !== shard) continue;
    if (most > 0 && played >= most) break;
    appendFileSync(out, `${JSON.stringify(await play(run, order, end, begin))}\n`);
    played += 1;
  }
  expect(played).toBeGreaterThan(0);
}, 3_500_000);
