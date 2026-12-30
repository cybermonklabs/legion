import {
  captureCommand,
  type DispatchGet,
  dispatchApiAnswer,
  dispatchCreateKey,
} from "./commands.ts";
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
import { learningReviewAskId, reviewAskId } from "./learning-review-ref.ts";
import type { Owner } from "./learning-types.ts";
import type { Ledger } from "./ledger.ts";

export const learningDispatchGet: DispatchGet = async (path) => {
  const result = await captureCommand(["dispatch", "api", "--path", path], { timeoutMs: 30_000 });
  return dispatchApiAnswer(result.code, result.stdout, result.stderr);
};

type ReviewIntent = {
  parent: string;
  ref: string;
  question: string;
  owner: string;
  session: string;
};
type ReviewRequest = Omit<ReviewIntent, "session">;

function reviewIntent(entry: ProxyEntry): ReviewIntent | undefined {
  if (entry.type !== "principle_target") return;
  const kind = asObject(entry.target)?.kind;
  if (kind !== "file" && kind !== "document") return;
  const { parent, ref, question, owner, session } = asObject(entry.review_intent) ?? {};
  if (
    typeof parent !== "string" ||
    !/^\/api\/v1\/(?:issues\/[A-Z][A-Z0-9]*-\d+|artifacts\/[\da-f-]{36})\/asks$/.test(parent) ||
    typeof ref !== "string" ||
    !/^dispatch:\/\/[A-Z][A-Z0-9]*(?:-\d+|\/artifact\/[\w.-]+|\/spec)$/.test(ref) ||
    typeof question !== "string" ||
    typeof owner !== "string" ||
    typeof session !== "string" ||
    !session
  )
    return;
  return { parent, ref, question, owner, session };
}

function sameReviewContainer(first: ReviewRequest, second: ReviewRequest) {
  return first.parent === second.parent && first.ref === second.ref && first.owner === second.owner;
}

async function originalQuestion(ask: Record<string, unknown>, id: string) {
  if (ask.edited_at == null) return ask.question;
  const response = await learningDispatchGet(`/api/v1/asks/${id}`);
  const body = asObject(response.body);
  const current = asObject(body?.ask);
  const edits = body?.edits;
  const original = asObject(asObject(Array.isArray(edits) ? edits[0] : undefined)?.previous);
  if (
    response.status !== 200 ||
    current?.id !== id ||
    current.kind !== "question" ||
    typeof original?.question !== "string"
  )
    throw new Error(`Cannot verify the original wording of review ask ${id}`);
  return original.question;
}

async function findReviewAsk(intents: readonly ReviewIntent[]) {
  const first = intents[0];
  if (!first) return;
  const response = await learningDispatchGet(`${first.parent}?state=all`);
  const asks = asObject(response.body)?.asks ?? response.body;
  if (response.status !== 200 || !Array.isArray(asks))
    throw new Error(`Cannot read prior review asks for ${first.ref}`);
  const container = first.parent.split("/").at(-2);
  const containerField = first.parent.startsWith("/api/v1/issues/") ? "issue_key" : "artifact_id";
  const matches = new Set<string>();
  for (const value of asks) {
    const ask = asObject(value);
    const author = asObject(ask?.author);
    const askContainer = ask?.[containerField];
    const target = ask?.asked_of ?? ask?.waiting_on_person;
    if (
      ask?.kind !== "question" ||
      (askContainer !== undefined && askContainer !== container) ||
      typeof target !== "string" ||
      target.toLowerCase() !== first.owner ||
      author?.kind !== "session" ||
      author.proven !== true ||
      !intents.some((intent) => intent.session === author.id)
    )
      continue;
    const ref = `${first.ref}/ask/${String(ask.id)}`;
    const id = reviewAskId(ref);
    if (!id) continue;
    const question = await originalQuestion(ask, id);
    if (intents.some((intent) => intent.session === author.id && intent.question === question))
      matches.add(ref);
  }
  if (matches.size > 1)
    throw new Error(`More than one native learning review ask exists for ${first.ref}`);
  return matches.values().next().value;
}

async function saveIntent(ledger: Ledger, plan: ProxyEntry, intent: ReviewIntent, ask?: string) {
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
      review_ask: ask,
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

export function recordReviewIntent(ledger: Ledger, plan: ProxyEntry) {
  return async (
    parent: string,
    ref: string,
    question: string,
    owner: Owner,
    stop: () => Promise<void>,
    options?: { label: string; description: string }[],
    recoverOnly = false
  ) => {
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
    const saved = records.findLast(learningReviewAskId)?.review_ask;
    if (typeof saved === "string") {
      if (committed) {
        await attributeCommittedLearningCreate(write, committed, async () => saved, recordCommit);
      }
      return saved;
    }
    let ask = committed
      ? await attributeCommittedLearningCreate(
          write,
          committed,
          () => findReviewAsk(previous),
          recordCommit
        )
      : await findReviewAsk(previous);
    if (!ask && recoverOnly) return undefined;
    if (!ask && previous.length)
      throw new Error(`Delivery of the owner review ask for ${ref} remains uncertain`);
    const intent = previous[0] ?? { ...request, session: proxySession() };
    if (!ask) {
      await stop();
      await saveIntent(ledger, plan, intent);
      await stop();
      const outcome = await postLearningCreate(parent, write, {
        asked_of: owner.email,
        question: intent.question,
        options,
        actor: { kind: "session", id: intent.session },
      });
      ask =
        outcome === "committed_no_receipt"
          ? await attributeCommittedLearningCreate(
              write,
              undefined,
              () => findReviewAsk([intent]),
              recordCommit
            )
          : await findReviewAsk([intent]);
    }
    if (!ask) throw new Error(`The owner review ask for ${ref} did not read back`);
    if (!records.some((row) => learningReviewAskId(row) === reviewAskId(ask))) {
      await saveIntent(ledger, plan, intent, ask);
    }
    return ask;
  };
}

export type ReviewPublisher = ReturnType<typeof recordReviewIntent>;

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
    let ask: string | undefined;
    try {
      ask = await findReviewAsk(intents);
    } catch (error) {
      if (!unreadable) throw error;
      const intent = intents[0];
      await unreadable(intent.ref, (item) => reviewContainerIncludes(intent, item), error);
      continue;
    }
    if (ask) records.push(await saveIntent(ledger, plan, intents[0], ask));
  }
}
