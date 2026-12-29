import { isDeepStrictEqual } from "node:util";
import { approvalRepair } from "./daily-review-repair-approval.ts";
import {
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
import { asObject, field } from "./json.ts";
import { dispatchAskTarget } from "./judge-packet.ts";

type Row = Record<string, unknown>;

type DispatchContext = RepairContext & { ask: Row; path: string; notice: NoticeTarget };

function ownerAnswer(ctx: RepairContext, answer: Row | undefined, session: string) {
  return (
    !!answer &&
    sameLogin(answer.user, ctx.config.owner.email) &&
    field(answer.act, "session") === session
  );
}

function answerContent(answer: Row, selected: string[], words: string | null) {
  return isDeepStrictEqual(answer.selected, selected) && (answer.text ?? null) === words;
}

function issueNotice(ask: Row, issue: string): NoticeTarget {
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
    path: `/api/v1/issues/${issue}/comments`,
    link: `dispatch://${issue}`,
    recipient: `${author.kind === "user" ? "person" : "session"}:${author.id}`,
    thread: ask.id,
  };
}

export async function dispatchRepair(
  ctx: RepairContext,
  replacement: Extract<Replacement, { kind: "question" | "approval" }>
) {
  const { original, delivery } = ctx;
  let target: { issue: string; id: string };
  try {
    target = dispatchAskTarget(original.item);
  } catch {
    throw new RepairRefused("Confirmed act has no Dispatch ask reference");
  }
  if (!original.project || original.project !== target.issue.split("-")[0]) {
    throw new RepairRefused("Confirmed Dispatch ask and ledger project differ");
  }
  const path = `/api/v1/asks/${target.id}`;
  async function readAsk() {
    const response = asObject(await delivery.request({ source: "dispatch", path }));
    const ask = asObject(response?.ask) ?? response;
    if (
      !ask ||
      ask.id !== target.id ||
      ask.issue_key !== target.issue ||
      ask.kind !== replacement.kind ||
      ask.state !== "answered"
    ) {
      throw new RepairRefused("The settled Dispatch ask does not match the confirmed act");
    }
    return ask;
  }
  const ask = await readAsk();
  const source = { ...ctx, ask, path, notice: issueNotice(ask, target.issue) };
  if (replacement.kind === "question")
    return prepareRepair(questionRepair(source, replacement), ask);
  return approvalRepair(source, replacement);
}

function questionRepair(
  ctx: DispatchContext,
  replacement: Extract<Replacement, { kind: "question" }>
): RepairOperation<Row> {
  const { original, correction, ask } = ctx;
  const previous = asObject(field(original.receipt, "answer"));
  const revision = original.revision;
  if (
    !previous ||
    !time(previous.at) ||
    !selectedLabels(previous.selected) ||
    !ownerAnswer(ctx, previous, String(original.judge_session ?? original.session)) ||
    (revision !== null && !time(revision)) ||
    ask.edited_at !== revision
  ) {
    throw new RepairRefused("No matching confirmed answer at the judged Dispatch edit time");
  }
  const labels = Array.isArray(ask.options)
    ? ask.options.map((option) => field(option, "label"))
    : [];
  if (
    replacement.selected.some((label) => !labels.includes(label)) ||
    (ask.multiple !== true && replacement.selected.length > 1)
  ) {
    throw new RepairRefused("The replacement selects options the judged question does not accept");
  }
  if (answerContent(previous, replacement.selected, replacement.text ?? null)) {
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
          selected: replacement.selected,
          text: repairWords(replacement.text, key, true),
        },
      };
    },
    async read() {
      const response = asObject(await ctx.delivery.request({ source: "dispatch", path: ctx.path }));
      return asObject(response?.ask) ?? response ?? {};
    },
    current(value) {
      return value.edited_at === revision && isDeepStrictEqual(value.answer, previous);
    },
    match(value, session, key) {
      const answer = asObject(value.answer);
      if (
        value.id !== ask.id ||
        value.issue_key !== ask.issue_key ||
        value.kind !== "question" ||
        value.state !== "answered" ||
        value.edited_at !== revision ||
        !answer ||
        !time(answer.at) ||
        answer.at === previous.at ||
        Date.parse(answer.at) < Date.parse(correction.answered_at) ||
        !ownerAnswer(ctx, answer, session) ||
        !answerContent(answer, replacement.selected, repairWords(replacement.text, key, true))
      )
        return;
      return {
        id: text(answer.id) ? answer.id : `${ask.id}:${answer.at}`,
        link: original.item,
        at: answer.at,
      };
    },
  };
}
