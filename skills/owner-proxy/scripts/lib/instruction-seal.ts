import { createHash } from "node:crypto";

export interface CitedDecisionRevision {
  source: string;
  revision: string;
}

export interface InstructionSeal {
  instructions_revision?: string;
  guidance_revision?: string;
  cited_decisions?: readonly CitedDecisionRevision[];
}

export type ReadDecisionRevisions = (
  sources: readonly string[]
) => Promise<readonly CitedDecisionRevision[]>;

function orderedDecisions(cited: readonly CitedDecisionRevision[]): CitedDecisionRevision[] {
  const compare = (left: string, right: string) => (left < right ? -1 : left > right ? 1 : 0);
  const sorted = [...cited].sort(
    (left, right) => compare(left.source, right.source) || compare(left.revision, right.revision)
  );
  return sorted.filter(
    ({ source, revision }, index) =>
      sorted[index - 1]?.source !== source || sorted[index - 1]?.revision !== revision
  );
}

export function bindInstructionDecisions(
  guidanceRevision: string,
  cited: readonly CitedDecisionRevision[]
): string {
  if (!cited.length) return guidanceRevision;
  const pairs = orderedDecisions(cited).map(({ source, revision }) => [source, revision]);
  return createHash("sha256")
    .update(JSON.stringify([guidanceRevision, pairs]))
    .digest("hex");
}

export function sealInstructions(
  guidanceRevision: string | undefined,
  cited: readonly CitedDecisionRevision[]
): InstructionSeal {
  if (!guidanceRevision) return {};
  const citations = orderedDecisions(cited);
  return {
    instructions_revision: bindInstructionDecisions(guidanceRevision, citations),
    ...(citations.length && { guidance_revision: guidanceRevision, cited_decisions: citations }),
  };
}

export async function instructionSealMatches(
  seal: InstructionSeal,
  currentGuidanceRevision: string,
  readCurrent: ReadDecisionRevisions
): Promise<boolean> {
  const {
    instructions_revision: digest,
    guidance_revision: guidance,
    cited_decisions: cited,
  } = seal;
  if (!digest) return false;
  if (guidance === undefined && cited === undefined) return digest === currentGuidanceRevision;
  if (
    guidance !== currentGuidanceRevision ||
    !Array.isArray(cited) ||
    !cited.length ||
    cited.some(({ source, revision }) => !source || !revision) ||
    bindInstructionDecisions(guidance, cited) !== digest
  ) {
    return false;
  }
  const sources = [...new Set(orderedDecisions(cited).map(({ source }) => source))];
  const actual = await readCurrent(sources);
  return bindInstructionDecisions(guidance, actual) === digest;
}
