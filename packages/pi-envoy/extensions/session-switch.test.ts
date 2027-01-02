import { describe, expect, test } from "bun:test";
import { mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { topicForms } from "@legion/contracts";
import { DEFAULT_HEARTBEAT_MS } from "@legion/envoy-client/envoy-settings";
import {
  mockScheduledFileSystem,
  mockScheduledTimers,
} from "@legion/envoy-client/test/harness-scheduler";
import { projectRefusal } from "@legion/envoy-client/test/subscribe-answer";
import { restoreEnvironment } from "@legion/test-fixtures/environment";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import type { EnvoyModule } from "../test/envoy-module";
import { useExtensionHarness } from "../test/extension-harness";
import { dispatchRemoval, mail, savedIn, takeEveryFrame } from "../test/process-scope";
import { recordEntry } from "../test/stored-records";
import { names, switchWorld } from "../test/switch-world";

mockScheduledFileSystem();
mockScheduledTimers();
const entry: EnvoyModule = await import("./envoy.ts?session-switch");

useExtensionHarness();
restoreEnvironment(["ENVOY_ROLE_TOPICS"]);

type World = Awaited<ReturnType<typeof switchWorld>>;

test.each([
  ["new", "refused", 1],
  ["new", "accepted", 0],
  ["fork", "refused", 1],
  ["fork", "accepted", 1],
] as const)(
  "after a %s while the listener withholds GitHub topics, the conversation names that interruption as often as it hit it: %s",
  async (how, answer, told) => {
    const first = await switchWorld(entry, `ses_withheld_${how}_${answer}`);
    let isWithheld = true;
    first.listener.holdEvery(
      ({ op }) => op === "subscribe",
      "before-apply",
      (hold) =>
        isWithheld
          ? hold.fail(503, {
              error: "the repositories of PRIV's issues could not be read",
              reason: "repositories_unknown",
            })
          : hold.release()
    );
    const notices = () =>
      JSON.stringify(first.host.context.sessionManager.getBranch?.()).match(
        /Envoy GitHub topics \w+/g
      ) ?? [];
    await first.beat();
    const before = notices();
    isWithheld = answer === "refused";
    await first.move(`${first.A}_x`, how);
    await first.beat();
    const during = notices();
    isWithheld = false;
    await first.beat();
    const WITHHELD = "Envoy GitHub topics withheld";
    expect({ before, during, after: notices() }).toEqual({
      before: [WITHHELD],
      during: Array.from({ length: told }, () => WITHHELD),
      after: Array.from({ length: told }, () => WITHHELD),
    });
    await first.stop();
  }
);

test("each session registers its own topics alone, at its start and at each return to it", async () => {
  const T = "notifications.team.switch-first";
  const U = "notifications.team.switch-second";
  const w = await switchWorld(entry, "ses_own_topics");
  const B = `${w.A}_x`;
  const follow = (topic: string) =>
    w.does(w.host, "follow", () => w.host.tool("envoy_subscribe", { topics: [topic] }));
  const registered = async (session: string, how: "new" | "resume") => {
    const since = w.mark();
    await w.move(session, how);
    await w.beat();
    return [T, U].map((topic) => w.asked("subscribe", topic, session, since));
  };
  await follow(T);
  const first = await registered(B, "new");
  await follow(U);
  expect([first, await registered(w.A, "resume"), await registered(B, "resume")]).toEqual([
    [false, false],
    [true, false],
    [false, true],
  ]);
  await w.stop();
});

const scratch = temporaryDirectories("session-switch");

const filesWithSubagent = (A: string) => {
  const sessionFile = join(scratch(), `2026-09-23T00-00-00-000Z_${A}.jsonl`);
  const childFile = join(sessionFile.slice(0, -".jsonl".length), "Scout.jsonl");
  mkdirSync(join(childFile, ".."));
  for (const file of [sessionFile, childFile]) writeFileSync(file, "");
  return { sessionFile, childFile };
};

const startsSubagent = async (w: World, childFile: string) => {
  const child = await w.processes.boot(w.host.process, {
    sessionID: `${w.A}_child`,
    sessionFile: childFile,
    entries: [],
  });
  await w.does(child, "child-start", () => child.handle("session_start"));
  return child;
};

describe("the topics of a running subagent", () => {
  const C = "notifications.team.switch-child";
  const U = "notifications.team.switch-own";

  const withSubagent = async (A: string, topic = C) => {
    const { sessionFile, childFile } = filesWithSubagent(A);
    const w = await switchWorld(entry, A, { sessionFile });
    const child = await startsSubagent(w, childFile);
    await w.does(w.host, "own", () => w.host.tool("envoy_subscribe", { topics: [U] }));
    await w.does(child, "follow", () => child.tool("envoy_subscribe", { topics: [topic] }));
    return { w, child };
  };

  test.each(["new", "fork"] as const)(
    "go along into a fork alone, and after the return from a %s it is shown each post from the time away, once",
    async (how) => {
      const { w, child } = await withSubagent(`ses_child_${how}`);
      const B = `${w.A}_x`;
      const left = w.mark();
      await w.move(B, how);
      await w.beat();
      const isThere = w.asked("subscribe", C, B, left);
      const saved = savedIn(w.host.context.sessionManager.getEntries()).state;
      const away = w.now();
      if (isThere) await w.post("child-away", 7, C, away);
      const during = w.shown("child-away", child);
      await w.lapse(10 * 60_000);
      await w.move(w.A, "resume");
      await w.post("child-away", 7, C, away);
      await w.post("own-away", 8, U, away);
      await w.post("child-later", 9, C, w.now());
      expect({
        isThere,
        isSavedThere: saved?.unfollowed?.includes(C) ?? false,
        during,
        child: ["child-away", "child-later"].map((label) => w.shown(label, child)),
        parent: ["child-away", "child-later", "own-away"].map((label) => w.shown(label)),
        isOwn: await w.follows(C),
      }).toEqual({
        isThere: how === "fork",
        isSavedThere: how === "fork",
        during: how === "fork" ? 1 : 0,
        child: [1, 1],
        parent: [0, 0, 1],
        isOwn: false,
      });
      await w.stop(child);
      await w.stop();
    }
  );

  test.each(["ends", "unsubscribes"] as const)(
    "come off its parent's list at the return where the subagent %s in the time away",
    async (how) => {
      const { w, child } = await withSubagent(`ses_child_${how}`);
      const isListed = () => w.listener.row(w.A)?.topics.includes(C);
      const B = `${w.A}_x`;
      await w.move(B, "new");
      if (how === "ends") await w.stop(child);
      else await w.does(child, "leave", () => child.tool("envoy_unsubscribe", { topics: [C] }));
      const during = [isListed(), w.asked("unsubscribe", C, B, 0)];
      const back = w.mark();
      await w.move(w.A, "resume");
      await w.beat();
      expect({
        during,
        isRegistered: w.asked("subscribe", C, w.A, back),
        after: isListed(),
      }).toEqual({ during: [true, false], isRegistered: false, after: false });
      if (how !== "ends") await w.stop(child);
      await w.stop();
    }
  );

  test.each(["unsubscribed there", "taken off there by a person", "refused there"] as const)(
    "stay its own where another session follows one of them that is %s",
    async (how) => {
      const topic = "notifications.dispatch.issue.INFRA-93";
      const { w, child } = await withSubagent(`ses_child_same_${how.length}`, topic);
      const B = `${w.A}_x`;
      const inB = (tool: string) =>
        w.does(w.host, tool, () => w.host.tool(tool, { topics: [topic] }));
      await w.move(B, "new");
      if (how === "refused there") {
        w.listener.holdEvery(names("subscribe", topic, B), "before-apply", ({ fail }) =>
          fail(403, projectRefusal([topic], "topic_not_in_project"))
        );
      }
      await inB("envoy_subscribe");
      if (how === "unsubscribed there") await inB("envoy_unsubscribe");
      if (how === "taken off there by a person") {
        await w.lapse(60_000);
        dispatchRemoval(w.host, "taken-off", 8, w.now(), [topic]);
        await takeEveryFrame(w.scheduler, w.host);
        await w.beat();
      }
      const there = [await w.follows(topic), w.listener.row(B)?.topics.includes(topic)];
      await w.move(w.A, "resume");
      await w.post("child-later", 9, topic, w.now());
      expect({ there, later: w.shown("child-later", child) }).toEqual({
        there: [false, false],
        later: 1,
      });
      await w.stop(child);
      await w.stop();
    }
  );

  test("grow by one that it follows in a fork, not in a new session, and keep it after the return", async () => {
    const N = "notifications.team.switch-found";
    const { w, child } = await withSubagent("ses_child_found");
    const F = `${w.A}_f`;
    const isFollowed = async () => {
      const follow = () => child.tool("envoy_subscribe", { topics: [N] });
      return (await w.does(child, "follow", follow)).isError !== true;
    };
    await w.move(`${w.A}_x`, "new");
    const isInNew = await isFollowed();
    await w.move(w.A, "resume");
    await w.move(F, "fork");
    const isInFork = await isFollowed();
    await w.post("found-in-fork", 7, N, w.now());
    const lists = () => [F, w.A].map((id) => w.listener.row(id)?.topics.includes(N));
    const during = lists();
    await w.lapse(60_000);
    await w.move(w.A, "resume");
    await w.post("found-later", 8, N, w.now());
    const back = lists();
    const isOwn = await w.follows(N);
    await w.stop(child);
    const ended = lists();
    await w.move(F, "resume");
    await w.beat();
    expect({
      isInNew,
      isInFork,
      lists: [during, back, ended, lists()],
      child: ["found-in-fork", "found-later"].map((label) => w.shown(label, child)),
      parent: ["found-in-fork", "found-later"].map((label) => w.shown(label)),
      isOwn: [isOwn, await w.follows(N)],
    }).toEqual({
      isInNew: false,
      isInFork: true,
      lists: [
        [true, false],
        [true, true],
        [true, false],
        [false, false],
      ],
      child: [1, 1],
      parent: [0, 0],
      isOwn: [false, false],
    });
    await w.stop();
  });
});

describe("topics that only the listener's list names", () => {
  const LISTED = "notifications.team.switch-listed";
  const U = "notifications.team.switch-own";
  const V = "notifications.team.switch-left";
  const D = "notifications.dispatch.issue.SWITCH-1";
  const reads = ({ op }: { readonly op: string }): boolean => op === "read";

  const unreadListWorld = async (
    A: string,
    status: 404 | 500,
    isRowTaken = false,
    sessionFile?: string
  ) => {
    const failing = { on: true };
    const w = await switchWorld(entry, A, {
      ...(sessionFile === undefined ? {} : { sessionFile }),
      entries: [
        recordEntry(A, "follow-change", {
          operation: "replace",
          topics: [U, V, D],
          ...(isRowTaken ? { rowTaken: true } : {}),
        }),
      ],
      before(listener) {
        listener.seedRow(A, [U, V, D, LISTED]);
        listener.holdEvery(
          (arrival) => failing.on && reads(arrival),
          "before-apply",
          ({ fail }) => fail(status)
        );
      },
    });
    return { w, failing };
  };

  test("are followed once the list answers, where its first read failed, and a message from before is shown once", async () => {
    const { w, failing } = await unreadListWorld("ses_list_unread", 500);
    const at = w.now();
    await w.post("early", 1, LISTED, at);
    await w.beat();
    const before = [w.replies("early").at(-1), await w.follows(LISTED)];
    failing.on = false;
    await w.beat();
    for (const _ of ["again", "and again"]) await w.post("early", 1, LISTED, at);
    expect({
      before,
      follows: [await w.follows(U), await w.follows(LISTED)],
      shown: w.shown("early"),
    }).toEqual({ before: ["nak", false], follows: [true, true], shown: 1 });
    await w.stop();
  });

  test.each([
    ["the session's saved list has the mark", 500, true, LISTED],
    ["the session has left the topic, and the listener did not take it off yet", 500, false, V],
    ["the listener has no list for the session", 404, false, LISTED],
  ] as const)("make no message go back where %s", async (_why, status, isRowTaken, topic) => {
    const { w } = await unreadListWorld(
      `ses_list_owed_${status}_${topic === V}`,
      status,
      isRowTaken
    );
    if (topic === V) {
      w.listener.holdEvery(names("unsubscribe", V), "before-apply", ({ fail }) => fail(503));
      await w.does(w.host, "leave", () => w.host.tool("envoy_unsubscribe", { topics: [V] }));
      await w.beat();
    }
    const isFollowed = await w.follows(topic);
    await w.post("unfollowed", 1, topic, w.now());
    expect([isFollowed, w.replies("unfollowed").at(-1), w.shown("unfollowed")]).toEqual([
      false,
      "done",
      0,
    ]);
    await w.stop();
  });

  const unfollows = (w: World, topic: string) =>
    w.does(w.host, "leave", () => w.host.tool("envoy_unsubscribe", { topics: [topic] }));
  const follows = (w: World, topic: string) =>
    w.does(w.host, "follow", () => w.host.tool("envoy_subscribe", { topics: [topic] }));
  const removes = async (w: World, topic: string) => {
    dispatchRemoval(w.host, "removed", 7, w.now(), [topic]);
    await takeEveryFrame(w.scheduler, w.host);
    await w.scheduler.settle();
  };

  test.each([
    ["the agent left", V, false, unfollows],
    ["the agent left, and that only the list names,", LISTED, false, unfollows],
    ["a person took off", D, false, removes],
    [
      "the agent left and followed again",
      V,
      true,
      async (w: World, topic: string) => {
        await unfollows(w, topic);
        await follows(w, topic);
      },
    ],
  ] as const)(
    "a topic that %s while a repeated read of the list ran: %s, followed after it: %p",
    async (_what, topic, isFollowed, change) => {
      const { w, failing } = await unreadListWorld(`ses_list_slow_${isFollowed}_${topic}`, 500);
      failing.on = false;
      const held = w.listener.holdNext(reads, "after-apply");
      await w.lapse(DEFAULT_HEARTBEAT_MS);
      await held.reached;
      await change(w, topic);
      held.release();
      await w.beat();
      expect({
        isFollowed: await w.follows(topic),
        isRegistered: w.listener.row(w.A)?.topics.includes(topic),
        listed: await w.follows(LISTED),
      }).toEqual({
        isFollowed,
        isRegistered: isFollowed,
        listed: topic !== LISTED,
      });
      await w.stop();
    }
  );

  test("a topic that a person took off before a repeated read of the list, and whose removal is saved while the read runs, does not come back", async () => {
    const { w, failing } = await unreadListWorld("ses_list_removed_before", 500);
    failing.on = false;
    const held = w.listener.holdNext(reads, "after-apply");
    await w.lapse(DEFAULT_HEARTBEAT_MS - 2_000);
    const saved = Promise.withResolvers<void>();
    const manager = w.host.context.sessionManager;
    manager.ensureOnDisk = async () => {};
    manager.flushSyncThenConfirm = () => saved.promise;
    await removes(w, D);
    await w.lapse(2_000);
    await held.reached;
    const isSaving = await w.follows(D);
    saved.resolve();
    await w.scheduler.settle();
    const isLeft = [await w.follows(D), w.listener.row(w.A)?.topics.includes(D)];
    held.release();
    await w.beat();
    expect({
      isSaving,
      isLeft,
      isFollowed: await w.follows(D),
      isRegistered: w.listener.row(w.A)?.topics.includes(D),
    }).toEqual({
      isSaving: true,
      isLeft: [false, false],
      isFollowed: false,
      isRegistered: false,
    });
    await w.stop();
  });

  test.each([
    ["taken off, where the list still names it", false],
    ["followed, where the listener had taken it off and the list names it again", true],
  ])(
    "a topic that was left before a repeated read of the list began is %s",
    async (_what, isBack) => {
      const { w, failing } = await unreadListWorld(`ses_list_left_before_${isBack}`, 500);
      let isRefused = !isBack;
      w.listener.holdEvery(names("unsubscribe", V), "before-apply", ({ fail, release }) =>
        isRefused ? fail(503) : release()
      );
      await unfollows(w, V);
      isRefused = false;
      const isNamed = w.listener.row(w.A)?.topics.includes(V);
      if (isBack) w.listener.seedRow(w.A, [`notifications.agent.${w.A}`, U, V, LISTED]);
      failing.on = false;
      await w.beat();
      expect({
        isNamed,
        isFollowed: await w.follows(V),
        isRegistered: w.listener.row(w.A)?.topics.includes(V),
      }).toEqual({ isNamed: !isBack, isFollowed: isBack, isRegistered: isBack });
      await w.stop();
    }
  );

  test("a topic that the agent follows and leaves while the listener refuses each call does not come back in a session without saved topics", async () => {
    const A = "ses_list_left_in_outage";
    let isOut = true;
    const w = await switchWorld(entry, A, {
      entries: [{ type: "message", message: { role: "user", content: "from before" } }],
      before(listener) {
        listener.seedRow(A, [V, LISTED]);
        listener.holdEvery(
          () => isOut,
          "before-apply",
          ({ fail }) => fail(503)
        );
      },
    });
    await follows(w, V);
    const isAsked = await w.follows(V);
    await unfollows(w, V);
    isOut = false;
    await w.beat();
    expect({
      isAsked,
      isFollowed: await w.follows(V),
      isRegistered: w.listener.row(A)?.topics.includes(V),
      listed: await w.follows(LISTED),
    }).toEqual({ isAsked: true, isFollowed: false, isRegistered: false, listed: true });
    await w.stop();
  });

  const outageWorld = (
    A: string,
    isOut: (arrival: { readonly op: string; readonly process: string }) => boolean,
    roleTopics: Readonly<Record<string, readonly string[]>> = {}
  ) =>
    switchWorld(entry, A, {
      roleTopics,
      entries: [recordEntry(A, "follow-change", { operation: "replace", topics: [U] })],
      before(listener) {
        listener.seedRow(A, [U, LISTED]);
        listener.holdEvery(isOut, "before-apply", ({ fail }) => fail(503));
      },
    });
  const owedIn = (w: World) =>
    savedIn(w.host.context.sessionManager.getEntries()).state?.unfollowed ?? [];

  test.each([
    ["stays left at the read after the outage", "waits", false],
    ["stays left where the next process reads the list", "is killed", false],
    ["stays followed where the agent follows it again before the read", "follows again", true],
  ] as const)(
    "a topic that only the list names and that the agent leaves in an outage %s",
    async (_what, then, isFollowed) => {
      let isOut = true;
      const w = await outageWorld(`ses_list_named_${then.replace(" ", "_")}`, () => isOut);
      await unfollows(w, LISTED);
      if (then === "follows again") await follows(w, LISTED);
      isOut = false;
      if (then === "is killed") w.processes.kill(w.host.process);
      const on = then === "is killed" ? await w.next(w.A, w.entries) : w.host;
      await w.beat(on.process.name);
      expect({
        isFollowed: await w.follows(LISTED, on),
        isRegistered: w.listener.row(w.A)?.topics.includes(LISTED),
        own: await w.follows(U, on),
      }).toEqual({ isFollowed, isRegistered: isFollowed, own: true });
      await w.stop(on);
    }
  );

  test("a topic that only the list names and that the agent leaves while a pass whose read of the list failed checks the row for role topics stays left at the next pass", async () => {
    let isOut = true;
    let isRegistrationRefused = false;
    let isArmed = false;
    const w = await outageWorld("ses_list_row_check", ({ op }) => {
      if (isRegistrationRefused && op === "read") isOut = false;
      if (isArmed && op === "subscribe") isRegistrationRefused = true;
      return isOut;
    });
    isArmed = true;
    const held = w.listener.holdNext((arrival) => !isOut && reads(arrival), "after-apply");
    let isHeld = false;
    void held.reached.then(() => {
      isHeld = true;
    });
    while (!isHeld) await w.lapse(1_000);
    await unfollows(w, LISTED);
    held.release();
    await w.beat();
    expect({
      isFollowed: await w.follows(LISTED),
      isRegistered: w.listener.row(w.A)?.topics.includes(LISTED),
    }).toEqual({ isFollowed: false, isRegistered: false });
    await w.stop();
  });

  test("a name that the list does not have is owed until the list is read, and the listener is asked once to remove it", async () => {
    const MISTYPED = "notifications.team.switch-mistyped";
    let isOut = true;
    const w = await outageWorld("ses_list_mistyped", () => isOut);
    await unfollows(w, MISTYPED);
    const before = owedIn(w);
    isOut = false;
    await w.beat();
    await w.beat();
    expect({
      before,
      after: owedIn(w),
      asked: w.listener.log().filter(names("unsubscribe", MISTYPED)).length,
      follows: [await w.follows(U), await w.follows(LISTED), await w.follows(MISTYPED)],
    }).toEqual({ before: [MISTYPED], after: [], asked: 1, follows: [true, true, false] });
    await w.stop();
  });

  test.each([
    ["a team's topic", "notifications.team.switch-role"],
    ["an issue's topic", "notifications.dispatch.issue.SWITCH.SWITCH-2"],
  ])(
    "%s that the session's role holds and the agent names in an unsubscribe before the list is read is not owed, and the next start asks for no removal of it and shows the mail that waited",
    async (what, topic) => {
      const ROLE = "switch-reviewer";
      let isOut = true;
      const w = await outageWorld(
        `ses_list_role_${what.length}`,
        (arrival) => isOut && reads(arrival),
        { [ROLE]: [topic] }
      );
      await w.role(ROLE);
      await unfollows(w, topic);
      const before = {
        owed: owedIn(w),
        isFollowed: await w.follows(topic),
        isListRead: await w.follows(LISTED),
      };
      w.processes.kill(w.host.process);
      isOut = false;
      const storedAt = w.now();
      await w.lapse(60_000);
      const since = w.mark();
      const next = await w.next(w.A, w.entries);
      await w.beat("p2");
      mail(next, "waited", 7, storedAt, topic);
      await takeEveryFrame(w.scheduler, next);
      await w.scheduler.settle();
      expect({
        before,
        removed: topicForms(topic).filter((form) => w.asked("unsubscribe", form, w.A, since)),
        isFollowed: [await w.follows(topic, next), await w.follows(LISTED, next)],
        shown: w.shown("waited", next),
      }).toEqual({
        before: { owed: [], isFollowed: true, isListRead: false },
        removed: [],
        isFollowed: [true, true],
        shown: 1,
      });
      await w.stop(next);
    }
  );

  test("a topic that one process leaves before its read of the list, and that a second live process of the session follows, is back on the row at the second one's next registration", async () => {
    let isOut = true;
    const w = await outageWorld(
      "ses_list_two_processes",
      ({ process }) => isOut && process === "p1"
    );
    await unfollows(w, LISTED);
    const second = await w.next(w.A, [
      recordEntry(w.A, "follow-change", { operation: "replace", topics: [U] }),
    ]);
    await w.does(second, "follow", () => second.tool("envoy_subscribe", { topics: [LISTED] }));
    isOut = false;
    await w.beat();
    const isOnRow = () => w.listener.row(w.A)?.topics.includes(LISTED);
    const afterRead = [isOnRow(), await w.follows(LISTED), await w.follows(LISTED, second)];
    await w.beat("p2");
    expect({
      afterRead,
      later: [isOnRow(), await w.follows(LISTED), await w.follows(LISTED, second)],
    }).toEqual({ afterRead: [false, false, true], later: [true, false, true] });
    await w.stop();
    await w.stop(second);
  });

  test("an unsubscribe before the list is read whose save is not confirmed says so, and its topic stays left", async () => {
    let isOut = true;
    const w = await outageWorld("ses_list_named_unsaved", () => isOut);
    const saved = Promise.withResolvers<void>();
    const manager = w.host.context.sessionManager;
    manager.ensureOnDisk = async () => {};
    manager.flushSyncThenConfirm = () => saved.promise;
    const answer = await unfollows(w, LISTED);
    isOut = false;
    await w.beat();
    const isFollowed = await w.follows(LISTED);
    saved.resolve();
    await w.beat();
    expect({
      isToldUnsaved: JSON.stringify(answer.content).includes("Not saved yet"),
      isFollowed: [isFollowed, await w.follows(LISTED)],
      isRegistered: w.listener.row(w.A)?.topics.includes(LISTED),
    }).toEqual({ isToldUnsaved: true, isFollowed: [false, false], isRegistered: false });
    await w.stop();
  });

  test("a topic that the agent leaves while the read list takes another one off the row comes off at the next read", async () => {
    const { w, failing } = await unreadListWorld("ses_list_left_in_release", 500);
    let isRefused = true;
    w.listener.holdEvery(names("unsubscribe", V), "before-apply", ({ fail, release }) =>
      isRefused ? fail(503) : release()
    );
    await unfollows(w, V);
    isRefused = false;
    failing.on = false;
    const held = w.listener.holdNext(names("unsubscribe", V), "after-apply");
    await w.lapse(DEFAULT_HEARTBEAT_MS);
    await held.reached;
    await unfollows(w, LISTED);
    held.release();
    await w.beat();
    await w.beat();
    expect({
      isFollowed: await w.follows(LISTED),
      row: w.listener.row(w.A)?.topics.filter((topic) => topic.startsWith("notifications.team.")),
    }).toEqual({ isFollowed: false, row: [U] });
    await w.stop();
  });

  test.each(["a person takes off", "its subagent leaves"] as const)(
    "a topic that %s while the read list takes another one off the row, and that the listener confirms at once, does not come back",
    async (how) => {
      const A = `ses_list_confirmed_${how.length}`;
      const { sessionFile, childFile } = filesWithSubagent(A);
      const { w, failing } = await unreadListWorld(A, 500, false, sessionFile);
      const child = await startsSubagent(w, childFile);
      const X = how === "a person takes off" ? `${D}0` : "notifications.team.switch-child";
      if (how === "a person takes off") {
        w.listener.seedRow(A, [`notifications.agent.${A}`, U, V, D, LISTED, X]);
      } else await w.does(child, "follow", () => child.tool("envoy_subscribe", { topics: [X] }));
      let isRefused = true;
      w.listener.holdEvery(names("unsubscribe", V), "before-apply", ({ fail, release }) =>
        isRefused ? fail(503) : release()
      );
      await unfollows(w, V);
      isRefused = false;
      failing.on = false;
      const held = w.listener.holdNext(names("unsubscribe", V), "after-apply");
      await w.lapse(DEFAULT_HEARTBEAT_MS);
      await held.reached;
      const isNamed = w.listener.row(A)?.topics.includes(X);
      if (how === "a person takes off") await removes(w, X);
      else await w.does(child, "leave", () => child.tool("envoy_unsubscribe", { topics: [X] }));
      const isConfirmed = w.listener.row(A)?.topics.includes(X) === false;
      held.release();
      await w.beat();
      await w.beat();
      expect({
        isNamed,
        isConfirmed,
        isFollowed: [await w.follows(X), await w.follows(LISTED)],
        isRegistered: w.listener.row(A)?.topics.includes(X),
      }).toEqual({
        isNamed: true,
        isConfirmed: true,
        isFollowed: [false, true],
        isRegistered: false,
      });
      await w.stop(child);
      await w.stop();
    }
  );

  test("a topic of a subagent that ended, whose unsubscribe got no answer, does not become its parent's at the next read", async () => {
    const A = "ses_list_child_ended";
    const X = "notifications.team.switch-child";
    const { sessionFile, childFile } = filesWithSubagent(A);
    const { w, failing } = await unreadListWorld(A, 500, false, sessionFile);
    const child = await startsSubagent(w, childFile);
    await w.does(child, "follow", () => child.tool("envoy_subscribe", { topics: [X] }));
    let isOut = true;
    w.listener.holdEvery(names("unsubscribe", X), "before-apply", ({ drop, release }) =>
      isOut ? drop() : release()
    );
    await w.stop(child);
    isOut = false;
    const isNamed = w.listener.row(A)?.topics.includes(X);
    failing.on = false;
    await w.beat();
    await w.beat();
    expect({
      isNamed,
      isFollowed: [await w.follows(X), await w.follows(LISTED)],
      isRegistered: w.listener.row(A)?.topics.includes(X),
    }).toEqual({ isNamed: true, isFollowed: [false, true], isRegistered: false });
    await w.stop();
  });

  test.each([
    ["names a topic", [LISTED], "(none)"],
    ["names none", undefined, [D, V, U].join(", ")],
  ])(
    "the text of an unsubscribe that %s before the list is read says what ends later and what can stay",
    async (what, topics, ended) => {
      const { w } = await unreadListWorld(`ses_list_told_text_${what.length}`, 500);
      const { content } = await w.does(w.host, "leave", () =>
        w.host.tool("envoy_unsubscribe", topics === undefined ? {} : { topics })
      );
      const [{ text }] = content as [{ readonly text: string }];
      expect(text.split("\n").filter((line) => !line.startsWith("Kept"))).toEqual([
        `Unsubscribed: ${ended}`,
        "Warnings: Envoy has not answered yet which topics this session follows. A topic that you named ends once it has answered. A topic that you did not name can still be followed afterwards: unsubscribe from it again later.",
      ]);
      await w.stop();
    }
  );

  test.each([
    ["only the list can name one", false, [V, LISTED], true],
    ["it names none", false, undefined, true],
    ["it ends each one that it names", false, [V], false],
    ["it names a role's topic alone", false, ["notifications.role.switch-other"], false],
    [
      "it names a role's topic and one that only the list can name",
      false,
      ["notifications.role.switch-other", LISTED],
      true,
    ],
    ["the session's saved list has the mark", true, [LISTED], false],
  ] as const)(
    "an unsubscribe before the list is read says that a topic can still be followed afterwards, where %s",
    async (why, isRowTaken, topics, isTold) => {
      const { w } = await unreadListWorld(`ses_list_told_${why.length}`, 500, isRowTaken);
      const answer = await w.does(w.host, "leave", () =>
        w.host.tool("envoy_unsubscribe", topics === undefined ? {} : { topics })
      );
      expect(JSON.stringify(answer).includes("can still be followed afterwards")).toBe(isTold);
      await w.stop();
    }
  );

  test("are followed at the return to a session with an empty file, whose first start asks for no list", async () => {
    const w = await switchWorld(entry, "ses_list_empty");
    const readsAtStart = w.listener.log().filter(reads).length;
    await w.move(`${w.A}_x`, "new");
    w.listener.seedRow(w.A, [`notifications.agent.${w.A}`, LISTED]);
    await w.move(w.A, "resume");
    expect([readsAtStart, await w.follows(LISTED)]).toEqual([0, true]);
    await w.stop();
  });

  test.each(["new", "fork"] as const)(
    "are in no answer of envoy_list whose read a move by %s overtakes",
    async (how) => {
      const w = await switchWorld(entry, `ses_list_moved_${how}`);
      await w.does(w.host, "follow", () => w.host.tool("envoy_subscribe", { topics: [U] }));
      const held = w.listener.holdNext(reads, "before-apply");
      const { pending: listing } = await w.opens("list", "envoy_list", {});
      const answered = Promise.allSettled([listing]);
      await held.reached;
      const { pending: leaving } = await w.leave(`${w.A}_x`, how);
      await w.scheduler.settle();
      held.release();
      const [answer] = await w.clocked("the list", answered);
      await w.clocked("the move", leaving);
      const isList = answer?.status === "fulfilled" && answer.value.isError !== true;
      expect({ isList, text: JSON.stringify(answer) }).toEqual({
        isList: false,
        text: expect.stringContaining("the session changed while its topics were read"),
      });
      await w.stop();
    }
  );
});
