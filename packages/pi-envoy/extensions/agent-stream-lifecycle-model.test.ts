import { afterAll, beforeAll, describe, expect, spyOn, test } from "bun:test";
import {
  AGENT_STREAM_TOOL_LIMITS,
  type AgentStreamFrame,
  type AgentStreamStartedChild,
  type AgentStreamSubagent,
  agentStreamSubagentEnded,
} from "@legion/contracts";
import { resetEnvoyPluginInterfaceForTests } from "@legion/pi-shared/interface";
import { testAgentRoster } from "@legion/pi-shared/test/host-registry";
import { resetEnvoySessionsForTests } from "../src/envoy-session";
import * as ompSessionFile from "../src/omp-session-file";
import { settle, useExtensionHarness } from "../test/extension-harness";
import { advanceRowGeneration, natsState, resetNatsStandIn } from "../test/listener-stand-in";
import {
  type Binding,
  childPage,
  clockAt,
  controlsOf,
  Disk,
  dispose,
  listedJob,
  OmpProcess,
  published,
  replay,
  SESSION_EXIT,
  waitFor,
} from "../test/omp-lifecycle-host";
import { RowSessionStorage } from "../test/session-storage";

useExtensionHarness();

const LIMIT = 3;
const limits = AGENT_STREAM_TOOL_LIMITS as { subagents: number };
const BOUND = limits.subagents;
beforeAll(() => {
  limits.subagents = LIMIT;
});
afterAll(() => {
  limits.subagents = BOUND;
});

const ROOT = "/omp-lifecycle-model";

type Stop = "stop" | "error" | "aborted";
type Judgment = "completed" | "failed" | "aborted";
type Ended = "completed" | "failed" | "incomplete";
type Storage = "files" | "rows";
type SessionKey = "a" | "b" | "c";

type Step =
  | { readonly k: "spawn"; readonly names: readonly string[]; readonly foreground: boolean }
  | { readonly k: "gspawn"; readonly parent: string; readonly name: string }
  | { readonly k: "launch"; readonly agent: string }
  | { readonly k: "bind"; readonly agent: string }
  | { readonly k: "begin"; readonly agent: string }
  | { readonly k: "work"; readonly agent: string }
  | { readonly k: "bash"; readonly owner: string }
  | { readonly k: "settle"; readonly job: string }
  | { readonly k: "end"; readonly agent: string; readonly stop: Stop; readonly pause: boolean }
  | { readonly k: "yield"; readonly agent: string }
  | { readonly k: "frame"; readonly agent: string; readonly status: Judgment }
  | { readonly k: "deliver"; readonly agent: string }
  | { readonly k: "wake"; readonly agent: string }
  | { readonly k: "park"; readonly agent: string }
  | { readonly k: "revive"; readonly agent: string }
  | { readonly k: "switch"; readonly update: boolean }
  | { readonly k: "fork" }
  | { readonly k: "heal" }
  | { readonly k: "abort" }
  | { readonly k: "reload" }
  | { readonly k: "restart"; readonly clean: boolean; readonly late?: true }
  | { readonly k: "exited" }
  | { readonly k: "foreign" }
  | { readonly k: "reply"; readonly retry: "held" | "recovered" | "superseded" };

type Event = Step & { readonly skew: number; readonly idle: boolean; readonly long?: true };

interface ModelRun {
  readonly start: number;
  readonly first: boolean;
  hooked: boolean;
  paused: boolean;
  yielded?: { readonly at: number; readonly held: boolean };
  delivered?: number;
  cancelled: boolean;
  end?: number;
  recorded?: boolean;
  cut?: boolean;
  stop?: Stop;
  judged?: Judgment;
}

type OwnCall = { readonly call: string } & (
  | { readonly kind: "read" }
  | { readonly kind: "yield" }
  | { readonly kind: "bash"; readonly job: string; readonly process: number }
  | { readonly kind: "task"; readonly agent: string }
);

interface ModelAgent {
  readonly key: string;
  readonly name: string;
  session: SessionKey;
  readonly depth: 1 | 2;
  readonly parent?: string;
  readonly call: string;
  readonly process: number;
  file: string;
  readonly runs: ModelRun[];
  readonly calls: OwnCall[];
  launched: boolean;
  bound: boolean;
  parked: boolean;
  job: "running" | "settled" | "delivered" | "cancelled";
  jobAt: number;
  readonly foreground: boolean;
  cancelledAt?: number;
  cancelRecorded?: boolean;
  framed?: boolean;
  gone?: number;
  goneFixed?: boolean;
  exitAt?: number;
  copied?: boolean;
  strayed?: boolean;
}

interface ModelJob {
  readonly id: string;
  readonly process: number;
  session: SessionKey;
  readonly owner: string;
  readonly call: string;
  end?: number;
  state?: "completed" | "incomplete";
  recorded?: boolean;
}

interface Turns {
  at?: number;
  reported: readonly string[];
  ended: boolean;
}

class Model {
  process = 1;
  session: SessionKey = "a";
  storage: Storage | undefined;
  pair: readonly [SessionKey, SessionKey] = ["a", "b"];
  readonly agents = new Map<string, ModelAgent>();
  readonly jobs: ModelJob[] = [];
  numbered = 0;
  calls = 0;
  readonly visited = new Set<SessionKey>(["a"]);
  heals = 0;
  turn = false;
  readonly newest = new Map<string, number>();
  foreigners = 0;
  readonly untaken = new Map<SessionKey, ((at: number | undefined) => void)[]>();
  lateExit:
    | {
        readonly session: SessionKey;
        readonly process: number;
        readonly at: number;
        readonly holds: ((at: number) => void)[];
      }
    | undefined;
  readonly replies: {
    session: SessionKey;
    readonly at: number;
    readonly retry: Extract<Step, { readonly k: "reply" }>["retry"];
  }[] = [];
  readonly turns = new Map<SessionKey, Turns>();

  turnsOf(session: SessionKey): Turns {
    let turns = this.turns.get(session);
    if (turns === undefined) {
      turns = { ended: true, reported: [] };
      this.turns.set(session, turns);
    }
    return turns;
  }

  other(): SessionKey {
    return this.pair[0] === this.session ? this.pair[1] : this.pair[0];
  }

  forked(): void {
    const from = this.session;
    const to: SessionKey = "c";
    this.pair = this.pair[0] === from ? [to, this.pair[1]] : [this.pair[0], to];
    this.copied(true);
    for (const agent of this.agents.values()) if (agent.session === from) agent.session = to;
    for (const job of this.jobs) if (job.session === from) job.session = to;
    for (const reply of this.replies) if (reply.session === from) reply.session = to;
    this.turns.set(to, { ...this.turnsOf(from) });
    for (const [key, at] of [...this.newest]) {
      if (key.endsWith(`:${from}`)) this.newest.set(`${key.slice(0, -from.length)}${to}`, at);
    }
    this.session = to;
    this.visited.add(to);
    this.lateExit = undefined;
  }

  copied(strays: boolean): void {
    for (const agent of this.here()) {
      if (!agent.launched || agent.process !== this.process) continue;
      agent.copied = true;
      agent.strayed ||= strays;
    }
  }

  ownWrote(agent: ModelAgent, at: number): boolean {
    if (agent.strayed === true) return false;
    this.wrote(at, agent.session);
    return true;
  }

  prompted(session: SessionKey, at: number, reported: readonly string[] = []): void {
    const turns = this.turnsOf(session);
    if (turns.ended) {
      turns.at = at;
      turns.reported = reported;
    }
    turns.ended = false;
  }

  called(session: SessionKey): void {
    this.turnsOf(session).ended = false;
  }

  replied(session: SessionKey): void {
    this.turnsOf(session).ended = true;
  }

  wrote(at: number, session = this.session, process = this.process): void {
    const key = `${process}:${session}`;
    this.newest.set(key, Math.max(this.newest.get(key) ?? 0, at));
  }

  newestOf(session: SessionKey, except?: number): number | undefined {
    const times = [...this.newest].flatMap(([key, time]) =>
      key.endsWith(`:${session}`) && key !== `${except}:${session}` ? [time] : []
    );
    return times.length === 0 ? undefined : Math.max(...times);
  }

  takeUp(session: SessionKey): void {
    for (const date of this.untaken.get(session) ?? []) date(this.newestOf(session));
    this.untaken.delete(session);
    const others = this.newestOf(session, this.process);
    for (const job of this.jobs) {
      if (job.process >= 0 || job.session !== session || job.end !== undefined) continue;
      job.end = others;
      job.state = "incomplete";
      job.recorded = false;
    }
  }

  agent(key: string): ModelAgent {
    const found = this.agents.get(key);
    if (found === undefined) throw new Error(`no agent ${key}`);
    return found;
  }

  here(): ModelAgent[] {
    return [...this.agents.values()].filter((agent) => agent.session === this.session);
  }

  below(agent: ModelAgent): ModelAgent[] {
    return [...this.agents.values()].filter((each) => each.parent === agent.key);
  }

  live(agent: ModelAgent): ModelRun | undefined {
    const run = agent.runs.at(-1);
    return run?.end === undefined && agent.gone === undefined && agent.process === this.process
      ? run
      : undefined;
  }

  busy(agent: ModelAgent): boolean {
    const job = this.jobs.some((each) => each.owner === agent.key && each.end === undefined);
    const below = this.below(agent).some(
      (each) => each.job === "running" || each.job === "settled"
    );
    return job || below;
  }
}

function shownEnd(run: ModelRun): Ended {
  const aborted = run.stop === "aborted" || (run.stop === undefined && run.cancelled);
  const stopped = run.stop === "error" ? "failed" : aborted ? "aborted" : "completed";
  const by = run.judged ?? stopped;
  return by === "aborted" ? "incomplete" : by;
}

const JUDGMENTS: Readonly<Record<Stop, readonly Judgment[]>> = {
  aborted: ["aborted"],
  error: ["failed", "aborted"],
  stop: ["completed", "failed", "aborted"],
};

function random(seed: number): () => number {
  let state = seed >>> 0;
  return () => {
    state = (state + 0x6d2b79f5) >>> 0;
    let mixed = state;
    mixed = Math.imul(mixed ^ (mixed >>> 15), mixed | 1);
    mixed ^= mixed + Math.imul(mixed ^ (mixed >>> 7), mixed | 61);
    return ((mixed ^ (mixed >>> 14)) >>> 0) / 4_294_967_296;
  };
}

function choices(model: Model): [Step, number][] {
  const out: [Step, number][] = [];
  const used = new Set(model.here().map((agent) => agent.name));
  const free = ["A", "B", "C"].filter((name) => !used.has(name));
  for (const name of free) {
    out.push([{ foreground: false, k: "spawn", names: [name] }, 3 / free.length]);
    out.push([{ foreground: true, k: "spawn", names: [name] }, 2 / free.length]);
  }
  const pairs = free.flatMap((first, index) =>
    free.slice(index + 1).map((second) => [first, second])
  );
  for (const names of pairs) out.push([{ foreground: false, k: "spawn", names }, 1 / pairs.length]);
  for (const agent of model.agents.values()) {
    if (agent.process !== model.process || agent.gone !== undefined) continue;
    const run = agent.runs.at(-1);
    const open = model.live(agent);
    const cut = run?.cancelled === true && run.stop === undefined ? run : undefined;
    const turn = open ?? cut;
    const spawner = agent.parent === undefined ? undefined : model.agent(agent.parent);
    if (!agent.launched && agent.job === "running" && spawner?.copied !== true) {
      out.push([{ agent: agent.key, k: "launch" }, 5]);
    }
    if (agent.launched && !agent.bound && !agent.parked && open !== undefined && !open.cancelled) {
      out.push([{ agent: agent.key, k: "bind" }, 6]);
    }
    if (open !== undefined && agent.bound && !open.hooked && !open.cancelled) {
      out.push([{ agent: agent.key, k: "begin" }, 6]);
    }
    if (turn?.hooked && !turn.paused) {
      if (!turn.cancelled) {
        out.push([{ agent: agent.key, k: "work" }, 1]);
        if (model.jobs.filter((job) => job.owner === agent.key).length < 2) {
          out.push([{ k: "bash", owner: agent.key }, 1]);
        }
        if (agent.depth === 1 && agent.copied !== true) {
          for (const name of ["G", "H"]) {
            const weight = agent.foreground ? 6 : 2;
            if (!used.has(name)) out.push([{ k: "gspawn", name, parent: agent.key }, weight]);
          }
        }
      }
      const busy = !turn.cancelled && model.busy(agent);
      const stops: readonly Stop[] =
        turn.cancelled || busy ? ["aborted"] : ["stop", "error", "aborted"];
      for (const stop of stops) out.push([{ agent: agent.key, k: "end", pause: false, stop }, 2]);
      if (busy) {
        const weight = agent.foreground ? 8 : 2;
        for (const stop of ["stop", "error"] as const) {
          out.push([{ agent: agent.key, k: "end", pause: true, stop }, weight]);
        }
        out.push([{ agent: agent.key, k: "yield" }, 1]);
      }
    }
    const unjudged = run !== undefined && run.judged === undefined;
    const stopped = run?.cancelled === true && (!run.hooked || run.paused);
    const reaped = model.below(agent).every((each) => each.job !== "cancelled" || !unframed(each));
    const worker = workerRun(agent) !== undefined;
    if (unjudged && (run.stop !== undefined || stopped || worker) && reaped) {
      const statuses: readonly Judgment[] =
        run.stop !== undefined
          ? JUDGMENTS[run.stop]
          : stopped
            ? ["aborted"]
            : ["completed", "failed"];
      for (const status of statuses) out.push([{ agent: agent.key, k: "frame", status }, 3]);
    }
    if (run === undefined && agent.job === "cancelled" && !agent.framed) {
      out.push([{ agent: agent.key, k: "frame", status: "aborted" }, 2]);
    }
    if (agent.job === "settled" && run?.judged !== "aborted" && !inTurn(agent)) {
      const takes =
        spawner === undefined
          ? agent.session === model.session
          : model.live(spawner)?.hooked === true;
      if (takes) out.push([{ agent: agent.key, k: "deliver" }, 2]);
    }
    const idle = run?.judged !== undefined && agent.depth === 1;
    const wakes = agent.session === model.session && agent.copied !== true;
    if (idle && agent.bound && !agent.parked) {
      if (wakes) out.push([{ agent: agent.key, k: "wake" }, 1]);
      const settled = model
        .below(agent)
        .every((each) =>
          each.runs.length === 0 ? each.job === "cancelled" : each.runs.at(-1)?.judged !== undefined
        );
      if (!model.busy(agent) && settled) {
        out.push([{ agent: agent.key, k: "park" }, agent.foreground ? 6 : 1]);
      }
    }
    if (idle && agent.parked && wakes) {
      out.push([{ agent: agent.key, k: "revive" }, 1]);
    }
  }
  const ownJobs = model.jobs.filter((job) => job.owner === "Main" && job.session === model.session);
  if (ownJobs.length < 2) out.push([{ k: "bash", owner: "Main" }, 1]);
  for (const job of model.jobs) {
    if (job.end !== undefined || job.process !== model.process) continue;
    const owner = job.owner === "Main" ? undefined : model.agent(job.owner);
    const takes = owner === undefined ? job.session === model.session : model.live(owner)?.hooked;
    if (takes) out.push([{ job: job.id, k: "settle" }, 2]);
  }
  if (model.turn) out.push([{ k: "abort" }, 1]);
  else {
    for (const retry of ["held", "recovered", "superseded"] as const) {
      out.push([{ k: "reply", retry }, 1 / 3]);
    }
  }
  const progressing = model.here().filter((agent) => agent.job === "running" && agent.depth === 1);
  const waiting = progressing.some((agent) => inTurn(agent) && agent.runs.at(-1)?.paused);
  out.push([{ k: "switch", update: false }, 3]);
  if (progressing.length > 0) out.push([{ k: "switch", update: true }, waiting ? 10 : 1]);
  out.push(
    [{ k: "reload" }, 2],
    [{ clean: false, k: "restart" }, 1],
    [{ clean: true, k: "restart" }, 1],
    [{ clean: true, k: "restart", late: true }, 1]
  );
  if (model.lateExit !== undefined) out.push([{ k: "exited" }, 3]);
  if (model.foreigners < 2) out.push([{ k: "foreign" }, 1]);
  if (!model.visited.has("c") && !model.turn) out.push([{ k: "fork" }, 1]);
  if (model.heals < 2) out.push([{ k: "heal" }, 1]);
  return out;
}

function pick<T>(next: () => number, weighted: readonly [T, number][]): T {
  const total = weighted.reduce((sum, [, weight]) => sum + weight, 0);
  let at = next() * total;
  for (const [item, weight] of weighted) {
    at -= weight;
    if (at < 0) return item;
  }
  const last = weighted.at(-1);
  if (last === undefined) throw new Error("no step to pick");
  return last[0];
}

const SKEWS = [0, 0, 0, 250] as const;

const FOREIGN_WRITES = 500;

const FAILED_REPLY = "429 Too Many Requests";
const RETRY_NOTE = "rate-limited; switched model; retried";

function generate(seed: number, length: number): Event[] {
  const next = random(seed);
  const model = new Model();
  const events: Event[] = [];
  for (let index = 0; index < length; index += 1) {
    const step = pick(next, choices(model));
    const skew = SKEWS[Math.floor(next() * SKEWS.length)] ?? 0;
    const idle = next() < (step.k === "switch" ? 0.4 : 0.1);
    const long = idle && step.k === "switch" && next() < 0.3;
    const event: Event = { ...step, idle, skew, ...(long && { long: true as const }) };
    events.push(event);
    advance(model, event, 0);
  }
  return events;
}

type Cut = { readonly recorded: boolean };

function cancel(model: Model, agent: ModelAgent, at: number, cut?: Cut): void {
  if (agent.job === "settled") agent.job = "cancelled";
  if (agent.job !== "running") return;
  agent.job = "cancelled";
  const run = agent.runs.at(-1);
  if (run === undefined) {
    agent.cancelledAt = at;
    agent.cancelRecorded = cut?.recorded === true;
    return;
  }
  if (run.end === undefined) {
    run.cancelled = true;
    if (cut !== undefined) {
      run.end = at;
      run.recorded = cut.recorded;
      run.cut = true;
    }
  }
  if (run.first && run.stop === undefined && (cut !== undefined || run.paused)) {
    reap(model, agent, at, cut?.recorded === true);
  }
}

function reap(model: Model, agent: ModelAgent, at: number, recorded: boolean): void {
  for (const below of model.below(agent)) {
    const run = below.runs.at(-1);
    if (run === undefined && below.cancelledAt !== undefined && below.cancelRecorded !== true) {
      below.cancelledAt = at;
      below.cancelRecorded = recorded;
    } else if (run?.recorded === false && (run.cut === true || run.end === at)) {
      run.end = at;
      run.recorded = recorded;
    } else {
      cancel(model, below, at, { recorded });
    }
  }
  for (const job of model.jobs) {
    if (job.owner !== agent.key) continue;
    if (job.end !== undefined && (job.recorded !== false || job.state !== "incomplete")) continue;
    job.end = at;
    job.state = "incomplete";
    job.recorded = recorded;
  }
}

function unframed(agent: ModelAgent): boolean {
  const run = agent.runs.at(-1);
  return run === undefined ? !agent.framed : run.judged === undefined;
}

function workerRun(agent: ModelAgent): ModelRun | undefined {
  const run = agent.runs.at(-1);
  return run !== undefined && !agent.bound && !run.hooked && !run.cancelled ? run : undefined;
}

function inTurn(agent: ModelAgent): boolean {
  return agent.foreground && agent.runs.at(-1)?.first !== false;
}

function* foregroundAborts(model: Model, at: number): Generator<Step> {
  for (const agent of model.here()) {
    if (!inTurn(agent) || agent.process !== model.process || agent.gone !== undefined) continue;
    if (agent.job !== "running") continue;
    cancel(model, agent, at);
    yield* aborts(model, agent);
  }
  model.turn = false;
}

function* aborts(model: Model, agent: ModelAgent): Generator<Step> {
  const run = agent.runs.at(-1);
  if (run !== undefined && run.stop === undefined && run.hooked && !run.paused) {
    yield { agent: agent.key, k: "end", pause: false, stop: "aborted" };
  }
  for (const below of model.below(agent)) {
    if (below.job === "cancelled" && unframed(below)) yield* aborts(model, below);
  }
  if (unframed(agent)) yield { agent: agent.key, k: "frame", status: "aborted" };
}

function advance(model: Model, event: Event, at: number): void {
  const step: Step = event;
  const heard = at + event.skew;
  switch (step.k) {
    case "spawn":
    case "gspawn": {
      const parent = step.k === "gspawn" ? model.agent(step.parent) : undefined;
      const foreground = step.k === "spawn" && step.foreground;
      if (foreground) model.turn = true;
      const call = `t${++model.calls}`;
      for (const name of step.k === "spawn" ? step.names : [step.name]) {
        const key = `${name}@${model.session}`;
        model.agents.set(key, {
          bound: false,
          call,
          calls: [],
          depth: parent === undefined ? 1 : 2,
          file: "",
          foreground,
          job: "running",
          jobAt: at,
          key,
          launched: false,
          name,
          parked: false,
          process: model.process,
          runs: [],
          session: model.session,
          ...(parent !== undefined && { parent: parent.key }),
        });
        parent?.calls.push({ agent: key, call, kind: "task" });
      }
      model.wrote(at);
      if (parent === undefined) model.called(model.session);
      return;
    }
    case "launch": {
      const agent = model.agent(step.agent);
      agent.launched = true;
      agent.runs.push({
        cancelled: false,
        first: true,
        hooked: false,
        paused: false,
        start: at,
      });
      model.ownWrote(agent, at);
      return;
    }
    case "bind":
      model.agent(step.agent).bound = true;
      return;
    case "begin":
    case "work": {
      const agent = model.agent(step.agent);
      const run = agent.runs.at(-1);
      if (run !== undefined) run.hooked = true;
      if (step.k === "work") agent.calls.push({ call: `w${++model.calls}`, kind: "read" });
      model.ownWrote(agent, at);
      return;
    }
    case "bash": {
      const owner = step.owner === "Main" ? undefined : model.agent(step.owner);
      const session = owner?.session ?? model.session;
      const job = {
        call: `t${++model.calls}`,
        id: `bg_${++model.numbered}`,
        owner: step.owner,
        process: model.process,
        session,
      };
      model.jobs.push(job);
      owner?.calls.push({ call: job.call, job: job.id, kind: "bash", process: job.process });
      if (owner !== undefined) {
        model.ownWrote(owner, at);
        return;
      }
      model.wrote(at, session);
      model.called(session);
      return;
    }
    case "settle": {
      const job = model.jobs.find((each) => each.id === step.job && each.process === model.process);
      if (job === undefined) return;
      job.end = at;
      job.state = "completed";
      job.recorded = true;
      if (job.owner === "Main") {
        model.wrote(at, job.session);
        model.prompted(job.session, at);
        return;
      }
      const owner = model.agent(job.owner);
      model.ownWrote(owner, at);
      resume(owner);
      return;
    }
    case "end":
    case "yield": {
      const agent = model.agent(step.agent);
      const run = agent.runs.at(-1);
      const held = model.ownWrote(agent, at);
      if (run === undefined) return;
      if (step.k === "yield" || step.pause) {
        if (step.k === "yield") agent.calls.push({ call: `yield-${at}`, kind: "yield" });
        if (step.k === "yield") run.yielded = { at, held };
        run.paused = true;
        return;
      }
      if (run.end === undefined || run.cut === true) {
        run.end = at;
        run.recorded = held;
        run.cut = false;
      }
      run.stop = step.stop;
      if (run.first) reap(model, agent, run.end ?? at, run.recorded === true);
      return;
    }
    case "frame": {
      const agent = model.agent(step.agent);
      const run = agent.runs.at(-1);
      const result = inTurn(agent);
      if (result) model.wrote(heard, agent.session);
      if (run === undefined) {
        agent.framed = true;
        if (result) agent.cancelRecorded = true;
        return;
      }
      run.judged = step.status;
      if (run.stop === undefined && workerRun(agent) !== undefined) {
        const held = model.ownWrote(agent, heard);
        run.stop = step.status === "failed" ? "error" : "stop";
        if (run.first) reap(model, agent, heard, held);
        run.end = heard;
        run.recorded = held;
        run.cut = false;
      }
      const yielded = run.yielded;
      if (yielded !== undefined && (run.end === undefined || run.recorded === false)) {
        if (run.first) reap(model, agent, yielded.at, yielded.held);
        run.end = yielded.at;
        run.recorded = yielded.held;
        run.cut = false;
      } else if (run.end === undefined || (run.cut === true && run.recorded === false)) {
        if (run.first) reap(model, agent, heard, result);
        run.end = heard;
        run.recorded = result;
        run.cut = false;
      }
      if (agent.job === "running") agent.job = "settled";
      return;
    }
    case "deliver": {
      const agent = model.agent(step.agent);
      agent.job = "delivered";
      const spawner = agent.parent === undefined ? undefined : model.agent(agent.parent);
      let held = true;
      if (spawner === undefined) {
        model.wrote(at, agent.session);
        model.prompted(agent.session, at, [agent.name]);
      } else {
        held = model.ownWrote(spawner, at);
        resume(spawner);
      }
      const run = agent.runs.at(-1);
      if (held && run?.recorded === false && run.end !== undefined) run.delivered = at;
      return;
    }
    case "wake":
    case "revive": {
      const agent = model.agent(step.agent);
      agent.exitAt = undefined;
      agent.parked = false;
      agent.bound = true;
      agent.job = "running";
      agent.jobAt = at;
      agent.runs.push({
        cancelled: false,
        first: false,
        hooked: true,
        paused: false,
        start: at,
      });
      model.wrote(at, agent.session);
      model.called(model.session);
      return;
    }
    case "park": {
      const agent = model.agent(step.agent);
      agent.parked = true;
      agent.bound = false;
      agent.exitAt = model.ownWrote(agent, at) ? at : undefined;
      return;
    }
    case "abort":
      for (const each of foregroundAborts(model, heard)) advance(model, { ...event, ...each }, at);
      model.wrote(heard);
      model.replied(model.session);
      return;
    case "switch": {
      for (const each of foregroundAborts(model, heard)) advance(model, { ...event, ...each }, at);
      for (const job of model.jobs) {
        if (job.owner === "Main" && job.session === model.session && job.end === undefined) {
          job.end = at;
          job.state = "incomplete";
          job.recorded = false;
        }
      }
      for (const agent of model.here()) {
        if (agent.depth === 1 && agent.gone === undefined && agent.process === model.process) {
          cancel(model, agent, at, { recorded: false });
        }
      }
      model.session = model.other();
      model.visited.add(model.session);
      model.lateExit = undefined;
      model.takeUp(model.session);
      return;
    }
    case "fork":
      model.forked();
      return;
    case "heal":
      model.heals += 1;
      model.copied(model.storage !== "rows");
      return;
    case "reload":
      for (const each of foregroundAborts(model, heard)) advance(model, { ...event, ...each }, at);
      return;
    case "foreign": {
      const session = model.other();
      const process = -++model.foreigners;
      model.visited.add(session);
      model.jobs.push({ call: `f${++model.calls}`, id: "bg_1", owner: "Main", process, session });
      model.wrote(at + FOREIGN_WRITES, session, process);
      model.prompted(session, at);
      model.called(session);
      model.replied(session);
      return;
    }
    case "exited": {
      const late = model.lateExit;
      model.lateExit = undefined;
      if (late === undefined) return;
      for (const hold of late.holds) hold(late.at);
      model.wrote(late.at, late.session, late.process);
      model.wrote(at);
      model.replied(model.session);
      return;
    }
    case "reply":
      model.replies.push({ at: at + 1, retry: step.retry, session: model.session });
      model.wrote(step.retry === "held" ? at + 3 : at + 4);
      model.prompted(model.session, at);
      model.replied(model.session);
      return;
    case "restart": {
      const exited = new Set<string>();
      if (step.clean) {
        if (step.late !== true) {
          model.wrote(at, model.session);
          model.turnsOf(model.session).ended = true;
        }
        for (const agent of model.agents.values()) {
          if (agent.process !== model.process || !agent.bound || agent.strayed === true) continue;
          exited.add(agent.key);
          model.wrote(at, agent.session);
        }
      }
      const held = (session: SessionKey, owner: string | undefined): boolean => {
        if (!step.clean) return false;
        if (session === model.session && step.late !== true) return true;
        for (let key = owner; key !== undefined; key = model.agents.get(key)?.parent) {
          if (exited.has(key)) return true;
        }
        return false;
      };
      const holds: ((time: number) => void)[] = [];
      const owed = (
        session: SessionKey,
        fixed: boolean,
        date: (time: number | undefined) => void,
        hold: (time: number) => void
      ) => {
        if (fixed) return;
        if (session !== model.session) {
          model.untaken.set(session, [...(model.untaken.get(session) ?? []), date]);
        } else if (step.late === true) {
          holds.push(hold);
        }
      };
      for (const agent of model.agents.values()) {
        const before = agent.runs.at(-2);
        const last = agent.runs.at(-1);
        if (last !== undefined && before !== undefined && !before.recorded) {
          agent.runs.splice(-2, 2, { ...last, start: before.start });
        }
        const run = agent.runs.at(-1);
        const fixed = held(agent.session, agent.key);
        const newest = model.newestOf(agent.session);
        const open =
          agent.process === model.process &&
          (run === undefined ? agent.job === "running" : run.end === undefined);
        const ownEnd = run?.recorded === true;
        if (run?.recorded === false && run.delivered !== undefined) {
          run.end = run.delivered;
          run.recorded = true;
        } else if (run?.recorded === false && run.end !== undefined) {
          run.end = agent.exitAt ?? newest ?? run.end;
          run.judged = "aborted";
          run.recorded = fixed || agent.exitAt !== undefined ? true : run.recorded;
          if (agent.exitAt === undefined) {
            owed(
              agent.session,
              fixed,
              (time) => {
                run.end = time ?? run.end;
              },
              (time) => {
                run.end = time;
                run.recorded = true;
              }
            );
          }
        }
        if (agent.cancelledAt !== undefined && agent.cancelRecorded !== true) {
          agent.cancelledAt = newest ?? agent.cancelledAt;
          agent.cancelRecorded = fixed;
          owed(
            agent.session,
            fixed,
            (time) => {
              agent.cancelledAt = time ?? agent.cancelledAt;
            },
            (time) => {
              agent.cancelledAt = time;
              agent.cancelRecorded = true;
            }
          );
        }
        if (open || (agent.gone !== undefined && agent.goneFixed !== true)) {
          agent.gone = newest ?? (open ? run?.start : agent.gone);
          agent.goneFixed = fixed;
          owed(
            agent.session,
            fixed,
            (time) => {
              agent.gone = time ?? agent.gone;
            },
            (time) => {
              agent.gone = time;
              agent.goneFixed = true;
            }
          );
        }
        if (agent.process !== model.process) continue;
        if (!open && ownEnd && agent.job !== "delivered" && !inTurn(agent)) {
          run.judged = undefined;
        }
        agent.bound = false;
        if (agent.job === "running" || agent.job === "settled") agent.job = "cancelled";
      }
      for (const job of model.jobs) {
        if (job.recorded === true || (job.end === undefined && job.process !== model.process)) {
          continue;
        }
        job.end = model.newestOf(job.session) ?? job.end ?? 0;
        const fixed = held(job.session, job.owner === "Main" ? undefined : job.owner);
        job.recorded = fixed;
        job.state = "incomplete";
        owed(
          job.session,
          fixed,
          (time) => {
            job.end = time ?? job.end;
          },
          (time) => {
            job.end = time;
            job.recorded = true;
          }
        );
      }
      model.lateExit =
        step.late === true
          ? { at: at + event.skew + 5, holds, process: model.process, session: model.session }
          : undefined;
      model.turn = false;
      model.process += 1;
      model.numbered = 0;
      return;
    }
  }
}

function resume(agent: ModelAgent): void {
  const run = agent.runs.at(-1);
  if (run?.paused === true && run.end === undefined) run.paused = false;
}

const NOTICE = "e:omp:failed:";

interface Notice {
  readonly id: string;
  readonly at: number;
  readonly after?: string;
  readonly words: string;
}

interface View {
  readonly subagents: readonly AgentStreamSubagent[];
  readonly results: ReadonlyMap<string, { readonly status?: string; readonly endedAt?: number }>;
  readonly started: ReadonlyMap<string, readonly AgentStreamStartedChild[]>;
  readonly notices: readonly Notice[];
}

function startedOf(
  frames: readonly AgentStreamFrame[]
): Map<string, readonly AgentStreamStartedChild[]> {
  const started = new Map<string, readonly AgentStreamStartedChild[]>();
  for (const frame of frames) {
    if (frame.kind !== "tool-result") continue;
    const view = frame.result.view;
    if (view?.kind === "subagent") started.set(frame.result.toolCallId, view.started ?? []);
  }
  return started;
}

function viewOf(frames: readonly AgentStreamFrame[]): View {
  const frame = frames.findLast((each) => each.kind === "subagents");
  const results = new Map<string, { readonly status?: string; readonly endedAt?: number }>();
  const rows = new Map<string, Extract<AgentStreamFrame, { kind: "message" }>["message"]>();
  for (const each of frames) {
    if (each.kind === "conversation-cleared") rows.clear();
    if (each.kind === "message") rows.set(each.message.id, each.message);
    if (each.kind !== "tool-result") continue;
    const { endedAt, status, toolCallId } = each.result;
    results.set(toolCallId, { endedAt, status });
  }
  const ordered = [...rows.values()].sort((one, other) => one.at - other.at);
  const notices = ordered.flatMap(({ at, id, parts }, index) => {
    if (!id.startsWith(NOTICE)) return [];
    const words = parts.flatMap((part) => ("text" in part ? [part.text] : [])).join(" ");
    return [{ after: ordered[index - 1]?.id, at, id, words }];
  });
  const subagents = frame?.kind === "subagents" ? frame.subagents : [];
  return { notices, results, started: startedOf(frames), subagents };
}

interface Page {
  readonly statuses: ReadonlyMap<string, string | undefined>;
  readonly started: ReadonlyMap<string, readonly AgentStreamStartedChild[]>;
}

interface Views {
  readonly live: View;
  readonly replayed: View;
  readonly pages: ReadonlyMap<string, Page>;
  readonly unanswered: readonly string[];
  readonly uncursored: readonly string[];
}

function pageStatuses(frames: readonly AgentStreamFrame[]): Map<string, string | undefined> {
  const calls = new Map<string, string | undefined>();
  const results = new Map<string, string | undefined>();
  for (const frame of frames) {
    if (frame.kind === "tool-result") results.set(frame.result.toolCallId, frame.result.status);
    if (frame.kind !== "message") continue;
    for (const part of frame.message.parts) {
      if (part.type === "tool-call") calls.set(part.toolCallId, part.status);
    }
  }
  return new Map(
    [...calls].map(([id, status]) => [id, results.has(id) ? results.get(id) : status])
  );
}

class Trial {
  readonly model = new Model();
  readonly disk: Disk;
  readonly processes: OmpProcess[] = [];
  readonly bindings = new Map<string, Binding>();
  #base:
    | {
        readonly session: string;
        readonly frames: readonly AgentStreamFrame[];
        readonly from: number;
      }
    | undefined;
  readonly shown = new Map<string, number | undefined>();
  readonly polls = new Set<() => void>();
  readonly seenRuns = new Map<
    string,
    {
      cut?: { readonly at: number; readonly bound: boolean; closed?: number };
      done?: number;
      end?: number;
    }
  >();
  #disconnected = false;
  #lateParent: string | null = null;

  constructor(
    readonly id: string,
    storage: Storage
  ) {
    this.disk = new Disk(ROOT, storage === "rows" ? new RowSessionStorage() : undefined);
    this.model.storage = storage;
  }

  readonly #ids = new Map<SessionKey, string>();

  readonly #moves: { readonly from: string; readonly to: string }[] = [];

  #followed(file: string): string {
    let now = file;
    for (const { from, to } of this.#moves) {
      if (now.startsWith(`${from}/`)) now = `${to}${now.slice(from.length)}`;
    }
    return now;
  }

  sessionId(key: SessionKey): string {
    return this.#ids.get(key) ?? `ses_lm${this.id}${key}`;
  }

  get process(): OmpProcess {
    const process = this.processes.at(-1);
    if (process === undefined) throw new Error("no process");
    return process;
  }

  get current(): string {
    return this.sessionId(this.model.session);
  }

  binding(key: string): Binding {
    const found = this.bindings.get(key);
    if (found === undefined) throw new Error(`no binding of ${key}`);
    return found;
  }

  spawnerOf(agent: ModelAgent): Binding {
    return agent.parent === undefined ? this.process.main : this.binding(agent.parent);
  }

  async start(at: number): Promise<void> {
    clockAt(at);
    const process = await OmpProcess.start(0, this.disk, this.current);
    this.processes.push(process);
    await process.main.hook("session_start");
  }

  async drive(event: Event, at: number): Promise<void> {
    await this.#drive(event, at);
    if (event.k !== "restart") this.syncJobs(at + event.skew);
  }

  syncJobs(at: number): void {
    const model = this.model;
    for (const job of model.jobs) {
      if (job.process !== model.process || job.state !== "incomplete") continue;
      const binding = job.owner === "Main" ? this.process.main : this.bindings.get(job.owner);
      if (!binding?.jobs.running.some((each) => each.id === job.id)) continue;
      binding.jobs.cancel(job.id);
      binding.jobs.settle(job.id, "cancelled", at);
    }
    for (const agent of model.agents.values()) {
      if (agent.process !== model.process || agent.job !== "cancelled") continue;
      const spawner =
        agent.parent === undefined ? this.process.main : this.bindings.get(agent.parent);
      spawner?.jobs.cancel(agent.name, agent.jobAt);
    }
  }

  async #drive(event: Event, at: number): Promise<void> {
    const model = this.model;
    const hookAt = at + event.skew;
    clockAt(hookAt);
    switch (event.k) {
      case "spawn":
      case "gspawn": {
        const spawner = event.k === "gspawn" ? this.binding(event.parent) : this.process.main;
        const foreground = event.k === "spawn" && event.foreground;
        const opening = foreground && !model.turn;
        advance(model, event, at);
        const names = event.k === "spawn" ? event.names : [event.name];
        const agents = names.map((name) => model.agent(`${name}@${model.session}`));
        const call = agents[0]?.call ?? "";
        const progress = names.map((name, index) => ({
          assignment: `Task ${name}`,
          id: name,
          index,
          status: "pending",
        }));
        const owner = event.k === "gspawn" ? model.agent(event.parent) : undefined;
        for (const agent of agents) {
          const parentFile = owner?.file ?? this.disk.sessionFile(this.current);
          agent.file = this.disk.childFile(parentFile, agent.name);
        }
        if (opening) await spawner.hook("agent_start");
        const items = names.map((name) => ({
          agent: "task",
          name,
          solutionSpace: "Any.",
          task: `Task ${name}`,
        }));
        const args = items.length === 1 ? items[0] : { context: "Work.", tasks: items };
        await spawner.call(call, "task", args ?? {}, at);
        await spawner.progress(call, names);
        if (foreground) return;
        for (const name of names) {
          spawner.jobs.add(listedJob(name, "task", owner?.name ?? "Main", at));
        }
        await spawner.result(
          call,
          "task",
          { async: { jobId: names[0], state: "running", type: "task" }, progress, results: [] },
          at
        );
        return;
      }
      case "abort": {
        await this.abortForeground(event, at, false);
        advance(model, event, at);
        const reply = { content: [], role: "assistant", stopReason: "aborted" };
        await this.process.main.message(reply, hookAt);
        await this.process.main.hook("agent_end", {
          messages: [{ ...reply, completedAt: hookAt, timestamp: hookAt }],
        });
        return;
      }
      case "launch": {
        advance(model, event, at);
        const agent = model.agent(event.agent);
        const parent = agent.parent === undefined ? undefined : model.agent(agent.parent);
        agent.file = this.disk.childFile(
          parent?.file ?? this.disk.sessionFile(this.sessionId(agent.session)),
          agent.name
        );
        const journal = this.disk.journal(agent.file, agent.name);
        journal.made(at);
        journal.add({ modelId: "stand-in", provider: "stand-in", type: "model_change" }, at);
        this.spawnerOf(agent).frame(agent.name, "started", agent.call, agent.file);
        return;
      }
      case "bind": {
        advance(model, event, at);
        const agent = model.agent(event.agent);
        const parent = agent.parent === undefined ? undefined : model.agent(agent.parent).name;
        const own = this.#followed(agent.file);
        this.bindings.set(agent.key, await this.process.bind(agent.name, own, parent));
        return;
      }
      case "begin": {
        advance(model, event, at);
        const binding = this.binding(event.agent);
        const prompt = `Task ${model.agent(event.agent).name}`;
        await binding.hook("before_agent_start", { prompt, reason: "prompt", systemPrompt: [] });
        await binding.hook("agent_start");
        await binding.message({ content: prompt, role: "user" }, at);
        return;
      }
      case "work": {
        advance(model, event, at);
        const binding = this.binding(event.agent);
        const call = model.agent(event.agent).calls.at(-1)?.call ?? "";
        await binding.call(call, "read", { path: "README.md" }, at);
        await binding.result(call, "read", {}, at);
        return;
      }
      case "bash": {
        advance(model, event, at);
        const job = model.jobs.at(-1);
        if (job === undefined) return;
        const owner = job.owner === "Main" ? undefined : model.agent(job.owner);
        const binding = owner === undefined ? this.process.main : this.binding(owner.key);
        await binding.call(job.call, "bash", { command: "sleep 900" }, at);
        binding.jobs.add(listedJob(job.id, "bash", owner?.name ?? "Main", at));
        const details = { async: { jobId: job.id, state: "running", type: "bash" } };
        await binding.result(job.call, "bash", details, at);
        return;
      }
      case "settle": {
        const job = model.jobs.find(
          (each) => each.id === event.job && each.process === model.process
        );
        if (job === undefined) return;
        const owner = job.owner === "Main" ? undefined : model.agent(job.owner);
        const paused = owner?.runs.at(-1)?.paused === true;
        advance(model, event, at);
        const binding = owner === undefined ? this.process.main : this.binding(owner.key);
        binding.jobs.settle(job.id, "completed", at);
        const ended = {
          durationMs: 1_000,
          id: job.id,
          jobId: job.id,
          status: "completed",
          type: "bash",
        };
        await binding.jobsEnded([ended], at);
        if (paused) await this.goOn(binding);
        return;
      }
      case "end": {
        advance(model, event, at);
        const binding = this.binding(event.agent);
        const reply = {
          content: [{ text: "Done.", type: "text" }],
          role: "assistant",
          stopReason: event.stop,
        };
        await binding.message(reply, at);
        await binding.hook("agent_end", {
          messages: [{ ...reply, completedAt: at, timestamp: at }],
          ...(event.pause && { awaitingAsyncWork: true, willContinue: true }),
        });
        return;
      }
      case "yield": {
        advance(model, event, at);
        const binding = this.binding(event.agent);
        const call = { arguments: {}, id: `yield-${at}`, name: "yield", type: "toolCall" };
        const asked = { content: [call], role: "assistant", stopReason: "toolUse" };
        await binding.message(asked, at);
        const result = {
          content: [{ text: "", type: "text" }],
          details: {},
          isError: false,
          role: "toolResult",
          toolCallId: call.id,
          toolName: "yield",
        };
        await binding.message(result, at);
        await binding.hook("agent_end", {
          messages: [
            { ...asked, completedAt: at, timestamp: at },
            { ...result, timestamp: at },
          ],
        });
        await binding.hook("before_agent_start", {
          prompt: "",
          reason: "prompt",
          systemPrompt: [],
        });
        await binding.hook("agent_start");
        await binding.message({ content: "Your background jobs still run.", role: "user" }, at);
        return;
      }
      case "frame": {
        const agent = model.agent(event.agent);
        const worker = workerRun(agent)?.stop === undefined ? workerRun(agent) : undefined;
        advance(model, event, at);
        const spawner = this.spawnerOf(agent);
        if (worker?.stop !== undefined) {
          const reply = { content: [{ text: "Done.", type: "text" }], role: "assistant" };
          const message = {
            ...reply,
            completedAt: hookAt,
            stopReason: worker.stop,
            timestamp: hookAt,
          };
          const own = this.#followed(agent.file);
          this.disk.journal(own, agent.name).add({ message, type: "message" }, hookAt);
        }
        spawner.jobs.settle(
          agent.name,
          event.status === "completed" ? "completed" : "failed",
          hookAt
        );
        spawner.frame(agent.name, event.status, agent.call, agent.file);
        if (!inTurn(agent)) return;
        const details = {
          progress: [
            { assignment: `Task ${agent.name}`, id: agent.name, index: 0, status: event.status },
          ],
          results: [],
        };
        if (!this.#disconnected) {
          await spawner.result(agent.call, "task", details, hookAt);
          return;
        }
        const content = [{ text: "", type: "text" }];
        const message = { content, details, isError: false, role: "toolResult", timestamp: hookAt };
        spawner
          .journal()
          .add(
            { message: { ...message, toolCallId: agent.call, toolName: "task" }, type: "message" },
            hookAt
          );
        return;
      }
      case "deliver": {
        const agent = model.agent(event.agent);
        const spawner = agent.parent === undefined ? undefined : model.agent(agent.parent);
        const paused = spawner?.runs.at(-1)?.paused === true;
        const status = agent.runs.at(-1)?.judged === "failed" ? "failed" : "completed";
        advance(model, event, at);
        const binding = this.spawnerOf(agent);
        const ended = {
          agentId: agent.name,
          durationMs: 1_000,
          jobId: agent.name,
          label: agent.name,
          status,
          type: "task",
        };
        await binding.jobsEnded([ended], at);
        if (paused) await this.goOn(binding);
        return;
      }
      case "wake":
      case "revive": {
        const agent = model.agent(event.agent);
        advance(model, event, at);
        const main = this.process.main;
        const write = `m${++model.calls}`;
        await main.call(write, "write", { content: "Again", path: `agent://${agent.name}` }, at);
        await main.result(write, "write", {}, at);
        if (event.k === "revive") {
          const binding = await this.process.bind(agent.name, this.#followed(agent.file));
          this.bindings.set(agent.key, binding);
          await binding.hook("before_agent_start", {
            prompt: "",
            reason: "revive",
            systemPrompt: [],
          });
        }
        main.jobs.add(listedJob(agent.name, "task", "Main", at));
        main.frame(agent.name, "started", agent.call, agent.file);
        const binding = this.binding(agent.key);
        await binding.hook("before_agent_start", { prompt: "", reason: "wake", systemPrompt: [] });
        await binding.hook("agent_start");
        await binding.message({ content: "Again", role: "user" }, at);
        return;
      }
      case "park": {
        advance(model, event, at);
        await dispose(this.binding(event.agent), at);
        return;
      }
      case "switch":
      case "reload": {
        const from = this.current;
        const main = this.process.main;
        const reason = event.k === "reload" || model.visited.has(model.other()) ? "resume" : "new";
        const target = event.k === "reload" ? from : this.sessionId(model.other());
        const targetSessionFile = this.disk.sessionFile(target);
        const progressing =
          event.k === "switch" && event.update
            ? model
                .here()
                .filter((each) => each.job === "running" && each.depth === 1)
                .sort((x, y) => Number(y.foreground) - Number(x.foreground))[0]
            : undefined;
        clockAt(at);
        await main.hook(
          "session_before_switch",
          reason === "new" ? { reason } : { reason, targetSessionFile }
        );
        clockAt(hookAt);
        if (progressing !== undefined) await main.progress(progressing.call, [progressing.name]);
        await this.abortForeground(event, at, true);
        advance(model, event, at);
        if (event.k === "switch") {
          this.syncJobs(hookAt);
          main.jobs.settled = main.jobs.settled.filter((job) => job.status === "cancelled");
          this.process.current = this.current;
        }
        const previousSessionFile = this.disk.sessionFile(from);
        await main.hook("session_switch", { previousSessionFile, reason });
        return;
      }
      case "fork": {
        const from = this.current;
        const main = this.process.main;
        clockAt(at);
        await main.hook("session_before_switch", { reason: "fork" });
        clockAt(hookAt);
        advance(model, event, at);
        const copy = this.disk.journal(this.disk.sessionFile(this.current), this.current);
        copy.copied(this.disk.journal(this.disk.sessionFile(from), from), hookAt);
        this.disk.copyBeside(this.disk.sessionFile(from), this.disk.sessionFile(this.current));
        this.process.current = this.current;
        const previousSessionFile = this.disk.sessionFile(from);
        await main.hook("session_switch", { previousSessionFile, reason: "fork" });
        return;
      }
      case "heal": {
        const from = this.current;
        advance(model, event, at);
        const to = `${from}h`;
        this.#ids.set(model.session, to);
        const copy = this.disk.journal(this.disk.sessionFile(to), to);
        copy.copied(this.disk.journal(this.disk.sessionFile(from), from), at);
        this.disk.copyBeside(this.disk.sessionFile(from), this.disk.sessionFile(to));
        if (this.disk.rows !== undefined) {
          this.#moves.push({
            from: this.disk.sessionFile(from).slice(0, -".jsonl".length),
            to: this.disk.sessionFile(to).slice(0, -".jsonl".length),
          });
          this.process.follow(this.disk.sessionFile(from), this.disk.sessionFile(to));
        }
        this.process.current = to;
        const before = controlsOf(to);
        this.process.heartbeat();
        await waitFor(
          "the healed session's control subscription",
          () => controlsOf(to) > before || undefined,
          () => `${controlsOf(to)} control subscriptions of ${to}`
        );
        return;
      }
      case "restart": {
        if (event.clean) {
          for (const [key, binding] of this.bindings) {
            if (!binding.disposed) await dispose(binding, at);
            this.bindings.delete(key);
          }
          if (event.late !== true) this.process.main.journal().add(SESSION_EXIT, at);
          await this.process.main.hook("session_shutdown");
        }
        this.#lateParent = this.process.main.journal().entries.at(-1)?.id ?? null;
        advance(model, event, at);
        this.process.crash();
        this.bindings.clear();
        const before = controlsOf(this.current);
        clockAt(at + event.skew + 1);
        const process = await OmpProcess.start(model.process - 1, this.disk, this.current);
        this.processes.push(process);
        await process.main.hook("session_start");
        await waitFor(
          "the new process's control subscription",
          () => controlsOf(this.current) > before || undefined,
          () => `${controlsOf(this.current)} control subscriptions, ${before} before the restart`
        );
        return;
      }
      case "exited": {
        const late = model.lateExit;
        advance(model, event, at);
        if (late === undefined) return;
        const data = {
          kind: "signal",
          reason: "sigterm",
          recordedAt: new Date(late.at).toISOString(),
        };
        this.process.main
          .journal()
          .aside({ customType: "session_exit", data, type: "custom" }, late.at, this.#lateParent);
        const reply = { content: [{ text: "Still here.", type: "text" }], role: "assistant" };
        await this.process.main.message({ ...reply, stopReason: "stop" }, at);
        return;
      }
      case "foreign": {
        advance(model, event, at);
        const job = model.jobs.at(-1);
        if (job === undefined) return;
        const session = this.sessionId(job.session);
        const journal = this.disk.journal(this.disk.sessionFile(session), session);
        const intent = "Running bash";
        journal.add(
          { message: { content: "Go on.", role: "user", timestamp: at }, type: "message" },
          at
        );
        const call = { arguments: { command: "sleep 900" }, id: job.call, intent, name: "bash" };
        const asked = { content: [{ ...call, type: "toolCall" }], role: "assistant" };
        journal.add(
          {
            message: { ...asked, completedAt: at + 1, stopReason: "toolUse", timestamp: at + 1 },
            type: "message",
          },
          at + 1
        );
        journal.add(
          {
            customType: "tool_execution_start",
            data: {
              intent,
              startedAt: new Date(at + 1).toISOString(),
              toolCallId: job.call,
              toolName: "bash",
            },
            type: "custom",
          },
          at + 1
        );
        const details = { async: { jobId: job.id, state: "running", type: "bash" } };
        const result = {
          content: [{ text: "", type: "text" }],
          details,
          isError: false,
          role: "toolResult",
        };
        journal.add(
          {
            message: { ...result, timestamp: at + 2, toolCallId: job.call, toolName: "bash" },
            type: "message",
          },
          at + 2
        );
        const waiting = { content: [{ text: "Waiting.", type: "text" }], role: "assistant" };
        const last = at + FOREIGN_WRITES;
        journal.add(
          {
            message: { ...waiting, completedAt: last, stopReason: "stop", timestamp: last },
            type: "message",
          },
          last
        );
        return;
      }
      case "reply": {
        advance(model, event, at);
        const main = this.process.main;
        await main.hook("agent_start");
        await main.message({ content: "Go on.", role: "user" }, at);
        const attempt = {
          content: [],
          errorMessage: FAILED_REPLY,
          role: "assistant",
          stopReason: "error",
          ...(event.retry === "held" && { heldByModelCallGuard: true }),
        };
        await main.message(attempt, at + 1);
        const tried = main.journal().entries.at(-1);
        if (event.retry === "held") main.journal().discardNewest(at + 2);
        const done = {
          content: [{ text: "Done.", type: "text" }],
          role: "assistant",
          stopReason: "stop",
        };
        await main.message(done, at + 3);
        if (event.retry !== "held" && tried !== undefined) {
          const retryRecovery = {
            attempt: 1,
            kind: "auto-retry",
            note: RETRY_NOTE,
            recovery: "model",
            status: event.retry,
            ...(event.retry === "recovered" && { recoveredAt: new Date(at + 4).toISOString() }),
          };
          Object.assign(tried.message as object, { retryRecovery });
          const patches = [{ entryId: tried.id, message: { retryRecovery } }];
          main
            .journal()
            .add({ customType: "entry_patch", data: { patches }, type: "custom" }, at + 4);
        }
        await main.hook("agent_end", {
          messages: [{ ...done, completedAt: at + 3, timestamp: at + 3 }],
        });
        return;
      }
    }
  }

  async abortForeground(event: Event, at: number, disconnected: boolean): Promise<void> {
    this.#disconnected = disconnected;
    try {
      for (const step of foregroundAborts(this.model, at + event.skew)) {
        await this.drive({ ...event, ...step }, at);
      }
    } finally {
      this.#disconnected = false;
    }
  }

  async goOn(binding: Binding): Promise<void> {
    await binding.hook("before_agent_start", { prompt: "", reason: "wake", systemPrompt: [] });
    await binding.hook("agent_start");
  }

  async views(reconnect: boolean): Promise<Views> {
    if (reconnect || this.#base?.session !== this.current) this.#base = undefined;
    let previous = "";
    for (let read = 0; read < 20; read += 1) {
      for (const poll of [...this.polls]) poll();
      await settle();
      const frames = await replay(this.current);
      const from = natsState.published.length;
      await settle();
      const replayed = viewOf(frames);
      const base = this.#base;
      const live =
        base === undefined
          ? replayed
          : viewOf([...base.frames, ...published(this.current, base.from)]);
      const now = JSON.stringify([
        live.subagents,
        replayed.subagents,
        [...live.results],
        [...replayed.results],
        live.notices,
        replayed.notices,
      ]);
      if (now === previous) {
        this.#base = { frames, from, session: this.current };
        return { live, replayed, ...(await this.#pages(replayed)) };
      }
      previous = now;
    }
    throw new Error("the views never settled");
  }

  async #pages(view: View): Promise<Pick<Views, "pages" | "uncursored" | "unanswered">> {
    const pages = new Map<string, Page>();
    const unanswered: string[] = [];
    const uncursored: string[] = [];
    const agents = this.model.here().sort((one, other) => one.depth - other.depth);
    for (const agent of agents) {
      if (agent.calls.length === 0) continue;
      const parent = agent.parent === undefined ? undefined : this.model.agent(agent.parent).name;
      const row = (parent === undefined ? view : pages.get(parent))?.started
        .get(agent.call)
        ?.find((each) => each.id === agent.name);
      const card = view.subagents.find((each) => each.id === agent.name);
      const cursor = card?.transcript ?? row?.transcript;
      if (cursor === undefined) {
        uncursored.push(agent.key);
        continue;
      }
      const frames = await childPage(this.current, cursor);
      if (frames === undefined) {
        unanswered.push(agent.key);
        continue;
      }
      pages.set(agent.name, { started: startedOf(frames), statuses: pageStatuses(frames) });
    }
    return { pages, uncursored, unanswered };
  }

  async stop(): Promise<void> {
    for (const process of this.processes) await process.stop();
  }
}

interface Violation {
  readonly invariant: number;
  readonly kind: string;
  readonly subject: string;
  readonly detail: string;
}

function expectedOf(agent: ModelAgent): {
  readonly state: "running" | Ended;
  readonly end?: number;
} {
  const run = agent.runs.at(-1);
  if (agent.gone !== undefined) return { end: agent.gone, state: "incomplete" };
  if (run === undefined && agent.cancelledAt !== undefined) {
    return { end: agent.cancelledAt, state: "incomplete" };
  }
  if (run === undefined || run.end === undefined) return { state: "running" };
  return { end: run.end, state: shownEnd(run) };
}

function rowless(model: Model, agent: ModelAgent): boolean {
  const unreturned = agent.runs.at(-1)?.judged === undefined && agent.framed !== true;
  return agent.foreground && agent.process !== model.process && unreturned;
}

function ownCallStatus(model: Model, call: OwnCall): string {
  if (call.kind === "read" || call.kind === "yield") return "completed";
  if (call.kind === "task") {
    const { state } = expectedOf(model.agent(call.agent));
    return state === "running" ? "in_progress" : state;
  }
  const job = model.jobs.find(
    (each) => each.id === call.job && each.process === call.process && each.end !== undefined
  );
  return job === undefined ? "in_progress" : (job.state ?? "in_progress");
}

function check(trial: Trial, views: Views): Violation[] {
  const model = trial.model;
  const found: Violation[] = [];
  const flag = (invariant: number, kind: string, subject: string, detail: string) =>
    found.push({ detail, invariant, kind, subject });
  const { at: turnAt, reported } = model.turnsOf(model.session);
  const crowded = model.here().length > LIMIT;
  for (const [name, view] of [
    ["live", views.live],
    ["replay", views.replayed],
  ] as const) {
    const cards = new Map(view.subagents.map((card) => [card.id, card]));
    for (const card of view.subagents) {
      const agent = model.here().find((each) => each.name === card.id);
      if (agent === undefined) {
        flag(1, "card of no child of the session", card.id, `${name}: ${card.id}`);
      } else if (card.toolCallId !== agent.call) {
        const detail = `${name}: ${agent.key} under ${card.toolCallId}, spawned by ${agent.call}`;
        flag(1, "card under another call", agent.key, detail);
      }
    }
    for (const agent of model.here()) {
      const run = agent.runs.at(-1);
      const card = cards.get(agent.name);
      const tag = `${name}: ${agent.key}`;
      const want = expectedOf(agent);
      const pinned =
        want.state === "running" ||
        want.end === undefined ||
        turnAt === undefined ||
        want.end >= turnAt ||
        reported.includes(agent.name);
      if (!pinned) {
        if (card !== undefined) {
          const detail = `${tag} reads ${card.state} after the turn that started at ${turnAt}`;
          flag(4, "ended child still listed", agent.key, detail);
          continue;
        }
        if (crowded || rowless(model, agent)) continue;
        const parent = agent.parent === undefined ? undefined : model.agent(agent.parent);
        const page = parent === undefined ? undefined : views.pages.get(parent.name);
        if (parent !== undefined && page === undefined) {
          if (!rowless(model, parent)) {
            flag(4, "parent page missing", agent.key, `${tag}'s parent ${parent.key} has no page`);
          }
          continue;
        }
        const started = (page ?? view).started
          .get(agent.call)
          ?.find((each) => each.id === agent.name);
        if (started?.state !== want.state) {
          const detail = `${tag}'s call lists it ${started?.state}, the release holds ${want.state}`;
          flag(3, `dropped ${want.state} child reads ${started?.state}`, agent.key, detail);
        }
        continue;
      }
      if (run === undefined) {
        if (card === undefined && (crowded || (agent.foreground && agent.gone !== undefined))) {
          continue;
        }
        const ended = card !== undefined && agentStreamSubagentEnded(card.state);
        if (card === undefined || ended === (want.state === "running")) {
          flag(
            want.state === "running" ? 2 : 3,
            `unlaunched child reads ${card?.state}`,
            agent.key,
            tag
          );
        } else if (ended && card.endedAt !== want.end) {
          const detail = `${tag} ended at ${card.endedAt}, its job ended at ${want.end}`;
          flag(5, "unlaunched end moved", agent.key, detail);
        }
        continue;
      }
      if (card === undefined && crowded) continue;
      if (card === undefined) {
        flag(want.state === "running" ? 4 : 3, "child not listed", agent.key, tag);
        continue;
      }
      if (card.startedAt !== run.start) {
        const detail = `${tag} started at ${card.startedAt}, the release started it at ${run.start}`;
        flag(5, "start moved", agent.key, detail);
      }
      if (want.state === "running") {
        if (card.state !== "running") {
          const detail = `${tag} reads ${card.state} at ${card.endedAt}`;
          flag(2, `open run reads ${card.state}`, agent.key, detail);
        }
      } else if (card.state !== want.state) {
        const detail = `${tag} reads ${card.state}, the release holds ${want.state}`;
        flag(3, `${want.state} run reads ${card.state}`, agent.key, detail);
      } else if (card.endedAt !== want.end) {
        const detail = `${tag} ended at ${card.endedAt}, the release ended it at ${want.end}`;
        const kind = agent.gone === undefined ? "end moved" : "take-up end moved";
        flag(5, kind, agent.key, detail);
      }
      const unrecorded =
        (agent.gone !== undefined && agent.goneFixed !== true) || run.recorded === false;
      const boundary = run.cut === true ? "cut" : "own";
      const shownKey = `${agent.key}#${agent.runs.length}#${unrecorded ? model.process : 0}#${boundary}`;
      const first = trial.shown.get(shownKey);
      if (!trial.shown.has(shownKey) && agentStreamSubagentEnded(card.state)) {
        trial.shown.set(shownKey, card.endedAt);
      } else if (trial.shown.has(shownKey) && first !== card.endedAt) {
        const detail = `${tag} ended at ${first}, then at ${card.endedAt}`;
        flag(6, "end shown twice", agent.key, detail);
      }
    }
    for (const job of model.jobs) {
      if (job.session !== model.session || job.owner !== "Main") continue;
      const result = view.results.get(job.call);
      if (result === undefined) continue;
      const tag = `${name}: ${job.id} of process ${job.process} (${job.call})`;
      if (job.end === undefined) {
        if (result.status !== "in_progress") {
          const invariant = job.process < model.process ? 6 : 2;
          flag(invariant, `running job reads ${result.status}`, job.call, tag);
        }
        continue;
      }
      if (result.status !== job.state) {
        flag(3, `${job.state} job reads ${result.status}`, job.call, tag);
      } else if (result.endedAt !== job.end) {
        const detail = `${tag} ended at ${result.endedAt}, the release ended it at ${job.end}`;
        flag(5, "job end moved", job.call, detail);
      }
    }
    for (const agent of model.here()) {
      if (agent.depth !== 1 || agent.runs.length === 0 || agent.foreground) continue;
      if (crowded && !cards.has(agent.name)) continue;
      const result = view.results.get(agent.call);
      if (result === undefined) continue;
      const siblings = model.here().filter((each) => each.call === agent.call);
      if (siblings.length > 1) continue;
      const { end, state } = expectedOf(agent);
      const want = state === "running" ? "in_progress" : state;
      if (result.status !== want) {
        const detail = `${name}: ${agent.call} of ${agent.key} reads ${result.status}, the release holds ${want}`;
        flag(state === "running" ? 2 : 3, `task call reads ${result.status}`, agent.call, detail);
      } else if (result.endedAt !== end) {
        const detail = `${name}: ${agent.call} of ${agent.key} ended at ${result.endedAt}, the release ended it at ${end}`;
        flag(5, "task call end moved", agent.call, detail);
      }
    }
    for (const reply of model.replies) {
      if (reply.session !== model.session) continue;
      const id = `${NOTICE}a${reply.at}`;
      const shown = view.notices.find((notice) => notice.id === id);
      const want =
        reply.retry === "superseded"
          ? undefined
          : reply.retry === "recovered"
            ? `Oh My Pi: ${RETRY_NOTE}`
            : `Oh My Pi: Error: ${FAILED_REPLY}`;
      if (shown?.words !== want) {
        const detail = `${name}: the ${reply.retry} reply at ${reply.at} shows ${shown?.words}, the terminal ${want}`;
        flag(7, `${reply.retry} reply's notice`, id, detail);
      }
    }
  }
  for (const key of views.unanswered) {
    flag(4, "page did not answer", key, `${key}'s row gives a page that did not answer`);
  }
  for (const key of views.uncursored) {
    const agent = model.here().find((each) => each.key === key);
    if (agent !== undefined && (crowded || rowless(model, agent))) continue;
    flag(4, "page not reached", key, `${key}'s card and row give no page`);
  }
  const carded = new Set(views.live.subagents.map((card) => card.id));
  for (const agent of model.here()) {
    const listed = views.pages.get(agent.name)?.statuses;
    if (listed === undefined || (agent.strayed === true && !agent.bound)) continue;
    for (const call of agent.calls) {
      if (crowded && call.kind === "task" && !carded.has(model.agent(call.agent).name)) continue;
      const own = ownCallStatus(model, call);
      const shown = listed.get(call.call);
      if (shown === own) continue;
      const detail = `${agent.key}'s page lists ${call.call} ${shown}, the release holds ${own}`;
      flag(own === "in_progress" ? 2 : 3, "page calls", agent.key, detail);
    }
  }
  const now = Date.now();
  for (const agent of model.agents.values()) {
    const run = agent.runs.at(-1);
    if (run === undefined || agent.process !== model.process) continue;
    const source = trial.process.module.ompLiveSourceForTests?.(trial.sessionId(agent.session));
    if (source === undefined) continue;
    const counted = `${agent.key}#${agent.runs.length}`;
    const seen = trial.seenRuns.get(counted) ?? {};
    trial.seenRuns.set(counted, seen);
    if (agent.depth === 1 && run.cut === true && run.end !== undefined) {
      seen.cut ??= { at: run.end, bound: agent.bound };
    }
    if (seen.cut !== undefined && agent.session === model.session) {
      const owns = source.owned([agent.name], undefined, undefined, now);
      if (!owns) {
        seen.cut.closed ??= now;
      } else if (!seen.cut.bound && now > seen.cut.at) {
        flag(8, "cut run owns work", agent.key, `owns work at ${now}, cut at ${seen.cut.at}`);
      } else if (seen.cut.closed !== undefined && now >= seen.cut.closed) {
        const detail = `owns work at ${now}, none at ${seen.cut.closed}`;
        flag(8, "cut run owns work again", agent.key, detail);
      }
    }
    const ran = source.served().ran?.(agent.name, now, []) === true;
    if ((run.judged !== undefined && !agent.bound) || agent.parked) seen.done ??= now;
    if (seen.done !== undefined && now > seen.done && ran) {
      flag(8, "records run past the run's end", agent.key, `ran at ${now}, ended by ${seen.done}`);
    }
    const earlier = source.earlierEnd(agent.name);
    const end = earlier?.end?.at;
    if (end !== undefined && end >= run.start && model.live(agent) !== undefined && !run.paused) {
      flag(8, "take-up end of an open run", agent.key, `end ${end} of the run from ${run.start}`);
    }
    if (end !== undefined && end >= run.start) {
      seen.end ??= end;
      if (seen.end !== end) flag(8, "take-up end moved", agent.key, `${seen.end}, then ${end}`);
    }
    const reaches = earlier?.windows?.some((each) => each.from <= now && now <= each.until);
    if (reaches !== undefined && reaches !== ran) {
      flag(8, "take-up and records disagree", agent.key, `ran ${ran}, take-up ${reaches}`);
    }
  }
  const live = JSON.stringify(views.live.notices);
  const replayed = JSON.stringify(views.replayed.notices);
  if (live !== replayed) {
    flag(7, "notice differs live and on replay", "notices", `live ${live}, replay ${replayed}`);
  }
  return found;
}

type Found = Violation & { readonly step: number; readonly after: Step["k"] };

type Outcome = "invalid" | readonly Found[];

function signature(found: Found): string {
  return `(${found.invariant}) ${found.kind} after ${found.after}`;
}

const BASE = Date.UTC(2026, 11, 20, 12);
let trials = 0;

async function trial(
  events: readonly Event[],
  storage: Storage,
  after?: (run: Trial, step: number, from: number) => void
): Promise<Outcome> {
  advanceRowGeneration();
  resetNatsStandIn();
  testAgentRoster().splice(0);
  resetEnvoySessionsForTests();
  resetEnvoyPluginInterfaceForTests();
  const run = new Trial(`${++trials}`, storage);
  const watch = spyOn(ompSessionFile, "watchChildSession").mockImplementation(
    (_storage, _path, changed) => {
      run.polls.add(changed);
      return () => run.polls.delete(changed);
    }
  );
  const seen: Found[] = [];
  let before = new Set<string>();
  try {
    let at = BASE;
    await run.start(at);
    for (const [index, event] of events.entries()) {
      at += event.long ? 301_000 : event.idle ? 31_000 : 1_000;
      if (!choices(run.model).some(([step]) => sameStep(step, event))) return "invalid";
      const from = natsState.published.length;
      await run.drive(event, at);
      const now = new Set<string>();
      const reconnect = event.idle || event.k === "switch" || event.k === "restart";
      for (const violation of check(run, await run.views(reconnect))) {
        const id = `${violation.invariant} ${violation.kind} ${violation.subject}`;
        now.add(id);
        if (before.has(id)) continue;
        const found = { ...violation, after: event.k, step: index };
        if (!seen.some((each) => signature(each) === signature(found))) seen.push(found);
      }
      before = now;
      after?.(run, index, from);
    }
    return seen;
  } finally {
    await run.stop();
    watch.mockRestore();
    advanceRowGeneration();
  }
}

function sameStep(step: Step, event: Event): boolean {
  const { idle: _idle, long: _long, skew: _skew, ...rest } = event;
  const keyed = (value: object) => JSON.stringify(value, Object.keys(value).sort());
  return keyed(step) === keyed(rest);
}

function swapped(event: Event): Event {
  const swap = (key: string) => key.replace(/@([ab])$/, (_, side) => (side === "a" ? "@b" : "@a"));
  const fields = { ...event } as Record<string, unknown>;
  for (const field of ["agent", "owner", "parent"]) {
    if (typeof fields[field] === "string") fields[field] = swap(fields[field] as string);
  }
  return fields as Event;
}

function mentions(event: Event, key: string): boolean {
  return [
    "agent" in event && event.agent,
    "owner" in event && event.owner,
    "parent" in event && event.parent,
  ].includes(key);
}

function* lighterOrders(events: readonly Event[]): Generator<Event[]> {
  let side: SessionKey = "a";
  for (const [index, event] of events.entries()) {
    if (event.k === "switch") {
      yield [...events.slice(0, index), ...events.slice(index + 1).map(swapped)];
      side = side === "a" ? "b" : "a";
    }
    if (event.k !== "spawn" || event.names.length < 2) continue;
    for (const kept of event.names) {
      const dropped = event.names.filter((name) => name !== kept).map((name) => `${name}@${side}`);
      const rest = events
        .slice(index + 1)
        .filter((each) => !dropped.some((key) => mentions(each, key)));
      yield [...events.slice(0, index), { ...event, names: [kept] }, ...rest];
    }
  }
}

async function shrink(
  events: readonly Event[],
  wanted: string,
  storage: Storage
): Promise<Event[]> {
  const fails = async (candidate: readonly Event[]) => {
    const outcome = await trial(candidate, storage);
    return outcome !== "invalid" && outcome.some((found) => signature(found) === wanted);
  };
  let best = [...events];
  const first = await trial(best, storage);
  const at =
    first === "invalid" ? undefined : first.find((found) => signature(found) === wanted)?.step;
  if (at !== undefined) best = best.slice(0, at + 1);
  for (let shorter = true; shorter; ) {
    shorter = false;
    for (
      let size = Math.max(1, Math.floor(best.length / 2));
      size >= 1;
      size = Math.floor(size / 2)
    ) {
      let start = 0;
      while (start < best.length) {
        const candidate = [...best.slice(0, start), ...best.slice(start + size)];
        if (candidate.length > 0 && (await fails(candidate))) best = candidate;
        else start += size;
      }
    }
    for (const candidate of lighterOrders(best)) {
      if (await fails(candidate)) {
        best = candidate;
        shorter = true;
        break;
      }
    }
  }
  for (let index = 0; index < best.length; index += 1) {
    const update = best[index]?.k === "switch" ? [{ update: false }] : [];
    const gaps = [{ idle: false, long: undefined }, { long: undefined }];
    for (const lighter of [...gaps, { skew: 0 }, ...update]) {
      const event = best[index];
      if (event === undefined) continue;
      const candidate = best.map((each, place) =>
        place === index ? { ...each, ...lighter } : each
      );
      if (JSON.stringify(candidate[index]) !== JSON.stringify(event) && (await fails(candidate))) {
        best = candidate;
      }
    }
  }
  return best;
}

function describeEvents(events: readonly Event[]): string {
  return events
    .map((event, index) => {
      const { idle, k, long, skew, ...rest } = event;
      const args = Object.entries(rest)
        .map(([name, value]) => `${name}=${Array.isArray(value) ? value.join(",") : value}`)
        .join(" ");
      const gap = long
        ? " (301 s after the event before)"
        : idle
          ? " (31 s after the event before)"
          : "";
      const lag = skew > 0 ? ` (hooks ${skew} ms after its records)` : "";
      return `  ${index + 1}. ${k}${args ? ` ${args}` : ""}${gap}${lag}`;
    })
    .join("\n");
}

const SEED = Number(process.env.LIFECYCLE_SEED ?? 20261220);
const RUNS = Number(process.env.LIFECYCLE_RUNS ?? 600);
const LENGTH = 20;

const SEQUENCES_PER_ROW = 75;

function storagesOf(events: readonly Event[]): Storage[] {
  return events.some((event) => event.k === "restart" || event.k === "foreign")
    ? ["files", "rows"]
    : ["files"];
}

describe("Oh My Pi's subagent lifecycle, under generated interleavings", () => {
  for (let first = SEED; first < SEED + RUNS; first += SEQUENCES_PER_ROW) {
    const last = Math.min(first + SEQUENCES_PER_ROW, SEED + RUNS) - 1;
    test(`the sequences from seeds ${first} to ${last} keep every invariant after every event`, () =>
      everySequence(first, last));
  }
});

function row(step: Step, timing: Partial<Pick<Event, "idle" | "long" | "skew">> = {}): Event {
  return { idle: false, skew: 0, ...step, ...timing };
}

const KEPT: readonly (readonly [string, readonly Event[]])[] = [
  [
    "a same-file reload keeps a running child's end",
    [
      row({ foreground: false, k: "spawn", names: ["A"] }),
      row({ agent: "A@a", k: "launch" }),
      row({ agent: "A@a", k: "bind" }),
      row({ agent: "A@a", k: "begin" }),
      row({ k: "reload" }),
      row({ agent: "A@a", k: "end", pause: false, stop: "error" }),
    ],
  ],
  [
    "a same-file reload keeps a child's start",
    [
      row({ foreground: false, k: "spawn", names: ["A"] }),
      row({ k: "reload" }),
      row({ agent: "A@a", k: "launch" }),
      row({ agent: "A@a", k: "bind" }),
      row({ agent: "A@a", k: "begin" }),
    ],
  ],
  [
    "a late end frame of a session left lands on no child of the session the host is on",
    [
      row({ foreground: false, k: "spawn", names: ["C"] }),
      row({ k: "switch", update: false }, { idle: true }),
      row({ foreground: false, k: "spawn", names: ["C"] }),
      row({ agent: "C@b", k: "launch" }),
      row({ agent: "C@a", k: "frame", status: "aborted" }),
    ],
  ],
  [
    "an aborted end frame after a completed reply ends the child incomplete",
    [
      row({ foreground: false, k: "spawn", names: ["A"] }),
      row({ agent: "A@a", k: "launch" }),
      row({ agent: "A@a", k: "bind" }),
      row({ agent: "A@a", k: "begin" }),
      row({ agent: "A@a", k: "end", pause: false, stop: "stop" }),
      row({ agent: "A@a", k: "frame", status: "aborted" }),
    ],
  ],
  [
    "a restore keeps the end a child's reply recorded",
    [
      row({ foreground: false, k: "spawn", names: ["A"] }),
      row({ agent: "A@a", k: "launch" }),
      row({ agent: "A@a", k: "bind" }),
      row({ agent: "A@a", k: "begin" }),
      row({ agent: "A@a", k: "end", pause: false, stop: "stop" }),
      row({ clean: true, k: "restart" }),
    ],
  ],
  [
    "a launch whose hooks come late keeps the start its session was made at",
    [
      row({ foreground: false, k: "spawn", names: ["B"] }),
      row({ agent: "B@a", k: "launch" }, { skew: 250 }),
    ],
  ],
  [
    "a same-file reload before a child's agent_start keeps its aborted end",
    [
      row({ foreground: false, k: "spawn", names: ["B"] }),
      row({ agent: "B@a", k: "launch" }),
      row({ agent: "B@a", k: "bind" }),
      row({ k: "reload" }),
      row({ agent: "B@a", k: "begin" }),
      row({ agent: "B@a", k: "end", pause: false, stop: "aborted" }),
    ],
  ],
  [
    "a same-file reload keeps the judgment a child's later frame gives",
    [
      row({ foreground: false, k: "spawn", names: ["B"] }),
      row({ agent: "B@a", k: "launch" }),
      row({ agent: "B@a", k: "bind" }),
      row({ agent: "B@a", k: "begin" }),
      row({ k: "reload" }),
      row({ agent: "B@a", k: "end", pause: false, stop: "stop" }),
      row({ agent: "B@a", k: "frame", status: "failed" }),
    ],
  ],
  [
    "a same-file reload keeps the end of a child's own job its run's end reaped",
    [
      row({ k: "bash", owner: "Main" }),
      row({ foreground: false, k: "spawn", names: ["B"] }),
      row({ k: "bash", owner: "Main" }),
      row({ agent: "B@a", k: "launch" }),
      row({ foreground: true, k: "spawn", names: ["A"] }),
      row({ agent: "B@a", k: "bind" }),
      row({ k: "reload" }),
      row({ agent: "B@a", k: "begin" }),
      row({ k: "bash", owner: "B@a" }),
      row({ agent: "B@a", k: "end", pause: false, stop: "aborted" }),
    ],
  ],
  [
    "a same-file reload, then a switch away and back, keeps a grandchild its child started after the reload",
    [
      row({ foreground: false, k: "spawn", names: ["C"] }),
      row({ k: "switch", update: false }),
      row({ foreground: false, k: "spawn", names: ["C"] }),
      row({ agent: "C@b", k: "launch" }),
      row({ agent: "C@b", k: "bind" }),
      row({ k: "reload" }),
      row({ agent: "C@b", k: "begin" }),
      row({ k: "gspawn", name: "G", parent: "C@b" }),
      row({ k: "switch", update: false }),
      row({ k: "switch", update: false }),
    ],
  ],
  [
    "a same-file reload's abort of a foreground child ends the grandchild it reaps",
    [
      row({ foreground: true, k: "spawn", names: ["A"] }),
      row({ agent: "A@a", k: "launch" }),
      row({ agent: "A@a", k: "bind" }),
      row({ agent: "A@a", k: "begin" }),
      row({ k: "gspawn", name: "G", parent: "A@a" }),
      row({ k: "reload" }),
    ],
  ],
  [
    "a same-file reload's abort of a foreground child that replied ends it incomplete",
    [
      row({ foreground: false, k: "spawn", names: ["B"] }),
      row({ agent: "B@a", k: "launch" }),
      row({ foreground: true, k: "spawn", names: ["C"] }),
      row({ agent: "C@a", k: "launch" }),
      row({ agent: "C@a", k: "bind" }),
      row({ agent: "C@a", k: "begin" }),
      row({ agent: "B@a", k: "bind" }),
      row({ foreground: false, k: "spawn", names: ["A"] }),
      row({ agent: "C@a", k: "end", pause: false, stop: "stop" }),
      row({ agent: "A@a", k: "launch" }),
      row({ k: "reload" }),
    ],
  ],
  [
    "a same-file reload in the other session keeps a never-launched child of the first",
    [
      row({ foreground: true, k: "spawn", names: ["A"] }),
      row({ k: "switch", update: false }),
      row({ foreground: false, k: "spawn", names: ["C"] }),
      row({ foreground: false, k: "spawn", names: ["A"] }),
      row({ k: "reload" }),
      row({ agent: "A@b", k: "launch" }),
      row({ k: "switch", update: false }),
    ],
  ],
  [
    "an aborted end frame after a completed reply, sent while the host is on another session, ends the child incomplete",
    [
      row({ foreground: false, k: "spawn", names: ["C"] }),
      row({ agent: "C@a", k: "launch" }),
      row({ agent: "C@a", k: "bind" }),
      row({ agent: "C@a", k: "begin" }),
      row({ agent: "C@a", k: "end", pause: false, stop: "stop" }),
      row({ k: "switch", update: false }),
      row({ agent: "C@a", k: "frame", status: "aborted" }),
      row({ k: "switch", update: false }),
    ],
  ],
];

describe("Oh My Pi's subagent lifecycle, at the shortest sequences of a reload, a switch and a late frame", () => {
  for (const [name, events] of KEPT) {
    test(name, async () => {
      for (const storage of storagesOf(events)) expect(await trial(events, storage)).toEqual([]);
    });
  }
});

const BOUNDARY: readonly (readonly [string, readonly Event[]])[] = [
  [
    "a reap's cut of a running grandchild gives way to the grandchild's own aborted end",
    [
      row({ foreground: false, k: "spawn", names: ["C"] }),
      row({ agent: "C@a", k: "launch" }),
      row({ agent: "C@a", k: "bind" }),
      row({ agent: "C@a", k: "begin" }),
      row({ k: "gspawn", name: "G", parent: "C@a" }),
      row({ agent: "G@a", k: "launch" }),
      row({ agent: "G@a", k: "bind" }),
      row({ agent: "G@a", k: "begin" }),
      row({ agent: "C@a", k: "end", pause: false, stop: "aborted" }),
      row({ agent: "G@a", k: "end", pause: false, stop: "aborted" }),
    ],
  ],
  [
    "a later switch and a restart after a child's own end replaced a cut's keep that own end",
    [
      row({ foreground: false, k: "spawn", names: ["C"] }),
      row({ agent: "C@a", k: "launch" }),
      row({ agent: "C@a", k: "bind" }),
      row({ agent: "C@a", k: "begin" }),
      row({ k: "switch", update: false }),
      row({ agent: "C@a", k: "end", pause: false, stop: "aborted" }),
      row({ k: "switch", update: false }),
      row({ k: "switch", update: false }),
      row({ k: "switch", update: false }),
      row({ clean: false, k: "restart" }),
    ],
  ],
];

describe("Oh My Pi's subagent lifecycle, at the shortest sequences of a boundary end's rules", () => {
  for (const [name, events] of BOUNDARY) {
    test(name, async () => {
      for (const storage of storagesOf(events)) expect(await trial(events, storage)).toEqual([]);
    });
  }
});

const REVIVED: readonly (readonly [string, readonly Event[]])[] = [true, false].map((clean) => [
  `a revived run whose hooks come late starts at its message's record, live and after a ${clean ? "clean restart" : "crash"}`,
  [
    row({ foreground: false, k: "spawn", names: ["A"] }),
    row({ agent: "A@a", k: "launch" }),
    row({ agent: "A@a", k: "bind" }),
    row({ agent: "A@a", k: "begin" }),
    row({ agent: "A@a", k: "end", pause: false, stop: "stop" }),
    row({ agent: "A@a", k: "frame", status: "completed" }),
    row({ agent: "A@a", k: "deliver" }),
    row({ agent: "A@a", k: "park" }),
    row({ agent: "A@a", k: "revive" }, { skew: 250 }),
    row({ clean, k: "restart" }),
  ],
]);

describe("Oh My Pi's subagent lifecycle, at the shortest sequences of a revived run's start", () => {
  for (const [name, events] of REVIVED) {
    test(name, async () => {
      for (const storage of storagesOf(events)) expect(await trial(events, storage)).toEqual([]);
    });
  }
});

const CARRIED: readonly (readonly [string, readonly Event[]])[] = [
  [
    "a grandchild a wake run started reads running after the host leaves past its watch and the list's retention and comes back",
    [
      row({ foreground: false, k: "spawn", names: ["A"] }),
      row({ agent: "A@a", k: "launch" }),
      row({ agent: "A@a", k: "bind" }),
      row({ agent: "A@a", k: "begin" }),
      row({ agent: "A@a", k: "end", pause: false, stop: "stop" }),
      row({ agent: "A@a", k: "frame", status: "completed" }),
      row({ agent: "A@a", k: "wake" }),
      row({ k: "gspawn", name: "H", parent: "A@a" }),
      row({ agent: "H@a", k: "launch" }),
      row({ k: "switch", update: false }, { idle: true }),
      row({ agent: "A@a", k: "end", pause: false, stop: "aborted" }),
      row({ agent: "A@a", k: "frame", status: "aborted" }),
      row({ k: "switch", update: false }, { idle: true, long: true }),
    ],
  ],
  [
    "a grandchild's first run that ends after the host left and came back reaps its own job",
    [
      row({ foreground: false, k: "spawn", names: ["A"] }),
      row({ agent: "A@a", k: "launch" }),
      row({ agent: "A@a", k: "bind" }),
      row({ agent: "A@a", k: "begin" }),
      row({ agent: "A@a", k: "end", pause: false, stop: "stop" }),
      row({ agent: "A@a", k: "frame", status: "completed" }),
      row({ agent: "A@a", k: "wake" }),
      row({ k: "gspawn", name: "H", parent: "A@a" }),
      row({ agent: "H@a", k: "launch" }),
      row({ agent: "H@a", k: "bind" }),
      row({ agent: "H@a", k: "begin" }),
      row({ k: "bash", owner: "H@a" }),
      row({ k: "switch", update: false }),
      row({ k: "switch", update: false }),
      row({ agent: "H@a", k: "end", pause: false, stop: "aborted" }),
    ],
  ],
  [
    "a wake run whose job a move cut reads ended at the cut, and the grandchild it started running, once the host comes back within the list's retention after its watch lapsed",
    [
      row({ foreground: false, k: "spawn", names: ["A"] }),
      row({ agent: "A@a", k: "launch" }),
      row({ agent: "A@a", k: "bind" }),
      row({ agent: "A@a", k: "begin" }),
      row({ agent: "A@a", k: "end", pause: false, stop: "stop" }),
      row({ agent: "A@a", k: "frame", status: "completed" }),
      row({ agent: "A@a", k: "wake" }),
      row({ k: "gspawn", name: "H", parent: "A@a" }),
      row({ agent: "H@a", k: "launch" }),
      row({ k: "switch", update: false }, { idle: true }),
      row({ k: "switch", update: false }),
    ],
  ],
  [
    "a wake run's background job reads running after the host leaves past its watch and the list's retention and comes back",
    [
      row({ foreground: false, k: "spawn", names: ["A"] }),
      row({ agent: "A@a", k: "launch" }),
      row({ agent: "A@a", k: "bind" }),
      row({ agent: "A@a", k: "begin" }),
      row({ agent: "A@a", k: "end", pause: false, stop: "stop" }),
      row({ agent: "A@a", k: "frame", status: "completed" }),
      row({ agent: "A@a", k: "wake" }),
      row({ k: "bash", owner: "A@a" }),
      row({ k: "switch", update: false }, { idle: true }),
      row({ agent: "A@a", k: "end", pause: false, stop: "aborted" }),
      row({ agent: "A@a", k: "frame", status: "aborted" }),
      row({ k: "switch", update: false }, { idle: true, long: true }),
    ],
  ],
  [
    "a worker child's run a move cut owns no work again once its end frame comes after the host is back",
    [
      row({ foreground: false, k: "spawn", names: ["A"] }),
      row({ agent: "A@a", k: "launch" }),
      row({ k: "switch", update: false }),
      row({ k: "switch", update: false }),
      row({ agent: "A@a", k: "frame", status: "aborted" }),
    ],
  ],
  [
    "a wake run the release parked at a terminal yield gives a take-up the end it had, though its end frame came while the host was away with the session's view dropped",
    [
      row({ foreground: false, k: "spawn", names: ["A"] }),
      row({ agent: "A@a", k: "launch" }),
      row({ agent: "A@a", k: "bind" }),
      row({ agent: "A@a", k: "begin" }),
      row({ agent: "A@a", k: "end", pause: false, stop: "stop" }),
      row({ agent: "A@a", k: "frame", status: "completed" }),
      row({ agent: "A@a", k: "wake" }),
      row({ k: "bash", owner: "A@a" }),
      row({ agent: "A@a", k: "yield" }),
      row({ k: "switch", update: false }, { idle: true }),
      row({ agent: "A@a", k: "frame", status: "aborted" }),
      row({ k: "switch", update: false }),
    ],
  ],
  [
    "a worker grandchild of a wake run whose binding reports to an earlier serving runs no record of its own past its end frame, with the session's view dropped as the host leaves again",
    [
      row({ foreground: false, k: "spawn", names: ["A"] }),
      row({ agent: "A@a", k: "launch" }),
      row({ agent: "A@a", k: "bind" }),
      row({ agent: "A@a", k: "begin" }),
      row({ agent: "A@a", k: "end", pause: false, stop: "stop" }),
      row({ agent: "A@a", k: "frame", status: "completed" }),
      row({ agent: "A@a", k: "wake" }),
      row({ k: "gspawn", name: "G", parent: "A@a" }),
      row({ agent: "G@a", k: "launch" }),
      row({ agent: "A@a", k: "end", pause: false, stop: "aborted" }),
      row({ k: "switch", update: false }),
      row({ k: "switch", update: false }),
      row({ k: "switch", update: false }, { idle: true }),
      row({ agent: "G@a", k: "frame", status: "completed" }),
      row({ k: "switch", update: false }),
    ],
  ],
];

describe("Oh My Pi's subagent lifecycle, at the shortest sequences of a subagent run that outlives the host's moves", () => {
  for (const [name, events] of CARRIED) {
    test(name, async () => {
      for (const storage of ["files", "rows"] as const) {
        expect(await trial(events, storage)).toEqual([]);
      }
    });
  }
});

const MERGED: readonly (readonly [string, readonly Event[]])[] = [
  [
    "a first run a move cut while it waited on its own work reads as one run with a later wake after a crash",
    [
      row({ foreground: false, k: "spawn", names: ["A"] }),
      row({ agent: "A@a", k: "launch" }),
      row({ agent: "A@a", k: "bind" }),
      row({ agent: "A@a", k: "begin" }),
      row({ k: "bash", owner: "A@a" }),
      row({ agent: "A@a", k: "end", pause: true, stop: "stop" }),
      row({ k: "switch", update: false }),
      row({ agent: "A@a", k: "frame", status: "aborted" }),
      row({ k: "switch", update: false }),
      row({ agent: "A@a", k: "wake" }),
      row({ clean: false, k: "restart" }),
    ],
  ],
];

describe("Oh My Pi's subagent lifecycle, at the shortest sequences of the wake-start limit", () => {
  for (const [name, events] of MERGED) {
    test(name, async () => {
      for (const storage of storagesOf(events)) expect(await trial(events, storage)).toEqual([]);
    });
  }
});

const DROPPED: readonly (readonly [string, readonly Event[]])[] = [
  [
    "a launched foreground child a clean restart ended leaves the list once a prompt after the restart starts a turn, its call left with no result",
    [
      row({ foreground: true, k: "spawn", names: ["B"] }),
      row({ agent: "B@a", k: "launch" }),
      row({ clean: true, k: "restart" }),
      row({ k: "reply", retry: "recovered" }),
    ],
  ],
  [
    "…the restart's exit landing late, and after a switch away and back",
    [
      row({ foreground: true, k: "spawn", names: ["B"] }),
      row({ agent: "B@a", k: "launch" }),
      row({ clean: true, k: "restart", late: true }),
      row({ k: "exited" }),
      row({ k: "reply", retry: "recovered" }),
      row({ k: "switch", update: false }),
      row({ k: "switch", update: false }),
    ],
  ],
  [
    "…a launched foreground child whose own aborted reply ended its run before the restart",
    [
      row({ foreground: true, k: "spawn", names: ["A"] }),
      row({ agent: "A@a", k: "launch" }),
      row({ agent: "A@a", k: "bind" }),
      row({ agent: "A@a", k: "begin" }),
      row({ agent: "A@a", k: "end", pause: false, stop: "aborted" }),
      row({ clean: true, k: "restart" }),
      row({ k: "reply", retry: "recovered" }),
    ],
  ],
];

describe("Oh My Pi's subagent lifecycle, at the shortest sequences of a child a restart ended before the next turn", () => {
  for (const [name, events] of DROPPED) {
    test(name, async () => {
      for (const storage of storagesOf(events)) expect(await trial(events, storage)).toEqual([]);
    });
  }
});

const FOUND: readonly (readonly [string, readonly Event[]])[] = [
  [
    "an end frame of a child the release never launched keeps the end its job's cancel gave, the host back on the session",
    [
      row({ foreground: false, k: "spawn", names: ["C"] }),
      row({ k: "switch", update: false }),
      row({ k: "switch", update: false }),
      row({ agent: "C@a", k: "frame", status: "aborted" }),
    ],
  ],
  [
    "an end frame of a child the release never launched keeps the end its job's cancel gave, the host on the other session",
    [
      row({ foreground: false, k: "spawn", names: ["C"] }),
      row({ k: "switch", update: false }),
      row({ agent: "C@a", k: "frame", status: "aborted" }),
      row({ k: "switch", update: false }),
    ],
  ],
  [
    "a clean exit ends a foreground child whose run never began at the exit",
    [
      row({ foreground: true, k: "spawn", names: ["C"] }),
      row({ agent: "C@a", k: "launch" }),
      row({ clean: true, k: "restart" }),
      row({ clean: true, k: "restart" }),
    ],
  ],
  [
    "an earlier process's job whose id a later process's job took moves to the newest record at each restart",
    [
      row({ foreground: true, k: "spawn", names: ["B"] }),
      row({ k: "bash", owner: "Main" }),
      row({ clean: false, k: "restart" }),
      row({ k: "bash", owner: "Main" }),
      row({ clean: true, k: "restart" }),
    ],
  ],
  [
    "a child's wake turn starts at its prompt's record, live and on every replay",
    [
      row({ foreground: true, k: "spawn", names: ["A"] }),
      row({ agent: "A@a", k: "launch" }),
      row({ agent: "A@a", k: "bind" }),
      row({ foreground: false, k: "spawn", names: ["C"] }),
      row({ k: "reload" }),
      row({ agent: "A@a", k: "wake" }, { skew: 250 }),
    ],
  ],
  [
    "a child whose reply failed keeps that end after the host leaves the session and comes back",
    [
      row({ foreground: false, k: "spawn", names: ["A"] }),
      row({ agent: "A@a", k: "launch" }),
      row({ agent: "A@a", k: "bind" }),
      row({ agent: "A@a", k: "begin" }),
      row({ agent: "A@a", k: "end", pause: false, stop: "error" }),
      row({ k: "switch", update: false }, { idle: true }),
      row({ k: "switch", update: false }),
    ],
  ],
  [
    "a child's own background job that settles reads completed on its page",
    [
      row({ foreground: false, k: "spawn", names: ["A"] }),
      row({ agent: "A@a", k: "launch" }),
      row({ agent: "A@a", k: "bind" }),
      row({ agent: "A@a", k: "begin" }),
      row({ k: "bash", owner: "A@a" }),
      row({ k: "settle", job: "bg_1" }),
    ],
  ],
  [
    "a launched child's end frame that comes back on the session, its view lapsed, ends it at that frame, not at the switch's cut",
    [
      row({ foreground: false, k: "spawn", names: ["C"] }),
      row({ agent: "C@a", k: "launch" }),
      row({ k: "switch", update: false }, { idle: true }),
      row({ k: "switch", update: false }),
      row({ agent: "C@a", k: "frame", status: "aborted" }),
    ],
  ],
  [
    "a launched child's end frame while the host is on the other session, its view lapsed, ends it at that frame, not at the switch's cut",
    [
      row({ foreground: false, k: "spawn", names: ["A"] }),
      row({ agent: "A@a", k: "launch" }),
      row({ k: "switch", update: false }, { idle: true }),
      row({ agent: "A@a", k: "frame", status: "aborted" }),
      row({ k: "switch", update: false }),
    ],
  ],
  [
    "a launched child's end frame that replaced the switch's cut keeps its time after a later take-up of the session",
    [
      row({ foreground: false, k: "spawn", names: ["B"] }),
      row({ agent: "B@a", k: "launch" }),
      row({ k: "switch", update: false }),
      row({ agent: "B@a", k: "frame", status: "aborted" }),
      row({ foreground: false, k: "spawn", names: ["A"] }),
      row({ k: "switch", update: false }),
      row({ k: "switch", update: false }, { idle: true }),
      row({ k: "switch", update: false }),
    ],
  ],
  [
    "a child's own aborted end after the host came back replaces the switch's cut",
    [
      row({ foreground: false, k: "spawn", names: ["B"] }),
      row({ agent: "B@a", k: "launch" }),
      row({ agent: "B@a", k: "bind" }),
      row({ agent: "B@a", k: "begin" }),
      row({ k: "switch", update: false }),
      row({ k: "switch", update: false }),
      row({ agent: "B@a", k: "end", pause: false, stop: "aborted" }),
    ],
  ],
  [
    "a child's end frame that judged its completed run aborted keeps that judgment after the host leaves the session and comes back",
    [
      row({ foreground: false, k: "spawn", names: ["A"] }),
      row({ agent: "A@a", k: "launch" }),
      row({ agent: "A@a", k: "bind" }),
      row({ agent: "A@a", k: "begin" }),
      row({ agent: "A@a", k: "end", pause: false, stop: "stop" }),
      row({ agent: "A@a", k: "frame", status: "aborted" }),
      row({ k: "switch", update: false }, { idle: true }),
      row({ k: "switch", update: false }),
    ],
  ],
  [
    "a grandchild never launched, which a switch's reap ended, keeps that end at a later take-up",
    [
      row({ foreground: false, k: "spawn", names: ["A"] }),
      row({ agent: "A@a", k: "launch" }),
      row({ agent: "A@a", k: "bind" }),
      row({ agent: "A@a", k: "begin" }),
      row({ k: "gspawn", name: "G", parent: "A@a" }),
      row({ k: "switch", update: false }),
      row({ foreground: true, k: "spawn", names: ["B"] }),
      row({ k: "switch", update: false }),
      row({ clean: true, k: "restart" }),
    ],
  ],
  [
    "a child whose reply failed while its own child's job ran paused, and a clean exit ends it with that child",
    [
      row({ foreground: false, k: "spawn", names: ["A"] }),
      row({ agent: "A@a", k: "launch" }),
      row({ agent: "A@a", k: "bind" }),
      row({ agent: "A@a", k: "begin" }),
      row({ k: "gspawn", name: "G", parent: "A@a" }),
      row({ agent: "A@a", k: "end", pause: true, stop: "error" }),
      row({ clean: true, k: "restart" }),
    ],
  ],
  [
    "a foreground child paused on its own child, whose turn a reload aborts, ends at its end frame, not at the reply that paused it",
    [
      row({ foreground: true, k: "spawn", names: ["A"] }),
      row({ agent: "A@a", k: "launch" }),
      row({ agent: "A@a", k: "bind" }),
      row({ agent: "A@a", k: "begin" }),
      row({ k: "gspawn", name: "H", parent: "A@a" }),
      row({ agent: "A@a", k: "end", pause: true, stop: "error" }),
      row({ k: "reload" }),
    ],
  ],
  [
    "a child paused on its own job, which a switch cut, ends at its end frame after the host came back, not at the reply that paused it",
    [
      row({ foreground: false, k: "spawn", names: ["A"] }),
      row({ agent: "A@a", k: "launch" }),
      row({ agent: "A@a", k: "bind" }),
      row({ agent: "A@a", k: "begin" }),
      row({ k: "bash", owner: "A@a" }),
      row({ agent: "A@a", k: "end", pause: true, stop: "stop" }),
      row({ k: "switch", update: false }),
      row({ k: "switch", update: false }),
      row({ agent: "A@a", k: "frame", status: "aborted" }),
    ],
  ],
  [
    "a foreground child paused on its own child, whose turn a switch aborts after the move came, reaps that child as its run ends, not at the move",
    [
      row({ foreground: true, k: "spawn", names: ["B"] }),
      row({ agent: "B@a", k: "launch" }),
      row({ agent: "B@a", k: "bind" }),
      row({ agent: "B@a", k: "begin" }),
      row({ k: "gspawn", name: "G", parent: "B@a" }),
      row({ agent: "B@a", k: "end", pause: true, stop: "stop" }),
      row({ k: "switch", update: false }, { idle: true, skew: 250 }),
      row({ foreground: false, k: "spawn", names: ["C"] }),
      row({ k: "switch", update: false }),
    ],
  ],
  [
    "an earlier process's job whose id a later process's job took moves on to a child's later record at a later take-up",
    [
      row({ k: "bash", owner: "Main" }),
      row({ clean: false, k: "restart" }),
      row({ foreground: false, k: "spawn", names: ["A"] }),
      row({ agent: "A@a", k: "launch" }),
      row({ agent: "A@a", k: "bind" }),
      row({ k: "bash", owner: "Main" }),
      row({ k: "switch", update: false }),
      row({ clean: true, k: "restart" }),
      row({ k: "switch", update: false }),
    ],
  ],
  [
    "an earlier process's job a switch cut, whose id a later process's job took, moves on to a child's later record after a crash",
    [
      row({ k: "bash", owner: "Main" }),
      row({ k: "switch", update: false }),
      row({ k: "switch", update: false }),
      row({ clean: false, k: "restart" }),
      row({ k: "bash", owner: "Main" }),
      row({ foreground: false, k: "spawn", names: ["C"] }),
      row({ agent: "C@a", k: "launch" }),
      row({ clean: false, k: "restart" }),
    ],
  ],
  [
    "a grandchild never launched that a switch's cut reaped is reaped at its parent's own aborted end, which replaced the cut",
    [
      row({ foreground: false, k: "spawn", names: ["A"] }),
      row({ agent: "A@a", k: "launch" }),
      row({ agent: "A@a", k: "bind" }),
      row({ agent: "A@a", k: "begin" }),
      row({ k: "gspawn", name: "G", parent: "A@a" }),
      row({ k: "switch", update: false }),
      row({ foreground: true, k: "spawn", names: ["B"] }),
      row({ k: "switch", update: false }),
      row({ agent: "A@a", k: "end", pause: false, stop: "aborted" }),
      row({ clean: true, k: "restart" }),
    ],
  ],
  [
    "a child whose end frame replaced a switch's cut, then parked, ends at its own exit after a clean restart",
    [
      row({ foreground: false, k: "spawn", names: ["C"] }),
      row({ agent: "C@a", k: "launch" }),
      row({ agent: "C@a", k: "bind" }),
      row({ k: "switch", update: false }),
      row({ agent: "C@a", k: "frame", status: "aborted" }),
      row({ k: "switch", update: false }),
      row({ agent: "C@a", k: "park" }),
      row({ clean: true, k: "restart" }),
    ],
  ],
  [
    "a grandchild a wake run of its parent started runs on after the host leaves the session past its view's watch and comes back",
    [
      row({ foreground: true, k: "spawn", names: ["A"] }),
      row({ agent: "A@a", k: "launch" }),
      row({ agent: "A@a", k: "bind" }),
      row({ foreground: false, k: "spawn", names: ["C"] }),
      row({ k: "reload" }),
      row({ agent: "A@a", k: "wake" }),
      row({ k: "gspawn", name: "H", parent: "A@a" }),
      row({ agent: "A@a", k: "end", pause: false, stop: "aborted" }),
      row({ k: "switch", update: false }, { idle: true }),
      row({ agent: "H@a", k: "launch" }),
      row({ k: "switch", update: false }),
    ],
  ],
  [
    "a child's end frame that comes while the host is on the other session ends it there, though that session also had a child of its name a move cut",
    [
      row({ foreground: false, k: "spawn", names: ["A"] }),
      row({ k: "switch", update: false }),
      row({ foreground: false, k: "spawn", names: ["C"] }),
      row({ foreground: false, k: "spawn", names: ["A"] }),
      row({ agent: "A@b", k: "launch" }),
      row({ k: "switch", update: false }, { idle: true }),
      row({ agent: "A@b", k: "frame", status: "aborted" }),
      row({ k: "switch", update: false }),
    ],
  ],
  [
    "a grandchild never launched below a child paused on it and parked keeps its end after a crash",
    [
      row({ foreground: true, k: "spawn", names: ["C"] }),
      row({ k: "bash", owner: "Main" }),
      row({ agent: "C@a", k: "launch" }),
      row({ agent: "C@a", k: "bind" }),
      row({ agent: "C@a", k: "begin" }),
      row({ k: "gspawn", name: "G", parent: "C@a" }),
      row({ agent: "C@a", k: "end", pause: true, stop: "error" }),
      row({ k: "switch", update: false }),
      row({ agent: "C@a", k: "park" }),
      row({ foreground: false, k: "spawn", names: ["A"] }),
      row({ k: "switch", update: false }),
      row({ clean: false, k: "restart" }),
    ],
  ],
  [
    "a grandchild a switch away left running keeps its end after a clean restart and the host's return",
    [
      row({ foreground: true, k: "spawn", names: ["B"] }),
      row({ agent: "B@a", k: "launch" }),
      row({ agent: "B@a", k: "bind" }),
      row({ agent: "B@a", k: "begin" }),
      row({ k: "gspawn", name: "H", parent: "B@a" }),
      row({ agent: "H@a", k: "launch" }),
      row({ k: "switch", update: false }),
      row({ clean: true, k: "restart" }),
      row({ k: "switch", update: false }),
    ],
  ],
  [
    "a grandchild a wake run of its parent started after the host came back runs on across another switch away and back",
    [
      row({ foreground: false, k: "spawn", names: ["B"] }),
      row({ foreground: true, k: "spawn", names: ["A"] }),
      row({ agent: "A@a", k: "launch" }),
      row({ agent: "A@a", k: "bind" }),
      row({ k: "switch", update: false }),
      row({ k: "switch", update: false }),
      row({ agent: "A@a", k: "wake" }),
      row({ k: "gspawn", name: "G", parent: "A@a" }),
      row({ k: "switch", update: false }),
      row({ k: "switch", update: false }),
    ],
  ],
  [
    "an earlier process's job a clean exit held keeps that end after a later crash",
    [
      row({ k: "bash", owner: "Main" }),
      row({ clean: false, k: "restart" }),
      row({ k: "bash", owner: "Main" }),
      row({ clean: true, k: "restart" }),
      row({ k: "switch", update: false }),
      row({ k: "switch", update: false }),
      row({ foreground: false, k: "spawn", names: ["C"] }),
      row({ clean: false, k: "restart" }),
    ],
  ],
  [
    "a cut child's end frame that comes on the other session, which a move also cut a child of its name in, ends it at that frame back on its session",
    [
      row({ foreground: false, k: "spawn", names: ["A"] }),
      row({ agent: "A@a", k: "launch" }),
      row({ k: "switch", update: false }),
      row({ foreground: false, k: "spawn", names: ["A"] }),
      row({ k: "switch", update: false }),
      row({ k: "switch", update: false }),
      row({ agent: "A@a", k: "frame", status: "aborted" }),
      row({ foreground: true, k: "spawn", names: ["B"] }),
      row({ k: "switch", update: false }),
    ],
  ],
  [
    "a cut child's end frame that comes on the other session is the end the host's return shows, once",
    [
      row({ foreground: false, k: "spawn", names: ["C"] }),
      row({ foreground: false, k: "spawn", names: ["A"] }),
      row({ agent: "A@a", k: "launch" }),
      row({ k: "switch", update: false }),
      row({ k: "switch", update: false }),
      row({ k: "switch", update: false }),
      row({ agent: "A@a", k: "frame", status: "aborted" }),
      row({ k: "switch", update: false }),
      row({ agent: "C@a", k: "frame", status: "aborted" }),
    ],
  ],
  [
    "a grandchild never launched that its parent's aborted end reaped keeps that end after the host's view lapses",
    [
      row({ foreground: false, k: "spawn", names: ["A"] }),
      row({ agent: "A@a", k: "launch" }),
      row({ agent: "A@a", k: "bind" }),
      row({ agent: "A@a", k: "begin" }),
      row({ k: "gspawn", name: "H", parent: "A@a" }),
      row({ agent: "A@a", k: "end", pause: false, stop: "aborted" }),
      row({ k: "switch", update: false }, { idle: true }),
      row({ k: "switch", update: false }),
    ],
  ],
  [
    "a grandchild a switch's cut reaped ends at its own end frame that comes after the host's return",
    [
      row({ foreground: false, k: "spawn", names: ["B"] }),
      row({ agent: "B@a", k: "launch" }),
      row({ agent: "B@a", k: "bind" }),
      row({ foreground: false, k: "spawn", names: ["A"] }),
      row({ agent: "B@a", k: "begin" }),
      row({ k: "gspawn", name: "G", parent: "B@a" }),
      row({ agent: "G@a", k: "launch" }),
      row({ k: "switch", update: false }),
      row({ k: "switch", update: false }),
      row({ foreground: false, k: "spawn", names: ["C"] }),
      row({ agent: "G@a", k: "frame", status: "aborted" }),
    ],
  ],
  [
    "a wake run after a cut child's end frame keeps its start after a crash",
    [
      row({ foreground: false, k: "spawn", names: ["B"] }),
      row({ agent: "B@a", k: "launch" }),
      row({ agent: "B@a", k: "bind" }),
      row({ k: "switch", update: false }),
      row({ agent: "B@a", k: "frame", status: "aborted" }),
      row({ k: "switch", update: false }),
      row({ agent: "B@a", k: "wake" }),
      row({ clean: false, k: "restart" }),
    ],
  ],
  [
    "a grandchild a foreground child paused on, reaped as a switch aborts that child, keeps that end after a clean restart",
    [
      row({ foreground: true, k: "spawn", names: ["B"] }),
      row({ agent: "B@a", k: "launch" }),
      row({ agent: "B@a", k: "bind" }),
      row({ foreground: false, k: "spawn", names: ["C"] }),
      row({ agent: "B@a", k: "begin" }),
      row({ k: "gspawn", name: "G", parent: "B@a" }),
      row({ k: "bash", owner: "Main" }),
      row({ agent: "G@a", k: "launch" }),
      row({ agent: "B@a", k: "end", pause: true, stop: "stop" }),
      row({ k: "switch", update: false }),
      row({ foreground: false, k: "spawn", names: ["B"] }),
      row({ k: "switch", update: false }),
      row({ clean: true, k: "restart" }),
    ],
  ],
  [
    "a wake run after a cut child's end frame keeps its start after the host's view lapses",
    [
      row({ foreground: false, k: "spawn", names: ["A"] }),
      row({ agent: "A@a", k: "launch" }),
      row({ agent: "A@a", k: "bind" }),
      row({ k: "switch", update: false }),
      row({ k: "switch", update: false }),
      row({ agent: "A@a", k: "frame", status: "aborted" }),
      row({ agent: "A@a", k: "wake" }),
      row({ k: "switch", update: false }),
      row({ foreground: true, k: "spawn", names: ["A"] }),
      row({ k: "switch", update: false }),
      row({ k: "switch", update: false }, { idle: true }),
      row({ k: "switch", update: false }),
    ],
  ],
  [
    "a job a move cut keeps the end a clean exit held after a later clean exit",
    [
      row({ k: "bash", owner: "Main" }),
      row({ k: "switch", update: false }),
      row({ clean: true, k: "restart" }),
      row({ k: "switch", update: false }),
      row({ k: "bash", owner: "Main" }),
      row({ clean: true, k: "restart" }),
      row({ clean: true, k: "restart" }),
    ],
  ],
  [
    "a grandchild never launched that an abort whose hooks came late reaped keeps its parent's recorded end after the host's view lapses",
    [
      row({ foreground: true, k: "spawn", names: ["A"] }),
      row({ agent: "A@a", k: "launch" }),
      row({ agent: "A@a", k: "bind" }),
      row({ agent: "A@a", k: "begin" }),
      row({ k: "gspawn", name: "H", parent: "A@a" }),
      row({ k: "abort" }, { skew: 250 }),
      row({ k: "switch", update: false }, { idle: true }),
      row({ k: "switch", update: false }),
    ],
  ],
  [
    "a grandchild's end frame on its parent's bus after the host's view of the session lapsed ends it at that frame back on the session",
    [
      row({ foreground: false, k: "spawn", names: ["C"] }),
      row({ foreground: false, k: "spawn", names: ["A"] }),
      row({ agent: "C@a", k: "launch" }),
      row({ foreground: true, k: "spawn", names: ["B"] }),
      row({ agent: "A@a", k: "launch" }),
      row({ agent: "C@a", k: "bind" }),
      row({ agent: "C@a", k: "begin" }),
      row({ k: "gspawn", name: "G", parent: "C@a" }),
      row({ agent: "G@a", k: "launch" }),
      row({ k: "switch", update: false }, { idle: true }),
      row({ foreground: false, k: "spawn", names: ["B"] }),
      row({ agent: "B@b", k: "launch" }),
      row({ agent: "G@a", k: "frame", status: "aborted" }),
      row({ k: "switch", update: false }),
    ],
  ],
];

describe("Oh My Pi's subagent lifecycle, at the shortest sequences of a move's cut and a later end frame", () => {
  for (const [name, events] of FOUND) {
    test(name, async () => {
      for (const storage of storagesOf(events)) expect(await trial(events, storage)).toEqual([]);
    });
  }
  test("a reply that stops normally or fails while the run's own work runs pauses the run, which no such reply ends", async () => {
    const busy = [
      row({ foreground: false, k: "spawn", names: ["A"] }),
      row({ agent: "A@a", k: "launch" }),
      row({ agent: "A@a", k: "bind" }),
      row({ agent: "A@a", k: "begin" }),
      row({ k: "bash", owner: "A@a" }),
    ];
    const outcomes = [];
    for (const stop of ["stop", "error"] as const) {
      const paused = row({ agent: "A@a", k: "end", pause: true, stop });
      outcomes.push(await trial([...busy, paused], "files"));
    }
    expect(outcomes).toEqual([[], []]);
  });
  test("a terminal yield the release parks while the run's own work runs leaves that work running, live and on a replay, until a restart", async () => {
    const events = [
      row({ foreground: false, k: "spawn", names: ["A"] }),
      row({ agent: "A@a", k: "launch" }),
      row({ agent: "A@a", k: "bind" }),
      row({ agent: "A@a", k: "begin" }),
      row({ k: "bash", owner: "A@a" }),
      row({ agent: "A@a", k: "yield" }),
      row({ clean: false, k: "restart" }),
    ];
    for (const storage of storagesOf(events)) expect(await trial(events, storage)).toEqual([]);
  });
});

const SHAPES: readonly (readonly [string, readonly Event[]])[] = [
  ...[true, false].map((kept): readonly [string, readonly Event[]] => [
    `a job another process ran ends at that process's newest record as the host comes back, though a grandchild this process ran on wrote later in the session, the session's view ${kept ? "kept" : "let lapse"} meanwhile`,
    [
      row({ foreground: false, k: "spawn", names: ["A"] }),
      row({ agent: "A@a", k: "launch" }),
      row({ agent: "A@a", k: "bind" }),
      row({ agent: "A@a", k: "begin" }),
      row({ agent: "A@a", k: "end", pause: false, stop: "stop" }),
      row({ agent: "A@a", k: "frame", status: "completed" }),
      row({ agent: "A@a", k: "wake" }),
      row({ k: "gspawn", name: "H", parent: "A@a" }),
      row({ agent: "H@a", k: "launch" }),
      row({ agent: "H@a", k: "bind" }),
      row({ agent: "H@a", k: "begin" }),
      row({ k: "switch", update: false }, { idle: !kept }),
      row({ k: "foreign" }),
      row({ agent: "H@a", k: "work" }),
      row({ k: "switch", update: false }),
    ],
  ]),
  [
    "a job another process ran under the id of this process's job a move cut ends at that process's newest record as the host comes back, though the host's list still names the cut job",
    [
      row({ k: "bash", owner: "Main" }),
      row({ k: "switch", update: false }),
      row({ k: "foreign" }),
      row({ k: "switch", update: false }),
    ],
  ],
  [
    "the jobs two other processes ran under one id each end at the newest record of the processes before as the host comes back",
    [
      row({ foreground: true, k: "spawn", names: ["A"] }),
      row({ k: "switch", update: false }),
      row({ k: "foreign" }),
      row({ k: "foreign" }),
      row({ k: "switch", update: false }),
    ],
  ],
  [
    "a job another process ran keeps the end the host's return gave it once a job of this process takes its id",
    [
      row({ foreground: false, k: "spawn", names: ["C"] }),
      row({ k: "switch", update: false }),
      row({ foreground: false, k: "spawn", names: ["C"] }),
      row({ k: "foreign" }),
      row({ k: "switch", update: false }),
      row({ k: "bash", owner: "Main" }),
    ],
  ],
  [
    "a child's own exit holds its end when the exit of the session its process recorded lands after the restart",
    [
      row({ foreground: false, k: "spawn", names: ["A"] }),
      row({ agent: "A@a", k: "launch" }),
      row({ agent: "A@a", k: "bind" }),
      row({ clean: true, k: "restart", late: true }),
      row({ k: "exited" }),
    ],
  ],
  [
    "an earlier process's job keeps the end its exit that landed late gave it after the next restart",
    [
      row({ k: "bash", owner: "Main" }),
      row({ clean: true, k: "restart", late: true }),
      row({ k: "exited" }),
      row({ clean: true, k: "restart", late: true }),
    ],
  ],
  [
    "an earlier process's job keeps the end its exit that landed late gave it, though the next process's exit is read first after a clean restart",
    [
      row({ k: "bash", owner: "Main" }),
      row({ clean: true, k: "restart", late: true }),
      row({ k: "exited" }),
      row({ clean: true, k: "restart" }),
    ],
  ],
  [
    "an earlier process's job keeps the end its exit that landed late gave it after a later process's job took its id",
    [
      row({ k: "bash", owner: "Main" }),
      row({ clean: true, k: "restart", late: true }),
      row({ k: "exited" }),
      row({ foreground: false, k: "spawn", names: ["A"] }),
      row({ agent: "A@a", k: "launch" }),
      row({ agent: "A@a", k: "bind" }),
      row({ clean: true, k: "restart" }),
      row({ k: "bash", owner: "Main" }),
      row({ clean: true, k: "restart" }),
    ],
  ],
  [
    "a revived child whose run failed after the host came back reads failed after a crash",
    [
      row({ foreground: true, k: "spawn", names: ["C"] }),
      row({ agent: "C@a", k: "launch" }),
      row({ agent: "C@a", k: "bind" }),
      row({ agent: "C@a", k: "begin" }),
      row({ k: "gspawn", name: "G", parent: "C@a" }),
      row({ k: "switch", update: false }),
      row({ k: "switch", update: false }),
      row({ agent: "C@a", k: "park" }),
      row({ agent: "C@a", k: "revive" }),
      row({ agent: "C@a", k: "end", pause: false, stop: "error" }),
      row({ clean: false, k: "restart" }),
    ],
  ],
  [
    "a launched grandchild a reload's abort of its foreground parent reaps ends at that parent's recorded end, though the hooks come late",
    [
      row({ foreground: true, k: "spawn", names: ["A"] }),
      row({ agent: "A@a", k: "launch" }),
      row({ agent: "A@a", k: "bind" }),
      row({ agent: "A@a", k: "begin" }),
      row({ k: "gspawn", name: "G", parent: "A@a" }),
      row({ agent: "G@a", k: "launch" }),
      row({ k: "reload" }, { skew: 250 }),
    ],
  ],
  [
    "a child never launched keeps the end its process's exit that landed late gave it after a crash",
    [
      row({ foreground: false, k: "spawn", names: ["C"] }),
      row({ clean: true, k: "restart", late: true }),
      row({ k: "exited" }),
      row({ clean: false, k: "restart" }),
    ],
  ],
  [
    "a launched child keeps the end its process's exit that landed late gave it after the next restart",
    [
      row({ foreground: false, k: "spawn", names: ["B"] }),
      row({ agent: "B@a", k: "launch" }),
      row({ clean: true, k: "restart", late: true }),
      row({ k: "exited" }),
      row({ clean: true, k: "restart", late: true }),
    ],
  ],
  [
    "an attempt a retry recovered after a held reply was dropped shows the retry's note, live and on every replay",
    [row({ k: "reply", retry: "held" }), row({ k: "reply", retry: "recovered" })],
  ],
  [
    "an attempt a retry superseded after a held reply was dropped shows no notice, live and on every replay",
    [row({ k: "reply", retry: "held" }), row({ k: "reply", retry: "superseded" })],
  ],
  [
    "a background job that settles after a held reply was dropped ends completed",
    [
      row({ k: "reply", retry: "held" }),
      row({ k: "bash", owner: "Main" }),
      row({ job: "bg_1", k: "settle" }),
    ],
  ],
  [
    "a child never launched waits through a held reply after a switch to a session whose own child of its name was never launched",
    [
      row({ foreground: false, k: "spawn", names: ["B"] }),
      row({ k: "switch", update: false }),
      row({ foreground: false, k: "spawn", names: ["B"] }),
      row({ k: "reply", retry: "held" }),
    ],
  ],
];

describe("Oh My Pi's subagent lifecycle, at the shortest sequences of another process, a late exit and a retried reply", () => {
  for (const [name, events] of SHAPES) {
    test(name, async () => {
      for (const storage of storagesOf(events)) expect(await trial(events, storage)).toEqual([]);
    });
  }
  test("a move back to a session a viewer kept draws the records the session gained only once the take-up ended their work", async () => {
    const events = [
      row({ k: "bash", owner: "Main" }),
      row({ k: "switch", update: false }),
      row({ k: "foreign" }),
      row({ k: "switch", update: false }),
    ];
    for (const storage of storagesOf(events)) {
      const shown = new Set<string | undefined>();
      const outcome = await trial(events, storage, (run, step, from) => {
        if (step !== events.length - 1) return;
        const call = run.model.jobs.find((job) => job.process < 0)?.call;
        for (const frame of published(run.sessionId("a"), from)) {
          if (frame.kind === "tool-result" && frame.result.toolCallId === call) {
            shown.add(frame.result.status);
          }
        }
      });
      expect([outcome, [...shown]]).toEqual([[], ["incomplete"]]);
    }
  });
});

async function everySequence(first: number, last: number): Promise<void> {
  const failing = new Map<
    string,
    {
      readonly seed: number;
      readonly events: readonly Event[];
      readonly storage: Storage;
      readonly step: number;
      readonly under: Set<Storage>;
    }
  >();
  for (let seed = first; seed <= last; seed += 1) {
    const events = generate(seed, LENGTH);
    const storages = storagesOf(events);
    for (const storage of storages) {
      const outcome = await trial(events, storage);
      if (outcome === "invalid") throw new Error(`seed ${seed} made an order the model refuses`);
      for (const found of outcome) {
        const wanted = signature(found);
        const known = failing.get(wanted);
        if (known === undefined || found.step < known.step) {
          failing.set(wanted, {
            events,
            seed,
            step: found.step,
            storage,
            under: new Set([storage]),
          });
        } else if (known.seed === seed) {
          known.under.add(storage);
        }
      }
    }
  }
  const reports: string[] = [];
  for (const [wanted, { events, seed, storage, under }] of failing) {
    const shortest = await shrink(events, wanted, storage);
    const outcome = await trial(shortest, storage);
    const saw =
      outcome === "invalid" ? "" : outcome.find((found) => signature(found) === wanted)?.detail;
    const steps = describeEvents(shortest);
    const storages = [...under].map((each) => (each === "rows" ? "SQL" : "file")).join(" and ");
    reports.push(
      `${wanted}; seed ${seed}, ${storages} storage, ${shortest.length} events:\n${steps}\n  saw ${saw}`
    );
  }
  expect(reports).toEqual([]);
}
