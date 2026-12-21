import { createHash, randomUUID } from "node:crypto";
import { mkdirSync, readdirSync, readFileSync, rmSync } from "node:fs";
import { join } from "node:path";
import { DISPATCH_KEY_PATTERN } from "@legion/contracts";
import {
  DispatchGoalHolderSchema,
  DispatchGoalObjectiveSchema,
  type RenderInboundResult,
} from "@legion/envoy-client/delivery";
import type { DispatchClient } from "@legion/envoy-client/dispatch-http";
import { sessionStateRoot, writeAtomically } from "@legion/envoy-client/dispatch-session-directory";
import { messageFor } from "@legion/envoy-client/errors";
import { z } from "zod";

export const GOAL_CONTEXT_HEADER = "[Dispatch goal context]";
export const GOAL_CONTEXT_DEADLINE_MS = 8000;
const LIMIT = 10_000;
const ITEM_LIMIT = 200;

const Goal = z.object({
  goal_id: z.string().min(1),
  issue: z.string().regex(DISPATCH_KEY_PATTERN),
  holder: DispatchGoalHolderSchema,
  ended_at: z.string().nullish(),
  objective: DispatchGoalObjectiveSchema,
});
export type DispatchGoal = z.infer<typeof Goal>;

const Goals = z.object({
  goals: z.array(
    z.object({
      goal: Goal,
      relation: z.enum(["holder", "item_holder"]),
      item_ids: z.array(z.string()).nullish(),
    })
  ),
});
const Item = z.object({
  item_id: z.string(),
  block_id: z.string().nullish(),
  kind: z.enum(["owner", "legion"]),
  title: z.string(),
  state: z.string().nullish(),
  task_state: z.string().nullish(),
  holder_session: z.string().nullish(),
  waits_on: z
    .object({ kind: z.enum(["ask", "issue", "pull_request", "time"]), ref: z.string().nullish() })
    .nullish(),
  check_at: z.string().nullish(),
  removed_at: z.string().nullish(),
});
const Items = z.object({
  items: z.array(Item).nullable(),
  closed: z.object({ done: z.int().nonnegative(), dropped: z.int().nonnegative() }),
});
const GoalAnswer = z.object({ goal: Goal.nullable() });
const IssueItems = Items.extend({ goal: Goal.nullable() });
const StoredGoal = z.object({ goal: Goal, data: Items, read_at: z.string() });
const GoalCache = z.array(StoredGoal);
type StoredGoal = z.infer<typeof StoredGoal>;

export interface GoalContext {
  readonly text: string;
  readonly read_at: string;
  readonly stale: boolean;
}

function oneLine(text: string): string {
  return text.replace(/[\s\p{Cc}\p{Cf}]+/gu, " ").trim();
}

function cut(text: string, limit: number): string {
  if (text.length <= limit) return text;
  let end = Math.max(0, limit - 1);
  const last = text.charCodeAt(end - 1);
  if (last >= 0xd800 && last <= 0xdbff) end--;
  return `${text.slice(0, end)}…`;
}

function itemLine(item: z.infer<typeof Item>, issue: string | undefined): string {
  const block = cut(oneLine(item.block_id || item.item_id), 48);
  const from = issue === undefined ? "" : ` (${cut(oneLine(issue), 20)})`;
  const start = `- ${block}${from}: `;
  const state = cut(oneLine(item.state || item.task_state || "state not reported"), 19);
  const holder = cut(oneLine(item.holder_session || "unassigned"), 38);
  const wait =
    item.waits_on === null || item.waits_on === undefined
      ? ""
      : ` | waits on ${item.waits_on.kind} ${cut(oneLine(item.waits_on.ref ?? ""), 42)}`;
  const check = item.check_at ? ` | check ${cut(oneLine(item.check_at), 28)}` : "";
  const details = ` | ${state}${item.removed_at ? ", removed" : ""} | ${holder}`;
  const end = details + cut(wait + check, ITEM_LIMIT - start.length - details.length - 15);
  return start + cut(oneLine(item.title), ITEM_LIMIT - start.length - end.length) + end;
}

function render(
  snapshots: readonly StoredGoal[],
  sessionId: string,
  failure?: string
): GoalContext | undefined {
  const [first] = snapshots;
  if (first === undefined) return undefined;
  let readAt = first.read_at;
  let done = 0;
  let dropped = 0;
  const own: string[] = [];
  const others: string[] = [];
  const objectives: string[] = [];
  let objectiveLength = 0;
  for (const { goal, data, read_at } of snapshots) {
    if (read_at < readAt) readAt = read_at;
    const { title, spec, plan_link } = goal.objective;
    const read =
      snapshots.length > 1 ? `\nItems: \`dispatch goal read --issue ${goal.issue}\`` : "";
    const heading = `${goal.issue}: ${cut(oneLine(title), 350)}\nSpec: ${cut(oneLine(spec.link), 300)}\nPlan: ${cut(oneLine(plan_link), 300)}${read}`;
    if (objectiveLength + heading.length + 2 <= 4000) {
      objectives.push(heading);
      objectiveLength += heading.length + 2;
    }
    done += data.closed.done;
    dropped += data.closed.dropped;
    for (const item of data.items ?? []) {
      const state = item.state || item.task_state;
      if (
        !item.removed_at &&
        (state === "done" || state === "dropped" || state === "stopped" || state === "left")
      ) {
        continue;
      }
      const lines = item.holder_session === sessionId ? own : others;
      lines.push(itemLine(item, snapshots.length > 1 ? goal.issue : undefined));
    }
  }
  const omittedGoals = snapshots.length - objectives.length;
  const header = [
    GOAL_CONTEXT_HEADER,
    `Read at ${readAt}${failure === undefined ? "" : " (stale)"}`,
    ...objectives,
  ];
  if (omittedGoals) header.push(`${omittedGoals} more goals.`);
  if (failure !== undefined)
    header.push(`Dispatch goal read failed: ${cut(oneLine(failure), 300)}`);
  const command = snapshots.length === 1 ? first.goal.issue : "ISSUE";
  const ending = `; ${done} done, ${dropped} dropped. Run \`dispatch goal read --issue ${command}\` for ${snapshots.length === 1 ? "the full list" : "each issue's full list"}.`;
  const total = own.length + others.length;
  const lines = [header.join("\n")];
  let length = lines[0]?.length ?? 0;
  let shown = 0;
  const reserved = `\n${total} more${ending}`.length;
  items: for (const group of [own, others]) {
    for (const line of group) {
      if (length + 1 + line.length + reserved > LIMIT) break items;
      lines.push(line);
      length += line.length + 1;
      shown++;
    }
  }
  lines.push(`${total - shown} more${ending}`);
  return { text: lines.join("\n"), read_at: readAt, stale: failure !== undefined };
}

// Oh My Pi can load workspace dependencies separately for the caller and the shared reader.
// Comparing a client error to another copy of its constructor would miss a genuine 404.
function isAbsent(error: unknown): boolean {
  return (
    typeof error === "object" &&
    error !== null &&
    (!("fromDispatch" in error) || error.fromDispatch !== false) &&
    (("status" in error && error.status === 404) || ("code" in error && error.code === "NO_ROUTE"))
  );
}

function isDenied(error: unknown): boolean {
  return (
    typeof error === "object" &&
    error !== null &&
    (!("fromDispatch" in error) || error.fromDispatch !== false) &&
    "status" in error &&
    (error.status === 401 || error.status === 403)
  );
}

export async function readSessionGoals(
  client: DispatchClient | undefined,
  sessionId: string
): Promise<DispatchGoal[]> {
  if (client === undefined || !sessionId) return [];
  try {
    const { goals } = Goals.parse(await client.getSessionGoals(sessionId));
    return goals.map(({ goal }) => goal).filter(({ ended_at }) => !ended_at);
  } catch (error) {
    if (isAbsent(error)) return [];
    throw error;
  }
}

export async function reportLocalGoalEnd(
  client: DispatchClient | undefined,
  goalId: string,
  body: {
    readonly session_id: string;
    readonly kind: "complete" | "drop";
    readonly host_goal_id: string;
  }
): Promise<void> {
  if (client === undefined) throw new Error("This session has no Dispatch configuration");
  await client.recordGoalLocalEnd(goalId, body);
}

export function goalDelivery(rendered: RenderInboundResult): RenderInboundResult["goalDelivery"] {
  return rendered.goalDelivery;
}

interface GoalScope {
  readonly server: string;
  readonly sessionId: string;
  readonly issue?: string | undefined;
  readonly cacheDir?: string | undefined;
}

const CACHE_FILE = /^\d{20}\.\d{3}-[a-f0-9-]{36}\.json$/;

function goalCache({ server, sessionId, issue, cacheDir }: GoalScope) {
  const key = JSON.stringify([server.replace(/\/+$/, ""), sessionId, issue ?? ""]);
  const directory = join(
    cacheDir ?? join(sessionStateRoot(process.env), "goal-context"),
    createHash("sha256").update(key).digest("hex")
  );
  const files = (): string[] => {
    try {
      return readdirSync(directory)
        .filter((name) => CACHE_FILE.test(name))
        .sort();
    } catch {
      return [];
    }
  };
  return {
    load(): StoredGoal[] {
      let latest = files().at(-1);
      while (latest !== undefined) {
        try {
          return GoalCache.parse(JSON.parse(readFileSync(join(directory, latest), "utf8")));
        } catch {
          const next = files().at(-1);
          if (next === latest) return [];
          latest = next;
        }
      }
      return [];
    },
    store(startedAt: number, rows: readonly StoredGoal[]): void {
      // The read that started later wins even if its files were written in the other order.
      // An empty answer also needs a file: a superseded read must not revive a revoked goal.
      const stamp = startedAt.toFixed(3).padStart(24, "0");
      try {
        mkdirSync(directory, { recursive: true, mode: 0o700 });
        writeAtomically(join(directory, `${stamp}-${randomUUID()}.json`), JSON.stringify(rows));
        for (const older of files().slice(0, -1)) rmSync(join(directory, older), { force: true });
      } catch {
        // This request still has its result when the host cannot write its state directory.
      }
    },
  };
}

export function cachedGoalContext(
  input: GoalScope & { readonly failure: string }
): GoalContext | undefined {
  return render(goalCache(input).load(), input.sessionId, input.failure);
}

export async function goalContext(input: {
  readonly client: DispatchClient | undefined;
  readonly sessionId: string;
  readonly issue?: string;
  readonly cacheDir?: string;
}): Promise<GoalContext | undefined> {
  const { client, sessionId, issue, cacheDir } = input;
  if (client === undefined || sessionId === "") return undefined;
  const startedAt = performance.timeOrigin + performance.now();
  const cache = goalCache({ server: client.goalCacheScope, sessionId, issue, cacheDir });
  let previous: StoredGoal[] | undefined;
  const saved = () => (previous ??= cache.load());
  const snapshots: StoredGoal[] = [];
  let failure: string | undefined;
  let confirmed = false;
  const reads: Promise<DispatchGoal[]>[] = [];
  if (issue !== undefined) {
    reads.push(
      client.getIssueGoal(issue).then((answer) => {
        const { goal } = GoalAnswer.parse(answer);
        return goal !== null && !goal.ended_at && goal.issue === issue ? [goal] : [];
      })
    );
  }
  reads.push(
    readSessionGoals(client, sessionId).then((goals) =>
      goals.filter((goal) => goal.issue !== issue)
    )
  );
  const goals = new Map<string, DispatchGoal>();
  for (const [index, read] of (await Promise.allSettled(reads)).entries()) {
    if (read.status === "fulfilled") {
      confirmed = true;
      for (const goal of read.value) goals.set(goal.goal_id, goal);
    } else if (isAbsent(read.reason) || isDenied(read.reason)) {
      confirmed = true;
    } else {
      failure ??= messageFor(read.reason);
      const launchRead = issue !== undefined && index === 0;
      for (const row of saved()) {
        if ((row.goal.issue === issue) === launchRead) snapshots.push(row);
      }
    }
  }
  for (const read of await Promise.all(
    [...goals.values()].map(async (goal) => {
      try {
        const { goal: current, ...data } = IssueItems.parse(await client.getIssueItems(goal.issue));
        if (current?.goal_id !== goal.goal_id || current.issue !== goal.issue || current.ended_at)
          return {};
        return { snapshot: { goal: current, data, read_at: new Date().toISOString() } };
      } catch (error) {
        if (isAbsent(error) || isDenied(error)) return {};
        return {
          failure: messageFor(error),
          snapshot: saved().find((row) => row.goal.goal_id === goal.goal_id),
        };
      }
    })
  )) {
    if (read.snapshot !== undefined) snapshots.push(read.snapshot);
    failure ??= read.failure;
  }
  if (confirmed) cache.store(startedAt, snapshots);
  return render(snapshots, sessionId, failure);
}
