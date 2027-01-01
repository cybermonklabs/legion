import { linkedDecisions } from "../kinds/code-owner-reviews/discussion.ts";
import { askItem } from "../kinds/dispatch/shape.ts";
import { readAsDispatchOwner } from "../kinds/dispatch/transport.ts";
import { effectiveMode, loadConfig, type ProxyConfig } from "./config.ts";
import { dispatchAskTarget, readAsk } from "./dispatch-ask.ts";
import { isLifecycleEntry, newEntry, type ProxyEntry } from "./entry.ts";
import { field, stringField } from "./json.ts";
import { readJudgeInstructions } from "./judge-instructions.ts";
import { recordedJudgeSample } from "./judge-records.ts";
import { openLedger, stopIsCurrent } from "./ledger.ts";
import { requireCurrentLedger } from "./lifecycle-location.ts";
import type { WakeFields } from "./wake-state.ts";

function plainQuestion(question: string) {
  return question
    .trim()
    .replace(/\[[^[\]\n]+\]\((https:\/\/[^)\s]+)\)/g, "$1")
    .replace(/\s+/g, " ");
}

export function linkedReviewQuestion(question: string, pull: string): boolean {
  const plain = plainQuestion(question);
  if (!plain.includes(pull)) return false;
  const form = plain.replace(pull, "<pull>");
  return /^(?:(?:can|could|would|will) you\s+)?(?:please\s+)?(?:review|approve|request changes on)\s+(?:this (?:pr|pull request)\s*:?\s*)?<pull>\s*[?.!]?$/i.test(
    form
  );
}

export function linkedGitHubItem(question: string): string | undefined {
  const plain = plainQuestion(question);
  const pull = plain.match(/https:\/\/github\.com\/[\w.-]+\/[\w.-]+\/pull\/\d+/i)?.[0];
  if (pull && linkedReviewQuestion(question, pull)) return pull;
  return plain.match(
    /^(?:(?:can|could|would|will) you\s+)?(?:please\s+)?(?:approve|reject)\s+(?:(?:this|the)\s+)?(?:deployment(?: run)?\s*:?\s*)?(https:\/\/github\.com\/[\w.-]+\/[\w.-]+\/actions\/runs\/\d+(?:#environment-\d+)?)\s*[?.!]?$/i
  )?.[1];
}

export function linkedReceiptMatches(receipt: WakeFields, githubItem: string) {
  if (
    receipt.type !== "confirmed" ||
    typeof receipt.item !== "string" ||
    receipt.item.toLowerCase() !== githubItem.toLowerCase() ||
    !stringField(receipt, "judge_session").trim() ||
    !stringField(receipt, "token_id").trim() ||
    !stringField(receipt, "source_id").trim()
  )
    return false;
  if (receipt.kind === "deployments") return /#environment-\d+$/i.test(githubItem);
  if (receipt.kind !== "code_owner_reviews") return false;
  return (
    field(field(receipt.read_back, "review"), "state") !== "DISMISSED" &&
    field(receipt.read_back, "head_change") === undefined
  );
}

export function unhandledLinkedAsks(receipt: WakeFields, records: readonly WakeFields[]) {
  if (typeof receipt.item !== "string" || !linkedReceiptMatches(receipt, receipt.item)) return [];
  const refs = new Set<string>();
  const named = linkedAskRef(receipt);
  if (named) refs.add(named);
  const questions = new Map<string, WakeFields>();
  for (const row of records) {
    if (row.kind === "questions" && typeof row.item === "string") questions.set(row.item, row);
  }
  for (const [ref, row] of questions) {
    if (typeof row.linked_item === "string" && linkedReceiptMatches(receipt, row.linked_item))
      refs.add(ref);
  }
  return [...refs].filter(
    (ref) =>
      !records.some(
        (row) =>
          (row.linked_act_id === receipt.id && row.linked_ask_ref === ref) ||
          (row.linked_review_id === receipt.id && ref === named)
      )
  );
}

export function linkedAskRef(review: WakeFields): string | undefined {
  if (review.kind !== "code_owner_reviews" || review.type !== "confirmed" || !review.item) return;
  const source = field(review.read_back, "pull");
  const links = linkedDecisions(
    `${stringField(source, "title")}\n${stringField(source, "body")}`
  ).filter(({ id }) => id);
  return links.length === 1 ? links[0]?.ref : undefined;
}

export async function prepareLinkedQuestion(
  review: ProxyEntry,
  ref: string,
  config: ProxyConfig,
  session: string
) {
  if (!review.item || !linkedReceiptMatches(review, review.item)) return;
  const target = dispatchAskTarget(ref);
  const fresh = loadConfig(config.path);
  if (fresh.ledger !== config.ledger) return "waiting";
  const ledger = openLedger(requireCurrentLedger(fresh));
  const records = await ledger.readDays();
  if (
    stopIsCurrent(records) ||
    effectiveMode(fresh, records, "questions", target.project) !== "decide"
  )
    return "waiting";
  if (
    fresh.always_ask.some((key) =>
      [ref, target.issue, target.id, target.project, "kind:questions"].includes(key)
    )
  )
    return "waiting";
  const previous = records.findLast(
    (row) => isLifecycleEntry(row) && row.kind === "questions" && row.item === ref
  );
  if (
    previous &&
    (previous.verdict === "hold" ||
      previous.verdict === "cannot_judge" ||
      ["confirmed", "unknown", "owner_answer"].includes(previous.type))
  )
    return;
  if (
    previous &&
    ["intent", "sending", "sent", "judging", "verdict_before"].includes(previous.type)
  )
    return "waiting";
  const { ask } = await readAsk(target, (path) => readAsDispatchOwner(fresh, path));
  if (
    ask.kind !== "question" ||
    ask.state !== "open" ||
    ask.answer != null ||
    linkedGitHubItem(stringField(ask, "question"))?.toLowerCase() !== review.item.toLowerCase()
  )
    return;
  if (stringField(ask, "waiting_on_person").toLowerCase() !== fresh.owner.email.toLowerCase())
    return "waiting";
  const { item, project, revision, arrived, keys } = askItem(ask, "question");
  if (revision !== null && typeof revision !== "string") return "waiting";
  if (fresh.always_ask.some((key) => keys?.includes(key))) return "waiting";
  const prior = records.findLast(
    (row) =>
      isLifecycleEntry(row) &&
      row.kind === "questions" &&
      row.item === item &&
      row.revision === revision
  );
  if (prior?.id !== previous?.id && prior) return "waiting";
  const sample = recordedJudgeSample(records, { kind: "questions", item, revision });
  if (sample === undefined) return "waiting";
  const reviewLink = stringField(review, "link");
  if (!reviewLink) return;
  const statement =
    review.kind === "deployments"
      ? review.action === "approve"
        ? "approved the deployment"
        : "rejected the deployment"
      : review.action === "approve"
        ? "approved the pull request"
        : "requested changes";
  const attempt = field(
    review.read_back,
    review.action === "approve" ? "approved_attempt" : "rejected_attempt"
  );
  const qualification =
    review.kind !== "deployments"
      ? ""
      : typeof attempt === "number" &&
          Number.isSafeInteger(attempt) &&
          attempt > 0 &&
          field(review.read_back, "attempt_attribution") !== "unknown"
        ? ` on attempt ${attempt}`
        : " for this run and environment. GitHub did not identify the attempt";
  const { revision: instructionsRevision } = await readJudgeInstructions(fresh, project, records);
  return ledger.append(
    newEntry({
      type: "verdict",
      kind: "questions",
      state: "final",
      mode: "decide",
      item,
      project,
      revision,
      arrived,
      judge_session: session,
      session,
      actor: session,
      verdict: "act",
      action: "answer",
      instructions_revision: instructionsRevision,
      sample,
      act_text: `I ${statement}${qualification}. [GitHub decision](${reviewLink})`,
      evidence: [{ link: reviewLink, quote: stringField(review, "act_text") }],
      confirms_act: review.id,
    }),
    { ifLatest: prior?.id ?? null, ifRunning: true }
  );
}
