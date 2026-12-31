import { asObject } from "./json.ts";
import {
  nativeTime,
  type PublicLearningRead,
  provePublicLearningChoice,
} from "./learning-public-receipt-ask.ts";
import {
  decodePublicLearningOption,
  decodePublicLearningProposal,
  issueRef,
  type PublicLearningArtifact,
  parsePublicLearningVersionSummary,
  publicLearningWriteKey,
  splitPublicLearningKeepOption,
  validVersion,
} from "./learning-public-receipt-format.ts";
import { findRacedLearningWrite, publicKeepChoices } from "./learning-public-receipt-race.ts";
import { replaySpecEdit } from "./learning-version-replay.ts";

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

interface PublicLearningEvidence {
  artifact: PublicLearningArtifact;
  learningTo: string;
  owner: string;
  base: PublicLearningSnapshot;
  candidate: PublicLearningVersion;
  read: PublicLearningRead;
}

function sameArtifact(left: PublicLearningArtifact, right: PublicLearningArtifact) {
  return (
    left.artifact === right.artifact &&
    left.project === right.project &&
    left.document === right.document &&
    left.slug === right.slug
  );
}

function plannedParagraphs(markdown: string, blocks: unknown) {
  if (!Array.isArray(blocks)) return;
  const bytes = Buffer.from(markdown);
  const paragraphs = new Map<string, string>();
  for (const block of blocks) {
    const { type, id, from, to } = asObject(block) ?? {};
    if (type !== "paragraph" || !id) continue;
    if (
      typeof id !== "string" ||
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

async function matchEdit(
  evidence: PublicLearningEvidence,
  issue: string,
  openedAt: string,
  description: string
) {
  const { artifact, base, candidate, read } = evidence;
  const option = decodePublicLearningOption(description);
  if (
    !option ||
    !sameArtifact(option.target, artifact) ||
    option.target.baseVersion >= candidate.version
  )
    return;
  let edit = option.edit;
  if (option.proposal) {
    const { issue: proposalIssue, slug, version } = option.proposal;
    if (proposalIssue !== issue) return;
    const point = asObject(
      await read(`/api/v1/issues/${issue}/artifacts/${slug}/versions/${version}`)
    );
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
  const { baseVersion, block, old, text } = edit;
  if (replaySpecEdit(base.markdown, old, text) !== candidate.markdown) return;
  const root = `/api/v1/artifacts/${artifact.artifact}`;
  const planned = asObject(await read(`${root}/versions/${baseVersion}`));
  const plannedAt = nativeTime(planned?.created_at);
  if (
    !planned ||
    planned.number !== baseVersion ||
    !plannedAt ||
    plannedAt > openedAt ||
    typeof planned.created_at !== "string" ||
    typeof planned.markdown !== "string"
  )
    return;
  const timestamp = encodeURIComponent(planned.created_at);
  const history = asObject(await read(`${root}/text?blocks=true&as_of=${timestamp}`));
  if (
    !history ||
    history.version !== baseVersion ||
    history.markdown !== planned.markdown ||
    history.unsettled === true
  )
    return;
  const paragraphs = plannedParagraphs(planned.markdown, history.blocks);
  if (!paragraphs) return;
  if (block !== null) {
    if (
      paragraphs.get(block) === old &&
      base.paragraphs.get(block) === old &&
      candidate.paragraphs.get(block) === text
    ) {
      return block;
    }
    return;
  }
  if ([...paragraphs.values()].includes(text) || [...base.paragraphs.values()].includes(text))
    return;
  const added = [...candidate.paragraphs].filter(
    ([id, wording]) => !base.paragraphs.has(id) && wording === text
  );
  if (added.length === 1 && !paragraphs.has(added[0][0])) return added[0][0];
}

export async function matchesPublicLearnedSpecVersion(
  evidence: PublicLearningEvidence
): Promise<boolean> {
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
    return false;
  const issue = scope[1];
  try {
    const receipt = parsePublicLearningVersionSummary(candidate.summary);
    if (receipt) {
      if (receipt.issue !== issue) return false;
      const proof = await provePublicLearningChoice(
        read,
        issue,
        receipt.askId,
        receipt.option,
        owner
      );
      return (
        !!proof &&
        proof.answeredAt < writtenAt &&
        !!(await matchEdit(evidence, issue, proof.openedAt, proof.description))
      );
    }
    const key = publicLearningWriteKey(candidate.summary);
    if (!key || key !== candidate.summary) return false;
    const write = await findRacedLearningWrite(
      read,
      artifact.artifact,
      owner,
      candidate.version,
      key,
      writtenAt
    );
    if (write === undefined) return false;
    const target = `dispatch://${artifact.project}/artifact/${artifact.artifact}@v${candidate.version}#b-`;
    for await (const { askId, openingId, label } of publicKeepChoices(read, issue, write, target)) {
      const proof = await provePublicLearningChoice(read, issue, askId, label, owner);
      if (!proof || proof.openingId !== openingId || proof.openedAt <= writtenAt) continue;
      const keep = splitPublicLearningKeepOption(proof.description);
      if (!keep) continue;
      const block = await matchEdit(evidence, issue, proof.openedAt, keep.option);
      if (block && keep.target === target + block) return true;
    }
  } catch {
    return false;
  }
  return false;
}
