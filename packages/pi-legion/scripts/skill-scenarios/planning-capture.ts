/**
 * What the stage (rebuild.ts `rebuild`) captures of a planning case beside the case's own reads,
 * and the plans read it serves at the case's time: the fixed reads every owner may make at the
 * turn's start, followed through the answers captured so far, with the companion reads of each issue
 * and document the case's reads and those answers name (`caseWorldReads`); the captured answers
 * a run's judge input quotes (`capturedReads`); and a plans read's answer as Dispatch would have
 * given it at the case's time (`plansAtTheCut`). Dispatch's answer that is no read at the case's
 * time refuses the case (`DispatchRefusal`).
 */

import { DEFAULT_ISSUE_READ_EVENTS } from "@legion/contracts/dispatch-api-constants";
import { DISPATCH_PLANS_DEFAULT_COUNT } from "@legion/contracts/dispatch-tools";
import { issueProject } from "@legion/contracts/subject-project";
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

/** Dispatch answered, and the answer is no read at the case's time. Any other failure of the
 * capture leaves Dispatch unavailable. */
export class DispatchRefusal extends Error {}

/** A case's keys: its planned issues (`world.plans`, else the case's
 * issue), the owner's issue (`world.owner`, else the case's issue: a case that names no owner is
 * planned by its own issue's owner), and the issues its turn wrote to (`world.wrote`, which only a
 * planning world takes, else none). */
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

/** The issues of a case's planned issues (caseKeys) that its turn filed (`world.filed`), when its
 * writes are answered: absent at the case's time, so the stage captures none of their reads and
 * the run serves them from the agent's own filings. */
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

/** The walk up the `parent` chain that the planning capture (planningReads) and the reads a run's
 * judge input quotes (capturedReads) both take: from `parent` to the issue `parentOf` gives as its
 * parent, and so on, up to an issue with none, one whose parent `parentOf` cannot give, or one
 * `walked` holds already; each issue it meets goes into `walked`. */
function walkUp(
  parent: string | null | undefined,
  parentOf: (key: string) => string | null | undefined,
  walked: Set<string>
): void {
  for (let key = parent; key != null && !walked.has(key); key = parentOf(key)) walked.add(key);
}

/** A read's path and query as the dispatch CLI builds them (`DispatchClient`'s `#url`,
 * envoy-client's dispatch-http.ts): each segment URI-encoded, then each query member in order,
 * as `URLSearchParams` writes it. */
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

/** The members of a captured issue read that the fixed reads of a planning case follow. */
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
/** The `parent` of a captured issue read (capturedReads). */
const IssueParent = FollowedIssue.pick({ parent: true });

/** The events of a captured events page, as far as `eventTextsWhole` reads them. */
const EventsPage = z.array(
  z.looseObject({ type: z.string(), issue_key: z.string().nullish(), payload: z.unknown() })
);

/** The body of `read` as JSON, where Dispatch answered it 200 with a UTF-8 body; undefined for no
 *  read, another status or a body kept in base64. */
export function capturedBody(read: CapturedRead | undefined): unknown {
  return read !== undefined && read.status === 200 && "body" in read
    ? parsedJson(read.body)
    : undefined;
}

/** The body of the issue read of `route`, or the refusal of a read that holds no issue at the
 * case's time. */
export function issueBodyOf(route: string, read: CapturedRead | undefined): string {
  if (read === undefined) throw new DispatchRefusal(`Dispatch GET ${route} was not captured`);
  if (read.status !== 200)
    throw new DispatchRefusal(`Dispatch GET ${route} answered ${read.status}`);
  if (!("body" in read)) {
    throw new DispatchRefusal(`Dispatch GET ${route} answered with a non-UTF-8 body`);
  }
  return read.body;
}

/** The whole comment or message each event of a captured events page carries in part, read as
 * `eventTextsWhole` reads it (`wholeCarriedBody`, envoy-client's delivery.ts): a comment by its
 * id, an issue's message under its issue. A message of no issue is read through a session, which
 * no issue read names, so it is not read. */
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

/**
 * The fixed reads of a planning case (dispatch-capture.ts `FollowReads`): what every owner may read
 * at the case's cut, for each planned issue, for each issue its turn wrote to, for the owner's
 * issue (caseKeys) and for each ancestor of theirs, up the `parent` chain to an issue with none
 * (walkUp), each path as the dispatch CLI of this repository sends it, but the issue read's, from
 * the answers captured so far, by path (`byPath`). For each such issue:
 *
 * - `dispatch read --issue <KEY>` at a cut (`readCommand`, envoy-client's dispatch-commands/read.ts):
 *   the issue, the page of its newest DEFAULT_ISSUE_READ_EVENTS events (`DispatchClient.read`), and
 *   the whole of each comment or message an event carries in part (`carriedBodyReads`); the CLI
 *   reads every issue with `referenced_by_count=none` (`DispatchClient.getIssue`), and the capture
 *   reads it without, the read every other reader of the bundle takes, from which the replay
 *   answers the CLI's (dispatch-replay.ts `issueReadForm`);
 * - its events as `dispatch api --path /api/v1/issues/<KEY>/events` reads them, with no query;
 * - its comments, as `dispatch read --ref dispatch://<KEY>/comments` reads them (`getComments`);
 * - its asks, as `dispatch request-approval` reads them over a document that holds an ask block
 *   (`listIssueAsks`, dispatch-commands/open-decision-blocks.ts);
 * - its documents list, which `dispatch artifact --issue <KEY>` reads before an upload
 *   (`artifactCommand`'s `listIssueArtifacts`) and `dispatch api --path` reads as it is;
 * - `dispatch doc-read --issue <KEY> --artifact <slug>` for each document the issue lists
 *   (`docReadCommand`, dispatch-commands/documents.ts): beside the issue and its comments, a
 *   document's text (`docRead`) and its text with its blocks (`docReadWithBlocks`, which
 *   `--blocks` reads), whose block ids the replay names the document's blocks by
 *   (replay-document-reads.ts `capturedParsed`), or the latest version of a file or a picture
 *   (`readUploadedFile`).
 *
 * And for each planned issue, issue the turn wrote to and the owner's issue, `dispatch plans
 * --project <PROJECT>` (`plansCommand`), its project the issue key's.
 *
 * A planned issue that the turn filed (`filedPlans`) stood at no time the cut reads, so none of its
 * reads is captured: the run serves them from the agent's own filing. An issue read of the walk
 * that holds no issue at the cut refuses the case, as the case's own issue read does.
 */
function planningReads(
  input: Pick<RebuildCase, "issue" | "world">,
  byPath: ReadonlyMap<string, CapturedRead>
): string[] {
  const paths: string[] = [];
  // The issue as captured, or undefined while its read is not captured yet.
  const issueReads = (key: string): FollowedIssue | undefined => {
    const route = cliRoute(["api", "v1", "issues", key]);
    paths.push(
      route,
      cliRoute(["api", "v1", "issues", key, "comments"]),
      cliRoute(["api", "v1", "issues", key, "asks"]),
      cliRoute(["api", "v1", "issues", key, "artifacts"]),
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
        paths.push(cliRoute(["api", "v1", "artifacts", id, "versions", String(latest)]));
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
      paths.push(
        cliRoute(["api", "v1", "projects", project, "plans"], {
          planned_or_rated: true,
          limit: DISPATCH_PLANS_DEFAULT_COUNT,
        })
      );
    }
    if (issue !== undefined) walkUp(issue.parent, (parent) => issueReads(parent)?.parent, walked);
  }
  return paths;
}

/** Fixed planning reads plus the two companion reads for identities already named by a case's
 *  reads. No identity list is fetched and no linked object is followed for this closure. */
export function caseWorldReads(
  input: Pick<RebuildCase, "issue" | "world" | "dispatchReads">,
  answers: readonly CapturedRead[]
): string[] {
  const byPath = new Map(answers.map((read) => [read.path, read]));
  const paths = planningReads(input, byPath);
  const filed = filedPlans(input);
  const captured = (path: string) => capturedBody(byPath.get(path));
  // Whether the captured reads hold artifact `id` as a document, by its id.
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

/** An issue read, the issue's comments or its documents list, with the issue's key. */
const ISSUE_READ = /^\/api\/v1\/issues\/([^/?]+)(?:\/comments|\/artifacts)?$/;
/** A read of one comment with its thread. */
const COMMENT_READ = /^\/api\/v1\/comments\/[^/?]+$/;

/**
 * The answers of a staged planning case that a run's judge input quotes (owner-cases-panels.ts),
 * each as the bundle holds it, in its order: the issue read, the comments and the documents list
 * of each planned issue and of the owner's issue (caseKeys), and of each issue above them, up the
 * `parent` chain of the captured issue reads as planningReads walks it (walkUp); every read of a
 * document or of a comment; and every plans read. The launcher writes them as the run's
 * captured-reads.json (owner-cases-run.ts).
 */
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

/** Every plans read's path (`GET /api/v1/projects/{key}/plans`). Its route holds no history
 * (`asOfNoHistory`, packages/envoy/internal/dispatch/api/route_api_v1_projects_{key}_plans+get.go):
 * Dispatch refuses it a token that carries a cut, and an `as_of` too. */
export const PLANS_ROUTE = /^\/api\/v1\/projects\/[^/?]+\/plans(?:\?|$)/;

/** A time of a plans answer, as Go's encoding/json writes one (RFC 3339). */
const AnswerTime = z.string().refine((value) => parseInstant(value) !== undefined);
/** A plans answer (model.ProjectPlans, packages/envoy/internal/dispatch/model) as far as
 * `plansAtTheCut` reads it: each finished issue's key, its plan, each retro's rating with the end
 * of the retro's run, and the earliest start and the latest end of its runs; and `total`. */
const PlansAnswer = z.looseObject({
  issues: z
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
  total: z.number().int().optional(),
});

/** The members of a finished issue of a plans answer that its runs give (workflowstore's
 * ProjectPlans): the plan of its newest generation, its counts of failed runs, of runs against
 * their set model and of fixes, and the experiment and the variant its newest runs name. The
 * answer gives none of them a time of its own; the earliest start and the latest end of the
 * issue's runs bound them. */
const RUN_MEMBERS = [
  "plan",
  "failed_steps",
  "set_model_steps",
  "fixes",
  "experiment",
  "variant",
] as const;

/**
 * `read`, where it is a plans read (`PLANS_ROUTE`) Dispatch answered, as Dispatch would have
 * answered it at the case's time `at`, and each member it left out whose time the answer does not
 * give: `<issue key>.<member>`, or a member of the whole answer. The route serves no `as_of`, so
 * the capture reads the present, with `until=<at>`, which keeps the issues closed before the
 * case's time (dispatch-capture.ts `captureDispatch`); the answer of the cut is built from it by
 * the times it holds, and each member recorded after the cut is left out:
 * - each rating whose retro's run ended after the cut; and each rating whose end the answer does
 *   not give, which is named (`ratings`);
 * - `started_at` and `ended_at` where they are after the cut, and `duration_seconds` with either;
 * - the run members (RUN_MEMBERS), where a run of the issue started or ended after the cut: where
 *   every run started after it, they were all recorded after it; where a run ended after it and
 *   another started before it, the answer cannot say what the cut held of them, so each is named;
 * - on a read with `planned_or_rated=true`, each issue that held neither a plan nor a rating other
 *   than 0 at the cut, and `total` then counts it no more. Where the answer cannot say whether the
 *   issue held them then, `total` is left out and named; and where the read's `limit` left issues
 *   out, the cut would list one of them in place of such an issue, which the capture does not
 *   hold, so `issues` is named.
 * Any other read is kept as it is, and so is a plans answer that leaves nothing out; a plans
 * answer of another shape refuses the case.
 */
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
  for (const issue of answer.data.issues ?? []) {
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
    issues: answer.data.issues === null ? null : issues,
  };
  const { total } = answer.data;
  if (total !== undefined) {
    if (unknownListing) {
      delete body.total;
      leftOut.push("total");
    } else body.total = total - dropped;
    if ((dropped > 0 || unknownListing) && total > (answer.data.issues?.length ?? 0)) {
      leftOut.push("issues");
    }
  }
  const text = JSON.stringify(body);
  return {
    read: text === JSON.stringify(answer.data) ? read : { ...read, body: text },
    leftOut,
  };
}
