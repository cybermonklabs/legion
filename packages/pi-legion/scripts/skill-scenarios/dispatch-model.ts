/**
 * Dispatch's model as the Dispatch replay stand-in (replay-memory.ts, replay-writes.ts,
 * comment-routes.ts, approval-request.ts) reads it from the capture and gives it in its answers: a
 * member a model always gives (`modelString`, `modelInteger`), an issue's progress with the run's
 * filings counted (`progressWith`), a document's slug (`artifactSlug`), the part an issue's
 * document plays, its role or the role its slug names (`rolePlayed`), the issue member naming each
 * role's document (`ROLE_MEMBERS`), and the members of model.Issue (`ISSUE_MEMBERS`).
 */
import { issueFields } from "@legion/contracts";
import { isJson, type Json, text } from "./replay-values";

/** Member `member` of `value`, an answer of the capture's or the run's own filing, `of` naming that
 *  answer and its issue, where Dispatch's `model` always gives the member as a string. A capture
 *  that holds none breaks Dispatch's own shape, which the stand-in makes no answer up for: it
 *  throws a plain Error, a fault of its own (`write`, dispatch-replay.ts), and the run stops as a
 *  rig error. */
export function modelString(value: Json, member: string, of: string, model: string): string {
  const held = text(value[member]);
  if (held === undefined)
    throw new Error(`${of} names no ${member} as a string, which Dispatch's ${model} always names`);
  return held;
}

/** Member `member` of `value`, as `modelString` reads one, where Dispatch's `model` always gives
 *  the member as an integer: a capture that holds none is a fault of the stand-in's. */
export function modelInteger(value: Json, member: string, of: string, model: string): number {
  const held = value[member];
  if (typeof held !== "number" || !Number.isInteger(held))
    throw new Error(
      `${of} names no ${member} as an integer, which Dispatch's ${model} always names`
    );
  return held;
}

/** The progress of issue `key`, `issue` its captured read or the run's filing of it, with `filed`,
 *  the run's filings under it, counted among its direct children, as Dispatch counts them on each
 *  read (model.IssueProgress). Every issue read and every filing (filed-issue.ts) names a
 *  progress, whose `children` is null for an issue with no child, which counts from 0 done of 0,
 *  or a count whose `done` and `total` are integers (model.ProgressCount). Any other progress
 *  breaks Dispatch's shape: a fault of the stand-in's naming the issue (`modelString`). */
export function progressWith(key: string, issue: Json, filed: readonly Json[]): Json {
  const progress = issue.progress;
  if (!isJson(progress))
    throw new Error(
      `the read of issue ${key} names no progress, which Dispatch's model.IssueProgress always is on an issue read`
    );
  const counted = progress.children;
  if (counted !== null && !isJson(counted))
    throw new Error(
      `the progress of issue ${key} names its children as neither null nor a count, one of which Dispatch's model.IssueProgress always names`
    );
  const of = `the count of children in the progress of issue ${key}`;
  const done = counted === null ? 0 : modelInteger(counted, "done", of, "model.ProgressCount");
  const total = counted === null ? 0 : modelInteger(counted, "total", of, "model.ProgressCount");
  return {
    ...progress,
    children: {
      done: done + filed.filter((child) => child.status === "done").length,
      total: total + filed.length,
    },
  };
}

/** model.ArtifactSlug (packages/envoy/internal/dispatch/model/model.go): ASCII letters and digits,
 *  each other run one dash, none at either end. */
export function artifactSlug(name: string): string {
  return name
    .toLowerCase()
    .replace(/[^a-z0-9]+/g, "-")
    .replace(/^-+|-+$/g, "");
}

/** model.RoleDocumentSlugs: the role of an issue's document by its slug. It has no prototype, so
 *  a slug such as `constructor` names no role. */
const ROLE_SLUGS: Readonly<Record<string, string>> = Object.assign(Object.create(null), {
  "plan-md": "plan",
  "verification-md": "verification",
  "decisions-md": "decisions",
});

/** The part `artifact`, an issue's document, plays beside the issue's spec, as documentPlays reads
 *  it (api/artifacts.go): its role, else, for one that carries none, the role its slug names
 *  (ROLE_SLUGS); "" for a document that plays none. */
export function rolePlayed(artifact: Json): string {
  return text(artifact.role) || ROLE_SLUGS[text(artifact.slug) ?? ""] || "";
}

/** The issue member naming each role's document. It has no prototype, as ROLE_SLUGS has none. */
export const ROLE_MEMBERS: Readonly<Record<string, string>> = Object.assign(Object.create(null), {
  plan: "plan_artifact_id",
  verification: "verification_artifact_id",
  decisions: "decisions_artifact_id",
});

/** The members of `model.Issue`, which a write of an issue answers (IssueDetails carries more). */
export const ISSUE_MEMBERS = Object.keys(issueFields);

/** The members of `model.Issue` that Dispatch leaves out when it holds no value, rather than
 *  answering null: those whose contract takes no value and refuses null (an `omitempty` pointer
 *  such as `rank_revision`, which a Dispatch older than the field never answers). */
export const OMITTED_ISSUE_MEMBERS: ReadonlySet<string> = new Set(
  Object.entries(issueFields)
    .filter(([, field]) => field.safeParse(undefined).success && !field.safeParse(null).success)
    .map(([member]) => member)
);
