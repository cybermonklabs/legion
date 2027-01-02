import { parseBlockFragment } from "@legion/contracts/dispatch-block-ref";
import { lazySchema } from "@legion/contracts/lazy-schema";
import type { LegionGoalState } from "@legion/contracts/legion-api";
import { everyRow } from "@legion/contracts/whole-list";
import type { RouteAnswer } from "@legion/envoy-client/dispatch-http";
import { dispatchDocumentRef, dispatchIssueRef } from "@legion/envoy-client/dispatch-owner";
import { messageFor } from "@legion/envoy-client/errors";
import { z } from "zod";
import { LegionDaemonApiError, type LegionDaemonClient, type StateReader } from "./daemon-client";

const GOAL_CONTEXT_MARKER = "Legion runtime: goal context";
export const GOAL_CONTEXT_LIMIT = 8_000;
export const GOAL_CONTEXT_CAPS = {
  head: 600,
  summary: 1500,
  outcome: 800,
  unlinked: 1000,
  unreadable: 400,
};

export type GoalContextInput = {
  readonly root: string;
  readonly state: LegionGoalState;
  readonly dispatch: { readRoute(path: string): Promise<RouteAnswer> };
  readonly now: () => number;
  /**
   * Why the plans and tasks of the root's tree could not be read. Where it is set, `state` holds the
   * root's goal alone, and the context names this reason where the plans, the unlinked requirements
   * and the open tasks would stand.
   */
  readonly tasksUnreadable?: string;
  readonly byCommand?: boolean;
};

// The goal view of the root's tree writes exactly this refusal, a 502 with no code, where it cannot
// take the tree's plans and tasks from Dispatch (goalStateRoute in
// packages/daemon/internal/api/state_route.go, whose test holds its body to this text). Beside it
// the daemon names the cause, `reason`, which the client's error carries into its message. A proxy's
// 502, and a 502 the daemon codes, are no such refusal. A body that is not the daemon's refusal
// shape never has this detail, so the detail alone tells the refusal from such a body.
const GOAL_TASKS_REFUSED = "goal task state unavailable";

function goalTasksRefused(error: unknown): boolean {
  return (
    error instanceof LegionDaemonApiError &&
    error.status === 502 &&
    error.code === undefined &&
    error.detail === GOAL_TASKS_REFUSED
  );
}

/**
 * Reads the goal view of the root's tree for the goal context. The daemon's goal view refuses with
 * 502 where it cannot take the tree's plans and tasks from Dispatch: an issue imported into
 * Dispatch's task workflow has no other copy of them than the stale one the import read. That
 * refusal says nothing about the goal, so the root's own record supplies the goal, and the refusal,
 * with the cause the daemon names in it, becomes the reason the context gives in place of the plans
 * and tasks. Any other failure, another 502 included, fails the read as before.
 */
export async function readGoalState(
  daemon: Pick<LegionDaemonClient, "goalState" | "record">,
  reader: StateReader,
  root: string
): Promise<Pick<GoalContextInput, "state" | "tasksUnreadable">> {
  try {
    return { state: await daemon.goalState(reader) };
  } catch (error) {
    if (!goalTasksRefused(error)) throw error;
    const goal = (await daemon.record(root, { reader }))?.goal;
    return {
      state: { issues: goal === undefined ? {} : { [root]: { goal } } },
      tasksUnreadable: messageFor(error),
    };
  }
}

export type GoalContextRead =
  | { readonly kind: "closed" }
  | { readonly kind: "read"; readonly text: string; readonly at: string }
  // The goal, the approved spec and the last goal check, with the reason the plans and tasks could
  // not be read in their place: a reader shows it, and reads again rather than keep it as read.
  | {
      readonly kind: "partial";
      readonly text: string;
      readonly at: string;
      readonly reason: string;
    }
  | { readonly kind: "failed"; readonly reason: string };

export const OMITTED_PARTS = ["tasks", "headlines", "unlinked"] as const;
export type OmittedPart = (typeof OMITTED_PARTS)[number];

type Line = { readonly key: string; readonly text: string };
type Lines = Readonly<Record<OmittedPart, readonly Line[]>>;
type GoalBoard = {
  readonly specVersion: number;
  readonly specSlug: string;
  readonly summary: string | undefined;
  readonly plans: readonly {
    readonly key: string;
    readonly slug: string;
    readonly version: number;
  }[];
  readonly outcome: string;
  readonly lines: Lines;
  readonly unreadable: string | undefined;
  // Dispatch selects no plan for the root, an issue imported into Dispatch's task workflow: the root
  // has no plan and runs no task, not even the default one.
  readonly rootUnplanned: boolean;
};

const versionNumber = /* @__PURE__ */ lazySchema("goalContextVersionNumber", () =>
  z.number().int().positive()
);
const reviewPage = /* @__PURE__ */ lazySchema("goalContextReviewPage", () =>
  z.object({
    items: z
      .array(
        z.object({
          id: z.string().min(1),
          version: versionNumber,
          state: z.enum(["approved", "changes_requested"]),
          kind: z.string(),
          actor: z.object({ kind: z.string(), id: z.string() }),
        })
      )
      .nullable(),
    total: z.number().int().nonnegative(),
  })
);
const issueSpec = /* @__PURE__ */ lazySchema("goalContextIssueSpec", () =>
  z.object({ primary_artifact_id: z.string().min(1) })
);
const savedText = /* @__PURE__ */ lazySchema("goalContextSavedText", () =>
  z.object({ selected_version: z.object({ number: versionNumber }), markdown: z.string() })
);
const versionDocument = /* @__PURE__ */ lazySchema("goalContextVersionDocument", () =>
  savedText.extend({
    slug: z.string().min(1),
    blocks: z.array(
      z.object({
        id: z.string().min(1),
        type: z.string(),
        from: z.number().int().nonnegative(),
        to: z.number().int().nonnegative(),
        attributes: z.array(z.object({ name: z.string(), value: z.unknown() })).optional(),
      })
    ),
  })
);
const goalCheckRows = /* @__PURE__ */ lazySchema("goalContextGoalCheckRows", () =>
  z.object({
    items: z
      .array(
        z.object({
          id: z.string().min(1),
          slug: z.string(),
          version: versionNumber.optional(),
          markdown: z.string(),
          unsettled: z.boolean(),
        })
      )
      .nullable(),
  })
);

const epochStart = "0001-01-01T00:00:00Z";
const decoder = new TextDecoder();
const encoder = new TextEncoder();
const goalCheckSlug = "goal-check-md";
const goalSentence =
  "Deliver the approved spec as fast as possible without compromising its goals.";
const order = (a: string, b: string) => (a < b ? -1 : a > b ? 1 : 0);

function characters(text: string): number {
  let count = 0;
  for (const _ of text) count += 1;
  return count;
}

async function json<T>(input: GoalContextInput, path: string, schema: z.ZodType<T>): Promise<T> {
  const value = await input.dispatch.readRoute(path);
  if (value.status < 200 || value.status > 299) {
    throw new Error(`Dispatch answered HTTP ${value.status} for ${path}`);
  }
  if (!("payload" in value)) throw new Error(`Dispatch did not return JSON for ${path}`);
  const parsed = schema.safeParse(value.payload);
  if (!parsed.success) throw new Error(`Dispatch returned an unexpected shape for ${path}`);
  return parsed.data;
}

async function approvedSpec(input: GoalContextInput, issuePath: string) {
  const { primary_artifact_id: id } = await json(
    input,
    `${issuePath}?exclude=artifacts`,
    issueSpec
  );
  const reviews = await everyRow(
    ({ limit, offset }) =>
      json(input, `${artifactPath(id)}/reviews?limit=${limit}&offset=${offset}`, reviewPage),
    (review) => review.id,
    `The reviews of ${input.root}'s spec kept changing while they were read`
  );
  const decided = new Set<number>();
  let version = 0;
  for (const review of reviews) {
    if (
      review.actor.kind !== "user" ||
      review.actor.id === "" ||
      review.kind !== "person" ||
      decided.has(review.version)
    )
      continue;
    decided.add(review.version);
    if (review.state === "approved") version = Math.max(version, review.version);
  }
  if (version === 0) throw new Error(`Dispatch holds no standing approval of ${input.root}'s spec`);
  return readDocument(input, id, version);
}

function artifactPath(id: string): string {
  return `/api/v2/artifacts/${encodeURIComponent(id)}`;
}

async function readVersion<T extends z.output<typeof savedText>>(
  input: GoalContextInput,
  id: string,
  version: number,
  include: string,
  schema: z.ZodType<T>
): Promise<T> {
  const path = `${artifactPath(id)}?version=${version}&include=${include}`;
  const read = await json(input, path, schema);
  if (read.selected_version.number !== version)
    throw new Error(`Dispatch returned another version for ${path}`);
  return read;
}

async function readDocument(input: GoalContextInput, id: string, version: number) {
  const read = await readVersion(input, id, version, "text,blocks", versionDocument);
  return { number: version, slug: read.slug, markdown: read.markdown, blocks: read.blocks };
}

function section(markdown: string, title: string): string | undefined {
  let start: number | undefined;
  let level = 0;
  let fence: string | undefined;
  for (const match of markdown.matchAll(/^ {0,3}((?:`{3,}|~{3,}|#{1,6}(?=[ \t]|$)))([^\n]*)$/gm)) {
    const [, mark = "", rest = ""] = match;
    if (fence !== undefined) {
      if (mark[0] === fence[0] && mark.length >= fence.length && rest.trim() === "")
        fence = undefined;
    } else if (!mark.startsWith("#")) {
      fence = mark;
    } else if (start !== undefined && mark.length <= level) {
      return markdown.slice(start, match.index).trim();
    } else if (start === undefined && rest.replace(/[ \t]+#+[ \t]*$/, "").trim() === title) {
      start = match.index + match[0].length;
      level = mark.length;
    }
  }
  return start === undefined ? undefined : markdown.slice(start).trim();
}

async function lastOutcome(input: GoalContextInput, issuePath: string): Promise<string> {
  const { items } = await json(
    input,
    `${issuePath}/artifacts?slug=${goalCheckSlug}&include=text`,
    goalCheckRows
  );
  const live = items?.find(({ slug }) => slug === goalCheckSlug);
  if (live?.version === undefined) return "No goal check yet.";
  const saved = live.unsettled
    ? await readVersion(input, live.id, live.version, "text", savedText)
    : live;
  return (
    section(saved.markdown, "Outcome") ||
    `goal-check.md version ${live.version} has no Outcome section.`
  );
}

function headlines(spec: Awaited<ReturnType<typeof readDocument>>): Line[] {
  const encoded = encoder.encode(spec.markdown);
  return spec.blocks
    .filter((item) => item.type === "requirement")
    .map(({ id, from, to }) => {
      const body = decoder.decode(encoded.subarray(from, to));
      const statement = body
        .slice(body.indexOf("\n") + 1)
        .replace(/\n:::\s*$/, "")
        .trimStart();
      const bold = /^(\*\*|__)(.+?)\1/.exec(statement);
      const label = bold?.[2];
      const prose = statement.slice(bold?.[0].length ?? 0).trimStart();
      const firstSentence = /^[^\n]+?(?:[.?!](?=\s|$)|(?=\n|$))/.exec(prose)?.[0] ?? "";
      const headline =
        label !== undefined && !/^R\d+\.?$/.test(label)
          ? label
          : [label, firstSentence].filter(Boolean).join(" ");
      return { key: id, text: `- ${id}: ${headline || "No headline in this version."}` };
    });
}

function age(instant: number, now: number): string {
  const minutes = Math.max(0, Math.floor((now - instant) / 60_000));
  const [n, unit] =
    minutes >= 1440
      ? [Math.floor(minutes / 1440), "day"]
      : minutes >= 60
        ? [Math.floor(minutes / 60), "hour"]
        : [minutes, "minute"];
  return `${n} ${unit}${n === 1 ? "" : "s"}`;
}

async function collect(input: GoalContextInput, now: number): Promise<GoalBoard> {
  const issuePath = `/api/v2/issues/${encodeURIComponent(input.root)}`;
  // Where the plans and tasks could not be read, the state holds the root's goal alone: no plan or
  // task enters the context, and no requirement counts as linked or unlinked.
  const unreadable = input.tasksUnreadable;
  const keys =
    unreadable !== undefined
      ? []
      : Object.keys(input.state.issues).sort((a, b) =>
          a === input.root ? -1 : b === input.root ? 1 : order(a, b)
        );
  const plans: { key: string; document: string; version: number }[] = [];
  const ordered: (Line & { id: string; millis: number; fractional: string })[] = [];
  for (const key of keys) {
    const issue = input.state.issues[key];
    if (issue === undefined || (key !== input.root && issue.tree !== input.root)) continue;
    const plan = issue.plan;
    if (plan?.document) {
      if (plan.version === undefined)
        throw new Error(`The daemon did not name the selected plan version on ${key}`);
      plans.push({ key, document: plan.document, version: plan.version });
    }
    for (const task of issue.tasks ?? []) {
      if (task.state === "done" || task.state === "left") continue;
      if (task.id === undefined || task.state === undefined)
        throw new Error(`The daemon did not name an open task or its state on ${key}`);
      const id = `${key}/${task.id}`;
      const at = task.lastMovedAt ?? epochStart;
      const millis = Date.parse(at);
      const fractional = (/\.(\d+)/.exec(at)?.[1] ?? "").padEnd(9, "0");
      const movement =
        task.lastMovedAt === undefined ? "never moved" : `moved ${age(millis, now)} ago`;
      ordered.push({
        key: `${at},${id}`,
        id,
        millis,
        fractional,
        text: `- ${id}: ${task.state}; worker ${task.workerInTurn === true ? "working" : "not working"}; ${movement}`,
      });
    }
  }
  const [spec, outcome, planVersions] = await Promise.all([
    approvedSpec(input, issuePath),
    lastOutcome(input, issuePath),
    Promise.all(
      plans.map(async ({ key, document, version }) => ({
        key,
        ...(await readDocument(input, document, version)),
      }))
    ),
  ]);
  const linked = new Set<string>();
  const specRef = `${dispatchIssueRef(input.root)}/spec`;
  const specArtifact = dispatchDocumentRef(input.root, encodeURIComponent(spec.slug));
  for (const plan of planVersions) {
    for (const item of plan.blocks) {
      if (item.type !== "plan_task") continue;
      const serves = item.attributes?.find(({ name }) => name === "serves")?.value;
      if (typeof serves !== "string") continue;
      for (const value of serves.split(/\s+/)) {
        const hash = value.indexOf("#b-");
        const holder = value.slice(0, hash);
        if (hash < 0 || (holder !== specRef && holder !== specArtifact)) continue;
        const ref = parseBlockFragment(value.slice(hash + 3));
        if (ref !== undefined) linked.add(ref.block);
      }
    }
  }
  ordered.sort(
    (a, b) => a.millis - b.millis || order(a.fractional, b.fractional) || order(a.id, b.id)
  );
  const requirements = headlines(spec);
  const lines: Lines = {
    tasks: ordered,
    headlines: requirements,
    unlinked: unreadable !== undefined ? [] : requirements.filter((item) => !linked.has(item.key)),
  };
  return {
    specVersion: spec.number,
    specSlug: spec.slug,
    summary: section(spec.markdown, "Summary"),
    plans: planVersions.map(({ key, slug, number: version }) => ({ key, slug, version })),
    outcome,
    lines,
    unreadable,
    rootUnplanned:
      unreadable === undefined && input.state.issues[input.root]?.noPlanSelected === true,
  };
}

const omittedNames: Readonly<Record<OmittedPart, string>> = {
  tasks: "task lines",
  headlines: "requirement headlines",
  unlinked: "unlinked requirements",
};

const commandReads: Readonly<Record<OmittedPart, string>> = {
  tasks: "read each issue's tasks with `dispatch steps --issue <issue>`",
  headlines: "read them in the spec above with `dispatch doc-read --ref <spec>`",
  unlinked:
    "compare the spec's requirements with the `serves` of each task in the plans above, which `dispatch doc-read --ref <plan>` prints",
};

function omission(
  part: OmittedPart,
  lines: readonly Line[],
  shown: number,
  byCommand: boolean
): string {
  if (shown === lines.length) return "";
  const left = `${lines.length - shown} ${omittedNames[part]} left out`;
  if (byCommand) return `${left}: ${commandReads[part]}`;
  const last = lines[shown - 1];
  return `${left}: run the legion tool's read_goal_context with part "${part}"${last === undefined ? "" : ` and after ${JSON.stringify(last.key)}`}`;
}

function clippedText(title: string, text: string, cap: number, link: string): string {
  const head = `## ${title}\n`;
  if (characters(head) + characters(text) <= cap) return head + text;
  const tail = `\n… rest: ${link}`;
  const room = cap - characters(head) - characters(tail);
  let unit = 0;
  let end = 0;
  for (const codePoint of text) {
    if (unit === room) break;
    unit += 1;
    end += codePoint.length;
  }
  return head + text.slice(0, end).trimEnd() + tail;
}

function fitLines(
  title: string,
  lines: readonly Line[],
  part: OmittedPart,
  room: number,
  byCommand: boolean
) {
  const heading = `## ${title}`;
  const widths = lines.map(({ text }) => characters(text) + 1);
  let width = characters(heading) + widths.reduce((sum, n) => sum + n, 0);
  let shown = lines.length;
  let note: string;
  do {
    note = omission(part, lines, shown, byCommand);
    const empty = lines.length === 0 ? "\nNone." : "";
    const tail = note === "" ? "" : part === "unlinked" ? `\n… rest: ${note}` : `\n\n${note}`;
    if (shown === 0 || width + characters(empty) + characters(tail) <= room) break;
    shown -= 1;
    width -= widths[shown] ?? 0;
  } while (shown >= 0);
  const body = lines
    .slice(0, shown)
    .map(({ text }) => text)
    .join("\n");
  return {
    shown,
    note: part === "unlinked" ? "" : note,
    text: `${heading}${body ? `\n${body}` : lines.length === 0 ? "\nNone." : ""}${part === "unlinked" && note ? `\n… rest: ${note}` : ""}`,
  };
}

function render(root: string, read: GoalBoard, byCommand: boolean) {
  const { lines, specSlug, specVersion, plans, unreadable } = read;
  const link = dispatchIssueRef(root);
  const specLink = `${dispatchDocumentRef(root, encodeURIComponent(specSlug))}@v${specVersion}`;
  const outcomeLink = dispatchDocumentRef(root, goalCheckSlug);
  const mandatory = [
    GOAL_CONTEXT_MARKER,
    goalSentence,
    `Approved spec version: ${specVersion}`,
    `Spec: ${specLink}`,
    `Goal check: ${outcomeLink}`,
    unreadable === undefined
      ? `${lines.headlines.length} requirements; ${lines.unlinked.length} unlinked; ${lines.tasks.length} open tasks`
      : `${lines.headlines.length} requirements; the plans, unlinked requirements and open tasks could not be read`,
  ];
  // An imported root that Dispatch selects no plan for runs no task at all, so it does not get the
  // default task's sentence: that would name work that does not run.
  if (read.rootUnplanned)
    mandatory.push(`Dispatch selects no plan for ${root} yet; the root runs no task.`);
  else if (unreadable === undefined && plans[0]?.key !== root)
    mandatory.push("The root runs the default task: no plan document, no links.");
  const planLinks = plans.map(
    ({ key, slug, version }) =>
      `Plan: ${dispatchDocumentRef(key, encodeURIComponent(slug))}@v${version}`
  );
  const rest = `… rest: ${link}`;
  let head = mandatory.join("\n");
  for (const [i, planLink] of planLinks.entries()) {
    const more = i + 1 < planLinks.length ? `\n${rest}` : "";
    if (characters(`${head}\n${planLink}${more}`) > GOAL_CONTEXT_CAPS.head) {
      head += `\n${rest}`;
      break;
    }
    head += `\n${planLink}`;
  }
  const summary = clippedText(
    "Summary",
    read.summary || "No summary in the approved spec.",
    GOAL_CONTEXT_CAPS.summary,
    specLink
  );
  const outcome = clippedText(
    "Last goal-check outcome",
    read.outcome,
    GOAL_CONTEXT_CAPS.outcome,
    outcomeLink
  );
  // Where the plans and tasks could not be read, the unlinked and task parts name the reason, so the
  // reader never takes an empty list for a real one.
  const missing = `Could not be read: ${unreadable}`;
  const unlinked =
    unreadable === undefined
      ? fitLines(
          "Unlinked requirements",
          lines.unlinked,
          "unlinked",
          GOAL_CONTEXT_CAPS.unlinked,
          byCommand
        )
      : {
          shown: 0,
          note: "",
          text: clippedText("Unlinked requirements", missing, GOAL_CONTEXT_CAPS.unreadable, link),
        };
  const room =
    GOAL_CONTEXT_LIMIT -
    characters(head) -
    characters(summary) -
    characters(outcome) -
    characters(unlinked.text) -
    10;
  let headlines = fitLines(
    "Requirement headlines",
    lines.headlines,
    "headlines",
    Number.POSITIVE_INFINITY,
    byCommand
  );
  const tasks =
    unreadable === undefined
      ? fitLines(
          "Open plan tasks and their state",
          lines.tasks,
          "tasks",
          room - characters(headlines.text),
          byCommand
        )
      : {
          shown: 0,
          note: "",
          text: clippedText(
            "Open plan tasks and their state",
            missing,
            GOAL_CONTEXT_CAPS.unreadable,
            link
          ),
        };
  if (
    characters(headlines.text) +
      characters(tasks.text) +
      (tasks.note ? characters(tasks.note) + 2 : 0) >
    room
  ) {
    headlines = fitLines(
      "Requirement headlines",
      lines.headlines,
      "headlines",
      room - characters(tasks.text) - (tasks.note ? characters(tasks.note) + 2 : 0),
      byCommand
    );
  }
  const parts = [head, summary, headlines.text, unlinked.text, tasks.text, outcome];
  if (tasks.note) parts.push(tasks.note);
  if (headlines.note) parts.push(headlines.note);
  return {
    text: parts.join("\n\n"),
    shown: { tasks: tasks.shown, headlines: headlines.shown, unlinked: unlinked.shown },
  };
}

export async function readGoalContext(input: GoalContextInput): Promise<GoalContextRead> {
  if (!input.state.issues[input.root]?.goal) return { kind: "closed" };
  const now = input.now();
  try {
    const read = await collect(input, now);
    const text = render(input.root, read, input.byCommand === true).text;
    const at = new Date(now).toISOString();
    return read.unreadable === undefined
      ? { kind: "read", text, at }
      : { kind: "partial", text, at, reason: read.unreadable };
  } catch (error) {
    return { kind: "failed", reason: messageFor(error) };
  }
}

export async function omittedRecords(
  input: GoalContextInput,
  part: OmittedPart,
  after?: string
): Promise<string[]> {
  if (!input.state.issues[input.root]?.goal) return [];
  if (input.tasksUnreadable !== undefined && part !== "headlines") {
    throw new Error(
      `The goal context's ${omittedNames[part]} could not be read: ${input.tasksUnreadable}`
    );
  }
  const read = await collect(input, input.now());
  const lines = read.lines[part];
  const at =
    after === undefined
      ? render(input.root, read, input.byCommand === true).shown[part]
      : lines.findIndex(({ key }) => key === after) + 1;
  if (after !== undefined && at === 0)
    throw new Error(`The ${part} cut ${after} no longer exists in the current goal context`);
  return lines.slice(at).map(({ text }) => text);
}
