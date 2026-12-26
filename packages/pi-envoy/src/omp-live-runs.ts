import { rememberBounded, rememberBoundedEntry } from "@legion/pi-shared/bounded-set";
import type {
  OmpLiveAgent,
  OmpLiveBinding,
  OmpLiveLeft,
  OmpLiveProgress,
} from "./omp-live-binding";
import { EndedServings } from "./omp-live-ended";
import { FRAME_ENDS, lifecycleFrame } from "./omp-live-frames";
import {
  type OmpLiveBinder,
  type OmpLiveHeld,
  OmpLiveRecords,
  type OmpLiveRunRecord as Run,
} from "./omp-live-records";
import type { OmpLiveSource } from "./omp-live-source";
import { fields, text } from "./omp-tool-kinds";
import {
  ASYNC_RESULT,
  type CallResult,
  callResult,
  isTime,
  replyEnd,
  startsTurnMessage,
  terminalYield,
} from "./omp-turn-rules";

export const MAIN_AGENT = "Main";

const REMEMBERED = 4_096;

interface Agent extends OmpLiveHeld {
  reason?: string;
  readonly calls: Set<string>;
  readonly progress: Map<string, OmpLiveProgress>;
  entries?: () => readonly unknown[] | undefined;
  openedAt?: () => number | undefined;
  entry?: (entryId: string) => unknown;
  readonly results: Map<string, CallResult>;
}

interface Serving {
  key: string;
  readonly number: number;
  readonly start: number;
  readonly owner: object;
  readonly calls: Set<string>;
  readonly progress: Map<string, OmpLiveProgress>;
  readonly agents: Map<string, Agent>;
  readonly earlierRuns: ReadonlyMap<string, number>;
  readonly forgotten: Set<string>;
}

interface LiveSub {
  readonly id: string;
  serving: Serving;
}

function mainOf(agent: OmpLiveAgent | undefined): string | undefined {
  return agent?.kind === "sub" ? undefined : (agent?.id ?? MAIN_AGENT);
}

export class OmpLiveRuns {
  #servings = 0;
  readonly #sessions = new Map<string, Serving>();
  readonly #mains = new Map<string, string>();
  readonly #listeners = new Set<(session: string, agent: string) => void>();
  readonly #kept = new EndedServings(REMEMBERED);
  readonly #records = new OmpLiveRecords(REMEMBERED, (session, id) => this.#held(session, id));
  readonly #begunBy = new WeakMap<object, Set<string>>();
  readonly #subs = new Set<LiveSub>();

  bind(changed: (session: string, agent: string) => void, loadedAt: number): OmpLiveBinding {
    const owner = {};
    const binder: OmpLiveBinder = {};
    let sub: LiveSub | undefined;
    let ownEntries: (() => readonly unknown[] | undefined) | undefined;
    let move:
      | {
          readonly from: string;
          readonly file?: string;
          readonly branch: boolean;
          readonly at: number;
          healedTo?: string;
        }
      | undefined;
    let role: "main" | "sub" | undefined;
    let mainId: string | undefined;
    let subSpawner: string | undefined;
    let ownOpenedAt: (() => number | undefined) | undefined;
    let ownEntry: ((entryId: string) => unknown) | undefined;
    const ownReads = (facts: Agent): void => {
      facts.entries = ownEntries;
      if (ownOpenedAt !== undefined) facts.openedAt = ownOpenedAt;
      facts.entry = ownEntry;
      facts.binding = binder;
      const last = facts.runs.at(-1);
      if (last !== undefined) last.binding ??= binder;
    };
    this.#listeners.add(changed);
    const served = (): LiveSub | undefined => {
      if (sub === undefined) return undefined;
      const now = this.#sessions.get(sub.serving.key);
      if (now === undefined || now === sub.serving) return sub;
      if (now.number < sub.serving.number) return undefined;
      const calls = sub.serving.agents.get(sub.id)?.calls ?? [];
      const facts = this.#agent(now.key, sub.id, subSpawner);
      if (facts === undefined) return undefined;
      for (const call of calls) rememberBounded(facts.calls, call, REMEMBERED);
      ownReads(facts);
      sub.serving = now;
      return sub;
    };
    const subFacts = (): Agent | undefined =>
      sub !== undefined && served() !== undefined ? sub.serving.agents.get(sub.id) : undefined;
    const moved = (
      agent: OmpLiveAgent | undefined,
      session: string,
      cancels: boolean,
      copies = false
    ): OmpLiveLeft | undefined => {
      const main = mainOf(agent);
      if (main === undefined) return undefined;
      const ended = move;
      move = undefined;
      const at = ended?.at ?? Date.now();
      const left = ended?.from || this.#mains.get(main);
      const kept = ended?.healedTo === session ? this.#sessions.get(session) : undefined;
      if (left !== undefined && left !== session && kept !== undefined) {
        this.#rekey(kept, left);
        for (const id of kept.agents.keys()) this.#notify(left, id);
      }
      if (left === session && this.#sessions.has(session)) return undefined;
      const leaving = left === undefined ? undefined : this.#sessions.get(left);
      if (copies && leaving !== undefined && left !== session) {
        if (ended?.file !== undefined) this.#kept.left(leaving.key, ended.file);
        this.#rekey(leaving, session);
        this.#mains.set(main, session);
        for (const id of leaving.agents.keys()) this.#notify(session, id);
        return undefined;
      }
      if (leaving !== undefined) this.#kept.end(leaving.key, leaving.start, at, ended?.file);
      const cancelled = left !== undefined && left !== session && cancels;
      if (cancelled) {
        const ids = this.#holders(left).flatMap((serving) => [...serving.agents.keys()]);
        this.#records.cut(left, at, ids);
      }
      this.#begin(session, main, owner, at);
      return cancelled ? { at, file: ended?.file, left } : undefined;
    };
    const firstStart = (): number => (this.#begunBy.has(owner) ? Date.now() : loadedAt);
    const mainServing = (session: string, main: string, heal: boolean): Serving | undefined => {
      if (move !== undefined) return this.#sessions.get(move.healedTo ?? move.from);
      return heal ? this.#serving(session, main, owner, firstStart()) : this.#sessions.get(session);
    };
    return {
      agentEnded: (agent, event) => {
        const own = served();
        if (own === undefined || mainOf(agent) !== undefined) return;
        const reply = event.messages?.findLast((message) => message.role === "assistant");
        const at = Number.isFinite(reply?.completedAt) ? Number(reply?.completedAt) : Date.now();
        const yielded = terminalYield(event.messages?.at(-1));
        this.#settled(own.serving, own.id, at, event.willContinue, reply, yielded);
      },
      agentStarted: (agent, session) => {
        const main = mainOf(agent);
        const own = served();
        if (main !== undefined) {
          if (move === undefined) this.#serving(session, main, owner, firstStart());
          else if (!move.branch && session === move.from) move = undefined;
        } else if (own !== undefined) {
          this.#started(own.serving, own.id, Date.now());
        }
      },
      beforeAgentStart: (agent, event) => {
        const facts = mainOf(agent) === undefined ? subFacts() : undefined;
        if (facts !== undefined) facts.reason = text(event.reason);
      },
      beforeSwitch: (agent, session, branch, at, file) => {
        if (mainOf(agent) !== undefined) move = { at, branch, file, from: session };
      },
      branched: (agent, session) => moved(agent, session, true),
      frame: (data, at, hostFile) => {
        if (role === "main") {
          const current = mainId === undefined ? undefined : this.#mains.get(mainId);
          this.#frame(undefined, data, at, { current, hostFile });
        }
        if (role !== "sub") return;
        const own = served();
        if (own !== undefined) this.#frame(own, data, at);
        else if (sub !== undefined) this.#endUnplaced(lifecycleFrame(data), at, sub.serving.key);
      },
      cut: (left, jobs) =>
        this.#kept.cut(
          left,
          jobs,
          (agent) => this.#sessions.get(left.left)?.agents.get(agent)?.runs.at(-1)?.first === false
        ),
      dropped: (session) => this.#drop(session),
      messageEnded: (agent, message) => {
        const facts = mainOf(agent) === undefined ? subFacts() : undefined;
        const own = served();
        if (facts === undefined || own === undefined || sub === undefined) return;
        if (this.#turnStarted(facts, own.serving, message)) this.#changedRun(own.serving, own.id);
        const delivered = fields(message);
        if (delivered?.role === "custom" && delivered.customType === ASYNC_RESULT) {
          this.#notify(own.serving.key, own.id);
        }
        const result = callResult(message);
        if (result === undefined) return;
        const heard = { ...result, at: result.at ?? Date.now() };
        rememberBoundedEntry(facts.results, result.toolCallId, heard, REMEMBERED);
        this.#notify(own.serving.key, own.id);
      },
      served: (agent, session) => {
        const main = mainOf(agent);
        if (main === undefined) return;
        const healed = this.#heal(session, main);
        this.#serving(session, main, owner, firstStart());
        if (move !== undefined && healed) move.healedTo = session;
      },
      sessionStarted: (agent, session, subagent, entries, openedAt, entry) => {
        role = subagent ? "sub" : "main";
        if (!subagent) {
          const main = mainOf(agent);
          mainId = main;
          if (main !== undefined) this.#begin(session, main, owner, loadedAt);
          return;
        }
        if (agent?.kind !== "sub" || agent.id === undefined) return;
        ownEntries = entries;
        ownOpenedAt = openedAt;
        ownEntry = entry;
        sub = this.#bound(agent.id, agent.parentId, ownReads);
        if (sub !== undefined) this.#subs.add(sub);
        subSpawner = sub?.serving.agents.get(sub.id)?.spawner;
      },
      stop: () => {
        const stoppedAt = Date.now();
        binder.stoppedAt = stoppedAt;
        this.#listeners.delete(changed);
        if (sub !== undefined) this.#subs.delete(sub);
        const own = served();
        const facts = subFacts();
        if (own !== undefined && facts !== undefined && facts.entries === ownEntries) {
          facts.entries = undefined;
          facts.entry = undefined;
          facts.results.clear();
          const open = this.#open(facts, own.serving);
          if (open !== undefined) {
            open.end = stoppedAt;
            open.state = "incomplete";
            open.stopped = true;
            this.#changedRun(own.serving, own.id);
          }
        }
        for (const [session, serving] of this.#sessions) {
          if (serving.owner === owner) this.#drop(session);
        }
        for (const session of this.#begunBy.get(owner) ?? []) {
          this.#kept.forget(session);
          this.#records.forget(session);
        }
        this.#begunBy.delete(owner);
      },
      switched: (agent, session, reason) =>
        reason === undefined
          ? undefined
          : moved(agent, session, reason === "new" || reason === "resume", reason === "fork"),
      toolEnded: (agent, session, { toolCallId }) => {
        const main = mainOf(agent);
        if (main !== undefined) {
          mainServing(session, main, false)?.progress.delete(toolCallId);
          return;
        }
        const facts = subFacts();
        const own = served();
        if (own === undefined || facts === undefined) return;
        facts.progress.delete(toolCallId);
        this.#notify(own.serving.key, own.id);
      },
      toolStarted: (agent, session, { toolCallId }) => {
        const main = mainOf(agent);
        if (main !== undefined) {
          const serving = mainServing(session, main, true);
          if (serving !== undefined) rememberBounded(serving.calls, toolCallId, REMEMBERED);
          return;
        }
        const facts = subFacts();
        const own = served();
        if (own === undefined || facts === undefined) return;
        rememberBounded(facts.calls, toolCallId, REMEMBERED);
        facts.results.delete(toolCallId);
        this.#notify(own.serving.key, own.id);
      },
      toolUpdated: (agent, session, { partialResult, toolCallId, toolName }) => {
        if (toolName !== "task") return;
        const progress = { at: Date.now(), partialResult, toolCallId, toolName };
        const main = mainOf(agent);
        if (main !== undefined) {
          mainServing(session, main, true)?.progress.set(toolCallId, progress);
          return;
        }
        const facts = subFacts();
        const own = served();
        if (own === undefined || facts === undefined) return;
        facts.progress.set(toolCallId, progress);
        this.#notify(own.serving.key, own.id);
      },
    };
  }

  source(session: string): OmpLiveSource {
    const facts = (id: string) => this.#sessions.get(session)?.agents.get(id);
    return {
      confirmed: (id, toolCallId) => facts(id)?.results.delete(toolCallId),
      entries: (id) => facts(id)?.entries?.(),
      entry: (id, entryId) => facts(id)?.entry?.(entryId),
      openedAt: (id) => facts(id)?.openedAt?.(),
      forgotten: (id) => {
        const serving = this.#sessions.get(session);
        if (serving === undefined) return;
        this.#release(serving, id);
        rememberBounded(serving.forgotten, id, REMEMBERED);
      },
      owned: (ids, rootCall, child, at) => {
        const serving = this.#sessions.get(session);
        if (serving === undefined) return false;
        if (rootCall !== undefined && serving.calls.has(rootCall)) return true;
        const own = child === undefined ? undefined : serving.agents.get(child);
        if (own?.runs.some((run) => run.serving === serving.number) === true) return true;
        if (at === undefined) return false;
        return ids.some(
          (id) =>
            id !== child &&
            this.#records.covers(this.#records.records(session, id), at, "owns", serving.number)
        );
      },
      progress: (agent) => {
        const serving = this.#sessions.get(session);
        const progress = agent === undefined ? serving?.progress : facts(agent)?.progress;
        return progress?.values() ?? [];
      },
      reported: (id) => facts(id)?.entries !== undefined,
      results: (id) => facts(id)?.results.values() ?? [],
      runs: (id) => {
        const serving = this.#sessions.get(session);
        const known = serving?.agents.get(id);
        if (serving === undefined || known === undefined) return undefined;
        return this.#records.rows(known, serving.number);
      },
      served: () => {
        const serving = this.#sessions.get(session);
        const current = [...this.#mains.values()].includes(session) ? serving : undefined;
        return {
          earlier: this.#kept.earlier(session),
          ran: (id, at, ownEnds) =>
            this.#records.covers(
              this.#records.records(session, id),
              at,
              "until",
              undefined,
              ownEnds
            ),
          start: current?.start ?? Number.POSITIVE_INFINITY,
        };
      },
      cutOf: (id, startTime) => this.#kept.cutOf(session, id, startTime),
      earlierEnd: (id) =>
        (facts(id)?.runs.length ?? 0) === 0 ? this.#records.kept(session, id) : undefined,
    };
  }

  #drop(session: string): void {
    const serving = this.#sessions.get(session);
    if (serving === undefined) return;
    this.#keepEnds(serving);
    this.#sessions.delete(session);
    for (const [main, served] of this.#mains) if (served === session) this.#mains.delete(main);
  }

  #keepEnds(serving: Serving): void {
    for (const [id, facts] of serving.agents) this.#keep(serving.key, id, facts);
  }

  #keep(session: string, id: string, facts: Agent): void {
    this.#records.keep(session, id, [...(facts.past ?? []), ...facts.runs]);
  }

  #changedRun(serving: Serving, id: string): void {
    const facts = serving.agents.get(id);
    if (facts !== undefined && this.#sessions.get(serving.key) !== serving) {
      this.#keep(serving.key, id, facts);
    }
    this.#notify(serving.key, id);
  }

  record(): {
    readonly sessions: readonly string[];
    readonly agents: readonly string[];
    readonly kept: readonly string[];
  } {
    const agents = [...this.#sessions].flatMap(([session, serving]) =>
      [...serving.agents.keys()].map((id) => `${session}:${id}`)
    );
    const kept = new Set([...this.#kept.sessions(), ...this.#records.sessions()]);
    return {
      agents: agents.sort(),
      kept: [...kept].sort(),
      sessions: [...this.#sessions.keys()].sort(),
    };
  }

  #begin(session: string, main: string, owner: object, start: number): Serving | undefined {
    if (session === "") return undefined;
    this.#servings += 1;
    const earlier = this.#sessions.get(session);
    if (earlier !== undefined) this.#keepEnds(earlier);
    const earlierRuns = new Map(earlier?.earlierRuns);
    for (const [id, facts] of earlier?.agents ?? []) {
      earlierRuns.set(id, facts.dropped + facts.runs.length);
    }
    const serving: Serving = {
      agents: new Map(),
      calls: new Set(),
      earlierRuns,
      forgotten: new Set(),
      key: session,
      number: this.#servings,
      owner,
      progress: new Map(),
      start,
    };
    const before = new Set<Serving>(earlier === undefined ? [] : [earlier]);
    for (const sub of this.#subs) if (sub.serving.key === session) before.add(sub.serving);
    for (const from of before) {
      for (const [id, facts] of from.agents) {
        const run = facts.runs.at(-1);
        if (run?.serving !== from.number || run.cut !== undefined || serving.agents.has(id)) {
          continue;
        }
        const runs = this.#records.records(session, id);
        const window = this.#records.windows(runs).find((each) => each.run === run.id);
        if (window?.owns !== Number.POSITIVE_INFINITY) continue;
        facts.dropped += facts.runs.length - 1;
        run.serving = serving.number;
        facts.runs.splice(0, facts.runs.length, run);
        serving.agents.set(id, facts);
      }
    }
    for (const sub of this.#subs) {
      const facts = sub.serving.agents.get(sub.id);
      if (facts !== undefined && before.has(sub.serving) && serving.agents.get(sub.id) === facts) {
        sub.serving = serving;
      }
    }
    this.#sessions.set(session, serving);
    this.#mains.set(main, session);
    this.#servedBy(owner).add(session);
    return serving;
  }

  #servedBy(owner: object): Set<string> {
    let served = this.#begunBy.get(owner);
    if (served === undefined) {
      served = new Set();
      this.#begunBy.set(owner, served);
    }
    return served;
  }

  #serving(session: string, main: string, owner: object, start: number): Serving | undefined {
    if (session === "") return undefined;
    this.#heal(session, main);
    const serving = this.#sessions.get(session) ?? this.#begin(session, main, owner, start);
    this.#mains.set(main, session);
    return serving;
  }

  #heal(session: string, main: string): boolean {
    const previous = this.#mains.get(main);
    const moved = previous === undefined ? undefined : this.#sessions.get(previous);
    if (session === "" || this.#sessions.has(session) || previous === session) return false;
    if (moved === undefined) return false;
    this.#rekey(moved, session);
    return true;
  }

  #rekey(serving: Serving, key: string): void {
    this.#kept.rekey(serving.key, key);
    this.#records.rekey(serving.key, key);
    this.#sessions.delete(serving.key);
    serving.key = key;
    this.#sessions.set(key, serving);
    this.#servedBy(serving.owner).add(key);
  }

  #bound(
    id: string,
    parentId: string | undefined,
    reads: (facts: Agent) => void
  ): LiveSub | undefined {
    if (parentId === undefined) return undefined;
    let session = this.#mains.get(parentId);
    let spawner: string | undefined;
    if (session === undefined) {
      for (const [served, serving] of this.#sessions) {
        if (!serving.agents.has(parentId)) continue;
        session = served;
        spawner = parentId;
        break;
      }
    }
    const serving = session === undefined ? undefined : this.#sessions.get(session);
    if (session === undefined || serving === undefined) return undefined;
    const facts = this.#agent(session, id, spawner);
    if (facts === undefined) return undefined;
    reads(facts);
    this.#notify(session, id);
    return { id, serving };
  }

  #started(serving: Serving, id: string, at: number): void {
    const facts = serving.agents.get(id);
    if (facts === undefined) return;
    const open = this.#open(facts, serving);
    const last = facts.runs.at(-1);
    if (open !== undefined) {
      open.source = "hook";
    } else if (
      facts.reason === "prompt" &&
      last?.serving === serving.number &&
      last.source === "hook" &&
      !last.framedEnd &&
      last.stopped !== true
    ) {
      last.yielded = last.parked === true ? last.end : undefined;
      last.end = undefined;
      last.state = undefined;
      last.parked = undefined;
    } else {
      this.#records.push(facts, facts.reason === undefined || facts.reason === "prompt", {
        framedEnd: false,
        serving: serving.number,
        source: "hook",
        start: at,
      });
    }
    facts.reason = undefined;
    this.#changedRun(serving, id);
  }

  #settled(
    serving: Serving,
    id: string,
    at: number,
    willContinue: unknown,
    reply: unknown,
    yielded: boolean
  ): void {
    if (willContinue === true) return;
    const facts = serving.agents.get(id);
    const run =
      (facts === undefined ? undefined : this.#open(facts, serving)) ??
      this.#records.wentOn(serving.key, id);
    const settled = Date.now();
    const state = replyEnd(reply) ?? "completed";
    if (run !== undefined) {
      run.end = at;
      run.settled = settled;
      run.state = state;
      run.parked = yielded || undefined;
      run.yielded = undefined;
      if (facts !== undefined) this.#records.list(facts, run);
    } else if (facts !== undefined && facts.runs.at(-1)?.serving !== serving.number) {
      this.#records.push(facts, false, {
        end: at,
        framedEnd: false,
        serving: serving.number,
        settled,
        source: "hook",
        state,
        ...(yielded && { parked: true }),
      });
    } else {
      return;
    }
    this.#changedRun(serving, id);
  }

  #turnStarted(facts: Agent, serving: Serving, message: unknown): boolean {
    const open = this.#open(facts, serving);
    const at = fields(message)?.timestamp;
    if (open === undefined || open.first || open.startRecorded === true || !isTime(at)) {
      return false;
    }
    if (!startsTurnMessage(message)) return false;
    open.startRecorded = true;
    open.start = at;
    return true;
  }

  #frame(
    sub: LiveSub | undefined,
    data: unknown,
    at: number,
    host: { readonly current?: string; readonly hostFile?: string } = {}
  ): void {
    const frame = lifecycleFrame(data);
    if (frame === undefined) return;
    const byCall = sub?.serving.key ?? this.#framedSession(frame);
    const besideHost = frame.parentFile !== undefined && frame.parentFile === host.hostFile;
    const byFile = byCall === undefined && besideHost ? host.current : undefined;
    const ends = FRAME_ENDS[frame.status] !== undefined;
    const forked = byFile === undefined || !ends ? undefined : this.#kept.leftSession(frame);
    if (forked !== undefined && forked !== byFile && this.#records.ending(forked, frame.id)) {
      this.#endUnplaced(frame, at, forked);
      return;
    }
    const session = byCall ?? byFile;
    const serving =
      sub?.serving ?? (session === undefined ? undefined : this.#sessions.get(session));
    if (session === undefined || serving === undefined) {
      this.#endUnplaced(frame, at);
      return;
    }
    const calls = sub === undefined ? serving.calls : serving.agents.get(sub.id)?.calls;
    const named = frame.parentToolCallId !== undefined && calls?.has(frame.parentToolCallId);
    const known = serving.agents.get(frame.id);
    const makes =
      named === true ||
      (byFile !== undefined && (!ends || this.#records.ending(session, frame.id) !== undefined));
    const facts = known ?? (makes ? this.#agent(session, frame.id, sub?.id) : undefined);
    if (facts === undefined) {
      if (sub !== undefined || serving.forgotten.has(frame.id)) {
        this.#endUnplaced(frame, at, session);
      }
      return;
    }
    const open = this.#open(facts, serving);
    const last = facts.runs.at(-1);
    const state = FRAME_ENDS[frame.status];
    if (state === undefined) {
      if (open !== undefined) return;
      this.#records.push(facts, named === true, {
        framedEnd: false,
        serving: serving.number,
        source: "frame",
        start: at,
      });
    } else {
      const run =
        open ??
        (last?.serving === serving.number && !last.framedEnd
          ? last
          : this.#records.ending(session, frame.id));
      if (run !== undefined) {
        this.#records.endRun(session, run, at, state);
        this.#records.list(facts, run);
      } else if (last?.serving !== serving.number) {
        this.#records.push(facts, named === true, {
          end: at,
          framedEnd: true,
          serving: serving.number,
          source: "frame",
          state,
        });
      } else {
        return;
      }
    }
    this.#changedRun(serving, frame.id);
  }

  #endUnplaced(frame: ReturnType<typeof lifecycleFrame>, at: number, session?: string): void {
    const state = frame === undefined ? undefined : FRAME_ENDS[frame.status];
    if (frame === undefined || state === undefined) return;
    const ends = session ?? this.#kept.leftSession(frame) ?? this.#kept.cutSession(frame, at);
    if (ends === undefined) return;
    this.#records.ended(ends, frame.id, at, state);
    this.#notify(ends, frame.id);
  }

  #holders(session: string): Serving[] {
    const servings = [this.#sessions.get(session), ...[...this.#subs].map((live) => live.serving)];
    return [...new Set(servings)].filter((serving) => serving?.key === session) as Serving[];
  }

  #held(session: string, id: string): Run[] {
    return this.#holders(session).flatMap((serving) => {
      const facts = serving.agents.get(id);
      return facts === undefined ? [] : [...(facts.past ?? []), ...facts.runs];
    });
  }

  #framedSession(frame: {
    readonly id: string;
    readonly parentToolCallId?: string;
  }): string | undefined {
    const call = frame.parentToolCallId;
    for (const [session, serving] of this.#sessions) {
      if (call === undefined ? serving.agents.has(frame.id) : serving.calls.has(call)) {
        return session;
      }
    }
    return undefined;
  }

  #agent(session: string, id: string, spawner: string | undefined): Agent | undefined {
    const serving = this.#sessions.get(session);
    if (serving === undefined || serving.forgotten.has(id)) return undefined;
    const known = serving.agents.get(id);
    if (known !== undefined) return known;
    const made: Agent = {
      calls: new Set(),
      dropped: serving.earlierRuns.get(id) ?? 0,
      progress: new Map(),
      results: new Map(),
      runs: [],
      spawner,
    };
    serving.agents.set(id, made);
    if (serving.agents.size > REMEMBERED) {
      for (const [old, facts] of serving.agents) {
        if (old === id || this.#open(facts, serving) !== undefined) continue;
        this.#release(serving, old);
        break;
      }
    }
    return made;
  }

  #release(serving: Serving, id: string): void {
    const released = serving.agents.get(id);
    if (released !== undefined) this.#keep(serving.key, id, released);
    serving.agents.delete(id);
    for (const [below, facts] of serving.agents) {
      if (facts.spawner === id) this.#release(serving, below);
    }
  }

  #open(facts: Agent, serving: Serving): Run | undefined {
    const last = facts.runs.at(-1);
    return last?.end === undefined && last?.serving === serving.number ? last : undefined;
  }

  #notify(session: string, agent: string): void {
    for (const listener of this.#listeners) listener(session, agent);
  }
}
