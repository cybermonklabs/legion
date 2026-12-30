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
import { dispatchRepairReceipt } from "./daily-review-repair-dispatch-receipt.ts";
import { asObject, field } from "./json.ts";

type Row = Record<string, unknown>;
type DispatchContext = RepairContext & { ask: Row; path: string; notice: NoticeTarget };

function documentVersions(value: unknown) {
  if (!Array.isArray(value) || value.length === 0) return;
  const documents = new Map<string, number>();
  for (const row of value) {
    const id = field(row, "artifact_id");
    const version = field(row, "version");
    if (
      !text(id) ||
      !/^[0-9a-f-]{36}$/i.test(id) ||
      documents.has(id) ||
      typeof version !== "number" ||
      !Number.isSafeInteger(version) ||
      version < 1
    )
      return;
    documents.set(id, version);
  }
  return documents;
}

function hasSender(act: unknown, session: string, tokenId: string) {
  return field(act, "session") === session && field(act, "token_id") === tokenId;
}

export async function approvalRepair(
  ctx: DispatchContext,
  replacement: Extract<Replacement, { kind: "approval" }>
) {
  const { original, correction, delivery, ask, path } = ctx;
  const documents = documentVersions(field(original.revision, "documents"));
  const observed = asObject(original.read_back);
  const priorAsk = asObject(observed?.ask);
  const answer = asObject(observed?.answer);
  const priorReviews = observed?.reviews;
  const askId = ask.id;
  const editedAt = priorAsk?.edited_at;
  const answerAt = answer?.at;
  const judge = original.judge_session;
  const token = original.token_id;
  const owner = ctx.config.owner.email;
  const nextChoice = replacement.action === "approved" ? "Approve" : "Request changes";
  const priorChoice = nextChoice === "Approve" ? "Request changes" : "Approve";
  if (
    !documents ||
    !text(askId) ||
    !priorAsk ||
    priorAsk.id !== askId ||
    priorAsk.kind !== "approval" ||
    priorAsk.state !== "answered" ||
    priorAsk.issue_key !== ask.issue_key ||
    !isDeepStrictEqual(documentVersions(field(priorAsk.approval, "documents")), documents) ||
    (editedAt !== null && !time(editedAt)) ||
    !answer ||
    !time(answerAt) ||
    !sameLogin(answer.user, owner) ||
    !isDeepStrictEqual(answer.selected, [priorChoice]) ||
    !text(judge) ||
    !text(token) ||
    !hasSender(answer.act, judge, token) ||
    !Array.isArray(priorReviews) ||
    priorReviews.length !== documents.size
  )
    throw new RepairRefused("No matching confirmed approval answer and document set");

  const priorState = priorChoice === "Approve" ? "approved" : "changes_requested";
  const bindings = Array.from(documents, ([artifact_id, version]) => {
    const matching = priorReviews.filter((row) => field(row, "artifact_id") === artifact_id);
    const review = asObject(matching[0]);
    const actor = asObject(review?.actor);
    if (
      matching.length !== 1 ||
      !text(review?.id) ||
      review.ask_id !== askId ||
      review.version !== version ||
      review.state !== priorState ||
      actor?.kind !== "user" ||
      !sameLogin(actor.id, owner) ||
      !hasSender(actor.act, judge, token)
    )
      throw new RepairRefused("No matching prior approval review for a judged document");
    return { artifact_id, version, expected_review_id: review.id, review };
  });
  function matchesAsk(value: Row) {
    return (
      value.id === askId &&
      value.kind === "approval" &&
      value.issue_key === ask.issue_key &&
      value.state === "answered" &&
      value.edited_at === editedAt &&
      isDeepStrictEqual(documentVersions(field(value.approval, "documents")), documents)
    );
  }

  const operation: RepairOperation<{ ask: Row; latest: Row[] }> = {
    notice: ctx.notice,
    write(key) {
      return {
        source: "dispatch",
        path: `/api/v2/asks/${askId}/approval-review-corrections`,
        authority: "owner",
        key,
        body: {
          expected_edited_at: editedAt,
          expected_answer_at: answerAt,
          documents: bindings.map(({ artifact_id, version, expected_review_id }) => ({
            artifact_id,
            version,
            expected_review_id,
          })),
          state: replacement.action,
          reason: repairWords(replacement.reason, key, true),
          actor: { kind: "session", id: delivery.session },
        },
      };
    },
    async read() {
      const response = asObject(await delivery.request({ source: "dispatch", path }));
      const latest = await Promise.all(
        bindings.map(async ({ artifact_id }) => {
          const rows = await delivery.request({
            source: "dispatch",
            path: `/api/v1/artifacts/${artifact_id}/reviews`,
          });
          const newest = Array.isArray(rows) && asObject(rows[0]);
          if (!newest) throw new RepairRefused("Cannot read reviews for a judged document");
          return newest;
        })
      );
      return { ask: asObject(response?.ask) ?? response ?? {}, latest };
    },
    current(source) {
      return (
        matchesAsk(source.ask) &&
        isDeepStrictEqual(source.ask.answer, answer) &&
        bindings.every(({ review }, index) => isDeepStrictEqual(source.latest[index], review))
      );
    },
    async match(source, session, key, tokenId) {
      const replacementAnswer = asObject(source.ask.answer);
      const at = replacementAnswer?.at;
      const reason = repairWords(replacement.reason, key, true);
      if (
        !matchesAsk(source.ask) ||
        !tokenId ||
        !replacementAnswer ||
        !time(at) ||
        Date.parse(at) < Date.parse(correction.answered_at) ||
        at === answerAt ||
        replacementAnswer.text !== reason ||
        !isDeepStrictEqual(replacementAnswer.selected, [nextChoice]) ||
        !sameLogin(replacementAnswer.user, owner) ||
        !hasSender(replacementAnswer.act, session, tokenId) ||
        !bindings.every((document, index) => {
          const review = source.latest[index];
          const actor = asObject(review?.actor);
          return (
            text(review?.id) &&
            review.id !== document.expected_review_id &&
            review.ask_id === askId &&
            review.artifact_id === document.artifact_id &&
            review.version === document.version &&
            review.state === replacement.action &&
            review.reason === reason &&
            time(review.created_at) &&
            Date.parse(review.created_at) >= Date.parse(correction.answered_at) &&
            actor?.kind === "user" &&
            sameLogin(actor.id, owner) &&
            hasSender(actor.act, session, tokenId)
          );
        })
      )
        return;
      return dispatchRepairReceipt(ctx, ask, answer, replacementAnswer, session, tokenId);
    },
  };
  return prepareRepair(operation, await operation.read());
}
