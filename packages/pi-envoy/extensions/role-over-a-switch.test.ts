import { expect, test } from "bun:test";
import { DEFAULT_HEARTBEAT_MS } from "@legion/envoy-client/envoy-settings";
import {
  mockScheduledFileSystem,
  mockScheduledTimers,
} from "@legion/envoy-client/test/harness-scheduler";
import type { Arrival } from "@legion/envoy-client/test/listener-model";
import { claimEnvoyRole, subscribeLegionNotice } from "@legion/pi-shared/role-claim-bridge";
import { restoreEnvironment } from "@legion/test-fixtures/environment";
import type { EnvoyModule } from "../test/envoy-module";
import { useExtensionHarness } from "../test/extension-harness";
import { type Arriving, names, switchWorld } from "../test/switch-world";

mockScheduledFileSystem();
mockScheduledTimers();
const entry: EnvoyModule = await import("./envoy.ts?role-over-a-switch");

useExtensionHarness();
restoreEnvironment(["ENVOY_ROLE_TOPICS"]);

const ROLE = "reviewer";
const OTHER_ROLE = "release-captain";
const R_TOPIC = "notifications.team.switch-of-reviewer";
const S_TOPIC = "notifications.team.switch-of-captain";

const world = (A: string) =>
  switchWorld(entry, A, { roleTopics: { [ROLE]: [R_TOPIC], [OTHER_ROLE]: [S_TOPIC] } });

const asks =
  (op: "claim" | "role", role: string) =>
  (arrival: Arrival): boolean =>
    arrival.op === op && arrival.topics.some((topic) => topic.endsWith(role));

test.each([
  ["new", "before-apply"],
  ["new", "after-apply"],
  ["fork", "before-apply"],
] as const)(
  "a recorded role whose claim got no answer goes along into a fork alone: a %s, the answer lost %s",
  async (how, where) => {
    const first = await world(`ses_unanswered_${how}_${where}`);
    await first.role(ROLE);
    await first.stop();
    const isLost = (arrival: Arrival): boolean =>
      asks("claim", ROLE)(arrival) || asks("role", ROLE)(arrival);
    first.listener.holdEvery(
      (arrival) => arrival.process === "p2" && isLost(arrival),
      where,
      ({ drop }) => drop()
    );
    const host = await first.next(first.A, first.entries);
    const opening = await first.follows(R_TOPIC, host);
    const other = `${first.A}_x`;
    const since = first.mark();
    await first.move(other, how, host);
    await first.beat("p2");
    expect({
      opening,
      isCarried: first.asked("subscribe", R_TOPIC, other, since),
      isTakenOff: first.asked("unsubscribe", R_TOPIC, other, since),
      isFollowed: await first.follows(R_TOPIC, host),
      holder: first.holder(ROLE),
    }).toEqual({
      opening: true,
      isCarried: how === "fork",
      isTakenOff: false,
      isFollowed: how === "fork",
      holder: undefined,
    });
    await first.stop(host);
  }
);

test.each([
  ["new", ["new"]],
  ["resume", ["resume"]],
  ["fork", ["fork"]],
  ["new, and then another new", ["new", "new"]],
  ["fork, and then a new", ["fork", "new"]],
  ["new, and then a fork of it", ["new", "fork"]],
  ["fork, and then a fork of it", ["fork", "fork"]],
] as const)(
  "a role that is granted only after a %s goes along, with its topics, into a fork alone, and one asked for behind it is not claimed",
  async (_what, moves: readonly Arriving[]) => {
    const first = await world(`ses_queued_${moves.join("_")}`);
    const opened = moves.map((_, at) => `${first.A}_${at}`);
    const isForked = moves.every((how) => how === "fork");
    await first.lapse(DEFAULT_HEARTBEAT_MS - 1_000);
    const beating = first.listener.holdNext(
      names("subscribe", `notifications.agent.${first.A}`, first.A),
      "after-apply"
    );
    const waiting = first.listener.holdNext(asks("claim", OTHER_ROLE), "after-apply");
    const one = await first.opens("one", "envoy_role_set", { role: OTHER_ROLE });
    await waiting.reached;
    const two = await first.opens("two", "envoy_role_set", { role: ROLE });
    await first.lapse(1_500);
    await beating.reached;
    const since = first.mark();
    const leaving: Promise<unknown>[] = [];
    for (const [at, how] of moves.entries()) {
      leaving.push((await first.leave(opened[at] as string, how)).pending);
      await first.scheduler.settle();
    }
    waiting.release();
    await first.scheduler.settle();
    beating.release();
    const ended = await first.clocked("the calls", Promise.all([one.pending, two.pending]));
    await first.clocked("the moves", Promise.all(leaving));
    await first.beat();
    const last = opened.at(-1) as string;
    const registered = (topic: string) =>
      opened.filter((session) => first.asked("subscribe", topic, session, since));
    expect({
      failed: ended.map(({ isError }) => isError),
      isAsked: opened.some((session) =>
        first.asked("claim", `notifications.role.${ROLE}`, session, since)
      ),
      holders: [first.holder(OTHER_ROLE), first.holder(ROLE)],
      isGivenBack: first.asked("unsubscribe", `notifications.role.${OTHER_ROLE}`, first.A, since),
      registered: [registered(S_TOPIC), registered(R_TOPIC)],
      isFollowed: [await first.follows(S_TOPIC), await first.follows(R_TOPIC)],
    }).toEqual({
      failed: [true, true],
      isAsked: false,
      holders: [isForked ? last : undefined, undefined],
      isGivenBack: !isForked,
      registered: [isForked ? [last] : [], []],
      isFollowed: [isForked, false],
    });
    await first.stop();
  }
);

test.each(["new", "fork"] as const)(
  "a role that a plugin claims, granted after the host moved by %s and before it says so, goes along into a fork alone",
  async (how) => {
    const first = await world(`ses_untold_${how}`);
    const other = `${first.A}_x`;
    const waiting = first.listener.holdNext(asks("claim", ROLE), "after-apply");
    const claiming = Promise.allSettled([
      first.host.process.run(() => claimEnvoyRole(first.A, ROLE, first.host.context)),
    ]);
    await waiting.reached;
    const since = first.mark();
    await first.does(first.host, "leaving", () =>
      first.host.handle("session_before_switch", { reason: how })
    );
    const manager = first.host.context.sessionManager;
    const named = manager.getSessionId;
    manager.getSessionId = () => other;
    waiting.release();
    const [claimed] = await first.clocked("the claim", claiming);
    manager.getSessionId = named;
    await first.move(other, how);
    await first.beat();
    const isForked = how === "fork";
    expect({
      claimed: claimed.status,
      holder: first.holder(ROLE),
      isGivenBack: first.asked("unsubscribe", `notifications.role.${ROLE}`, first.A, since),
      isCarried: first.asked("subscribe", R_TOPIC, other, since),
      isFollowed: await first.follows(R_TOPIC),
    }).toEqual({
      claimed: "rejected",
      holder: isForked ? other : undefined,
      isGivenBack: !isForked,
      isCarried: isForked,
      isFollowed: isForked,
    });
    await first.stop();
  }
);

test.each([
  ["new", undefined],
  ["fork", undefined],
  ["new", ROLE],
  ["fork", ROLE],
] as const)(
  "a role granted only after a %s and back is handed back with its topics, and the session keeps the role it had: %p",
  async (how, kept) => {
    const first = await world(`ses_granted_late_${how}_${kept}`);
    if (kept !== undefined) await first.role(kept);
    const waiting = first.listener.holdNext(asks("claim", OTHER_ROLE), "before-apply");
    const claiming = await first.opens("role", "envoy_role_set", { role: OTHER_ROLE });
    await waiting.reached;
    const leaving = await first.leave(`${first.A}_x`, how);
    await first.scheduler.settle();
    const returning = await first.leave(first.A, "resume");
    await first.scheduler.settle();
    waiting.release();
    const answer = await first.clocked("the claim", claiming.pending);
    await first.clocked("the moves", Promise.all([leaving.pending, returning.pending]));
    await first.beat();
    expect({
      answer: answer.content[0]?.text,
      late: [first.holder(OTHER_ROLE), await first.follows(S_TOPIC)],
      before: [first.holder(ROLE), await first.follows(R_TOPIC)],
    }).toEqual({
      answer: expect.stringContaining(`session ${first.A} was left and opened again`),
      late: [undefined, false],
      before: kept === undefined ? [undefined, false] : [first.A, true],
    });
    await first.stop();
  }
);

test.each(["before-apply", "after-apply"] as const)(
  "a role is free after a stop that begins while its claim waits %s, and is granted in the stop's time",
  async (where) => {
    const first = await world(`ses_stops_${where}`);
    const waiting = first.listener.holdNext(asks("claim", ROLE), where);
    const claiming = await first.opens("role", "envoy_role_set", { role: ROLE });
    await waiting.reached;
    const stopping = await first.stops();
    await first.scheduler.settle();
    waiting.release();
    await first.clocked("the stop", stopping.pending);
    const answer = await first.clocked("the claim", claiming.pending);
    await first.scheduler.settle();
    expect([answer.isError, first.holder(ROLE)]).toEqual([true, undefined]);
  }
);

test.each(["a stop", "a new session", "a change to another role"] as const)(
  "a role that a fork took along, its claim taken and not answered, is free after %s",
  async (end) => {
    const first = await world(`ses_fork_leaves_${end.length}`);
    const fork = `${first.A}_f`;
    await first.role(ROLE);
    let isLosing = true;
    first.listener.holdEvery(asks("claim", ROLE), "after-apply", (hold) =>
      isLosing ? hold.drop() : hold.release()
    );
    await first.move(fork, "fork");
    isLosing = false;
    const landed = first.holder(ROLE);
    const since = first.mark();
    if (end === "a new session") await first.move(`${first.A}_x`, "new");
    if (end === "a change to another role") await first.role(OTHER_ROLE);
    if (end !== "a stop") await first.beat();
    const beforeTheStop = end === "a stop" ? undefined : first.holder(ROLE);
    await first.stop();
    const givesBack = names("unsubscribe", `notifications.role.${ROLE}`);
    const back = first.listener
      .log()
      .filter((arrival) => arrival.index >= since && givesBack(arrival));
    expect({
      landed,
      beforeTheStop,
      left: first.holder(ROLE),
      back: back.map(({ session }) => session).sort(),
    }).toEqual({
      landed: fork,
      beforeTheStop: undefined,
      left: undefined,
      back: [first.A, fork],
    });
  }
);

test("a role's notice that a fork also followed itself ends with the role in the session that the fork came from", async () => {
  const notice = "notifications.team.switch-notice";
  const w = await world("ses_notice_of_a_fork");
  await w.role(ROLE);
  await w.does(w.host, "notice", () =>
    w.host.process.run(() => subscribeLegionNotice(w.A, notice, w.host.context, ROLE))
  );
  await w.move(`${w.A}_f`, "fork");
  await w.does(w.host, "own", () => w.host.tool("envoy_subscribe", { topics: [notice] }));
  await w.move(w.A, "resume");
  const back = await w.follows(notice);
  const taker = await w.next(`${w.A}_other`, []);
  await w.does(taker, "take", () => taker.tool("envoy_role_set", { role: ROLE }));
  await w.beat();
  expect({ back, holder: w.holder(ROLE), after: await w.follows(notice) }).toEqual({
    back: true,
    holder: taker.session(),
    after: false,
  });
  await w.stop(taker);
  await w.stop();
});

test.each([false, true])(
  "a role whose hand-back failed is claimed again once it is free, unless another process of the left session has it since: %p",
  async (isTaken) => {
    const w = await world(`ses_kept_by_the_left_${isTaken}`);
    const left = `${w.A}_n`;
    const givesBack = names("unsubscribe", `notifications.role.${ROLE}`, left);
    await w.role(ROLE);
    await w.move(left, "new");
    await w.role(ROLE);
    w.listener.holdEvery(
      (arrival) => arrival.process === "p1" && givesBack(arrival),
      "before-apply",
      ({ fail }) => fail(500)
    );
    await w.move(`${w.A}_x`, "new");
    await w.move(w.A, "resume");
    const other = await w.next(left, []);
    if (isTaken) await w.does(other, "take", () => other.tool("envoy_role_set", { role: ROLE }));
    await w.beat();
    await w.beat();
    const kept = w.listener.roleClaim(ROLE);
    await w.stop(other);
    await w.listener.fetchFor("the listener")("http://listener/v1/interests/unsubscribe", {
      method: "POST",
      body: JSON.stringify({
        session_id: left,
        topics: [`notifications.role.${ROLE}`],
        client_instance_id: kept?.clientInstanceID,
      }),
    });
    const freed = w.holder(ROLE);
    await w.beat();
    expect({ kept: kept?.holder, freed, after: w.holder(ROLE) }).toEqual({
      kept: left,
      freed: undefined,
      after: isTaken ? undefined : w.A,
    });
    await w.stop();
  }
);
