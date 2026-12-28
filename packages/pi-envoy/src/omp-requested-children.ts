import { readdirSync } from "node:fs";
import path from "node:path";
import type { AgentWork } from "@legion/pi-shared/agent-work";
import type { HostSessionStorage } from "@legion/pi-shared/pi-types";
import type { ChildKeeper, ChildTimes, OpenTaskCall } from "./omp-jobs";
import { childSessionKey } from "./omp-session-file";

const RESERVED_IDS = ["local", "btw-history", "annotation-drafts", "url-search"];

const ADVISOR_ID = "__advisor";

export interface RequestedChildrenHost {
  readonly storage: () => HostSessionStorage | undefined;
  readonly generation: () => number;
  readonly found: () => void;
  readonly looking: () => () => void;
}

export class RequestedChildren<T extends ChildTimes> {
  readonly #work: AgentWork<T>;
  readonly #host: RequestedChildrenHost;
  readonly #claimed = new Set<string>();

  constructor(work: AgentWork<T>, host: RequestedChildrenHost) {
    this.#work = work;
    this.#host = host;
  }

  clear(): void {
    this.#claimed.clear();
  }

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

  async #look(
    storage: HostSessionStorage,
    folder: string,
    parentFile: string,
    scope: readonly string[],
    keeper: ChildKeeper<T>,
    asks: readonly { readonly call: OpenTaskCall; readonly key: string; readonly name: string }[],
    current: () => boolean
  ): Promise<void> {
    let sessions: Set<string>;
    let names: string[];
    try {
      await storage.refresh?.({ dirs: [folder] });
      if (!current()) return;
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
