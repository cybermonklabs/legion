import { describe, expect, test } from "bun:test";
import { mkdtempSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { DEFAULT_HEARTBEAT_MS } from "@legion/envoy-client/envoy-settings";
import {
  type Exploration,
  type ExploreRun,
  explore,
  type Invariant,
  type ScheduleEntry,
} from "@legion/envoy-client/test/harness-invariants";
import { mockScheduledFileSystem } from "@legion/envoy-client/test/harness-scheduler";
import { createListenerModel, type ListenerModel } from "@legion/envoy-client/test/listener-model";
import { expandSubscriptionTopics, type InterestScope } from "@legion/envoy-client/transport";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { consumerSnapshot, newestReplayState } from "../src/missed-messages";
import { readRefusedRemovals } from "../src/refused-removals";
import { useExtensionHarness, useListenerRetryDelay } from "../test/extension-harness";
import { type PiHost, type ProcessEntry, useSimProcesses } from "../test/process-scope";

mockScheduledFileSystem();

useExtensionHarness();
useListenerRetryDelay(0);

const EXPLORE = { depth: 2, samples: 120, length: 6, seed: 0x15266 } as const;

const EXPLORE_GUARD_MS = 60_000;

const DRAIN_STEPS = 200;

const OUTAGE_STEPS = 50;

const DRAIN_MS = 2 * DEFAULT_HEARTBEAT_MS + 1;

const MOST_LIVE = 2;

const MOST_STARTED = 3;

const TEAM = "notifications.team.explore";

const ISSUE_KEY = "INFRA-12";

const ISSUE = `notifications.dispatch.issue.${ISSUE_KEY}.>`;

const TOPICS = { team: TEAM, issue: ISSUE } as const;

const ROLE = "reviewer";

type Fault = "parallel" | "debt-cleared" | "expansion-twice" | "hand-back-unscoped";

type ActRecord = {
  -readonly [Key in keyof Extract<
    ScheduleEntry,
    { readonly kind: "follow" | "unfollow" }
  >]: Extract<ScheduleEntry, { readonly kind: "follow" | "unfollow" }>[Key];
};

const loadEntry = async (label: string): Promise<ProcessEntry> =>
  (await import(`./envoy.ts?harness-explore-${label}`)) as ProcessEntry;

const SCHEDULER_KINDS = ["call:", "frame:", "write:", "timer:", "advance:", "kill:"];

function isChoice(id: string): boolean {
  return SCHEDULER_KINDS.some((kind) => id.startsWith(kind));
}

function detailsOf(result: unknown): Record<string, unknown> {
  if (typeof result !== "object" || result === null || !("details" in result)) return {};
  const { details } = result;
  return typeof details === "object" && details !== null ? { ...details } : {};
}

function names(list: unknown, topics: readonly string[]): boolean {
  return Array.isArray(list) && topics.some((topic) => list.includes(topic));
}

function outcomeOf(kind: "follow" | "unfollow", topics: readonly string[], result: unknown) {
  const details = detailsOf(result);
  if (kind === "follow") {
    return names(details.added, topics) || names(details.already, topics) ? "followed" : "failed";
  }
  if (names(details.refused, topics)) return "refused";
  if (!names(details.removed, topics)) return "failed";
  return details.registrationError === undefined ? "removed" : "owed";
}

function debtClearingEntries(): unknown[] {
  const entries: unknown[] = [];
  let owed = new Set<string>();
  const lost = new Set<string>();
  const push = (...items: unknown[]): number => {
    for (const item of items) {
      const state =
        typeof item === "object" &&
        item !== null &&
        "customType" in item &&
        item.customType === "envoy-replay-state" &&
        "data" in item &&
        typeof item.data === "object" &&
        item.data !== null
          ? item.data
          : undefined;
      if (state === undefined) {
        Array.prototype.push.call(entries, item);
        continue;
      }
      const unfollowed: string[] =
        "unfollowed" in state && Array.isArray(state.unfollowed) ? state.unfollowed : [];
      if ([...owed].some((topic) => !unfollowed.includes(topic))) {
        for (const topic of owed) lost.add(topic);
      }
      const kept = unfollowed.filter((topic) => !lost.has(topic));
      owed = new Set(kept);
      Array.prototype.push.call(entries, { ...item, data: { ...state, unfollowed: kept } });
    }
    return entries.length;
  };
  Object.defineProperty(entries, "push", { value: push });
  return entries;
}

function expandingTwice(inner: ListenerModel, scopes: Map<string, InterestScope>): ListenerModel {
  return {
    ...inner,
    fetchFor: (process) => {
      const sent = inner.fetchFor(process);
      const removed = new Map<string, Set<string>>();
      return Object.assign(
        async (...request: Parameters<typeof fetch>): Promise<Response> => {
          const [input, init] = request;
          const answer = await sent(input, init);
          const url = new URL(input instanceof Request ? input.url : String(input));
          const body = typeof init?.body === "string" ? JSON.parse(init.body) : undefined;
          if (answer.status !== 200 || body === undefined) return answer;
          const session: string = body.session_id;
          const topics: readonly string[] = body.topics ?? [];
          const expanded = removed.get(session) ?? new Set<string>();
          removed.set(session, expanded);
          if (url.pathname.endsWith("/unsubscribe"))
            for (const topic of topics) expanded.add(topic);
          const again = topics.filter((topic) => expanded.has(topic));
          const scope = scopes.get(process);
          if (!url.pathname.endsWith("/subscribe") || again.length === 0 || scope === undefined) {
            return answer;
          }
          scope.lastSubscribe.delete(session);
          scope.issued = Math.max(scope.now() * 1000, scope.issued + 1);
          await sent(new URL("/v1/interests/unsubscribe", url).toString(), {
            method: "POST",
            headers: init?.headers ?? {},
            body: JSON.stringify({
              session_id: session,
              topics: again,
              interest_order: scope.issued,
            }),
          });
          return answer;
        },
        { preconnect: fetch.preconnect }
      );
    },
  };
}

function handingBackUnscoped(
  inner: ListenerModel,
  scopes: Map<string, InterestScope>,
  stopping: Set<string>
): ListenerModel {
  return {
    ...inner,
    fetchFor: (process) => {
      const sent = inner.fetchFor(process);
      return Object.assign(
        async (...request: Parameters<typeof fetch>): Promise<Response> => {
          const [input, init] = request;
          const url = new URL(input instanceof Request ? input.url : String(input));
          const body = typeof init?.body === "string" ? JSON.parse(init.body) : undefined;
          const scope = scopes.get(process);
          const handBack =
            stopping.has(process) &&
            url.pathname.endsWith("/unsubscribe") &&
            Array.isArray(body?.topics) &&
            body.topics.some((topic: unknown) => String(topic).startsWith("notifications.role."));
          if (!handBack || scope === undefined) return await sent(input, init);
          return await sent(input, {
            ...init,
            body: JSON.stringify({ ...body, interest_order: scope.now() * 1000 }),
          });
        },
        { preconnect: fetch.preconnect }
      );
    },
  };
}

function openRun(entry: ProcessEntry, fault: Fault | undefined, run: number): ExploreRun {
  const sessionID = `ses_explore_${run}`;
  const model = createListenerModel();
  const scopes = new Map<string, InterestScope>();
  const stopping = new Set<string>();
  const listener =
    fault === "expansion-twice"
      ? expandingTwice(model, scopes)
      : fault === "hand-back-unscoped"
        ? handingBackUnscoped(model, scopes, stopping)
        : model;
  const processes = useSimProcesses(listener, entry, { seed: EXPLORE.seed });
  const { scheduler } = processes;
  const entries = fault === "debt-cleared" ? debtClearingEntries() : [];
  const schedule: ScheduleEntry[] = [];
  const hosts = new Map<string, PiHost>();
  const pending = new Map<string, Set<Promise<unknown>>>();
  const armed = new Set<string>();
  const failing = new Set<string>();
  let started = 0;
  let steps = 0;
  scheduler.hold(
    ({ process, op }) =>
      (op === "subscribe" || op === "unsubscribe") &&
      (armed.delete(process) || failing.has(process)),
    "before-apply"
  );

  const live = () =>
    [...hosts.values()].filter((host) => host.process.alive() && !stopping.has(host.process.name));

  const startProcess = async (): Promise<void> => {
    started += 1;
    const name = `p${started}`;
    const process = processes.start(name, { offset: started * 1_000 });
    scopes.set(name, process.scope);
    if (fault === "parallel") process.scope.queues.get = () => undefined;
    const host = await processes.boot(process, { sessionID, entries });
    hosts.set(name, host);
    schedule.push({
      kind: "start",
      process: name,
      visit: sessionID,
      row: sessionID,
      calls: model.log().length,
    });
    steps += 1;
    await scheduler.inject(`${name}:session_start#${steps}`, () => {
      const starting = host.handle("session_start");
      track(name, starting);
      return starting;
    });
  };

  const track = (name: string, work: Promise<unknown>): void => {
    const own = pending.get(name) ?? new Set<Promise<unknown>>();
    pending.set(name, own);
    const settled: Promise<unknown> = work.then(
      () => own.delete(settled),
      () => own.delete(settled)
    );
    own.add(settled);
  };

  const act = async (
    host: PiHost,
    kind: "follow" | "unfollow",
    topic: string,
    mode: "plain" | "hold" | "fail"
  ): Promise<void> => {
    const name = host.process.name;
    const topics = expandSubscriptionTopics([topic]);
    const record: ActRecord = {
      kind,
      process: name,
      visit: sessionID,
      row: sessionID,
      topics,
      at: host.process.now(),
      calls: model.log().length,
      outcome: "pending",
    };
    schedule.push(record);
    if (mode !== "plain") armed.add(name);
    steps += 1;
    await scheduler.inject(`${name}:${kind}:${topic}#${steps}`, () => {
      const acting = host
        .tool(kind === "follow" ? "envoy_subscribe" : "envoy_unsubscribe", { topics: [topic] })
        .then(
          (result) => {
            record.outcome = outcomeOf(kind, topics, result);
          },
          () => {
            record.outcome = "failed";
          }
        );
      track(name, acting);
      return acting;
    });
    armed.delete(name);
    if (mode !== "fail") return;
    failing.add(name);
    try {
      for (let step = 0; step < OUTAGE_STEPS && record.outcome === "pending"; step += 1) {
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

  const dispatchRemoval = async (host: PiHost): Promise<void> => {
    const name = host.process.name;
    schedule.push({
      kind: "removal",
      cause: "dispatch",
      process: name,
      visit: sessionID,
      row: sessionID,
      topics: expandSubscriptionTopics([ISSUE]),
      at: host.process.now(),
      calls: model.log().length,
    });
    steps += 1;
    await scheduler.inject(`${name}:dispatch-removal#${steps}`, () =>
      host.dispatchRemoval(ISSUE_KEY, ISSUE)
    );
    const frame = scheduler.choices().find(({ id }) => id.startsWith(`frame:${name}:`));
    if (frame !== undefined) await scheduler.take(frame.id);
  };

  const claim = async (host: PiHost): Promise<void> => {
    const name = host.process.name;
    steps += 1;
    await scheduler.inject(`${name}:claim#${steps}`, () => {
      const claiming = host.tool("envoy_role_set", { role: ROLE });
      track(name, claiming);
      return claiming;
    });
  };

  const stop = async (host: PiHost): Promise<void> => {
    const name = host.process.name;
    schedule.push({ kind: "stop", process: name, calls: model.log().length });
    stopping.add(name);
    steps += 1;
    await scheduler.inject(`${name}:stop#${steps}`, () => host.shutdown());
  };

  const acts = (host: PiHost): string[] => {
    const name = host.process.name;
    return [
      ...Object.keys(TOPICS).flatMap((topic) => [
        `${name}:follow:${topic}`,
        `${name}:follow:${topic}:hold`,
        `${name}:unfollow:${topic}`,
        `${name}:unfollow:${topic}:fail`,
      ]),
      `${name}:dispatch-removal`,
      `${name}:claim`,
      `${name}:stop`,
    ];
  };

  const busy = (): boolean =>
    scheduler
      .choices()
      .some(({ kind }) => kind === "call" || kind === "frame" || kind === "write") ||
    live().some((host) => (pending.get(host.process.name)?.size ?? 0) > 0);

  const opened: ExploreRun = {
    options: () => [
      ...live().flatMap(acts),
      ...(live().length < MOST_LIVE && started < MOST_STARTED ? ["start"] : []),
      ...scheduler
        .choices()
        .filter(({ kind }) => kind !== "event")
        .map(({ id }) => id),
    ],
    play: async (id) => {
      if (id === "start") return await startProcess();
      if (isChoice(id)) {
        if (id.startsWith("kill:")) {
          schedule.push({
            kind: "crash",
            process: id.slice("kill:".length),
            calls: model.log().length,
          });
        }
        await scheduler.take(id);
        return;
      }
      const [name, verb, topic, mode] = id.split(":");
      const host = hosts.get(name ?? "");
      if (host === undefined) throw new Error(`${id} names no process of this run`);
      if (verb === "dispatch-removal") return await dispatchRemoval(host);
      if (verb === "claim") return await claim(host);
      if (verb === "stop") return await stop(host);
      await act(
        host,
        verb === "follow" ? "follow" : "unfollow",
        TOPICS[topic as keyof typeof TOPICS],
        mode === "hold" || mode === "fail" ? mode : "plain"
      );
    },
    observe: async (drained) => {
      const quiet = !busy();
      const views = [];
      if (quiet) {
        for (const host of live()) {
          views.push({
            process: host.process.name,
            visit: sessionID,
            followed: await scheduler.settled(`${host.process.name}'s topics`, host.followed()),
          });
        }
      }
      return {
        schedule: schedule.map((each) => ({ ...each })),
        log: model.log(),
        rows: { [sessionID]: model.row(sessionID) },
        hosts: views,
        durable: {
          [sessionID]: {
            state: newestReplayState(entries),
            consumer: consumerSnapshot(entries, sessionID),
            refusedRecords: readRefusedRemovals(process.env, sessionID),
          },
        },
        mail: { frames: [], cards: [] },
        quiet,
        drained: drained && quiet,
      };
    },
    drain: async () => {
      let advanced = 0;
      for (let step = 0; step < DRAIN_STEPS; step += 1) {
        const choices = scheduler.choices();
        const next =
          choices.filter(({ kind, id }) => kind === "call" && id.endsWith(":release")).at(-1) ??
          choices.find(({ kind }) => kind === "frame" || kind === "write" || kind === "timer");
        if (next !== undefined) {
          await scheduler.take(next.id);
          continue;
        }
        const advance = choices.find(({ kind }) => kind === "advance");
        if (advance === undefined || advanced >= DRAIN_MS) return;
        advanced += Number(advance.id.slice("advance:".length));
        await scheduler.take(advance.id);
      }
    },
    close: async () => {
      scheduler.uninstall();
    },
  };
  return opened;
}

async function opening(
  entry: ProcessEntry,
  fault: Fault | undefined,
  run: number
): Promise<ExploreRun> {
  const opened = openRun(entry, fault, run);
  await opened.play("start");
  await opened.play("p1:follow:team");
  await opened.play("p1:follow:issue");
  return opened;
}

function foundBy(exploration: Exploration): Partial<Record<Invariant, string[]>> {
  return Object.fromEntries(
    Object.entries(exploration.found).map(([invariant, found]) => [
      invariant,
      (found?.shortest ?? []).map(
        ({ sequence, read, drained }) =>
          `${sequence.join(" ")}${drained ? " (drain)" : ""}: ${read}`
      ),
    ])
  );
}

describe("the explorer over Pi hosts in simulated processes", () => {
  const planted: [Fault, Invariant][] = [
    ["parallel", "refusal-has-cause"],
    ["debt-cleared", "settles-what-was-sent"],
    ["expansion-twice", "followed-survives"],
    ["hand-back-unscoped", "refusal-has-cause"],
  ];

  test.each(planted)(
    "a planted %s fault is caught as %s by the explorer's exhaustive walk",
    async (fault, invariant) => {
      useRowGuard(EXPLORE_GUARD_MS);
      const entry = await loadEntry(fault);
      let runs = 0;
      const exploration = await explore({
        ...EXPLORE,
        stopAt: (finding) => finding.invariant === invariant,
        open: () => opening(entry, fault, ++runs),
      });
      const caught = (exploration.found[invariant]?.shortest ?? []).some(
        ({ sequence }) => sequence.length <= EXPLORE.depth
      );
      expect({ caught, found: caught ? {} : foundBy(exploration) }).toEqual({
        caught: true,
        found: {},
      });
    },
    EXPLORE_GUARD_MS
  );

  test.skipIf(process.env.HARNESS_EXPLORE_PRODUCT !== "1")(
    "the product at this head keeps every invariant over the explored schedules",
    async () => {
      useRowGuard(EXPLORE_GUARD_MS);
      const entry = await loadEntry("product");
      const trace = join(mkdtempSync(join(tmpdir(), "harness-explore-pi-")), "violations.jsonl");
      let runs = 0;
      const exploration = await explore({
        ...EXPLORE,
        trace,
        open: () => opening(entry, undefined, ++runs),
      });
      console.error(
        `explored ${exploration.played} Pi schedules, ${exploration.undone} cross-process undos; violations kept in ${trace}`
      );
      expect(foundBy(exploration)).toEqual({});
    },
    EXPLORE_GUARD_MS
  );
});
