import type {
  ActCheck,
  ActContext,
  ActReceipt,
  ActWrite,
  PreparedAct,
} from "../../lib/act-types.ts";
import { asObject, field, stringField } from "../../lib/json.ts";
import {
  commitSha,
  type PullTarget,
  pullBinding,
  pullPath,
  pullTarget,
  readPull,
  reviewRows,
  teamName,
} from "../code-owner-reviews/review-api.ts";
import { instant, positiveId } from "../deployments/api.ts";
import type { GitHubRead } from "./transport.ts";

const reviewActions = {
  approve: { event: "APPROVE", state: "APPROVED" },
  request_changes: { event: "REQUEST_CHANGES", state: "CHANGES_REQUESTED" },
} as const;

function bindReview({ entry }: ActContext) {
  const target = pullTarget(entry.item ?? "");
  const head = entry.revision;
  const action = entry.action;
  if (
    !target ||
    typeof head !== "string" ||
    !commitSha.test(head) ||
    (action !== "approve" && action !== "request_changes")
  ) {
    throw new Error("The entry does not bind a pull request, head and review action.");
  }
  return { target, head, ...reviewActions[action] };
}

function requested({ config }: ActContext, target: PullTarget, pull: unknown) {
  const users = field(pull, "requested_reviewers");
  const teams = field(pull, "requested_teams");
  if (!Array.isArray(users) || !Array.isArray(teams)) {
    throw new Error("GitHub did not return the pull request's requested reviewers.");
  }
  const allowed = new Set(config.github.teams.map((team) => team.toLowerCase()));
  return (
    users.some(
      (user) => stringField(user, "login").toLowerCase() === config.owner.github.toLowerCase()
    ) || teams.some((team) => allowed.has(teamName(team, target.repository)))
  );
}

function sameOwner(ctx: ActContext, review: unknown) {
  return (
    stringField(field(review, "user"), "login").toLowerCase() ===
    ctx.config.owner.github.toLowerCase()
  );
}

export async function prepareReviewAct(ctx: ActContext, read: GitHubRead): Promise<PreparedAct> {
  const { target, head, event } = bindReview(ctx);
  const arrived = Date.parse(ctx.entry.arrived ?? "");
  let answered = false;
  for await (const review of reviewRows(
    read,
    ctx.config,
    target.repository,
    `${pullPath(target)}/reviews?per_page=100`
  )) {
    if (!sameOwner(ctx, review) || field(review, "commit_id") !== head) continue;
    if (!["APPROVED", "CHANGES_REQUESTED"].includes(stringField(review, "state"))) continue;
    const at = instant(field(review, "submitted_at"));
    if (!at) throw new Error("GitHub did not return the time of the owner's review.");
    if (!Number.isFinite(arrived) || Date.parse(at) >= arrived) {
      answered = true;
      break;
    }
  }
  const raw = await readPull(read, ctx.config, target);
  const pull = pullBinding(raw, target);
  if (pull.head !== head) return { status: "changed", reason: "The pull request head moved." };
  if (pull.state !== "open" || !requested(ctx, target, raw) || answered) {
    return {
      status: "answered",
      reason: "The pull request no longer waits for this owner's review.",
    };
  }
  return {
    status: "ready",
    write: {
      path: `${pullPath(target)}/reviews`,
      method: "POST",
      body: { event, commit_id: head, body: ctx.text },
    },
  };
}

export async function verifyReviewAct(ctx: ActContext, read: GitHubRead): Promise<ActCheck> {
  const { target, head, state } = bindReview(ctx);
  const matches: Record<string, unknown>[] = [];
  for await (const value of reviewRows(
    read,
    ctx.config,
    target.repository,
    `${pullPath(target)}/reviews?per_page=100`
  )) {
    const review = asObject(value);
    if (
      review &&
      sameOwner(ctx, review) &&
      review.body === ctx.text &&
      review.commit_id === head &&
      (review.state === state || review.state === "DISMISSED")
    )
      matches.push(review);
  }
  const [review] = matches;
  const id = positiveId(review?.id);
  const actedAt = instant(review?.submitted_at);
  const link = stringField(review, "html_url");
  const [pullLink, anchor] = link.split("#");
  const source = pullTarget(pullLink ?? "");
  if (
    matches.length !== 1 ||
    !review ||
    !id ||
    !actedAt ||
    anchor !== `pullrequestreview-${id}` ||
    source?.repository.toLowerCase() !== target.repository.toLowerCase() ||
    source.number !== target.number
  ) {
    return {
      status: "unknown",
      reason:
        "GitHub did not return one review by the owner with the exact act text and judged head.",
    };
  }
  const raw = await readPull(read, ctx.config, target);
  const pull = pullBinding(raw, target);
  const receipt: ActReceipt = {
    source_id: String(id),
    source_id_kind: "native",
    acted_at: actedAt,
    link,
    read_back: {
      review,
      pull: { ...pull, title: stringField(raw, "title"), body: stringField(raw, "body") },
    },
  };
  if (pull.head !== head) {
    const reason = `The review targeted ${head}. The pull request head is now ${pull.head}.`;
    if (review.state === "DISMISSED") return { status: "stale", receipt, reason };
    return {
      status: "stale",
      receipt,
      reason,
      undo: {
        path: `${pullPath(target)}/reviews/${id}/dismissals`,
        method: "PUT",
        body: {
          event: "DISMISS",
          message: `The owner's proxy withdrew its stale review of ${head}.`,
        },
      },
    };
  }
  if (review.state === "DISMISSED")
    return { status: "unknown", reason: "GitHub has already dismissed the review." };
  return { status: "confirmed", receipt };
}

export async function verifyReviewUndo(ctx: ActContext, write: ActWrite, read: GitHubRead) {
  const { target, head } = bindReview(ctx);
  const path = `${pullPath(target)}/reviews/`;
  const id = positiveId(Number(/^(\d+)\/dismissals$/.exec(write.path.slice(path.length))?.[1]));
  if (!id || write.path !== `${path}${id}/dismissals` || write.method !== "PUT") return false;
  const result = await read(ctx.config, target.repository, `${path}${id}`);
  if (!result.ok) return false;
  const review: unknown = await result.json();
  return (
    field(review, "id") === id &&
    field(review, "state") === "DISMISSED" &&
    field(review, "commit_id") === head &&
    field(review, "body") === ctx.text &&
    sameOwner(ctx, review)
  );
}
