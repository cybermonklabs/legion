import { dispatchCreateKey } from "./commands.ts";
import { newEntry, type ProxyEntry } from "./entry.ts";
import { proxySession } from "./failure-report.ts";
import { asObject } from "./json.ts";
import {
  attributeCommittedLearningCreate,
  type LearningDispatchCreate,
  postLearningCreate,
  reportCommittedLearningCreate,
  savedLearningCommit,
} from "./learning-dispatch-create.ts";
import { learningReviewAskId } from "./learning-review-ref.ts";
import {
  findReviewAsk,
  type ReviewIntent,
  reviewIntent,
  type ReviewOptions,
  reviewQuestion,
  type ReviewReceipt,
  sameReviewContainer,
} from "./learning-review-source.ts";
import type { Owner } from "./learning-types.ts";
import type { Ledger } from "./ledger.ts";

export { learningDispatchGet } from "./learning-dispatch-create.ts";

async function saveIntent(
  ledger: Ledger,
  plan: ProxyEntry,
  intent: ReviewIntent,
  receipt?: ReviewReceipt
) {
  const session = proxySession();
  return ledger.append(
    newEntry({
      type: "principle_target",
      kind: "proxy",
      actor: `agent:${session}`,
      session,
      project: plan.project,
      principle_id: plan.principle_id,
      publication_id: plan.publication_id,
      target: plan.target,
      file_transaction: plan.file_transaction,
      previous_line: plan.previous_line,
      review_intent: intent,
      review_ask: receipt?.ref,
      review_event_id: receipt?.eventId,
    })
  );
}

function reviewKey(row: ProxyEntry) {
  return JSON.stringify([row.principle_id, row.publication_id]);
}

function reviewWrite(plan: ProxyEntry, ref: string): LearningDispatchCreate {
  return {
    key: dispatchCreateKey(
      "learning-review",
      String(plan.principle_id ?? plan.id),
      String(plan.publication_id)
    ),
    ref,
    operation: "learning_review_ask",
  };
}

export type ReviewPublisher = (
  parent: string,
  ref: string,
  question: string,
  owner: Owner,
  stop: () => Promise<void>,
  options?: ReviewOptions,
  recoverOnly?: boolean
) => Promise<string | undefined>;

export function recordReviewIntent(ledger: Ledger, plan: ProxyEntry): ReviewPublisher {
  return async (parent, ref, question, owner, stop, options, recoverOnly = false) => {
    const all = await ledger.readDays();
    const records = all.filter((row) => reviewKey(row) === reviewKey(plan));
    const previous = records.flatMap((row) => reviewIntent(row) ?? []);
    const request = { parent, ref, question, owner: owner.email.toLowerCase() };
    if (previous.some((intent) => !sameReviewContainer(intent, request)))
      throw new Error("The owner or parent of the saved review ask changed");
    const write = reviewWrite(plan, ref);
    const committed = savedLearningCommit(all, write);
    const recordCommit = (fields: Record<string, unknown>) => {
      const session = proxySession();
      return ledger.append(
        newEntry({
          ...fields,
          kind: "proxy",
          session,
          actor: `agent:${session}`,
          project: plan.project,
          principle_id: plan.principle_id,
        })
      );
    };
    const saved = records.findLast(
      (row) => learningReviewAskId(row) && typeof row.review_event_id === "number"
    );
    if (saved && typeof saved.review_ask === "string") {
      if (committed) await reportCommittedLearningCreate(write, committed);
      return saved.review_ask;
    }
    let receipt = committed
      ? await attributeCommittedLearningCreate(
          write,
          committed,
          () => findReviewAsk(write, previous),
          recordCommit
        )
      : await findReviewAsk(write, previous);
    if (!receipt && recoverOnly) return;
    const origin = previous[0];
    const session = proxySession();
    const intent = {
      ...request,
      question: reviewQuestion(origin?.question ?? question, write.key),
      session,
      ...(origin?.options ? { options: origin.options } : options ? { options } : {}),
    };
    if (!receipt) {
      await stop();
      const sending = previous.some(
        (row) => row.session === session && row.question === intent.question
      )
        ? previous
        : [...previous, intent];
      if (sending !== previous) await saveIntent(ledger, plan, intent);
      await stop();
      const outcome = await postLearningCreate(parent, write, {
        asked_of: intent.owner,
        question: intent.question,
        options: intent.options,
      });
      if (outcome.status === "uncertain") {
        receipt = await findReviewAsk(write, sending);
      } else {
        receipt = await attributeCommittedLearningCreate(
          write,
          undefined,
          async () => {
            if (outcome.status === "committed_no_receipt") return findReviewAsk(write, sending);
            const native = asObject(outcome.receipt);
            if (typeof native?.id !== "string" || typeof native.opened_event_id !== "number") return;
            return findReviewAsk(write, sending, { id: native.id, eventId: native.opened_event_id });
          },
          recordCommit
        );
      }
    }
    if (!receipt) throw new Error(`The owner review ask for ${ref} did not read back`);
    await saveIntent(ledger, plan, intent, receipt);
    return receipt.ref;
  };
}

function reviewContainerIncludes(intent: ReviewIntent, item: string): boolean {
  if (item.startsWith(`${intent.ref}/ask/`)) return true;
  if (!intent.parent.startsWith("/api/v1/artifacts/")) return false;
  const artifact = intent.parent.split("/").at(-2);
  const project = intent.ref.split("/")[2];
  return item.startsWith(`dispatch://${project}/artifact/${artifact}/ask/`);
}

interface ReviewRecovery {
  item?: string;
  unreadable?(ref: string, matches: (item: string) => boolean, error: unknown): Promise<void>;
}

export async function recoverReviewAsks(
  ledger: Ledger,
  records: ProxyEntry[],
  { item, unreadable }: ReviewRecovery = {}
) {
  const known = new Set(
    records.filter((row) => learningReviewAskId(row)).map((row) => row.principle_id)
  );
  const pending = new Map<string, { plan: ProxyEntry; intents: ReviewIntent[] }>();
  for (const row of records) {
    const intent = reviewIntent(row);
    if (!intent || known.has(row.principle_id)) continue;
    if (item && !reviewContainerIncludes(intent, item)) continue;
    const key = reviewKey(row);
    const current = pending.get(key);
    if (current && sameReviewContainer(current.intents[0], intent)) current.intents.push(intent);
    else pending.set(key, { plan: row, intents: [intent] });
  }
  for (const { plan, intents } of pending.values()) {
    const write = reviewWrite(plan, intents[0].ref);
    const committed = savedLearningCommit(records, write);
    if (committed) await reportCommittedLearningCreate(write, committed);
    let receipt: ReviewReceipt | undefined;
    try {
      receipt = await findReviewAsk(write, intents);
    } catch (error) {
      if (!unreadable) throw error;
      const intent = intents[0];
      await unreadable(intent.ref, (item) => reviewContainerIncludes(intent, item), error);
      continue;
    }
    if (receipt) records.push(await saveIntent(ledger, plan, intents[0], receipt));
  }
}
