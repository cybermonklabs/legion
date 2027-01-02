export interface PublicLearningArtifact {
  artifact: string;
  project: string;
  document: string;
  slug: string;
}

export interface PublicLearningEdit extends PublicLearningArtifact {
  block: string | null;
  baseVersion: number;
  old: string | null;
  text: string;
  source: string;
  revert?: boolean;
}

const issuePattern = "[A-Z][A-Z0-9]*-[1-9][0-9]*";
const uuidPattern = "[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}";
const keyPattern = "owner-proxy:[0-9a-f]{64}";
export const issueRef = new RegExp(`^dispatch://(${issuePattern})$`);
export const askIdPattern = new RegExp(`^${uuidPattern}$`);
export const editLabel = /^Edit [1-8]$/;
const keyOnly = new RegExp(`^${keyPattern}$`);
const summaryPattern = new RegExp(
  `^Learning edit: (dispatch://(${issuePattern})/ask/(${uuidPattern})) ([^\\r\\n]{1,64})\\nWrite key: (${keyPattern})$`
);
const proposalPattern = new RegExp(
  `^dispatch://(${issuePattern})/artifact/([\\w.-]+)@v([1-9]\\d*)$`
);
const proposalDownloadPattern = new RegExp(
  `^/api/v[12]/artifacts/(${uuidPattern})/versions/([1-9]\\d*)\\?download=true$`
);
const approvalQuestion = new RegExp(
  `^Which project spec edits do you approve for \\d{4}-\\d{2}-\\d{2}\\? Select every edit to apply\\.\\n\\nOwner proxy request key: ${keyPattern}$`
);
const optionHeader = new RegExp(
  `^Document ([\\w.-]+) in ([A-Z][A-Z0-9]*)\\nSlug: ([\\w.-]+)\\nTarget: dispatch://\\2/artifact/(${uuidPattern})@v([1-9]\\d*)(?:#b-([a-zA-Z0-9][\\w-]*))?\\n\\n`
);
const inlineBody = /^Old: ([^\n]+)\nNew: ([^\n]+)\n\n\[Owner's decision\]\(([^\s()]+)\)$/;
const pinnedBody = /^\[Exact proposed edit\]\(([^\s()]+)\)$/;
const revertPrefix = "Revert this previously applied edit.\n\n";
const keepPrefix =
  "Select to keep this edit. Leave it clear to revert it if the paragraph still matches.\n\nKept version: ";
const proposalHeading = "# Proposed Spec edit\n\n";
const proposalFence = /^(`{3,})text\n/;

export function validVersion(value: unknown): value is number {
  return (
    typeof value === "number" && Number.isInteger(value) && value >= 1 && value <= 2_147_483_647
  );
}

export function isLearningApprovalQuestion(value: unknown): value is string {
  return typeof value === "string" && approvalQuestion.exec(value)?.[0] === value;
}

export function publicLearningProposalRef(id: string, version: number) {
  return `/api/v2/artifacts/${id}/versions/${version}?download=true`;
}

export function encodePublicLearningOption(edit: PublicLearningEdit, proposalRef?: string) {
  const { artifact, project, document, slug, block, baseVersion, old, text, source, revert } = edit;
  const target = `dispatch://${project}/artifact/${artifact}@v${baseVersion}${block === null ? "" : `#b-${block}`}`;
  const heading = `Document ${document} in ${project}\nSlug: ${slug}\nTarget: ${target}\n\n`;
  const body =
    proposalRef === undefined
      ? `Old: ${JSON.stringify(old)}\nNew: ${JSON.stringify(text)}\n\n[Owner's decision](${source})`
      : `[Exact proposed edit](${proposalRef})`;
  return (revert ? revertPrefix : "") + heading + body;
}

export function encodePublicLearningProposal(edit: PublicLearningEdit) {
  const option = encodePublicLearningOption(edit);
  let length = 3;
  for (const run of option.matchAll(/`+/g)) length = Math.max(length, run[0].length + 1);
  const fence = "`".repeat(length);
  return `${proposalHeading}${fence}text\n${option}\n${fence}\n`;
}

export function encodePublicLearningKeepOption(
  edit: PublicLearningEdit,
  keptVersion: number,
  keptBlock: string,
  proposalRef?: string
) {
  const target = `dispatch://${edit.project}/artifact/${edit.artifact}@v${keptVersion}#b-${keptBlock}`;
  return `${keepPrefix}${target}\n\n${encodePublicLearningOption(edit, proposalRef)}`;
}

export function splitPublicLearningKeepOption(description: string) {
  if (!description.startsWith(keepPrefix)) return;
  const end = description.indexOf("\n\n", keepPrefix.length);
  if (end < 0) return;
  return { target: description.slice(keepPrefix.length, end), option: description.slice(end + 2) };
}

export function encodePublicLearningVersionSummary(ask: string, option: string, writeKey: string) {
  const summary = `Learning edit: ${ask} ${option}\nWrite key: ${writeKey}`;
  if (summary.length > 1_000 || !parsePublicLearningVersionSummary(summary)) {
    throw new Error("Invalid Dispatch learning version summary");
  }
  return summary;
}

export function parsePublicLearningVersionSummary(summary: unknown) {
  const match = typeof summary === "string" ? summaryPattern.exec(summary) : null;
  if (!match || match[0] !== summary) return;
  const [, , issue, askId, option, writeKey] = match;
  return { issue, askId, option, writeKey };
}

export function publicLearningWriteKey(summary: unknown) {
  if (typeof summary === "string" && keyOnly.exec(summary)?.[0] === summary) return summary;
  return parsePublicLearningVersionSummary(summary)?.writeKey;
}

export function decodePublicLearningOption(description: string) {
  const revert = description.startsWith(revertPrefix);
  const wordingStart = revert ? revertPrefix.length : 0;
  const matched = optionHeader.exec(description.slice(wordingStart));
  if (!matched) return;
  const [targetHeading, document, project, slug, artifact, version, blockId] = matched;
  const heading = description.slice(0, wordingStart) + targetHeading;
  const baseVersion = Number(version);
  if (!validVersion(baseVersion)) return;
  const target = { document, project, slug, artifact, baseVersion, block: blockId ?? null };
  const body = description.slice(heading.length);
  const pinned = pinnedBody.exec(body);
  if (pinned?.[0] === body) {
    const download = proposalDownloadPattern.exec(pinned[1]);
    const downloadVersion = Number(download?.[2]);
    if (download && validVersion(downloadVersion)) {
      return { heading, target, proposal: { artifact: download[1], version: downloadVersion } };
    }
    const ref = proposalPattern.exec(pinned[1]);
    const proposalVersion = Number(ref?.[3]);
    if (ref && validVersion(proposalVersion)) {
      return {
        heading,
        target,
        proposal: { issue: ref[1], slug: ref[2], version: proposalVersion },
      };
    }
    return;
  }
  const wording = inlineBody.exec(body);
  if (!wording || wording[0] !== body) return;
  const [, oldJson, textJson, source] = wording;
  try {
    const old: unknown = JSON.parse(oldJson);
    const text: unknown = JSON.parse(textJson);
    if (
      (target.block === null ? old !== null : typeof old !== "string" || !old.trim()) ||
      (old !== null && typeof old !== "string") ||
      typeof text !== "string" ||
      (!text.trim() && !(revert && target.block !== null && text === "")) ||
      old === text
    )
      return;
    const edit = { ...target, old, text, source, revert };
    if (encodePublicLearningOption(edit) === description) return { heading, target, edit };
  } catch {
    return;
  }
}

export function decodePublicLearningProposal(markdown: string) {
  const body = markdown.endsWith("\n") ? markdown.slice(0, -1) : markdown;
  if (!body.startsWith(proposalHeading)) return;
  const fenced = body.slice(proposalHeading.length);
  const opening = proposalFence.exec(fenced);
  if (!opening) return;
  const closing = `\n${opening[1]}`;
  if (!fenced.endsWith(closing)) return;
  return decodePublicLearningOption(fenced.slice(opening[0].length, -closing.length));
}
