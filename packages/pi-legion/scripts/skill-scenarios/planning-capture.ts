import { issueProject } from "@legion/contracts";
import { DEFAULT_ISSUE_READ_EVENTS } from "@legion/contracts/dispatch-api-constants";
import { DISPATCH_PLANS_DEFAULT_COUNT } from "@legion/contracts/dispatch-tools";
import { bodyWasCut, carriedItem } from "@legion/envoy-client/delivery";
import { z } from "zod";
import { DOCUMENT_READ } from "./bet-992";
import { capturedArtifact } from "./captured-lookups";
import { goPathSegments } from "./go-request-path";
import { parsedJson } from "./json-text";
import type { CapturedRead } from "./owner-cases-contracts";
import { parseInstant } from "./production-dispatch";
import type { CaseWorld, RebuildCase, StagedCase } from "./rebuild-case";
import { isJson } from "./replay-values";

export class DispatchRefusal extends Error {}

export function caseKeys({
  issue,
  world,
}: {
  readonly issue: { readonly key: string };
  readonly world: CaseWorld;
}): {
  readonly planned: readonly string[];
  readonly owner: string;
  readonly wrote: readonly string[];
} {
  return {
    planned: world.plans ?? [issue.key],
    owner: world.owner ?? issue.key,
    wrote: world.moment === "planning" ? (world.wrote ?? []) : [],
  };
}

export function filedPlans({
  issue,
  world,
}: {
  readonly issue: { readonly key: string };
  readonly world: CaseWorld;
}): ReadonlySet<string> {
  if (world.writes !== "answered") return new Set();
  return new Set(caseKeys({ issue, world }).planned.filter((key) => world.filed?.includes(key)));
}

function walkUp(
  parent: string | null | undefined,
  parentOf: (key: string) => string | null | undefined,
  walked: Set<string>
): void {
  for (let key = parent; key != null && !walked.has(key); key = parentOf(key)) walked.add(key);
}

export function cliRoute(
  segments: readonly string[],
  query: Readonly<Record<string, string | number | boolean>> = {}
): string {
  const url = new URL(
    segments.map((segment) => encodeURIComponent(segment)).join("/"),
    "http://x/"
  );
  for (const [name, value] of Object.entries(query)) url.searchParams.set(name, String(value));
  return `${url.pathname}${url.search}`;
}

const FollowedIssue = z.looseObject({
  last_seq: z.number().int().nonnegative(),
  parent: z.string().min(1).nullish(),
  artifacts: z
    .array(
      z.looseObject({
        id: z.string().min(1),
        kind: z.string(),
        versions: z.array(z.looseObject({ number: z.number().int() })).nullish(),
      })
    )
    .nullish(),
});
type FollowedIssue = z.infer<typeof FollowedIssue>;
const IssueParent = FollowedIssue.pick({ parent: true });

const EventsPage = z.array(
  z.looseObject({ type: z.string(), issue_key: z.string().nullish(), payload: z.unknown() })
);

export function capturedBody(read: CapturedRead | undefined): unknown {
  return read !== undefined && read.status === 200 && "body" in read
    ? parsedJson(read.body)
    : undefined;
}

export function issueBodyOf(route: string, read: CapturedRead | undefined): string {
  if (read === undefined) throw new DispatchRefusal(`Dispatch GET ${route} was not captured`);
  if (read.status !== 200)
    throw new DispatchRefusal(`Dispatch GET ${route} answered ${read.status}`);
  if (!("body" in read)) {
    throw new DispatchRefusal(`Dispatch GET ${route} answered with a non-UTF-8 body`);
  }
  return read.body;
}

function carriedBodyReads(read: CapturedRead | undefined): string[] {
  const events = EventsPage.safeParse(capturedBody(read));
  if (!events.success) return [];
  return events.data.flatMap((event) => {
    if (!bodyWasCut(event.payload)) return [];
    const item = carriedItem({ ...event, issue_key: event.issue_key ?? null });
    if (item === undefined) return [];
    if (item.resource === "comment") return [cliRoute(["api", "v1", "comments", item.id])];
    return item.issueKey === null
      ? []
      : [cliRoute(["api", "v1", "issues", item.issueKey, "messages", item.id])];
  });
}

function planningReads(
  input: Pick<RebuildCase, "issue" | "world">,
  byPath: ReadonlyMap<string, CapturedRead>
): string[] {
  const paths: string[] = [];
  const issueReads = (key: string): FollowedIssue | undefined => {
    const route = cliRoute(["api", "v1", "issues", key]);
    paths.push(
      route,
      cliRoute(["api", "v1", "issues", key, "comments"]),
      cliRoute(["api", "v1", "issues", key, "asks"]),
      cliRoute(["api", "v1", "issues", key, "artifacts"]),
      cliRoute(["api", "v1", "issues", key, "artifacts"], { include_deleted: true }),
      cliRoute(["api", "v1", "issues", key, "events"])
    );
    const read = byPath.get(route);
    if (read === undefined) return undefined;
    const issue = FollowedIssue.safeParse(parsedJson(issueBodyOf(route, read)));
    if (!issue.success) throw new DispatchRefusal(`Dispatch GET ${route} answered no issue`);
    const events = cliRoute(["api", "v1", "issues", key, "events"], {
      after: Math.max(0, issue.data.last_seq - DEFAULT_ISSUE_READ_EVENTS),
      limit: DEFAULT_ISSUE_READ_EVENTS,
    });
    paths.push(events, ...carriedBodyReads(byPath.get(events)));
    for (const { id, kind, versions } of issue.data.artifacts ?? []) {
      const latest = Math.max(0, ...(versions ?? []).map((version) => version.number));
      if (kind === "file" || kind === "image") {
        const file = ["api", "v1", "artifacts", id];
        paths.push(cliRoute(file), cliRoute([...file, "versions", String(latest)]));
        continue;
      }
      const text = ["api", "v1", "artifacts", id, "text"];
      paths.push(cliRoute(text), cliRoute(text, { blocks: true }));
    }
    return issue.data;
  };
  const { planned, owner, wrote } = caseKeys(input);
  const filed = filedPlans(input);
  const walked = new Set<string>();
  for (const key of new Set([...planned, owner, ...wrote])) {
    const issue = filed.has(key) ? undefined : issueReads(key);
    const project = issueProject(key);
    if (project !== undefined) {
      const plans = ["api", "v2", "projects", project, "plans"];
      paths.push(
        cliRoute(plans, { planned_or_rated: true, limit: DISPATCH_PLANS_DEFAULT_COUNT }),
        cliRoute(plans, { limit: 1 })
      );
    }
    if (issue !== undefined) walkUp(issue.parent, (parent) => issueReads(parent)?.parent, walked);
  }
  return paths;
}

export function caseWorldReads(
  input: Pick<RebuildCase, "issue" | "world" | "dispatchReads">,
  answers: readonly CapturedRead[]
): string[] {
  const byPath = new Map(answers.map((read) => [read.path, read]));
  const paths = planningReads(input, byPath);
  const filed = filedPlans(input);
  const captured = (path: string) => capturedBody(byPath.get(path));
  const documents = new Map<string, boolean>();
  const capturedDocument = (id: string) => {
    let known = documents.get(id);
    if (known === undefined) {
      known =
        capturedArtifact(
          byPath.keys(),
          captured,
          (artifact) => artifact.id === id && artifact.kind === "doc"
        ) !== undefined;
      documents.set(id, known);
    }
    return known;
  };
  for (const route of new Set([...input.dispatchReads, ...byPath.keys()])) {
    const [api, v1, kind, id, sub] = goPathSegments(route.split("?")[0] ?? "") ?? [];
    if (api !== "api" || v1 !== "v1" || id === undefined) continue;
    if (kind === "issues") {
      if (!filed.has(id)) paths.push(cliRoute(["api", "v1", "issues", id, "asks"]));
      continue;
    }
    if (kind !== "artifacts") continue;
    const body = sub === undefined ? captured(route) : undefined;
    const document =
      sub === "text" ||
      sub === "blocks" ||
      (sub === undefined && isJson(body) && body.kind === "doc") ||
      (sub === "versions" && capturedDocument(id));
    if (document) {
      paths.push(cliRoute(["api", "v1", "artifacts", id, "text"], { blocks: true }));
    }
  }
  return [...new Set(paths)];
}

const ISSUE_READ = /^\/api\/v1\/issues\/([^/?]+)(?:\/comments|\/artifacts)?$/;
const COMMENT_READ = /^\/api\/v1\/comments\/[^/?]+$/;

export function capturedReads(staged: StagedCase): CapturedRead[] {
  const parentOf = (key: string): string | undefined => {
    const route = cliRoute(["api", "v1", "issues", key]);
    const read = staged.dispatch.find((each) => each.path === route);
    return IssueParent.safeParse(capturedBody(read)).data?.parent ?? undefined;
  };
  const { planned, owner } = caseKeys(staged);
  const keys = new Set([...planned, owner]);
  for (const key of [...keys]) walkUp(parentOf(key), parentOf, keys);
  return staged.dispatch.filter((read) => {
    const issue = ISSUE_READ.exec(read.path)?.[1];
    return (
      (issue !== undefined && keys.has(issue)) ||
      DOCUMENT_READ.test(read.path) ||
      COMMENT_READ.test(read.path) ||
      PLANS_ROUTE.test(read.path)
    );
  });
}

export const PLANS_ROUTE = /^\/api\/v2\/projects\/[^/?]+\/plans(?:\?|$)/;

const AnswerTime = z.string().refine((value) => parseInstant(value) !== undefined);
const PlansAnswer = z.looseObject({
  items: z
    .array(
      z.looseObject({
        issue: z.string(),
        plan: z.unknown(),
        ratings: z
          .array(z.looseObject({ rating: z.number(), ended_at: AnswerTime.nullable() }))
          .nullable(),
        started_at: AnswerTime.nullable(),
        ended_at: AnswerTime.nullable(),
      })
    )
    .nullable(),
  total: z.number().int(),
});

const RUN_MEMBERS = [
  "plan",
  "failed_steps",
  "set_model_steps",
  "fixes",
  "experiment",
  "variant",
] as const;

export function plansAtTheCut(
  read: CapturedRead,
  at: string
): { read: CapturedRead; leftOut: string[] } {
  if (!PLANS_ROUTE.test(read.path) || read.status !== 200 || !("body" in read)) {
    return { read, leftOut: [] };
  }
  const cut = parseInstant(at);
  if (cut === undefined) throw new Error("the case's time is not an RFC 3339 instant");
  const answer = PlansAnswer.safeParse(parsedJson(read.body));
  if (!answer.success) throw new DispatchRefusal(`Dispatch GET ${read.path} answered no plans`);
  const time = (value: string | null) => (value === null ? undefined : parseInstant(value));
  const plannedOrRated =
    new URL(read.path, "http://localhost").searchParams.get("planned_or_rated") === "true";
  const leftOut: string[] = [];
  const issues: Record<string, unknown>[] = [];
  let dropped = 0;
  let unknownListing = false;
  for (const issue of answer.data.items ?? []) {
    const ratings =
      issue.ratings?.filter((rating) => {
        const end = time(rating.ended_at);
        return end !== undefined && end <= cut;
      }) ?? null;
    const untimed = issue.ratings?.filter((rating) => rating.ended_at === null) ?? [];
    const started = time(issue.started_at);
    const ended = time(issue.ended_at);
    const startedAfter = started !== undefined && started > cut;
    const endedAfter = ended !== undefined && ended > cut;
    const runs =
      !startedAfter && !endedAfter
        ? "kept"
        : startedAfter && (ended === undefined || endedAfter)
          ? "after"
          : "untimed";
    if (plannedOrRated && !(ratings ?? []).some((rating) => rating.rating !== 0)) {
      const planned = (issue.plan ?? null) !== null;
      if (untimed.some((rating) => rating.rating !== 0) || (planned && runs === "untimed")) {
        unknownListing = true;
      } else if (!planned || runs === "after") {
        dropped += 1;
        continue;
      }
    }
    const served: Record<string, unknown> = { ...issue, ratings };
    if (untimed.length > 0) leftOut.push(`${issue.issue}.ratings`);
    if (startedAfter) delete served.started_at;
    if (endedAfter) delete served.ended_at;
    if (runs !== "kept") {
      delete served.duration_seconds;
      for (const member of RUN_MEMBERS) delete served[member];
      if (runs === "untimed") {
        leftOut.push(...RUN_MEMBERS.map((member) => `${issue.issue}.${member}`));
      }
    }
    issues.push(served);
  }
  const body: Record<string, unknown> = {
    ...answer.data,
    items: answer.data.items === null ? null : issues,
  };
  const { total } = answer.data;
  if (unknownListing) {
    delete body.total;
    leftOut.push("total");
  } else body.total = total - dropped;
  if ((dropped > 0 || unknownListing) && total > (answer.data.items?.length ?? 0)) {
    leftOut.push("items");
  }
  const text = JSON.stringify(body);
  return {
    read: text === JSON.stringify(answer.data) ? read : { ...read, body: text },
    leftOut,
  };
}
