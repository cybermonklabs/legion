import {
  type AgentStreamStartedChild,
  type AgentStreamSubagentState,
  capAgentStreamLine,
} from "@legion/contracts";
import { AgentWork } from "@legion/pi-shared/agent-work";
import { rememberBoundedEntry } from "@legion/pi-shared/bounded-set";
import type { HostSessionStorage } from "@legion/pi-shared/pi-types";
import { childTitle } from "./omp-child-cards";
import {
  type ChildKeeper,
  type ChildTimes,
  type JobRecord,
  liveRunState,
  noteRuns,
  noteWork,
  progressState,
  recordSnapshots,
  snapshotChild,
  type WorkRecord,
} from "./omp-jobs";
import type { OmpLiveSource } from "./omp-live-source";
import { SessionFileCalls, type SessionSource, sessionStored } from "./omp-session-file";
import { text } from "./omp-tool-kinds";

const UNHELD_KEPT = 4_096;

type Listed = Extract<WorkRecord, { readonly kind: "listed" }>;

const madeTimes: ChildKeeper<ChildTimes>["make"] = (_id, _record, since) => ({ since });

interface UnheldWork {
  readonly work: AgentWork<ChildTimes>;
  readonly file: SessionFileCalls<ChildTimes>;
  stored: boolean;
}

interface UnheldChild {
  readonly toolCallId: string;
  readonly state: "pending" | "running";
  readonly at: number | undefined;
  made?: UnheldWork;
}

export interface UnheldChildrenHost {
  readonly held: (id: string) => AgentStreamSubagentState | undefined;
  readonly path: (id: string) => string | undefined;
  readonly source: (id: string) => SessionSource;
  readonly storage: () => HostSessionStorage | undefined;
  readonly live: OmpLiveSource;
  readonly mint: (body: string) => string | undefined;
  readonly moved: (toolCallId: string) => void;
  readonly changed: () => void;
}

export class UnheldChildren {
  readonly #host: UnheldChildrenHost;
  readonly #children = new Map<string, UnheldChild>();
  readonly #ends = new Map<
    string,
    { readonly job: Record<string, unknown>; readonly at: number | undefined }
  >();
  #listed: Listed | undefined;

  constructor(host: UnheldChildrenHost) {
    this.#host = host;
  }

  clear(): void {
    this.#children.clear();
    this.#ends.clear();
    this.#listed = undefined;
  }

  takeUp(listed: Listed): void {
    this.#listed = listed;
    for (const child of this.#children.values()) this.#remake(child);
  }

  keepEnds(record: JobRecord): void {
    for (const job of recordSnapshots(record)) {
      const id = snapshotChild(job);
      if (id === undefined || this.#host.held(id) !== undefined) continue;
      rememberBoundedEntry(this.#ends, id, { at: record.at, job }, UNHELD_KEPT);
      const child = this.#children.get(id);
      if (child !== undefined) this.#remake(child);
    }
  }

  started(
    id: string,
    entry: Record<string, unknown>,
    own: { readonly toolCallId: string | undefined; readonly at: number | undefined } | undefined
  ): AgentStreamStartedChild | undefined {
    const listed = progressState(entry.status);
    const known = this.#host.held(id);
    const listsOwn =
      known === undefined &&
      own?.toolCallId !== undefined &&
      (listed === "pending" || listed === "running");
    if (listsOwn && !this.#children.has(id)) {
      rememberBoundedEntry(
        this.#children,
        id,
        { at: own.at, state: listed, toolCallId: own.toolCallId },
        UNHELD_KEPT
      );
    }
    const unheld = listsOwn ? this.#made(id) : undefined;
    const state = known ?? unheld?.work.state(id)?.state ?? listed;
    if (state === undefined) return undefined;
    const agent = text(entry.agent);
    const stored = unheld === undefined ? state !== "pending" : unheld.stored;
    const transcript =
      own !== undefined && stored && this.#host.path(id) !== undefined
        ? this.#host.mint(JSON.stringify(["c", id]))
        : undefined;
    return {
      id,
      state,
      title: childTitle(entry, id),
      ...(agent && { agent: capAgentStreamLine(agent) }),
      ...(transcript && { transcript }),
    };
  }

  page(
    id: string,
    path: string
  ): {
    readonly file: SessionFileCalls<ChildTimes>;
    readonly state: () => AgentStreamSubagentState | undefined;
  } {
    const made = this.#made(id);
    if (made !== undefined) return { file: made.file, state: () => made.work.state(id)?.state };
    const work = new AgentWork<ChildTimes>({ turnStartedAt: () => undefined });
    const keeper = { make: madeTimes };
    const file = new SessionFileCalls(path, this.#host.source(id), work, keeper, [id]);
    return { file, state: () => this.#host.held(id) };
  }

  #made(id: string): UnheldWork | undefined {
    const child = this.#children.get(id);
    if (child === undefined || child.made !== undefined) return child?.made;
    const path = this.#host.path(id);
    if (path === undefined) return undefined;
    const { live } = this.#host;
    const keeper: ChildKeeper<ChildTimes> = {
      live: (each) => liveRunState(live.runs(each), live.reported(each)),
      make: madeTimes,
    };
    const work = new AgentWork<ChildTimes>({
      served: () => live.served(),
      turnStartedAt: () => undefined,
    });
    work.child(id, child.toolCallId, () => ({ since: child.at }), {
      at: child.at,
      startKnown: false,
      state: child.state,
    });
    const runs = live.runs(id);
    if (runs !== undefined) noteRuns(work, id, runs);
    const later = this.#ends.get(id);
    if (later !== undefined) {
      noteWork(work, { at: later.at, jobs: [later.job], kind: "jobs" }, keeper);
    }
    if (this.#listed !== undefined) noteWork(work, this.#listed, keeper);
    const made: UnheldWork = {
      file: new SessionFileCalls(path, this.#host.source(id), work, keeper, [id]),
      stored: false,
      work,
    };
    child.made = made;
    const current = () => child.made === made && this.#children.get(id) === child;
    void (async () => {
      const read = await made.file.read(current).catch(() => false);
      const storage = this.#host.storage();
      const stored =
        live.entries(id) !== undefined ||
        (storage !== undefined && (await sessionStored(storage, path)));
      if (!current() || (!read && !stored)) return;
      made.stored = stored;
      this.#host.moved(child.toolCallId);
      this.#host.changed();
    })();
    return made;
  }

  #remake(child: UnheldChild): void {
    delete child.made;
    this.#host.moved(child.toolCallId);
  }
}
