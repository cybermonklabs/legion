// The children an open `task` call requested that no record names, found by the file the release
// gives each beside its parent's session, as the release names them.
import { readdirSync } from "node:fs";
import path from "node:path";
import type { AgentWork } from "@legion/pi-shared/agent-work";
import type { HostSessionStorage } from "@legion/pi-shared/pi-types";
import type { ChildKeeper, ChildTimes, OpenTaskCall } from "./omp-jobs";
import { childSessionKey } from "./omp-session-file";

/** The entries a session's folder holds beside its subagents' files, which no id the release
 *  gives a top-level session's subagent may name in any letter case (`RESERVED_AGENT_IDS`,
 *  `session/artifacts-dir-entries.ts:16-21` at the pinned release). */
const RESERVED_IDS = ["local", "btw-history", "annotation-drafts", "url-search"];

/** The advisor's transcript stem, which no subagent id at any depth may name in any letter case
 *  (`task/output-manager.ts:65-68`). */
const ADVISOR_ID = "__advisor";

/** What looking for requested children reads of the session's reader. */
export interface RequestedChildrenHost {
  /** The session's own storage, which holds its subagents' sessions. */
  readonly storage: () => HostSessionStorage | undefined;
  /** Moves on at each stop of the reader, so a look begun before it keeps nothing. */
  readonly generation: () => number;
  /** A look kept a child. */
  readonly found: () => void;
  /** A look begins: what ends it, once `found` began the reads of the children it kept. */
  readonly looking: () => () => void;
}

/**
 * Keeps each child an open `task` call requests and no record names: a foreground child, whose
 * call registers no job and whose progress no file keeps (`task/index.ts:2098`,
 * `session/agent-session.ts:6286-6289` at the pinned release), so once its process ended only the
 * call's arguments and the child's own file name it. That file lies beside its parent's, at the
 * first id the release gives the name that nothing in the parent's folder took in any letter case,
 * a result's markdown or another child's session, keeping the request's own case: the name, then
 * `-2`, `-3`, after the spawner's id and a dot for a child's own call
 * (`task/output-manager.ts:102-145`). A session stored at that id in that case makes the child,
 * which the file's read starts and the take-up ends (`AgentWork.child`), and an id another
 * spelling took is another child's; a free id with no session never ran. A call whose work the
 * records give already is left as they give it, and each call and name is looked for once.
 */
export class RequestedChildren<T extends ChildTimes> {
  readonly #work: AgentWork<T>;
  readonly #host: RequestedChildrenHost;
  /** Each open `task` call and name a child was looked for under. */
  readonly #claimed = new Set<string>();

  constructor(work: AgentWork<T>, host: RequestedChildrenHost) {
    this.#work = work;
    this.#host = host;
  }

  /** Looks again for every call and name, as a restore reads the records anew. */
  clear(): void {
    this.#claimed.clear();
  }

  /** Looks for the children `calls`, the open `task` calls of the file of `scope`, request beside
   *  `parentFile`, keeping each as `keeper` keeps it. */
  claim(
    scope: readonly string[],
    parentFile: string | undefined,
    keeper: ChildKeeper<T>,
    calls: readonly OpenTaskCall[]
  ): void {
    const storage = this.#host.storage();
    if (storage === undefined || parentFile === undefined || !parentFile.endsWith(".jsonl")) {
      return;
    }
    const folder = parentFile.slice(0, -".jsonl".length);
    const asks = calls
      .filter((call) => this.#work.callStatus(call.toolCallId) === undefined)
      .flatMap((call) =>
        call.names.map((name) => ({ call, key: JSON.stringify([call.toolCallId, name]), name }))
      )
      .filter(({ key }) => !this.#claimed.has(key));
    if (asks.length === 0) return;
    for (const { key } of asks) this.#claimed.add(key);
    const generation = this.#host.generation();
    const current = () => generation === this.#host.generation();
    const looked = this.#host.looking();
    void this.#look(storage, folder, parentFile, scope, keeper, asks, current).finally(looked);
  }

  /** Lists `folder`, beside `parentFile`, and keeps each child `asks` requests that a session
   *  there is stored at, while `current` says the reader has not stopped since the look began. */
  async #look(
    storage: HostSessionStorage,
    folder: string,
    parentFile: string,
    scope: readonly string[],
    keeper: ChildKeeper<T>,
    asks: readonly { readonly call: OpenTaskCall; readonly key: string; readonly name: string }[],
    current: () => boolean
  ): Promise<void> {
    // A failed listing finds nothing and lets the next look ask again: the release's file
    // storage rethrows any fault but a missing folder (`session/session-storage.ts:2166-2178`),
    // and it ends its process at an unhandled rejection (`utils/src/postmortem.ts:861-873`).
    let sessions: Set<string>;
    let names: string[];
    try {
      await storage.refresh?.({ dirs: [folder] });
      if (!current()) return;
      // Read with the storage's own listing, both synchronous, so the look ends within the turns
      // the storage's reads take, as each read of a child's file does.
      try {
        names = readdirSync(folder);
      } catch {
        names = [];
      }
      sessions = new Set(
        storage.listFilesSync(folder, "*.jsonl").map((key) => path.basename(key, ".jsonl"))
      );
    } catch {
      for (const { key } of asks) this.#claimed.delete(key);
      return;
    }
    const spawner = scope.at(-1);
    const prefix = spawner === undefined ? "" : `${spawner}.`;
    // Every name the folder holds, a result's markdown or a session, by its first segment after
    // the spawner's id in any letter case, as the release reserves it.
    const markdowns = names.flatMap((file) => (file.endsWith(".md") ? [file.slice(0, -3)] : []));
    const taken = new Set<string>();
    for (const name of [...sessions, ...markdowns]) {
      if (name.slice(0, prefix.length).toLowerCase() !== prefix.toLowerCase()) continue;
      const segment = name.slice(prefix.length).split(".")[0];
      if (segment) taken.add(segment.toLowerCase());
    }
    const reserved = new Set(spawner === undefined ? [...RESERVED_IDS, ADVISOR_ID] : [ADVISOR_ID]);
    const held = new Set(this.#work.children().map((child) => child.id.toLowerCase()));
    let kept = false;
    for (const { call, name } of asks) {
      for (let suffix = 1; ; suffix += 1) {
        const segment = suffix === 1 ? name : `${name}-${suffix}`;
        const id = `${prefix}${segment}`;
        if (childSessionKey(parentFile, id) === undefined) break;
        if (reserved.has(segment.toLowerCase()) || held.has(id.toLowerCase())) continue;
        if (this.#work.state(id) !== undefined) continue;
        if (!sessions.has(id)) {
          if (taken.has(segment.toLowerCase())) continue;
          held.add(id.toLowerCase());
          break;
        }
        held.add(id.toLowerCase());
        this.#work.child(id, call.toolCallId, () => keeper.make(id, {}, call.at), {
          at: call.at,
          scope,
          startKnown: false,
          state: "pending",
        });
        kept = true;
        break;
      }
    }
    if (kept && current()) this.#host.found();
  }
}
