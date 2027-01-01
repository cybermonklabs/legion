import { isDeepStrictEqual } from "node:util";
import {
  explicitReviewChoices,
  reviewChoices,
  reviewContainsAnswer,
} from "./daily-review-choices.ts";
import { approvalRepair } from "./daily-review-repair-approval.ts";
import {
  type DispatchRepairContext,
  matchesOwnerRepairWords,
  matchesSettledDispatchAsk,
  type NoticeTarget,
  prepareRepair,
  type RepairContext,
  type RepairOperation,
  RepairRefused,
  type Replacement,
  repairWords,
  sameLogin,
  selectedLabels,
  text,
  time,
} from "./daily-review-repair-contract.ts";
import { dispatchRepairReceipt } from "./daily-review-repair-dispatch-receipt.ts";
import {
  type DispatchAskTarget,
  dispatchAskTarget,
  readAsk,
  UnreadableDispatchFact,
} from "./dispatch-ask.ts";
import { asObject, field } from "./json.ts";

type Row = Record<string, unknown>;

function ownerAnswer(
  ctx: RepairContext,
  answer: Row | undefined,
  session: string,
  tokenId?: unknown
) {
  return (
    !!answer &&
    sameLogin(answer.user, ctx.config.owner.email) &&
    field(answer.act, "session") === session &&
    (tokenId === undefined || field(answer.act, "token_id") === tokenId)
  );
}

function answerContent(answer: Row, selected: readonly string[], words: string | null) {
  return isDeepStrictEqual(answer.selected, selected) && (answer.text ?? null) === words;
}

function askerNotice(
  ask: Row,
  root: { path: string; link: string },
  artifactId?: string
): NoticeTarget {
  const author = asObject(ask.author);
  if (
    !text(author?.id) ||
    !/^[\w@.+:-]+$/.test(author.id) ||
    !text(ask.id) ||
    (author.kind !== "user" && author.kind !== "session")
  )
    throw new RepairRefused("Cannot identify the Dispatch asker");
  return {
    source: "dispatch",
    path: `${artifactId ? `/api/v1/artifacts/${artifactId}` : root.path}/comments`,
    link: root.link,
    recipient: `${author.kind === "user" ? "person" : "session"}:${author.id}`,
    thread: ask.id,
    ...(artifactId && { artifactId }),
  };
}

export async function dispatchRepair(
  ctx: RepairContext,
  replacement: Extract<Replacement, { kind: "question" | "approval" }>
) {
  const { original, delivery } = ctx;
  let target: DispatchAskTarget;
  try {
    target = dispatchAskTarget(original.item);
  } catch {
    throw new RepairRefused("Confirmed act has no Dispatch ask reference");
  }
  if (!original.project || original.project !== target.project) {
    throw new RepairRefused("Confirmed Dispatch ask and ledger project differ");
  }
  const path = `/api/v1/asks/${target.id}`;
  const { ask, document } = await readAsk(target, async (requested) => {
    const response = await delivery.request({ source: "dispatch", path: requested });
    return requested === path && !asObject(field(response, "ask")) ? { ask: response } : response;
  }).catch((error: unknown) => {
    if (error instanceof UnreadableDispatchFact)
      throw new RepairRefused("The settled Dispatch ask does not match the confirmed act");
    throw error;
  });
  if (ask.kind !== replacement.kind || ask.state !== "answered") {
    throw new RepairRefused("The settled Dispatch ask does not match the confirmed act");
  }
  const artifactId = document && text(document.id) ? document.id : undefined;
  const root = {
    link: original.item.slice(0, -`/ask/${target.id}`.length),
    path: target.issue ? `/api/v1/issues/${target.issue}` : `/api/v1/artifacts/${artifactId}`,
  };
  const source = { ...ctx, ask, path, notice: askerNotice(ask, root, artifactId) };
  if (replacement.kind === "question")
    return prepareRepair(questionRepair(source, replacement), ask);
  return approvalRepair(source, replacement);
}

function questionRepair(
  ctx: DispatchRepairContext,
  replacement: Extract<Replacement, { kind: "question" }>
): RepairOperation<Row> {
  const { original, correction, ask } = ctx;
  const previous = asObject(
    field(original.read_back, "answer") ?? field(original.receipt, "answer")
  );
  const revision = original.revision;
  if (
    !previous ||
    !time(previous.at) ||
    !selectedLabels(previous.selected) ||
    !ownerAnswer(
      ctx,
      previous,
      String(original.judge_session ?? original.session),
      original.token_id
    ) ||
    (revision !== null && !time(revision)) ||
    ask.edited_at !== revision
  ) {
    throw new RepairRefused("No matching confirmed answer at the judged Dispatch edit time");
  }
  const labels = Array.isArray(ask.options)
    ? ask.options.map((option) => field(option, "label")).filter(text)
    : [];
  const comment = String(correction.answer ?? "");
  const explicit = explicitReviewChoices(comment).length > 0;
  const selected =
    explicit || replacement.selected.length
      ? reviewChoices(comment, replacement.selected, labels)
      : [];
  const answerText = explicit ? undefined : replacement.text;
  if (!selected || (ask.multiple !== true && selected.length > 1)) {
    throw new RepairRefused("The owner's option choice is ambiguous on this question");
  }
  if (answerText && !reviewContainsAnswer(comment, answerText))
    throw new RepairRefused("The owner's replacement answer is ambiguous on this question");
  if (answerContent(previous, selected, answerText ?? null)) {
    throw new RepairRefused("The correction repeats the confirmed answer");
  }
  return {
    notice: ctx.notice,
    write(key) {
      return {
        source: "dispatch",
        path: `${ctx.path}/answer`,
        authority: "owner",
        key,
        body: {
          expected_edited_at: revision,
          expected_answer_at: previous.at,
          selected,
          text: repairWords(answerText, key, true),
        },
      };
    },
    async read() {
      const response = asObject(await ctx.delivery.request({ source: "dispatch", path: ctx.path }));
      return asObject(response?.ask) ?? response ?? {};
    },
    current(value) {
      return (
        matchesSettledDispatchAsk(value, ask) &&
        value.edited_at === revision &&
        isDeepStrictEqual(value.answer, previous)
      );
    },
    async match(value, session, key, tokenId) {
      const answer = asObject(value.answer);
      if (
        !matchesSettledDispatchAsk(value, ask) ||
        value.edited_at !== revision ||
        !text(tokenId) ||
        !answer ||
        !time(answer.at) ||
        answer.at === previous.at ||
        Date.parse(answer.at) < Date.parse(correction.answered_at) ||
        !ownerAnswer(ctx, answer, session, tokenId) ||
        !isDeepStrictEqual(answer.selected, selected) ||
        !matchesOwnerRepairWords(answer.text, answerText, key)
      )
        return;
      return dispatchRepairReceipt(ctx, ask, previous, answer, session, tokenId);
    },
  };
}
