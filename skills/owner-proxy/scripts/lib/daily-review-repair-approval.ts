import { isDeepStrictEqual } from "node:util";
import {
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
import { asObject, field } from "./json.ts";

type Row = Record<string, unknown>;
type DispatchContext = RepairContext & { ask: Row; notice: NoticeTarget };

export async function approvalRepair(
  ctx: DispatchContext,
  replacement: Extract<Replacement, { kind: "approval" }>
) {
  const { original, correction, delivery, ask } = ctx;
  const documents = field(original.revision, "documents");
  const review = asObject(field(original.receipt, "review"));
  const artifact = review?.artifact_id;
  const version = review?.version;
  if (
    !review ||
    !text(review.id) ||
    !time(review.created_at) ||
    !text(artifact) ||
    !/^[0-9a-f-]{36}$/i.test(artifact) ||
    !Number.isSafeInteger(version) ||
    Number(version) < 1 ||
    review.ask_id !== ask.id ||
    !Array.isArray(documents) ||
    documents.length !== 1 ||
    field(documents[0], "artifact_id") !== artifact ||
    field(documents[0], "version") !== version ||
    field(review.actor, "kind") !== "user" ||
    !sameLogin(field(review.actor, "id"), ctx.config.owner.email) ||
    field(field(review.actor, "act"), "session") !== (original.judge_session ?? original.session) ||
    review.state === replacement.action
  )
    throw new RepairRefused("No matching confirmed single-document approval at the judged version");
  const askDocuments = field(ask.approval, "documents");
  if (
    !Array.isArray(askDocuments) ||
    askDocuments.length !== 1 ||
    field(askDocuments[0], "artifact_id") !== artifact ||
    field(askDocuments[0], "version") !== version
  ) {
    throw new RepairRefused("Current approval request does not name the judged document version");
  }
  const base = `/api/v1/artifacts/${artifact}`;
  const operation: RepairOperation<{ approval: Row; reviews: unknown[] }> = {
    notice: ctx.notice,
    write(key) {
      return {
        source: "dispatch",
        path: `${base}/versions/${version}/reviews`,
        authority: "owner",
        key,
        body: { state: replacement.action, reason: repairWords(replacement.reason, key, true) },
      };
    },
    async read() {
      const current = await delivery.request({ source: "dispatch", path: base });
      const reviews = await delivery.request({ source: "dispatch", path: `${base}/reviews` });
      const approval = asObject(field(current, "approval"));
      if (
        field(current, "id") !== artifact ||
        field(current, "issue_key") !== ask.issue_key ||
        !approval ||
        !Array.isArray(reviews)
      )
        throw new RepairRefused("Cannot read reviews at the approved document");
      return { approval, reviews };
    },
    current({ approval, reviews }) {
      return (
        approval.state === review.state &&
        approval.latest_version === version &&
        approval.at === review.created_at &&
        isDeepStrictEqual(reviews[0], review)
      );
    },
    match({ approval, reviews }, session, key) {
      const newest = asObject(reviews[0]);
      if (
        !newest ||
        !text(newest.id) ||
        !time(newest.created_at) ||
        newest.id === review.id ||
        newest.artifact_id !== artifact ||
        newest.version !== version ||
        newest.state !== replacement.action ||
        newest.ask_id !== null ||
        newest.reason !== repairWords(replacement.reason, key, true) ||
        field(newest.actor, "kind") !== "user" ||
        !sameLogin(field(newest.actor, "id"), ctx.config.owner.email) ||
        field(field(newest.actor, "act"), "session") !== session ||
        approval.state !== replacement.action ||
        approval.latest_version !== version ||
        approval.at !== newest.created_at ||
        Date.parse(newest.created_at) < Date.parse(correction.answered_at)
      )
        return;
      return {
        id: newest.id,
        link: `dispatch://${ask.issue_key}/artifact/${artifact}@v${version}`,
        at: newest.created_at,
      };
    },
  };
  return prepareRepair(operation, await operation.read());
}
