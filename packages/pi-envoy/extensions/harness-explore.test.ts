import { describe, expect, test } from "bun:test";
import { DEFAULT_HEARTBEAT_MS } from "@legion/envoy-client/envoy-settings";
import {
  type ActOutcome,
  type ExploreRun,
  explore,
  type HostView,
  judge,
  LATE_CALL_STAYS,
  type MailView,
  OTHER_END_UNSEEN,
  playSteps,
  recordStep,
  removable,
  type ScheduleEntry,
  topicIdentity,
  unsettled,
} from "@legion/envoy-client/test/harness-invariants";
import {
  mockScheduledFileSystem,
  mockScheduledTimers,
} from "@legion/envoy-client/test/harness-scheduler";
import { createListenerModel } from "@legion/envoy-client/test/listener-model";
import { expandSubscriptionTopics } from "@legion/envoy-client/transport";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { captureEnvironment } from "@legion/test-fixtures/environment";
import type { EnvoyModule } from "../test/envoy-module";
import { useExtensionHarness, useListenerRetryDelay } from "../test/extension-harness";
import {
  dispatchRemoval,
  mail,
  type PiHost,
  savedIn,
  savedListsIn,
  takeEveryFrame,
  takenRemovalsIn,
  useSimProcesses,
} from "../test/process-scope";
import type { ToolResult } from "../test/stand-in-host";

mockScheduledFileSystem();
mockScheduledTimers();
const entry: EnvoyModule = await import("./envoy.ts?harness-explore");

useExtensionHarness();
useListenerRetryDelay(0);

const EXPLORE = { depth: 2, samples: 120, length: 6, seed: 0x15266 } as const;

const EXPLORE_GUARD_MS = 800_000;

const OUTAGE_STEPS = 50;

const DRAIN_MS = 2 * DEFAULT_HEARTBEAT_MS + 1;

const MOST_LIVE = 2;

const MOST_STARTED = 3;

const STALE_BY_MS = 10 * 60_000;

const LAG_MS = 1_500;

const STEP_MS = 1;

const TEAM = "notifications.team.explore";

const ISSUE_KEY = "INFRA-12";

const ISSUE = `notifications.dispatch.issue.${ISSUE_KEY}.>`;

const TOPICS = {
  team: TEAM,
  issue: ISSUE,
  twin: `notifications.dispatch.issue.INFRA.${ISSUE_KEY}.>`,
  base: `notifications.dispatch.issue.${ISSUE_KEY}`,
  github: "notifications.github.acme.widgets.issue.93.>",
} as const;

const CONFIGURED_ROLES = JSON.stringify({ "release-captain": [TOPICS.github] });

const ROLE = "reviewer";

type Act = Extract<ScheduleEntry, { readonly kind: "follow" | "unfollow" }>;

const SCHEDULER_CHOICE = /^(call|frame|timer|advance|lag|kill):/;

function names(list: unknown, topics: readonly string[]): boolean {
  const identities = topics.map(topicIdentity);
  return Array.isArray(list) && list.some((each) => identities.includes(topicIdentity(each)));
}

function outcomeOf(
  kind: "follow" | "unfollow",
  topics: readonly string[],
  { details, isError }: ToolResult,
  isFollowOpen: boolean
): ActOutcome {
  if (kind === "follow") {
    if (names(details.added, topics) || names(details.already, topics)) return "followed";
    const { refused, registration_error: error } = details;
    const isRefused = Array.isArray(refused) && refused.length > 0;
    return isError === true || error !== undefined || isRefused ? "failed" : "left-out";
  }
  const { removed, kept, registration_error: error } = details;
  if (names(removed, topics)) return error === undefined ? "removed" : "owed";
  const hasKept = !Array.isArray(kept) || kept.length > 0;
  return Array.isArray(removed) && error === undefined && !hasKept && isFollowOpen
    ? "removed"
    : "failed";
}

function openRun(run: number): ExploreRun {
  const sessionID = `ses_explore_${run}`;
  const restore = captureEnvironment(["ENVOY_ROLE_TOPICS"]);
  process.env.ENVOY_ROLE_TOPICS = CONFIGURED_ROLES;
  const model = createListenerModel();
  const processes = useSimProcesses(model, entry, { seed: EXPLORE.seed });
  const { scheduler } = processes;
  const entries: unknown[] = [];
  const schedule: ScheduleEntry[] = [];
  const hosts = new Map<string, PiHost>();
  const held = new Set<string>();
  const lost = new Set<string>();
  const reads = new Set<string>();
  const failing = new Set<string>();
  const stopping = new Set<string>();
  const frames: MailView["frames"][number][] = [];
  const cards: MailView["cards"][number][] = [];
  let started = 0;
  let steps = 0;
  let relayed = 0;
  scheduler.hold(
    ({ process, op }) =>
      (op === "subscribe" || op === "unsubscribe") &&
      (held.delete(process) || failing.has(process)),
    "before-apply"
  );
  scheduler.hold(({ process, op }) => op === "unsubscribe" && lost.delete(process), "after-apply");
  scheduler.hold(({ process, op }) => op === "read" && reads.delete(process), "before-apply");

  const live = () =>
    [...hosts.values()].filter((host) => host.process.alive() && !stopping.has(host.process.name));

  const elapse = () => scheduler.advance(STEP_MS);

  const inject = async ({ process }: PiHost, what: string, work: () => Promise<unknown>) => {
    steps += 1;
    await scheduler.inject(`${process.name}:${what}#${steps}`, work);
  };

  const step = (host: PiHost, kind: "visit" | "claim", work: () => Promise<unknown>) =>
    inject(host, kind, () =>
      recordStep(schedule, (outcome) => ({ kind, process: host.process.name, outcome }), work())
    );

  const takeAnyFrame = async (host: PiHost): Promise<void> => {
    const frame = scheduler
      .choices()
      .find(({ kind, process }) => kind === "frame" && process === host.process.name);
    if (frame !== undefined) await scheduler.take(frame.id);
  };

  const showCards = (): void => {
    for (const { eventID } of frames) {
      if (cards.some((card) => card.eventID === eventID)) continue;
      const shown = [...hosts.values()].some(({ fixture }) =>
        fixture.deliveries.some((delivery) => JSON.stringify(delivery).includes(eventID))
      );
      if (shown) cards.push({ eventID, after: schedule.length });
    }
  };

  const answered = (): string[] =>
    [...hosts.values()].flatMap(({ process: { nats } }) =>
      nats.published
        .filter(({ data }) => data === "done")
        .map(({ subject }) => subject.slice("_INBOX.".length))
    );

  const startProcess = async (controller: boolean): Promise<void> => {
    started += 1;
    const name = `p${started}`;
    const process = processes.start(name, { offset: started * 1_000 });
    const found = savedIn(entries).state ?? { topics: [] };
    const host = await processes.boot(process, { sessionID, entries, controller });
    hosts.set(name, host);
    await inject(host, "start", () =>
      recordStep(
        schedule,
        (outcome) => ({ kind: "start", process: name, outcome, saved: found }),
        host.handle("session_start")
      )
    );
  };

  const act = async (
    host: PiHost,
    kind: "follow" | "unfollow",
    topic: string,
    mode: string | undefined
  ): Promise<void> => {
    const { name, now } = host.process;
    const topics = expandSubscriptionTopics([topic]);
    const pendingAct: Act = {
      kind,
      process: name,
      session: host.session(),
      saves: savedListsIn(entries).length,
      taken: takenRemovalsIn(entries),
      topics,
      named: [topic],
      at: now(),
      calls: model.log().length,
      outcome: "pending",
    };
    const isFollowOpen = schedule.some(
      (entry) =>
        entry.kind === "follow" &&
        entry.process === name &&
        entry.outcome === "pending" &&
        names(entry.topics, topics)
    );
    const at = schedule.push(pendingAct) - 1;
    const settle = (outcome: ActOutcome) => {
      schedule[at] = { ...pendingAct, outcome, entriesAtEnd: schedule.length };
    };
    if (mode === "hold" || mode === "fail") held.add(name);
    if (mode === "lost") lost.add(name);
    await inject(host, `${kind}:${topic}`, () =>
      host
        .tool(kind === "follow" ? "envoy_subscribe" : "envoy_unsubscribe", { topics: [topic] })
        .then(
          (result) => settle(outcomeOf(kind, topics, result, isFollowOpen)),
          () => settle("failed")
        )
    );
    held.delete(name);
    lost.delete(name);
    if (mode !== "fail") return;
    failing.add(name);
    try {
      for (let step = 0; step < OUTAGE_STEPS && schedule[at] === pendingAct; step += 1) {
        const choices = scheduler.choices().filter(({ process }) => process === name);
        const next =
          choices.find(({ id }) => id.startsWith("call:") && id.endsWith(":fail")) ??
          choices.find(({ kind }) => kind === "timer") ??
          scheduler.choices().find(({ kind }) => kind === "advance");
        if (next === undefined) break;
        await scheduler.take(next.id);
      }
    } finally {
      failing.delete(name);
    }
  };

  const removal = async (host: PiHost, stale: boolean): Promise<void> => {
    const { name, now } = host.process;
    const storedAt = now() - (stale ? STALE_BY_MS : 0);
    relayed += 1;
    const seq = relayed;
    const eventId = `dispatch-${run}-${seq}`;
    schedule.push({
      kind: "removal",
      process: name,
      session: sessionID,
      saves: savedListsIn(entries).length,
      topics: removable(schedule, expandSubscriptionTopics([ISSUE]), storedAt, sessionID),
      message: { eventId, topics: expandSubscriptionTopics([ISSUE]), storedAt },
      named: [ISSUE],
      at: now(),
      calls: model.log().length,
    });
    await inject(host, "dispatch-removal", async () =>
      dispatchRemoval(host, eventId, seq, storedAt, [ISSUE])
    );
    await takeAnyFrame(host);
  };

  const removalBetweenFollows = async (host: PiHost): Promise<void> => {
    await act(host, "follow", ISSUE, "hold");
    await elapse();
    await removal(host, false);
    await takeEveryFrame(scheduler, host);
    await elapse();
    await act(host, "follow", ISSUE, undefined);
  };

  const delivery = async (host: PiHost, old: boolean): Promise<void> => {
    relayed += 1;
    const seq = relayed;
    const eventID = `mail-${run}-${seq}`;
    const storedAt = host.process.now() - (old ? STALE_BY_MS : 0);
    frames.push({ eventID, topic: TEAM, storedAt });
    await inject(host, "mail", async () => mail(host, eventID, seq, storedAt, TEAM));
    await takeAnyFrame(host);
    await scheduler.settle();
    showCards();
  };

  const visit = async (host: PiHost): Promise<unknown> => {
    await host.visit(`${sessionID}_away`, "new");
    return await host.visit(sessionID, "resume");
  };

  const fork = async (host: PiHost): Promise<unknown> => {
    await host.fork(`${sessionID}_fork_${steps}`);
    return await host.visit(sessionID, "resume");
  };

  const stop = async (host: PiHost): Promise<void> => {
    const { name } = host.process;
    stopping.add(name);
    await inject(host, "stop", () =>
      recordStep(
        schedule,
        (outcome) => ({ kind: "stop", process: name, outcome, saved: savedIn(entries).state }),
        host.shutdown()
      )
    );
  };

  const acts = ({ process: { name, offset } }: PiHost): string[] => [
    ...Object.keys(TOPICS).flatMap((topic) => [
      `${name}:follow:${topic}`,
      `${name}:unfollow:${topic}`,
    ]),
    `${name}:follow:team:hold`,
    `${name}:unfollow:team:hold`,
    `${name}:unfollow:team:lost`,
    `${name}:unfollow:team:fail`,
    `${name}:dispatch-removal`,
    `${name}:dispatch-removal:stale`,
    `${name}:dispatch-removal:between-follows`,
    `${name}:mail`,
    `${name}:mail:old`,
    `${name}:visit`,
    `${name}:fork`,
    `${name}:reconnect`,
    `${name}:hold-read`,
    `${name}:claim`,
    `${name}:stop`,
    `lag:${name}:${offset() - LAG_MS}`,
  ];

  return {
    options: () => [
      ...live().flatMap(acts),
      ...(live().length < MOST_LIVE && started < MOST_STARTED ? ["start", "start:controller"] : []),
      ...scheduler
        .choices()
        .filter(({ kind }) => kind !== "event")
        .map(({ id }) => id),
    ],
    play: async (id) => {
      if (!SCHEDULER_CHOICE.test(id)) await elapse();
      if (id === "start" || id === "start:controller") return await startProcess(id !== "start");
      const [name = "", verb, topic, mode] = id.split(":");
      if (SCHEDULER_CHOICE.test(id)) {
        await scheduler.take(id);
        if (name === "kill" && verb !== undefined) {
          schedule.push({ kind: "crash", process: verb, saved: savedIn(entries).state });
        }
        return;
      }
      const host = hosts.get(name);
      if (host === undefined) throw new Error(`${id} names no process of this run`);
      if (verb === "dispatch-removal") {
        if (topic === "between-follows") return await removalBetweenFollows(host);
        return await removal(host, topic === "stale");
      }
      if (verb === "mail") return await delivery(host, topic === "old");
      if (verb === "visit") return await step(host, "visit", () => visit(host));
      if (verb === "fork") return await step(host, "visit", () => fork(host));
      if (verb === "reconnect") {
        return await inject(host, "reconnect", async () => host.process.nats.reconnect());
      }
      if (verb === "hold-read") {
        reads.add(name);
        return;
      }
      if (verb === "claim") {
        return await step(host, "claim", () => host.tool("envoy_role_set", { role: ROLE }));
      }
      if (verb === "stop") return await stop(host);
      await act(
        host,
        verb === "follow" ? "follow" : "unfollow",
        TOPICS[topic as keyof typeof TOPICS],
        mode
      );
    },
    observe: async (drained) => {
      const quiet =
        unsettled(schedule).length === 0 &&
        !scheduler.choices().some(({ kind }) => kind === "call" || kind === "frame");
      showCards();
      const views: HostView[] = [];
      for (const host of quiet ? live() : []) {
        const { name } = host.process;
        const followed = await scheduler.settled(`${name}'s topics`, host.followed());
        views.push({ process: name, followed });
      }
      const { state, position } = savedIn(entries);
      return {
        session: sessionID,
        schedule: [...schedule],
        log: model.log(),
        row: model.row(sessionID),
        hosts: views,
        durable: {
          state,
          saves: savedListsIn(entries),
          removals: takenRemovalsIn(entries),
          consumer: position,
        },
        mail: { frames: [...frames], cards: [...cards], answered: answered() },
        limits: [LATE_CALL_STAYS, OTHER_END_UNSEEN],
        quiet,
        drained,
      };
    },
    drain: () => scheduler.drain(DRAIN_MS),
    close: async () => {
      scheduler.uninstall();
      restore();
    },
  };
}

async function opening(run: number): Promise<ExploreRun> {
  const opened = openRun(run);
  for (const step of ["start", "p1:follow:team", "p1:follow:issue"]) await opened.play(step);
  return opened;
}

const ALPHABET: readonly (readonly string[])[] = [
  ["start"],
  ["start:controller"],
  ["p1:follow:twin"],
  ["p1:follow:base"],
  ["p1:follow:github"],
  ["p1:unfollow:github"],
  ["p1:follow:team:hold", "call:p1:"],
  ["p1:unfollow:team:hold", "call:p1:"],
  ["p1:unfollow:team:lost", "call:p1:"],
  ["p1:unfollow:team:fail"],
  ["p1:dispatch-removal"],
  ["p1:dispatch-removal:stale"],
  ["p1:dispatch-removal:between-follows"],
  ["p1:mail"],
  ["p1:mail:old"],
  ["p1:visit"],
  ["p1:fork"],
  ["p1:reconnect"],
  ["p1:hold-read", "p1:visit"],
  ["p1:claim", "p1:stop"],
  ["lag:p1:", "p1:unfollow:team"],
  ["start", "kill:p1", "start"],
];

const FOLLOWED_AGAIN_ELSEWHERE: readonly string[] = [
  "start",
  "p1:unfollow:issue",
  "p2:follow:issue",
  "p1:stop",
  "start",
  "kill:p2",
];

describe("the explorer over Pi hosts in simulated processes", () => {
  test("every step that the explorer can take plays on the Pi host, and its schedule is judged", async () => {
    let runs = 0;
    for (const steps of ALPHABET) await playSteps(await opening(++runs), steps);
    expect(runs).toBe(ALPHABET.length);
  });

  test.each([
    ["p1:dispatch-removal:between-follows"],
    ["p1:dispatch-removal:between-follows", "p1:unfollow:issue"],
    ["p1:dispatch-removal:between-follows", "p1:unfollow:base"],
    ["p1:dispatch-removal:between-follows", "p1:stop"],
    ["p1:reconnect", "p1:dispatch-removal:between-follows"],
    ["p1:follow:base", "p1:unfollow:issue"],
    ["p1:follow:base", "p1:unfollow:twin"],
    ["p1:follow:base", "p1:dispatch-removal"],
    ["p1:dispatch-removal", "p1:follow:issue"],
    ["p1:mail", "p1:dispatch-removal", "p1:follow:issue"],
    ["p1:mail", "p1:dispatch-removal:between-follows"],
    ["p1:follow:base", "p1:unfollow:base", "p1:unfollow:issue"],
  ])(
    "a removal beside or between follows is judged by what was asked for last: %s %s %s",
    async (...steps) => {
      expect(
        await playSteps(
          await opening(1),
          steps.filter((step) => step !== undefined)
        )
      ).toEqual([]);
    }
  );

  test.each([
    { wait: [], what: "at once may be ended by it", stays: false },
    { wait: ["advance:3000"], what: "3 s later stays", stays: true },
  ])(
    "a follow made while the message of an older removal still waits: one made $what",
    async ({ wait, stays }) => {
      const run = await opening(1);
      try {
        for (const step of ["p1:reconnect", "p1:dispatch-removal", ...wait, "p1:follow:issue"]) {
          await run.play(step);
        }
        await run.drain();
        const seen = await run.observe(true);
        expect({ stays: names(seen.row?.topics, [ISSUE]), found: judge(seen) }).toEqual({
          stays,
          found: [],
        });
      } finally {
        await run.close();
      }
    }
  );

  test("a topic that is followed a second time stays where a removal stored between the two follows comes after a move and a clock set back twice", async () => {
    const steps = [
      "advance:",
      "p1:follow:issue",
      "p1:visit",
      "lag:p1:-500",
      "lag:p1:-2000",
      "p1:dispatch-removal",
    ];
    expect(await playSteps(await opening(1), steps)).toEqual([]);
  });

  test("a topic that a second process followed stays once the first one comes back to the session, since it reads the transcript again", async () => {
    const steps = ["start", "p2:follow:github", "kill:p2", "p1:visit"];
    expect(await playSteps(await opening(1), steps)).toEqual([]);
  });

  test("a person's removal that no process has taken waits for the next one, also where its process is killed before that", async () => {
    const steps = ["p1:reconnect", "p1:dispatch-removal", "kill:p1"];
    for (const next of [[], ["start"]]) {
      expect(await playSteps(await opening(1), [...steps, ...next])).toEqual([]);
    }
  });

  test("a topic that the call of a killed process puts back after the next process left it is a limit that the guide names", async () => {
    const steps = ["p1:follow:team:hold", "kill:p1", "start", "p2:unfollow:issue"];
    expect(await playSteps(await opening(1), steps)).toEqual([]);
  });

  test("a topic that one process left by its own name, and the other one by its wide form without having read that, is a limit that the guide names", async () => {
    const steps = ["p1:follow:base", "start", "p1:unfollow:base", "p2:unfollow:issue"];
    expect(await playSteps(await opening(1), steps)).toEqual([]);
  });

  test("a topic that is asked for a second time keeps the time of its first follow after a restart", async () => {
    const steps = [
      "start",
      "p1:follow:team",
      "advance:",
      "p1:follow:team",
      "kill:p1",
      "start",
      "p2:mail",
    ];
    expect(await playSteps(openRun(1), steps)).toEqual([]);
  });

  test("a follow's answer without an error that names no topic as followed counts as left out", () => {
    const answered = (answer: Partial<ToolResult>) =>
      outcomeOf("follow", [TEAM], { content: [], details: {}, ...answer }, false);
    expect({
      bare: answered({}),
      error: answered({ isError: true }),
      registration: answered({ details: { added: [], registration_error: "no answer" } }),
      refused: answered({ details: { added: [], refused: [TEAM] } }),
    }).toEqual({ bare: "left-out", error: "failed", registration: "failed", refused: "failed" });
  });

  test("a follow made while an older removal still waits may be ended by the next process, which takes the message", async () => {
    const steps = ["p1:reconnect", "p1:dispatch-removal", "p1:follow:issue", "kill:p1", "start"];
    expect(await playSteps(await opening(1), steps)).toEqual([]);
  });

  test("a topic followed again in a second process stays followed after a third one starts and both have ended", async () => {
    expect(await playSteps(await opening(1), FOLLOWED_AGAIN_ELSEWHERE)).toEqual([]);
  });

  test.each(
    [
      ["p2:unfollow:team:hold", "p2:dispatch-removal"],
      ["p2:unfollow:team:lost", "p2:dispatch-removal"],
      ["p2:unfollow:team:hold", "p2:unfollow:issue"],
    ].flatMap(([open = "", removal = ""]) => [
      { open, removal, end: [] },
      { open, removal, end: ["kill:p1"] },
    ])
  )(
    "a topic that one process leaves while its unsubscribe of another topic is open stays on the row once a second process follows it again: $open $removal $end",
    async ({ open, removal, end }) => {
      const run = await opening(1);
      try {
        for (const step of ["start", open, removal]) await run.play(step);
        const before = (await run.observe(false)).log.length;
        for (const step of ["p1:follow:issue", ...end]) await run.play(step);
        await run.drain();
        const seen = await run.observe(true);
        const ofTopic = seen.log.filter(({ topics }) => names(topics, [ISSUE]));
        const again = seen.log
          .slice(before)
          .find(({ process, op }) => process === "p1" && op === "subscribe")?.appliedAt;
        const takenOff = ofTopic.filter(
          ({ op, appliedAt = 0 }) => op === "unsubscribe" && appliedAt > (again ?? 0)
        );
        expect({
          isFollowedAgain: again !== undefined,
          takenOff,
          stays: names(seen.row?.topics, [ISSUE]),
          found: judge(seen),
        }).toEqual({ isFollowedAgain: true, takenOff: [], stays: true, found: [] });
      } finally {
        await run.close();
      }
    }
  );

  test("a topic followed again after an unfollow keeps the time of the new follow where a second process that has not read of the unfollow saves its position", async () => {
    const steps = [
      "start",
      "p1:follow:team",
      "advance:",
      "p1:mail",
      "start",
      "p1:unfollow:team",
      "p1:follow:team",
    ];
    expect(await playSteps(openRun(1), steps)).toEqual([]);
  });

  test("both heartbeats of a process reach the listener during the drain, after a message was shown", async () => {
    const run = await opening(1);
    try {
      await run.play("p1:mail");
      const { log, mail: shown } = await run.observe(false);
      const ended = await run.drain();
      const beats = (await run.observe(true)).log
        .slice(log.length)
        .filter(({ op }) => op === "subscribe");
      expect({ shown: shown.cards.length, ended, beats: beats.length }).toEqual({
        shown: 1,
        ended: true,
        beats: 2,
      });
    } finally {
      await run.close();
    }
  });

  test.skipIf(process.env.HARNESS_EXPLORE_PRODUCT !== "1")(
    "the Pi host keeps every invariant over the explored schedules",
    async () => {
      useRowGuard(EXPLORE_GUARD_MS);
      let runs = 0;
      const { found } = await explore({ ...EXPLORE, open: () => opening(++runs) });
      expect(found).toEqual({});
    }
  );
});
