import { createHash } from "node:crypto";
import { isDeepStrictEqual } from "node:util";
import { matchesActText, matchesActWrite } from "../../lib/act-state.ts";
import type {
  ActCheck,
  ActContext,
  ActReceipt,
  ActWrite,
  PreparedAct,
  UndoCheck,
} from "../../lib/act-types.ts";
import type { ProxyEntry } from "../../lib/entry.ts";
import { asObject, field, stringField } from "../../lib/json.ts";
import { withAttribution } from "../../lib/judge-verdict.ts";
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
import { instant, positiveId } from "../deployments/reads.ts";
import { headActivity } from "./act-review-activity.ts";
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

function postedReviewId(entry: ProxyEntry) {
  const sourceId = stringField(entry, "write_source_id");
  const id = positiveId(Number(sourceId));
  if (
    !id ||
    String(id) !== sourceId ||
    !stringField(entry, "judge_session").trim() ||
    !stringField(entry, "token_id").trim()
  )
    return;
  return id;
}

function reviewDismissal(target: PullTarget, head: string, id: number): ActWrite {
  return {
    path: `${pullPath(target)}/reviews/${id}/dismissals`,
    method: "PUT",
    body: { event: "DISMISS", message: `The owner's proxy withdrew its stale review of ${head}.` },
  };
}

export function bindReviewDismissal(
  write: ActWrite,
  entry: ProxyEntry,
  session: string,
  tokenId: string
): ActWrite {
  const id = postedReviewId(entry);
  const intentId = stringField(entry, "intent_id");
  const message = stringField(write.body, "message");
  if (!id || !intentId.trim() || !session.trim() || !tokenId.trim() || !message.trim()) {
    throw new Error(
      "The dismissal needs the posted review, act intent, message and undo identity."
    );
  }
  const digest = createHash("sha256")
    .update(JSON.stringify([session, tokenId, String(id)]))
    .digest("hex");
  return {
    ...write,
    body: {
      ...write.body,
      message: withAttribution(`${message}\n\nOwner proxy dismissal ${intentId} (${digest}).`),
    },
  };
}

function undoReviewId(entry: ProxyEntry) {
  const id = postedReviewId(entry);
  const review = field(entry.read_back, "review");
  if (id && entry.source_id === String(id) && field(review, "id") === id) return id;
}

function matchesBoundDismissal(entry: ProxyEntry, write: ActWrite, template: ActWrite) {
  if (!isDeepStrictEqual(entry.undo_write, write)) return false;
  try {
    const expected = bindReviewDismissal(
      template,
      entry,
      stringField(entry, "undo_judge_session"),
      stringField(entry, "undo_token_id")
    );
    return matchesActWrite(write, expected, "message");
  } catch {
    return false;
  }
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

export async function refreshReviewAct(
  ctx: ActContext,
  write: ActWrite,
  read: GitHubRead
): Promise<PreparedAct> {
  const { target, head, event } = bindReview(ctx);
  const expected: ActWrite = {
    path: `${pullPath(target)}/reviews`,
    method: "POST",
    body: { event, commit_id: head, body: ctx.text },
  };
  if (!isDeepStrictEqual(write, expected)) {
    return { status: "changed", reason: "The prepared review request changed." };
  }
  const raw = await readPull(read, ctx.config, target);
  const pull = pullBinding(raw, target);
  if (pull.head !== head) return { status: "changed", reason: "The pull request head moved." };
  if (pull.state !== "open" || !requested(ctx, target, raw))
    return {
      status: "answered",
      reason: "The pull request no longer waits for this owner's review.",
    };
  return { status: "ready", write };
}

export async function verifyReviewAct(ctx: ActContext, read: GitHubRead): Promise<ActCheck> {
  const { target, head, state } = bindReview(ctx);
  const postedId = postedReviewId(ctx.entry);
  if (!postedId) {
    return {
      status: "unknown",
      reason: "The ledger lacks the review ID returned by GitHub or the sending identity.",
    };
  }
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
      matchesActText(review.body, ctx.text) &&
      review.commit_id === head &&
      review.state === state
    )
      matches.push(review);
  }
  const [review] = matches;
  const id = positiveId(review?.id);
  const actedAt = instant(review?.submitted_at);
  const link = stringField(review, "html_url");
  const [pullLink] = link.split("#");
  const source = pullTarget(pullLink ?? "");
  if (
    matches.length !== 1 ||
    !review ||
    id !== postedId ||
    link !== `${pullLink}#pullrequestreview-${id}` ||
    source?.repository.toLowerCase() !== target.repository.toLowerCase() ||
    source.number !== target.number
  ) {
    return {
      status: "unknown",
      reason: "GitHub did not return one matching review with the ID from the POST.",
    };
  }
  const receipt: ActReceipt = {
    source_id: String(id),
    source_id_kind: "native",
    ...(actedAt && { acted_at: actedAt }),
    link,
    read_back: { review },
  };
  const snapshot = await readPull(read, ctx.config, target)
    .then((raw) => ({ raw, pull: pullBinding(raw, target) }))
    .catch(() => undefined);
  if (!snapshot) {
    receipt.read_back.head_change = { ordering: "unknown" };
    return {
      status: "confirmed",
      receipt,
      reason: "GitHub recorded the review. The current pull request head could not be checked.",
    };
  }
  const { raw, pull } = snapshot;
  receipt.read_back.pull = {
    ...pull,
    title: stringField(raw, "title"),
    body: stringField(raw, "body"),
  };
  if (pull.head !== head) {
    const movement =
      actedAt &&
      (await headActivity(ctx.config, read, target, raw, head, pull.head).catch(() => undefined));
    const order = actedAt && movement ? Date.parse(movement.at) - Date.parse(actedAt) : 0;
    const ordering = order < 0 ? "before" : order > 0 ? "after" : "unknown";
    receipt.read_back.head_change = { ordering, ...(movement && { activity: movement.activity }) };
    receipt.read_back.needs_review = pull.state === "open";
    const reason = `The review targeted ${head}. The pull request head is now ${pull.head}.`;
    if (ordering === "after") {
      return {
        status: "confirmed",
        receipt,
        reason: `${reason} GitHub recorded the review before the head moved.`,
      };
    }
    if (ordering === "unknown") {
      return {
        status: "confirmed",
        receipt,
        reason: `${reason} GitHub could not establish whether the head moved before the review.`,
      };
    }
    return {
      status: "stale",
      receipt,
      reason,
      undo: reviewDismissal(target, head, id),
    };
  }
  return { status: "confirmed", receipt };
}

export async function refreshReviewUndo(ctx: ActContext, write: ActWrite, read: GitHubRead) {
  const { target, head, state } = bindReview(ctx);
  const before = field(ctx.entry.read_back, "review");
  const id = undoReviewId(ctx.entry);
  const path = `${pullPath(target)}/reviews/${id}`;
  const replacement = stringField(field(ctx.entry.read_back, "pull"), "head");
  const headChange = field(ctx.entry.read_back, "head_change");
  if (
    !id ||
    !matchesBoundDismissal(ctx.entry, write, reviewDismissal(target, head, id)) ||
    !commitSha.test(replacement) ||
    field(headChange, "ordering") !== "before"
  )
    return false;
  const result = await read(ctx.config, target.repository, path);
  if (!result.ok) return false;
  const review: unknown = await result.json();
  if (
    field(review, "id") !== id ||
    field(review, "state") !== state ||
    field(review, "commit_id") !== head ||
    !matchesActText(field(review, "body"), ctx.text) ||
    field(review, "submitted_at") !== field(before, "submitted_at") ||
    !sameOwner(ctx, review)
  )
    return false;
  const pull = await readPull(read, ctx.config, target);
  if (pullBinding(pull, target).head !== replacement) return false;
  const movement = await headActivity(ctx.config, read, target, pull, head, replacement);
  const prior = field(headChange, "activity");
  const submittedAt = instant(field(review, "submitted_at"));
  return Boolean(
    movement &&
      submittedAt &&
      Date.parse(movement.at) < Date.parse(submittedAt) &&
      movement.at === instant(field(prior, "timestamp")) &&
      field(movement.activity, "id") === field(prior, "id")
  );
}

export async function verifyReviewUndo(
  ctx: ActContext,
  write: ActWrite,
  read: GitHubRead
): Promise<UndoCheck> {
  const { target, head } = bindReview(ctx);
  const id = undoReviewId(ctx.entry);
  if (!id) return { confirmed: false };
  const template = reviewDismissal(target, head, id);
  if (write.path !== template.path || write.method !== template.method) return { confirmed: false };
  const result = await read(ctx.config, target.repository, `${pullPath(target)}/reviews/${id}`);
  if (!result.ok) return { confirmed: false };
  const review: unknown = await result.json();
  const submitted = instant(field(review, "submitted_at"));
  if (
    field(review, "id") !== id ||
    field(review, "state") !== "DISMISSED" ||
    field(review, "commit_id") !== head ||
    !matchesActText(field(review, "body"), ctx.text) ||
    field(review, "submitted_at") !== field(field(ctx.entry.read_back, "review"), "submitted_at") ||
    !sameOwner(ctx, review) ||
    !submitted
  ) {
    return { confirmed: false };
  }
  const dismissals = [];
  for await (const event of reviewRows(
    read,
    ctx.config,
    target.repository,
    `/repos/${target.repository}/issues/${target.number}/timeline?per_page=100`
  )) {
    if (
      field(event, "event") === "review_dismissed" &&
      field(field(event, "dismissed_review"), "review_id") === id
    ) {
      dismissals.push(event);
    }
  }
  const [event] = dismissals;
  if (dismissals.length !== 1 || !event) return { confirmed: false, read_back: { review } };
  const at = instant(field(event, "created_at"));
  const actor = stringField(field(event, "actor"), "login");
  if (!at || Date.parse(at) < Date.parse(submitted) || !actor)
    return { confirmed: false, read_back: { review, dismissal: event } };
  const read_back = { review, dismissal: event };
  if (actor.toLowerCase() !== ctx.config.owner.github.toLowerCase()) {
    return { confirmed: false, dismissed_by: actor, read_back };
  }
  return {
    confirmed:
      matchesBoundDismissal(ctx.entry, write, template) &&
      typeof write.body.message === "string" &&
      matchesActText(
        field(field(event, "dismissed_review"), "dismissal_message"),
        write.body.message
      ),
    read_back,
  };
}
