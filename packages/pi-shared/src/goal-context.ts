import { parseBlockFragment } from "@legion/contracts/dispatch-block-ref";
import { lazySchema } from "@legion/contracts/lazy-schema";
import type { LegionGoalState } from "@legion/contracts/legion-api";
import { DispatchServiceError, type RouteAnswer } from "@legion/envoy-client/dispatch-http";
import { messageFor } from "@legion/envoy-client/errors";
import { z } from "zod";

export const GOAL_CONTEXT_MARKER = "Legion runtime: goal context";
export const GOAL_CONTEXT_LIMIT = 8_000;
export const GOAL_CONTEXT_CAPS = { head: 600, summary: 1500, outcome: 800, unlinked: 1000 };

export type GoalContextInput = {
  readonly root: string;
  readonly state: LegionGoalState;
  readonly dispatch: { readRoute(path: string): Promise<RouteAnswer> };
  readonly now: () => number;
};

export type GoalContextRead =
  | { readonly kind: "closed" }
  | { readonly kind: "read"; readonly text: string; readonly at: string }
  | { readonly kind: "failed"; readonly reason: string };

export type OmittedPart = "tasks" | "headlines" | "unlinked";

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
};

const versionNumber = /* @__PURE__ */ lazySchema("goalContextVersionNumber", () =>
  z.number().int().positive()
);
const reviewList = /* @__PURE__ */ lazySchema("goalContextReviewList", () =>
  z.array(
    z.object({
      version: versionNumber,
      state: z.enum(["approved", "changes_requested"]),
      kind: z.string().optional(),
      actor: z.object({ kind: z.string(), id: z.string() }),
    })
  )
);
const issueSpec = /* @__PURE__ */ lazySchema("goalContextIssueSpec", () =>
  z.object({ primary_artifact_id: z.string().min(1) })
);
const documentSlug = /* @__PURE__ */ lazySchema("goalContextDocumentSlug", () =>
  z.object({ slug: z.string().min(1) })
);
const versionDocument = /* @__PURE__ */ lazySchema("goalContextVersionDocument", () =>
  z.object({
    number: versionNumber,
    markdown: z.string(),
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
const liveDocument = /* @__PURE__ */ lazySchema("goalContextLiveDocument", () =>
  z.object({
    version: z.nullable(versionNumber),
    markdown: z.string(),
    unsettled: z.boolean().optional(),
  })
);
const outcomeVersion = /* @__PURE__ */ lazySchema("goalContextOutcomeVersion", () =>
  z.object({ number: versionNumber, markdown: z.string() })
);

const epochStart = "0001-01-01T00:00:00Z";
const decoder = new TextDecoder();
const encoder = new TextEncoder();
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

async function approvedSpec(input: GoalContextInput, path: string) {
  const { primary_artifact_id: id } = await json(input, path, issueSpec);
  const base = `/api/v1/artifacts/${encodeURIComponent(id)}`;
  const reviews = await json(input, `${base}/reviews`, reviewList);
  const decided = new Set<number>();
  let version = 0;
  for (const review of reviews) {
    if (
      review.actor.kind !== "user" ||
      review.actor.id === "" ||
      (review.kind !== undefined && review.kind !== "person") ||
      decided.has(review.version)
    )
      continue;
    decided.add(review.version);
    if (review.state === "approved") version = Math.max(version, review.version);
  }
  if (version === 0) throw new Error(`Dispatch holds no standing approval of ${input.root}'s spec`);
  return readDocument(input, base, version);
}

async function readDocument(input: GoalContextInput, base: string, version: number) {
  const [result, identity] = await Promise.all([
    json(input, `${base}/versions/${version}?blocks=true`, versionDocument),
    json(input, base, documentSlug),
  ]);
  if (result.number !== version) throw new Error(`Dispatch returned another version of ${base}`);
  return { ...result, slug: identity.slug };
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

async function lastOutcome(input: GoalContextInput, route: string): Promise<string> {
  let live: z.output<typeof liveDocument>;
  try {
    live = await json(input, `${route}/text`, liveDocument);
  } catch (error) {
    if (
      error instanceof DispatchServiceError &&
      error.fromDispatch &&
      error.code === "ARTIFACT_NOT_FOUND"
    ) {
      return "No goal check yet.";
    }
    throw error;
  }
  if (live.version === null) return "No goal check yet.";
  const saved = live.unsettled
    ? await json(input, `${route}/versions/${live.version}`, outcomeVersion)
    : live;
  return (
    section(saved.markdown, "Outcome") ||
    `goal-check.md version ${live.version} has no Outcome section.`
  );
}

function headlines(spec: z.output<typeof versionDocument>): Line[] {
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
  const issuePath = `/api/v1/issues/${encodeURIComponent(input.root)}`;
  const keys = Object.keys(input.state.issues).sort((a, b) =>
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
    lastOutcome(input, `${issuePath}/artifacts/goal-check-md`),
    Promise.all(
      plans.map(async ({ key, document, version }) => ({
        key,
        ...(await readDocument(
          input,
          `/api/v1/artifacts/${encodeURIComponent(document)}`,
          version
        )),
      }))
    ),
  ]);
  const linked = new Set<string>();
  const specRef = `dispatch://${input.root}/spec`;
  const specArtifact = `dispatch://${input.root}/artifact/${encodeURIComponent(spec.slug)}`;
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
    unlinked: requirements.filter((item) => !linked.has(item.key)),
  };
  return {
    specVersion: spec.number,
    specSlug: spec.slug,
    summary: section(spec.markdown, "Summary"),
    plans: planVersions.map(({ key, slug, number: version }) => ({ key, slug, version })),
    outcome,
    lines,
  };
}

const omittedNames: Readonly<Record<OmittedPart, string>> = {
  tasks: "task lines",
  headlines: "requirement headlines",
  unlinked: "unlinked requirements",
};

function omission(part: OmittedPart, lines: readonly Line[], shown: number): string {
  if (shown === lines.length) return "";
  const last = lines[shown - 1];
  return `${lines.length - shown} ${omittedNames[part]} left out: run the legion tool's read_goal_context with part "${part}"${last === undefined ? "" : ` and after ${JSON.stringify(last.key)}`}`;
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

function fitLines(title: string, lines: readonly Line[], part: OmittedPart, room: number) {
  const heading = `## ${title}`;
  const widths = lines.map(({ text }) => characters(text) + 1);
  let width = characters(heading) + widths.reduce((sum, n) => sum + n, 0);
  let shown = lines.length;
  let note: string;
  do {
    note = omission(part, lines, shown);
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

function render(root: string, read: GoalBoard) {
  const { lines, specVersion, plans } = read;
  const link = `dispatch://${root}`;
  const specLink = `${link}/artifact/${encodeURIComponent(read.specSlug)}@v${specVersion}`;
  const outcomeLink = `${link}/artifact/goal-check-md`;
  const mandatory = [
    GOAL_CONTEXT_MARKER,
    goalSentence,
    `Approved spec version: ${specVersion}`,
    `Spec: ${specLink}`,
    `Goal check: ${outcomeLink}`,
    `${lines.headlines.length} requirements; ${lines.unlinked.length} unlinked; ${lines.tasks.length} open tasks`,
  ];
  if (plans[0]?.key !== root)
    mandatory.push("The root runs the default task: no plan document, no links.");
  const planLinks = plans.map(
    ({ key, slug, version }) =>
      `Plan: dispatch://${key}/artifact/${encodeURIComponent(slug)}@v${version}`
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
  const unlinked = fitLines(
    "Unlinked requirements",
    lines.unlinked,
    "unlinked",
    GOAL_CONTEXT_CAPS.unlinked
  );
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
    Number.POSITIVE_INFINITY
  );
  const tasks = fitLines(
    "Open plan tasks and their state",
    lines.tasks,
    "tasks",
    room - characters(headlines.text)
  );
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
      room - characters(tasks.text) - (tasks.note ? characters(tasks.note) + 2 : 0)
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
    return { kind: "read", text: render(input.root, read).text, at: new Date(now).toISOString() };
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
  const read = await collect(input, input.now());
  const lines = read.lines[part];
  const at =
    after === undefined
      ? render(input.root, read).shown[part]
      : lines.findIndex(({ key }) => key === after) + 1;
  if (after !== undefined && at === 0)
    throw new Error(`The ${part} cut ${after} no longer exists in the current goal context`);
  return lines.slice(at).map(({ text }) => text);
}
