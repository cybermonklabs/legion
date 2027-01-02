import { dispatchReadCut, requireDispatchCut, UnreadableDispatchFact } from "./dispatch-ask.ts";
import { artifactSlugPath, readDispatchRows } from "./dispatch-item-evidence.ts";
import { asObject } from "./json.ts";
import {
  nativeEvents,
  nativeTime,
  type PublicLearningRead,
  provePublicLearningChoice,
} from "./learning-public-receipt-ask.ts";
import {
  askIdPattern,
  decodePublicLearningOption,
  decodePublicLearningProposal,
  issueRef,
  type PublicLearningArtifact,
  parsePublicLearningVersionSummary,
  publicLearningWriteKey,
  splitPublicLearningKeepOption,
  validVersion,
} from "./learning-public-receipt-format.ts";
import {
  findRacedLearningWrite,
  publicKeepChoices,
  writerSession,
} from "./learning-public-receipt-race.ts";
import { removeParagraph, replaySpecEdit } from "./learning-version-replay.ts";
import { readVisibleVersionBlocks } from "./learning-version-text.ts";

export type { PublicLearningRead } from "./learning-public-receipt-ask.ts";
export {
  encodePublicLearningKeepOption,
  encodePublicLearningOption,
  encodePublicLearningProposal,
  encodePublicLearningVersionSummary,
  type PublicLearningArtifact,
  type PublicLearningEdit,
  publicLearningWriteKey,
} from "./learning-public-receipt-format.ts";

export interface PublicLearningSnapshot {
  version: number;
  markdown: string;
  paragraphs: ReadonlyMap<string, string>;
}

export interface PublicLearningVersion extends PublicLearningSnapshot {
  summary: unknown;
  createdAt: string;
}

export interface PublicLearningEvidence {
  artifact: PublicLearningArtifact;
  learningTo: string;
  owner: string;
  base: PublicLearningSnapshot;
  candidate: PublicLearningVersion;
  read: PublicLearningRead;
  onReadError?: (error: unknown) => void;
}

export interface PublicLearnedSpecReceipt {
  source: string;
  ask: string;
  option: string;
  version: number;
  block: string;
  approvedAt: string;
}

function sameArtifact(left: PublicLearningArtifact, right: PublicLearningArtifact) {
  return (
    left.artifact === right.artifact &&
    left.project === right.project &&
    left.document === right.document &&
    left.slug === right.slug
  );
}

function plannedParagraphs(markdown: unknown, blocks: unknown) {
  if (typeof markdown !== "string" || !Array.isArray(blocks)) return;
  const bytes = Buffer.from(markdown);
  const paragraphs = new Map<string, string>();
  for (const block of blocks) {
    const { type, id, from, to } = asObject(block) ?? {};
    if (typeof type !== "string" || !type) return;
    if (type !== "paragraph") continue;
    if (
      typeof id !== "string" ||
      !id ||
      paragraphs.has(id) ||
      typeof from !== "number" ||
      typeof to !== "number" ||
      !Number.isInteger(from) ||
      !Number.isInteger(to) ||
      from < 0 ||
      to <= from ||
      to > bytes.length
    )
      return;
    paragraphs.set(id, bytes.subarray(from, to).toString().trim());
  }
  return paragraphs;
}

async function resolveProposalSlug(read: PublicLearningRead, issue: string, slug: string) {
  const project = issue.slice(0, issue.indexOf("-"));
  const path = artifactSlugPath(project, issue, slug);
  const first = await read(path);
  const cut = dispatchReadCut(first);
  const rows = await readDispatchRows(
    path,
    "id",
    async (pagePath) => {
      const page = pagePath === path ? first : await read(pagePath);
      if (cut !== undefined) requireDispatchCut(page, cut, pagePath);
      return page;
    },
    cut
  );
  if (rows.length !== asObject(first)?.total)
    throw new UnreadableDispatchFact(`Dispatch returned an incomplete proposal list at ${path}`);
  const [row] = rows;
  if (
    rows.length === 1 &&
    typeof row.id === "string" &&
    askIdPattern.test(row.id) &&
    row.issue_key === issue &&
    row.project === project &&
    row.session_id == null &&
    row.slug === slug &&
    row.kind === "doc"
  )
    return row.id;
}

async function proposalArtifact(
  read: PublicLearningRead,
  issue: string,
  pin: { artifact: string } | { slug: string; issue: string },
  proof: { openedAt: string; openingId: number; openingSeq: number }
) {
  if ("artifact" in pin) {
    const { artifact } = pin;
    const metadata = asObject(await read(`/api/v2/artifacts/${artifact}`));
    const createdAt = nativeTime(metadata?.created_at);
    if (
      metadata?.id === artifact &&
      metadata.issue_key === issue &&
      metadata.kind === "doc" &&
      createdAt &&
      createdAt <= proof.openedAt
    )
      return artifact;
    return;
  }
  if (pin.issue !== issue) return;
  const { slug } = pin;
  const id = await resolveProposalSlug(read, issue, slug);
  if (!id) return;

  let found = false;
  for await (const event of nativeEvents(read, { issue })) {
    if (event.seq >= proof.openingSeq)
      return found && event.id === proof.openingId ? id : undefined;
    if (event.type !== "artifact.created") continue;
    const artifact = asObject(asObject(event.payload)?.artifact);
    if (artifact?.slug !== slug) continue;
    const writer = writerSession(event.actor);
    if (
      found ||
      artifact.id !== id ||
      artifact.issue_key !== issue ||
      artifact.kind !== "doc" ||
      event.issue_key !== issue ||
      event.artifact_id !== null ||
      !writer ||
      writerSession(artifact.created_by) !== writer
    )
      return;
    found = true;
  }
}

async function matchEdit(
  evidence: PublicLearningEvidence,
  issue: string,
  proof: { openedAt: string; openingId: number; openingSeq: number },
  description: string
) {
  const { artifact, base, candidate, read } = evidence;
  const { openedAt } = proof;
  const option = decodePublicLearningOption(description);
  if (
    !option ||
    !sameArtifact(option.target, artifact) ||
    option.target.baseVersion >= candidate.version
  )
    return;
  let edit = option.edit;
  if (option.proposal) {
    const { version } = option.proposal;
    const id = await proposalArtifact(read, issue, option.proposal, proof);
    if (!id) return;
    const point = asObject(await read(`/api/v2/artifacts/${id}/versions/${version}`));
    const createdAt = nativeTime(point?.created_at);
    if (
      !point ||
      point.number !== version ||
      !createdAt ||
      createdAt > openedAt ||
      typeof point.markdown !== "string"
    )
      return;
    const fixed = decodePublicLearningProposal(point.markdown);
    if (!fixed?.edit || fixed.heading !== option.heading) return;
    edit = fixed.edit;
  }
  if (!edit) return;
  const { baseVersion, block, old, text, source, revert } = edit;
  const removal = revert && old !== null && text === "";
  const removed = removal ? removeParagraph(base.markdown, old) : undefined;
  const replayed = removal
    ? removed && removed + base.markdown.slice(base.markdown.trimEnd().length)
    : replaySpecEdit(base.markdown, old, text);
  if (replayed !== candidate.markdown) return;
  const { text: history, cut } = await readVisibleVersionBlocks(
    read,
    artifact.artifact,
    baseVersion
  );
  const visibleAt = nativeTime(cut);
  if (!visibleAt || visibleAt > openedAt) return;
  const paragraphs = plannedParagraphs(history.markdown, history.blocks);
  if (!paragraphs) return;
  if (block !== null) {
    if (
      paragraphs.get(block) === old &&
      base.paragraphs.get(block) === old &&
      (removal ? !candidate.paragraphs.has(block) : candidate.paragraphs.get(block) === text)
    ) {
      return { block, source };
    }
    return;
  }
  if ([...paragraphs.values()].includes(text) || [...base.paragraphs.values()].includes(text))
    return;
  const added = [...candidate.paragraphs].filter(
    ([id, wording]) => !base.paragraphs.has(id) && wording === text
  );
  const id = added[0]?.[0];
  if (id && added.length === 1 && !paragraphs.has(id)) return { block: id, source };
}

export async function readPublicLearnedSpecVersion(
  evidence: PublicLearningEvidence
): Promise<PublicLearnedSpecReceipt | undefined> {
  const { artifact, learningTo, base, candidate, read } = evidence;
  const owner = evidence.owner.toLowerCase();
  const scope = issueRef.exec(learningTo);
  const writtenAt = nativeTime(candidate.createdAt);
  if (
    scope?.[0] !== learningTo ||
    !writtenAt ||
    !validVersion(base.version) ||
    !validVersion(candidate.version) ||
    base.version >= candidate.version ||
    base.markdown === candidate.markdown
  )
    return;
  const issue = scope[1];
  const result = (
    match: { block: string; source: string },
    askId: string,
    option: string,
    approvedAt: string
  ): PublicLearnedSpecReceipt => ({
    ...match,
    ask: `dispatch://${issue}/ask/${askId}`,
    option,
    version: candidate.version,
    approvedAt,
  });
  try {
    const receipt = parsePublicLearningVersionSummary(candidate.summary);
    if (receipt) {
      if (receipt.issue !== issue) return;
      const proof = await provePublicLearningChoice(
        read,
        issue,
        receipt.askId,
        receipt.option,
        owner
      );
      if (!proof || proof.selection.orderAt >= writtenAt) return;
      const match = await matchEdit(evidence, issue, proof, proof.description);
      if (match) return result(match, receipt.askId, receipt.option, candidate.createdAt);
      return;
    }
    const key = publicLearningWriteKey(candidate.summary);
    if (!key || key !== candidate.summary) return;
    const write = await findRacedLearningWrite(
      read,
      artifact.artifact,
      owner,
      candidate.version,
      key,
      writtenAt
    );
    if (write === undefined) return;
    const target = `dispatch://${artifact.project}/artifact/${artifact.artifact}@v${candidate.version}#b-`;
    for await (const { askId, openingId, label } of publicKeepChoices(read, issue, write, target)) {
      const proof = await provePublicLearningChoice(read, issue, askId, label, owner);
      if (!proof || proof.openingId !== openingId || proof.openedAt <= writtenAt) continue;
      const keep = splitPublicLearningKeepOption(proof.description);
      if (!keep) continue;
      const match = await matchEdit(evidence, issue, proof, keep.option);
      if (match && keep.target === target + match.block)
        return result(match, askId, label, proof.selection.at);
    }
  } catch (error) {
    evidence.onReadError?.(error);
  }
}

export async function matchesPublicLearnedSpecVersion(
  evidence: PublicLearningEvidence
): Promise<boolean> {
  return (await readPublicLearnedSpecVersion(evidence)) !== undefined;
}
