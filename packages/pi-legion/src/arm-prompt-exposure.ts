import { readFileSync } from "node:fs";
import { basename, dirname, isAbsolute, join } from "node:path";
import { BroadcastChannel, isMainThread } from "node:worker_threads";
import { grownWalk } from "@legion/pi-shared/grown-fold";
import { readOnce } from "@legion/pi-shared/read-once";
import { ANOTHER_ASSIGNEE, type TrialSeat } from "./vendor-base-trial";

const manifestSuffix = ".arms.json";

export const systemPromptArmsVariable = "LEGION_SYSTEM_PROMPT_ARMS_FILE";

interface AuthenticatedLaunch {
  readonly claimToken: string;
  readonly generation: number;
  readonly issue: string;
  readonly sessionID: string;
}

interface ArmExposure {
  readonly v: 1;
  readonly live: {
    readonly experiment: string;
    readonly arm: string;
    readonly issueKey: string;
    readonly intendedText: string;
    readonly surface: "system_prompt";
  };
}

export interface LaunchTrialPrompt {
  readonly arms: readonly ArmExposure[];
}

interface TrialRosterEntry {
  readonly id: string;
  readonly kind: string;
  readonly parentId?: string;
  readonly session: { readonly sessionManager: { getSessionId(): string } } | null;
}

interface TrialRoster {
  list(): readonly TrialRosterEntry[];
}

type ChildTrial =
  | {
      readonly kind: "verified";
      readonly rootSessionID: string;
      readonly arms: readonly ArmExposure[];
    }
  | { readonly kind: "unverified"; readonly rootSessionID?: string }
  | { readonly kind: "no-trial" };

const lookupChannel = "legion:trial-prompt:lookup:v1";

export class TrialPromptLineage {
  readonly #roots = new Map<string, LaunchTrialPrompt | undefined>();
  readonly #issues = new Map<string, string>();
  readonly #assignees = new Map<string, string | null>();
  #channel: BroadcastChannel | undefined;

  constructor(private readonly roster?: TrialRoster) {}

  register(rootSessionID: string, trial: LaunchTrialPrompt): void {
    this.#roots.set(rootSessionID, trial);
    this.#listen();
  }

  attach(rootSessionID: string): void {
    if (!this.#roots.has(rootSessionID)) this.#roots.set(rootSessionID, undefined);
    this.#listen();
  }

  registerIssue(rootSessionID: string, issueKey: string): void {
    this.#issues.set(rootSessionID, issueKey);
    this.#listen();
  }

  registerAssignee(issueKey: string, assignee: string | undefined): void {
    this.#assignees.set(issueKey, assignee ?? null);
    this.#listen();
  }

  #listen(): void {
    if (!isMainThread || !this.roster || this.#channel) return;
    this.#channel = new BroadcastChannel(lookupChannel);
    this.#channel.unref();
    this.#channel.onmessage = ({ data }: { data: unknown }) => {
      const request = recordOf(data);
      if (typeof request?.reply !== "string" || !/^[0-9a-f-]{36}$/.test(request.reply)) return;
      let resolved: unknown;
      if (request.want === "assignee") {
        if (typeof request.issueKey !== "string" || !this.#assignees.has(request.issueKey)) return;
        resolved = { assignee: this.#assignees.get(request.issueKey) };
      } else if (typeof request.sessionID !== "string") {
        return;
      } else if (request.want === "issue") {
        const issue = this.#issueOf(request.sessionID);
        if (issue === undefined) return;
        resolved = { issue };
      } else {
        resolved = this.#resolve(request.sessionID);
      }
      if (!resolved) return;
      const reply = new BroadcastChannel(`${lookupChannel}:${request.reply}`);
      try {
        reply.postMessage(resolved);
      } finally {
        reply.close();
      }
    };
  }

  forget(rootSessionID: string): void {
    this.#roots.delete(rootSessionID);
    const issue = this.#issues.get(rootSessionID);
    this.#issues.delete(rootSessionID);
    if (issue !== undefined && ![...this.#issues.values()].includes(issue))
      this.#assignees.delete(issue);
    if (this.#roots.size === 0 && this.#issues.size === 0 && this.#assignees.size === 0) {
      this.#channel?.close();
      this.#channel = undefined;
    }
  }

  async issueOf(sessionID: string, timeoutMs = 1_000): Promise<string | undefined> {
    if (isMainThread) return this.#issueOf(sessionID);
    if (!sessionID) return undefined;
    const answer = recordOf(await this.#ask({ sessionID, want: "issue" }, timeoutMs));
    return typeof answer?.issue === "string" ? answer.issue : undefined;
  }

  async assigneeOf(issueKey: string, timeoutMs = 1_000): Promise<string | null | undefined> {
    if (isMainThread) return this.#assignees.get(issueKey);
    const answer = recordOf(await this.#ask({ issueKey, want: "assignee" }, timeoutMs));
    if (answer === undefined || !("assignee" in answer)) return undefined;
    return typeof answer.assignee === "string" ? answer.assignee : null;
  }

  #issueOf(sessionID: string): string | undefined {
    if (!this.roster || !sessionID) return undefined;
    const root = this.#issues.has(sessionID)
      ? sessionID
      : rootSessionOf(sessionID, this.roster.list());
    return root === undefined ? undefined : this.#issues.get(root);
  }

  async #ask(request: Record<string, string>, timeoutMs: number): Promise<unknown> {
    const reply = crypto.randomUUID();
    const receive = new BroadcastChannel(`${lookupChannel}:${reply}`);
    const send = new BroadcastChannel(lookupChannel);
    const { promise, resolve } = Promise.withResolvers<unknown>();
    const clock = setTimeout(() => resolve(undefined), timeoutMs);
    receive.onmessage = ({ data }) => resolve(data);
    try {
      send.postMessage({ ...request, reply });
      return await promise;
    } finally {
      clearTimeout(clock);
      send.close();
      receive.close();
    }
  }

  soleRootSessionID(): string | undefined {
    let root: string | undefined;
    for (const [id, trial] of this.#roots) {
      if (!trial) continue;
      if (root !== undefined) return undefined;
      root = id;
    }
    return root;
  }

  async resolveChild(
    sessionID: string,
    timeoutMs = 1_000,
    late?: { readonly signal: AbortSignal; readonly onReply: (answer: ChildTrial) => void }
  ): Promise<ChildTrial | undefined> {
    if (late?.signal.aborted) return undefined;
    if (isMainThread) return this.#resolve(sessionID);
    if (!sessionID) return undefined;
    const reply = crypto.randomUUID();
    const receive = new BroadcastChannel(`${lookupChannel}:${reply}`);
    receive.unref();
    const { promise, resolve } = Promise.withResolvers<ChildTrial | undefined>();
    let timedOut = false;
    let closed = false;
    const finish = (answer: ChildTrial | undefined) => {
      if (closed) return;
      closed = true;
      clearTimeout(clock);
      receive.close();
      late?.signal.removeEventListener("abort", abort);
      resolve(answer);
    };
    const abort = () => finish(undefined);
    const clock = setTimeout(() => {
      timedOut = true;
      if (late) resolve(undefined);
      else finish(undefined);
    }, timeoutMs);
    receive.onmessage = ({ data }) => {
      if (closed) return;
      const answer = data as ChildTrial | undefined;
      finish(answer);
      if (timedOut && answer) late?.onReply(answer);
    };
    late?.signal.addEventListener("abort", abort, { once: true });
    const send = new BroadcastChannel(lookupChannel);
    try {
      send.postMessage({ sessionID, reply });
    } catch (error) {
      finish(undefined);
      throw error;
    } finally {
      send.close();
    }
    return promise;
  }

  #resolve(sessionID: string): ChildTrial | undefined {
    if (!this.roster || this.#roots.size === 0) return undefined;
    const child = this.child(sessionID, this.roster.list());
    if (child?.kind === "verified") {
      return { kind: "verified", rootSessionID: child.rootSessionID, arms: child.trial.arms };
    }
    if (child?.kind === "unverified") {
      const rootSessionID = this.soleRootSessionID();
      return rootSessionID === undefined ? child : { ...child, rootSessionID };
    }
    return child;
  }

  child(
    sessionID: string,
    roster: readonly TrialRosterEntry[]
  ):
    | {
        readonly kind: "verified";
        readonly rootSessionID: string;
        readonly trial: LaunchTrialPrompt;
      }
    | { readonly kind: "unverified" }
    | { readonly kind: "no-trial" }
    | undefined {
    if (this.#roots.size === 0 || !sessionID) return undefined;
    const own = roster.filter(
      (entry) => entry.session?.sessionManager.getSessionId() === sessionID
    );
    if (own.length !== 1 || own[0]?.kind !== "sub") return undefined;
    const seen = new Set([own[0].id]);
    let current = own[0];
    while (
      current.kind === "sub" &&
      current.parentId !== undefined &&
      !seen.has(current.parentId)
    ) {
      const parents = roster.filter((entry) => entry.id === current.parentId);
      const parent = parents[0];
      if (parents.length !== 1 || !parent) break;
      if (parent.kind === "main") {
        if (!parent.session) break;
        const rootSessionID = parent.session.sessionManager.getSessionId();
        if (!this.#roots.has(rootSessionID)) return undefined;
        const trial = this.#roots.get(rootSessionID);
        return trial === undefined
          ? { kind: "no-trial" }
          : { kind: "verified", rootSessionID, trial };
      }
      current = parent;
      seen.add(current.id);
    }
    for (const trial of this.#roots.values()) {
      if (trial) return { kind: "unverified" };
    }
    return undefined;
  }
}

export function rootSessionOf(
  sessionID: string,
  roster: readonly TrialRosterEntry[]
): string | undefined {
  const own = roster.filter((entry) => entry.session?.sessionManager.getSessionId() === sessionID);
  if (own.length !== 1 || own[0]?.kind !== "sub") return undefined;
  const seen = new Set([own[0].id]);
  let current = own[0];
  while (current.parentId !== undefined && !seen.has(current.parentId)) {
    const parents = roster.filter((entry) => entry.id === current.parentId);
    const parent = parents[0];
    if (parents.length !== 1 || !parent) return undefined;
    if (parent.kind === "main") return parent.session?.sessionManager.getSessionId();
    if (parent.kind !== "sub") return undefined;
    current = parent;
    seen.add(current.id);
  }
  return undefined;
}

const lineageKey = Symbol.for("@legion/pi-legion/authenticated-trial-prompts");
const registries = globalThis as typeof globalThis & {
  [lineageKey]?: WeakMap<object, TrialPromptLineage>;
};

export function trialLineageFor(roster: TrialRoster): TrialPromptLineage {
  registries[lineageKey] ??= new WeakMap();
  const lineages = registries[lineageKey];
  let lineage = lineages.get(roster);
  if (!lineage) {
    lineage = new TrialPromptLineage(roster);
    lineages.set(roster, lineage);
  }
  return lineage;
}

function recordOf(value: unknown): Record<string, unknown> | undefined {
  return typeof value === "object" && value !== null && !Array.isArray(value)
    ? (value as Record<string, unknown>)
    : undefined;
}

const journalData = readOnce((entry) => ({ data: Reflect.get(entry, "data") as unknown }));

const trialJournal = grownWalk((entry) => {
  const row = recordOf(entry);
  return row?.type === "custom" && row.customType === "experiments" ? journalData(row) : undefined;
});

export function hasPreparedTrialPolicy(entries: readonly unknown[]): boolean {
  return trialJournal(entries).some((row) => {
    const data = recordOf(row.data);
    const live = recordOf(data?.live);
    return (
      data?.v === 1 &&
      live?.surface === "system_prompt" &&
      typeof live.experiment === "string" &&
      typeof live.arm === "string" &&
      typeof live.issueKey === "string" &&
      typeof live.intendedText === "string" &&
      !("intendedArm" in live)
    );
  });
}

export function ranOnVendorBase(entries: readonly unknown[]): boolean {
  return trialJournal(entries).some((row) => {
    const live = recordOf(recordOf(row.data)?.live);
    return live?.transform === "vendor-base" && live.status === "applied";
  });
}

export function hasTrialJournalEntry(entries: readonly unknown[], data: unknown): boolean {
  return trialJournal(entries).some((row) => Bun.deepEquals(row.data, data));
}

export function latestVendorBaseRecord(entries: readonly unknown[]): unknown {
  return trialJournal(entries).findLast(
    (row) => recordOf(recordOf(row.data)?.live)?.transform === "vendor-base"
  )?.data;
}

export function tookPartInVendorBase(
  entries: readonly unknown[],
  seat: TrialSeat
): boolean | undefined {
  const decided = trialJournal(entries)
    .map((row) => recordOf(recordOf(row.data)?.live))
    .findLast(
      (live) =>
        live?.transform === "vendor-base" &&
        live.experiment === seat.experiment &&
        live.issueKey === seat.issueKey &&
        (typeof live.arm === "string" || live.detail === ANOTHER_ASSIGNEE)
    );
  if (decided?.detail === ANOTHER_ASSIGNEE) return false;
  return decided?.arm === seat.arm ? true : undefined;
}

export function readLaunchTrialPrompt(
  manifestPath: string,
  bootTokenPath: string,
  launch: AuthenticatedLaunch
): LaunchTrialPrompt | undefined {
  if (!isAbsolute(bootTokenPath) || !/^[a-z0-9-]+$/.test(launch.claimToken)) return undefined;
  const bootName = basename(bootTokenPath);
  const promptName =
    bootName === launch.claimToken
      ? `${launch.claimToken}-system-prompt.md`
      : bootName === "LEGION_BOOT_TOKEN" &&
          basename(dirname(bootTokenPath)) === `g${launch.generation}`
        ? "system-prompt.md"
        : undefined;
  if (promptName === undefined) return undefined;
  const promptPath = join(dirname(bootTokenPath), promptName);
  if (manifestPath !== `${promptPath}${manifestSuffix}`) return undefined;
  const manifest = recordOf(JSON.parse(readFileSync(manifestPath, "utf8")));
  if (
    manifest?.claim !== launch.claimToken ||
    manifest.generation !== launch.generation ||
    manifest.issue !== launch.issue ||
    !Array.isArray(manifest.arms)
  )
    return undefined;
  const arms: readonly unknown[] = manifest.arms;
  const records: ArmExposure[] = [];
  const seen = new Set<string>();
  for (const candidate of arms) {
    const { experiment, arm, text } = recordOf(candidate) ?? {};
    if (
      typeof experiment !== "string" ||
      typeof arm !== "string" ||
      !/^[a-zA-Z0-9_-]+$/.test(experiment) ||
      !/^[a-zA-Z0-9_-]+$/.test(arm) ||
      typeof text !== "string" ||
      seen.has(experiment)
    ) {
      throw new Error("invalid system prompt arm");
    }
    seen.add(experiment);
    records.push({
      v: 1,
      live: {
        experiment,
        arm,
        issueKey: launch.issue,
        intendedText: text,
        surface: "system_prompt",
      },
    });
  }
  return records.length === 0 ? undefined : { arms: records };
}
