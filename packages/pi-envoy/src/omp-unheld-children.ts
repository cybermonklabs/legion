// The children a result of the session's own lists that the session's work keeps no facts of, one
// behind a compaction's cut that a restore read no record of: each with no end there has a work of
// its own, which decides its row's state and its page's calls alike.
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

/** How many such children are kept, with a later job snapshot of each, as many as the session's
 *  work remembers of the children it forgot. */
const UNHELD_KEPT = 4_096;

/** The host's list at a take-up, which the work of each such child takes up too. */
type Listed = Extract<WorkRecord, { readonly kind: "listed" }>;

/** What a work of a child's own keeps of each child its records name: when the record that named
 *  it was written (`ChildKeeper.make`). */
const madeTimes: ChildKeeper<ChildTimes>["make"] = (_id, _record, since) => ({ since });

/** A work of its own of one such child, and its own file read into that work. */
interface UnheldWork {
  readonly work: AgentWork<ChildTimes>;
  readonly file: SessionFileCalls<ChildTimes>;
  /** Whether a stored file, or a binding of this process, holds its own session. */
  stored: boolean;
}

/** One such child: the call whose result lists it, the state and time of that result, and its
 *  work, made at the first ask after it went. */
interface UnheldChild {
  readonly toolCallId: string;
  readonly state: "pending" | "running";
  readonly at: number | undefined;
  made?: UnheldWork;
}

/** What the children read of the session's reader. */
export interface UnheldChildrenHost {
  /** The state the session's work gives the child `id`; undefined for one it keeps no facts of
   *  and remembers no state of. */
  readonly held: (id: string) => AgentStreamSubagentState | undefined;
  /** The key of the child `id`'s own session beside the session's; undefined where the session
   *  has none. */
  readonly path: (id: string) => string | undefined;
  /** Where the child `id`'s own session is read. */
  readonly source: (id: string) => SessionSource;
  readonly storage: () => HostSessionStorage | undefined;
  readonly live: OmpLiveSource;
  /** `AgentStreamPublisher.mintCursor` of the session's publisher. */
  readonly mint: (body: string) => string | undefined;
  /** The result of the call `toolCallId` is to be drawn again (`takeRedraws`). */
  readonly moved: (toolCallId: string) => void;
  /** The records changed outside any host event. */
  readonly changed: () => void;
}

/**
 * Each child a result of the session's own lists with no end that the session's work keeps no
 * facts of, with a work of its own: the child, the runs this process's events gave it, the newest
 * job snapshot of it a later record of the session gave (`keepEnds`), the newest take-up's list
 * (`takeUp`), and its own file, read into that work, give its state there as they give a child the
 * session's work holds, and its page is read from that one work. A later snapshot or take-up makes
 * the work anew at its next ask, and has the call that lists the child drawn again.
 */
export class UnheldChildren {
  readonly #host: UnheldChildrenHost;
  readonly #children = new Map<string, UnheldChild>();
  /** Of each child the session's work keeps no facts of, the newest job snapshot a later record
   *  of the session gave, an `async-result` or a `wait` result, with that record's time. */
  readonly #ends = new Map<
    string,
    { readonly job: Record<string, unknown>; readonly at: number | undefined }
  >();
  #listed: Listed | undefined;

  constructor(host: UnheldChildrenHost) {
    this.#host = host;
  }

  /** Lets go of every child and of what was kept for them, as a restore reads the records anew. */
  clear(): void {
    this.#children.clear();
    this.#ends.clear();
    this.#listed = undefined;
  }

  /** The host listed its jobs at a take-up (`listed`): the work of each child is made anew to take
   *  it up, and the call that lists the child is drawn again. */
  takeUp(listed: Listed): void {
    this.#listed = listed;
    for (const child of this.#children.values()) this.#remake(child);
  }

  /** Keeps each job snapshot the session's record `record` carries that names a child the
   *  session's work keeps no facts of. */
  keepEnds(record: JobRecord): void {
    for (const job of recordSnapshots(record)) {
      const id = snapshotChild(job);
      if (id === undefined || this.#host.held(id) !== undefined) continue;
      rememberBoundedEntry(this.#ends, id, { at: record.at, job }, UNHELD_KEPT);
      const child = this.#children.get(id);
      if (child !== undefined) this.#remake(child);
    }
  }

  /**
   * The child `id` as the progress `entry` of a result that lists it gives it, the release's own
   * record of its row: in the state the session's work gives it where it still knows it; and where
   * it is the session's own child (`own`, the call that lists it and the time of its result), one
   * that has no end there in the state its work of its own gives it, with the cursor of its own
   * rows where its file is stored.
   */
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

  /** The page of the child `id`'s own session at `path`, one the session's work keeps no facts
   *  of: its file, read into its work of its own where a result lists it with no end there (`file`),
   *  and the state of the child that page reads its calls with once they are read (`state`); for
   *  any other such child, its file read into a work no one else reads and the state the
   *  session's work remembers of it. */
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

  /** The work of its own of the child `id` and its file, made where it was not, with its own file
   *  read once into it, after which the call that lists it is drawn again; undefined for a child
   *  no result listed so, and one with no key. */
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

  /** Lets go of the work of `child`, to make it anew at its next ask, and has its call drawn
   *  again. */
  #remake(child: UnheldChild): void {
    delete child.made;
    this.#host.moved(child.toolCallId);
  }
}
