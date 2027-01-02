import { createHash } from "node:crypto";
import { askPath, dispatchOmissions } from "./dispatch-ask.ts";
import { asObject, field, isStrings, stringField } from "./json.ts";
import { UnreadableJudgeFact } from "./judge-read-failures.ts";
import { timestampMicros } from "./timestamp.ts";

export interface InstructionDecision {
  source: string;
  revision: string;
}

export interface InstructionDecisionRead {
  ownerEmail: string;
  readDispatch: (path: string, asOf?: string) => Promise<unknown>;
  asOf?: string;
}

interface DecisionCitation {
  kind: "answer" | "review" | "principle";
  link: string;
  quotes: readonly string[];
}

const uuid = "[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}";
const documentId = new RegExp(`^${uuid}$`);
const sourceRef = new RegExp(
  `^dispatch://([A-Z][A-Z0-9]*)(-\\d+)?(?:/artifact/([a-zA-Z0-9._-]+))?(/ask/${uuid})?/(ask|comment)/(${uuid})$`
);
const reviewRef = /^dispatch:\/\/([A-Z][A-Z0-9]*)(-\d+)?\/artifact\/([a-zA-Z0-9._-]+)@v([1-9]\d*)$/;
const pageSize = 100;
const requiredAskParts = [
  ["question", "the question of each ask whose wording a restore changed"],
  ["options", "the options of each ask whose wording a restore changed"],
  ["anchor.block_id", "the block id of each anchor a backfill pinned with no event"],
] as const;

function unreadable(source: string, reason: string): UnreadableJudgeFact {
  return new UnreadableJudgeFact(`Cannot verify the cited decision at ${source}: ${reason}`);
}

function readableDate(value: unknown, cutoff: bigint | undefined): value is string {
  const date = typeof value === "string" ? timestampMicros(value) : undefined;
  return date !== undefined && (cutoff === undefined || date <= cutoff);
}

function fromOwner(value: unknown, read: InstructionDecisionRead): boolean {
  return typeof value === "string" && value.toLowerCase() === read.ownerEmail.toLowerCase();
}

async function verifyAnchor(
  row: Record<string, unknown>,
  target: { project: string; issue: string | null; artifact?: string },
  source: string,
  read: InstructionDecisionRead
) {
  const { project, issue, artifact } = target;
  if (row.issue_key !== issue)
    throw unreadable(source, "the response belongs to a different issue");
  if (!artifact) return;
  const id = stringField(row, "artifact_id");
  if (!documentId.test(id)) throw unreadable(source, "the response has no artifact identity");
  const metadata = asObject(await read.readDispatch(`/api/v1/artifacts/${id}`, read.asOf));
  if (
    metadata?.id !== id ||
    metadata.project !== project ||
    metadata.issue_key !== issue ||
    (id !== artifact && metadata.slug !== artifact)
  )
    throw unreadable(source, "the response belongs to a different artifact");
}

function answerParts(
  row: Record<string, unknown>,
  source: string,
  read: InstructionDecisionRead,
  cutoff: bigint | undefined
) {
  const answer = asObject(row.answer);
  if (
    !answer ||
    !fromOwner(answer.user, read) ||
    answer.act != null ||
    !readableDate(answer.at, cutoff) ||
    typeof row.question !== "string" ||
    !row.question.trim() ||
    (answer.selected != null && !isStrings(answer.selected)) ||
    (answer.text != null && typeof answer.text !== "string")
  )
    throw unreadable(source, "no readable owner answer matched the requested date");
  const selected = Array.isArray(answer.selected) ? answer.selected : [];
  const text = typeof answer.text === "string" ? answer.text : "";
  const words = [...selected, text].filter((part) => part.trim());
  const options = Array.isArray(row.options)
    ? row.options.map((option) => [field(option, "label"), field(option, "description")])
    : [];
  return {
    words,
    version: [
      row.artifact_id,
      row.block_id,
      row.anchor,
      row.question,
      options,
      answer.at,
      answer.act,
      selected,
      text,
    ],
  };
}

function commentParts(
  row: Record<string, unknown>,
  source: string,
  read: InstructionDecisionRead,
  cutoff: bigint | undefined
) {
  const actor = asObject(row.author);
  const text = stringField(row, "body");
  const changed = row.edited_at ?? row.updated_at ?? row.created_at;
  if (
    actor?.kind !== "user" ||
    !fromOwner(actor.id, read) ||
    actor.act != null ||
    !readableDate(row.created_at, cutoff) ||
    !readableDate(changed, cutoff) ||
    !text.trim()
  )
    throw unreadable(source, "no readable owner comment matched the requested date");
  return {
    words: [text],
    version: [row.artifact_id, row.ask_id, row.created_at, changed, actor.act, text],
  };
}

async function reviewParts(
  ref: RegExpExecArray,
  source: string,
  read: InstructionDecisionRead,
  cutoff: bigint | undefined
) {
  const [, project, issueNumber, document, requestedVersion] = ref;
  const issue = issueNumber ? project + issueNumber : null;
  const version = Number(requestedVersion);
  if (!Number.isSafeInteger(version)) throw unreadable(source, "invalid review version");
  const root = issue ? `/api/v1/issues/${issue}` : `/api/v1/projects/${project}`;
  const metadataPath = documentId.test(document)
    ? `/api/v1/artifacts/${document}`
    : `${root}/artifacts/${document}`;
  const metadata = asObject(await read.readDispatch(metadataPath, read.asOf));
  const artifact = stringField(metadata, "id");
  if (
    !documentId.test(artifact) ||
    metadata?.project !== project ||
    metadata.issue_key !== issue ||
    (artifact !== document && metadata.slug !== document)
  )
    throw unreadable(source, "no matching native review document");

  const log = `/api/v1/${issue ? `issues/${issue}` : `artifacts/${artifact}`}/events`;
  let before: number | undefined;
  for (;;) {
    const path = `${log}?order=desc&limit=${pageSize}${before === undefined ? "" : `&before=${before}`}`;
    const page = await read.readDispatch(path, read.asOf);
    if (!Array.isArray(page) || page.length > pageSize)
      throw unreadable(source, "the native review event page is unreadable");
    let last = before ?? Infinity;
    for (const value of page) {
      const event = asObject(value);
      if (
        typeof event?.seq !== "number" ||
        !Number.isSafeInteger(event.seq) ||
        event.seq < 1 ||
        event.seq >= last ||
        typeof event.type !== "string"
      )
        throw unreadable(source, "the review event sequence is unreadable");
      last = event.seq;
      if (event.type !== "artifact.approved" && event.type !== "artifact.changes_requested")
        continue;
      const payload = asObject(event.payload);
      if (payload?.artifact_id !== artifact || payload.version !== version) continue;
      const actor = asObject(payload.actor);
      if (
        payload.kind !== "person" ||
        payload.carries_version != null ||
        actor?.kind !== "user" ||
        actor.act != null ||
        !fromOwner(actor.id, read)
      )
        continue;
      if (
        typeof event.id !== "number" ||
        !Number.isSafeInteger(event.id) ||
        event.id < 1 ||
        !readableDate(event.created_at, cutoff) ||
        (payload.reason != null && typeof payload.reason !== "string")
      )
        throw unreadable(source, "the native owner review was unreadable");
      const state = event.type.slice("artifact.".length);
      const reason = typeof payload.reason === "string" ? payload.reason : "";
      return {
        words: [state, reason].filter(Boolean),
        version: [artifact, version, event.id, event.created_at, state, reason, actor.act],
      };
    }
    if (page.length < pageSize) throw unreadable(source, "no native owner review of that version");
    before = last;
  }
}

async function nativeParts(
  source: string,
  read: InstructionDecisionRead,
  cutoff: bigint | undefined
) {
  const review = reviewRef.exec(source);
  if (review) return reviewParts(review, source, read, cutoff);
  const [, project, issueNumber, artifact, parentAsk, kind, id] = sourceRef.exec(source) ?? [];
  if (!project || !kind || !id || (!issueNumber && !artifact) || (parentAsk && kind !== "comment"))
    throw unreadable(source, "unsupported Dispatch reference");
  const path = kind === "ask" ? askPath(id) : `/api/v1/comments/${id}`;
  const body = await read.readDispatch(path, read.asOf);
  const row = asObject(kind === "ask" ? body : field(body, "comment"));
  if (row?.id !== id || (parentAsk && row.ask_id !== parentAsk.slice("/ask/".length)))
    throw unreadable(source, "the response has a different identity");
  await verifyAnchor(
    row,
    { project, issue: issueNumber ? project + issueNumber : null, artifact },
    source,
    read
  );
  if (kind !== "ask") return commentParts(row, source, read, cutoff);
  if (read.asOf !== undefined) {
    const omitted = dispatchOmissions(body);
    const required = requiredAskParts
      .filter(([, words]) => omitted.includes(words))
      .map(([field]) => field);
    if (required.length)
      throw unreadable(source, `Dispatch left out ${required.join(", ")} at ${read.asOf}`);
  }
  return answerParts(row, source, read, cutoff);
}

async function readSource(source: string, read: InstructionDecisionRead) {
  const cutoff = timestampMicros(read.asOf);
  if (read.asOf !== undefined && cutoff === undefined)
    throw unreadable(source, "invalid decision cutoff");
  const { words, version } = await nativeParts(source, read, cutoff);
  if (words.length === 0) throw unreadable(source, "the decision has no words or selected labels");
  const revision = createHash("sha256")
    .update(JSON.stringify([source, version]))
    .digest("hex");
  return { revision, words };
}

export function rereadInstructionDecisions(
  sources: readonly string[],
  read: InstructionDecisionRead
): Promise<InstructionDecision[]> {
  return Promise.all(
    [...new Set(sources)].map(async (source) => {
      const { revision } = await readSource(source, read);
      return { source, revision };
    })
  );
}

export async function resolveInstructionDecisions(
  evidence: readonly { link: string; quote: string }[],
  decisions: readonly DecisionCitation[],
  read: InstructionDecisionRead
): Promise<InstructionDecision[]> {
  const citations = new Map<string, string[]>();
  for (const { link, quote } of evidence) {
    const matches = decisions.filter(
      (decision) => decision.kind !== "principle" && decision.link === link
    );
    if (matches.length === 0) continue;
    if (
      !quote.trim() ||
      !matches.some(({ quotes }) => quotes.some((words) => words.includes(quote)))
    )
      throw unreadable(link, "the quotation was absent from decision support");
    const prior = citations.get(link);
    if (prior) prior.push(quote);
    else citations.set(link, [quote]);
  }
  return Promise.all(
    [...citations].map(async ([source, quotes]) => {
      const { revision, words } = await readSource(source, read);
      if (quotes.some((quote) => !words.some((text) => text.includes(quote))))
        throw unreadable(source, "the quotation was absent from the native decision");
      return { source, revision };
    })
  );
}
