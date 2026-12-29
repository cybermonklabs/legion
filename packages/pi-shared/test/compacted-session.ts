import * as path from "node:path";
import type { AnySessionReducer, HostEntry, PiApi, SessionContext } from "../src/pi-types";
import { TestSessionHistoryNotLoadedError } from "./host-registry";
import { fullAnswer, resumedAnswer, type StoredState, storedState } from "./session-reducers";

type SessionManager = SessionContext["sessionManager"];

export const OLDER_ENTRIES_RULE =
  'this reads entries before the newest compaction; register a session reducer (rule "Read entries before the newest compaction through a session reducer" in packages/pi-shared/AGENTS.md)';

/**
 * A function that may load a resumed session's older entries, and read them after its load. An inline
 * hook handler has no name to give here: the read needs a function of its own.
 */
export interface OlderReadException {
  /** The function's file, from the repository's root. */
  readonly file: string;
  readonly reader: string;
  /** Why it cannot use a session reducer yet. */
  readonly why: string;
  /** What ends it. */
  readonly until: string;
}

const repository = path.resolve(import.meta.dir, "../../..");

function readerIn(stack: string | undefined): string {
  const frames = (stack ?? "").split("\n").slice(1);
  const reader = frames.find((frame) => frame.includes("/") && !frame.includes(import.meta.path));
  return (reader ?? "code with no stack").trim().replaceAll(`${repository}/`, "");
}

export interface CompactedSession {
  readonly sessionManager: SessionManager;
  readonly append: (entry: HostEntry) => void;
}

/**
 * A host with session reducers whose sessions each resume from their newest compaction: it holds
 * the entries from the compaction's cut on and the state of each registered reducer. A read of an
 * older entry throws the host's fence, as Oh My Pi's session manager does, and is kept in
 * `olderReads` with the code that asked, since the host catches what a hook throws. A load of the
 * older entries is kept there too: it costs each resume the whole transcript.
 */
export class CompactedSessionHost {
  readonly olderReads: string[] = [];
  /** The exceptions whose function loaded or read older entries, which `olderReads` leaves out. */
  readonly usedExceptions = new Set<OlderReadException>();
  /** The hook that runs now, named in `olderReads`. */
  hook = "load";
  readonly #reducers = new Map<string, AnySessionReducer>();
  readonly #exceptions: readonly OlderReadException[];

  constructor(exceptions: readonly OlderReadException[] = []) {
    this.#exceptions = exceptions;
  }

  readonly registration: Required<
    Pick<PiApi, "registerSessionReducer" | "registerCarryRule" | "sessionReducerReads">
  > = {
    sessionReducerReads: 1,
    registerSessionReducer: (reducer) => {
      this.#reducers.set(reducer.id, reducer as unknown as AnySessionReducer);
    },
    registerCarryRule: () => undefined,
  };

  #note(what: string): void {
    const { stack = "" } = new Error();
    const frames = stack.split("\n").map((frame) => frame.trim().replace(/^at (async )?/, ""));
    const exception = this.#exceptions.find(({ file, reader }) =>
      frames.some((frame) => frame.startsWith(`${reader} (`) && frame.includes(`/${file}:`))
    );
    if (exception !== undefined) this.usedExceptions.add(exception);
    else this.olderReads.push(`${this.hook}: ${what} ${readerIn(stack)}`);
  }

  #refuse(what: string): never {
    const fence = new TestSessionHistoryNotLoadedError(`${what}: ${OLDER_ENTRIES_RULE}`);
    this.olderReads.push(`${this.hook}: ${what} ${readerIn(fence.stack)}`);
    throw fence;
  }

  /** The session `sessionID`, whose one branch is `entries`, compacted with its cut at the entry `cut`. */
  resume(sessionID: string, entries: HostEntry[], cut: string): CompactedSession {
    const compactedAt = Date.now();
    const states = new Map<string, StoredState>();
    const cutAt = entries.findIndex((entry) => entry.id === cut);
    let loaded = false;
    const every = (what: string): readonly HostEntry[] => {
      if (!loaded) return this.#refuse(what);
      this.#note(`${what} after a load`);
      return [...entries];
    };
    const sessionManager: SessionManager = {
      getSessionId: () => sessionID,
      getSessionFile: () => `/tmp/${sessionID}.jsonl`,
      ensureOnDisk: async () => undefined,
      getLeafId: () => String(entries.at(-1)?.id),
      getEntry: (id) => {
        const index = entries.findIndex((entry) => entry.id === id);
        return index === -1 || index >= cutAt ? entries[index] : every(`getEntry("${id}")`)[index];
      },
      getBranch: () => every("getBranch()"),
      getEntries: () => every("getEntries()"),
      readReducer: (reducer, query, now = Date.now()) => {
        const stored = reducer as unknown as AnySessionReducer;
        if (this.#reducers.get(reducer.id) !== stored) {
          return this.#refuse(`readReducer("${reducer.id}"), which no plugin registered`);
        }
        if (loaded) return fullAnswer(reducer, entries, entries, now, query);
        const state =
          states.get(reducer.id) ??
          storedState(stored, entries, new Set(entries.map(({ id }) => id)), cut, compactedAt);
        states.set(reducer.id, state);
        return resumedAnswer(reducer, entries, entries, state, now, query);
      },
      isHistoryLoaded: () => loaded,
      loadHistory: async (reason = "no reason given") => {
        this.#note(`loadHistory("${reason}")`);
        loaded = true;
      },
    };
    return {
      sessionManager,
      append: (entry: HostEntry): void => {
        const id = `${sessionID}-${entries.length}`;
        entries.push({
          id,
          parentId: String(entries.at(-1)?.id),
          timestamp: new Date().toISOString(),
          ...entry,
        });
      },
    };
  }
}
