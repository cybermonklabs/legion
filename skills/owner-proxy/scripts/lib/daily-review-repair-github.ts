import {
  matchesOwnerRepairWords,
  type NoticeTarget,
  prepareRepair,
  type RepairContext,
  type RepairOperation,
  RepairRefused,
  type Replacement,
  repairWords,
  sameLogin,
  text,
  time,
} from "./daily-review-repair-contract.ts";
import { releasedDeployment } from "./daily-review-repair-deployment.ts";
import { asObject, field } from "./json.ts";

const pullURL = /^https:\/\/github\.com\/([\w.-]+\/[\w.-]+)\/pull\/([1-9]\d*)$/;

export async function githubRepair(
  ctx: RepairContext,
  replacement: Extract<Replacement, { kind: "pull_request" | "deployment" }>
) {
  if (replacement.kind === "deployment") return releasedDeployment(ctx, replacement.newer_run);
  const { original, delivery, config } = ctx;
  const [, repo, number] = pullURL.exec(original.item) ?? [];
  const review = asObject(field(original.receipt, "review"));
  const head =
    typeof original.revision === "string"
      ? original.revision
      : field(original.revision, "head_sha");
  if (
    !repo ||
    !number ||
    !review ||
    !Number.isSafeInteger(review.id) ||
    typeof head !== "string" ||
    !/^[0-9a-f]{40}$/i.test(head) ||
    review.commit_id !== head ||
    !time(review.submitted_at) ||
    !["APPROVED", "CHANGES_REQUESTED"].includes(String(review.state)) ||
    !sameLogin(field(review.user, "login"), config.owner.github)
  )
    throw new RepairRefused("No confirmed GitHub review at the judged head");
  const base = `/repos/${repo}/pulls/${number}`;
  const comments = `/repos/${repo}/issues/${number}/comments`;
  const prior = await delivery.request({ source: "github", path: base });
  const merged = field(prior, "merged") === true;
  const recipient = field(field(prior, "user"), "login");
  if (
    field(prior, "html_url") !== original.item ||
    !text(recipient) ||
    !/^[\w-]+(?:\[bot\])?$/.test(recipient) ||
    (!merged && field(prior, "state") !== "open")
  )
    throw new RepairRefused("Cannot identify the pull request and its author");
  const notice: NoticeTarget = { source: "github", path: comments, recipient, link: original.item };
  const reviewPath = `${base}/reviews/${review.id}`;
  const followUp = `Follow-up requested after the owner's correction on ${ctx.correction.link}\n\n${replacement.follow_up}`;
  const dismiss = `Daily review correction ${ctx.correction.link}\n\n${replacement.follow_up}`;
  const operation: RepairOperation<{ review: unknown; rows: unknown; pull: unknown }> = {
    notice,
    write(key) {
      return merged
        ? {
            source: "github",
            path: comments,
            authority: "session",
            key,
            body: { body: repairWords(followUp, key, false) },
          }
        : {
            source: "github",
            path: `${reviewPath}/dismissals`,
            authority: "owner",
            method: "PUT",
            key,
            body: { message: repairWords(dismiss, key, true) },
          };
    },
    async read() {
      const pull = await delivery.request({ source: "github", path: base });
      const read = await delivery.request({ source: "github", path: reviewPath });
      const rows = await delivery.request({
        source: "github",
        path: merged
          ? `${comments}?per_page=100&sort=created&direction=desc`
          : `/repos/${repo}/issues/${number}/timeline?per_page=100`,
      });
      return { review: read, rows, pull };
    },
    current(value) {
      const read = value.review;
      return (
        field(value.pull, "html_url") === original.item &&
        field(value.pull, "merged") === merged &&
        field(field(value.pull, "head"), "sha") === head &&
        field(read, "id") === review.id &&
        field(read, "commit_id") === head &&
        field(read, "state") === review.state &&
        field(read, "submitted_at") === review.submitted_at &&
        sameLogin(field(field(read, "user"), "login"), config.owner.github)
      );
    },
    match({ review: read, rows, pull }, _session, key) {
      if (
        !key ||
        field(pull, "html_url") !== original.item ||
        field(pull, "merged") !== merged ||
        field(read, "id") !== review.id ||
        field(read, "commit_id") !== head ||
        !Array.isArray(rows)
      )
        return;
      if (!merged && field(read, "state") !== "DISMISSED") return;
      for (const row of rows) {
        const id = field(row, "id");
        const at = field(row, "created_at");
        if (typeof id !== "number" || !time(at)) continue;
        if (merged) {
          const link = `${original.item}#issuecomment-${id}`;
          if (
            field(row, "html_url") === link &&
            field(row, "body") === repairWords(followUp, key, false) &&
            text(field(field(row, "user"), "login")) &&
            !sameLogin(field(field(row, "user"), "login"), config.owner.github)
          ) {
            return { id: String(id), link, at };
          }
        } else {
          const dismissed = field(row, "dismissed_review");
          if (
            field(row, "event") === "review_dismissed" &&
            field(dismissed, "review_id") === review.id &&
            matchesOwnerRepairWords(field(dismissed, "dismissal_message"), dismiss, key) &&
            sameLogin(field(field(row, "actor"), "login"), config.owner.github)
          ) {
            return { id: String(id), link: `${original.item}#pullrequestreview-${review.id}`, at };
          }
        }
      }
    },
  };
  return prepareRepair(operation, await operation.read());
}
