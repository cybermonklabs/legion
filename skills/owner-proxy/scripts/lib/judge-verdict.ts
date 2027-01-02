import { readFile } from "node:fs/promises";
import { DAILY_REVIEW_PROMPT, parseDailyReviewEvidence } from "./daily-review-evidence.ts";
import { asObject, field, stringField } from "./json.ts";
import { JUDGE_ACTIONS, type JudgeActionKind, type JudgeArgumentChoices } from "./judge-actions.ts";
import type { Evidence, JudgeVerdict } from "./judge-stages.ts";

export const ATTRIBUTION = "Written by the owner's proxy, an agent that acts for the owner.";
export const LEGACY_ATTRIBUTION = "The owner's proxy wrote this.";
export const LEGACY_ACT_FOOTER =
  /^Owner proxy act [0-7][0-9A-HJKMNP-TV-Z]{25} \(judge [^\r\n]+\)\.$/;

export const JUDGE_FAILURE_FILE = "judge-failure.json";
export interface JudgeFailureReceipt {
  failure_class: "invalid_judgement" | "transient";
  reason: string;
}

export class InvalidJudgement extends Error {}

export function hasProxyAttribution(body: string): boolean {
  const lines = body.replace(/\r\n/g, "\n").split("\n");
  if (lines.at(-1) === "") lines.pop();
  const last = lines.at(-1) ?? "";
  return (
    last === ATTRIBUTION ||
    (lines.at(-3) === LEGACY_ATTRIBUTION && lines.at(-2) === "" && LEGACY_ACT_FOOTER.test(last))
  );
}

export function withAttribution(value: string): string {
  const body = value.replaceAll(ATTRIBUTION, "").replaceAll(LEGACY_ATTRIBUTION, "").trim();
  return body ? `${body}\n\n${ATTRIBUTION}` : ATTRIBUTION;
}

const HOLD_CATEGORIES = new Set([
  "destructive-act",
  "credential",
  "owner-only-setting",
  "outside-message",
  "outside-account",
  "changes-these-skills",
  "waiting-legion-root",
]);

const firstReads = [
  "owner_proxy_facts",
  "owner_proxy_instructions",
  "dispatch_decision_support",
  "owner_proxy_thread",
];

export const FIRST_PROMPT = `Judge this item using the owner's proxy skill. Call ${firstReads.join(", ")} in that order. Follow each tool result's artifact:// continuation with read until you have the full result.
Return one JSON object with verdict (act or hold) and evidence (objects with link and quote). For act include action and act_text. Use ${JUDGE_ACTIONS.approvals.join(" or ")} for approvals and code-owner reviews. Use ${JUDGE_ACTIONS.deployments.join(" or ")} for deployments.
Use and cite a decision in force when it conflicts with an approved Spec line or fallback guidance.
Where an approved Spec line and an ARCHITECTURE.md precedent differ, use and cite the approved Spec line.
Use the configured principles and the repository's root and component ARCHITECTURE.md files as guidance only if the project has no approved Spec.
Where the project has an approved Spec, use ARCHITECTURE.md excerpts from decision support as precedent and cite the ones you rely on.
For a question's first verdict, the asker's wording and options are sealed for the later read. Answer the decision topic using the dated facts, approved guidance, owner's instructions and decisions in force. Use action answer and write the answer in your own words. State any condition the evidence supports.
For an issue Spec review with approved provisions, check the issue_spec_review packet. A statement that relies on an approved provision needs a link to that provision in the statement. For a missing link, request changes, quote the statement and cite the exact approved provision. A link to that exact provision satisfies this check.
Use hold only when the evidence matches an exact always_ask entry or one of ${[...HOLD_CATEGORIES].join(", ")}. Put that exact entry or category in hold_reason. An unrecognized hold is rejected and the item is judged again under a new claim.
The runtime records cannot_judge for an established unreadable required fact or a gap in the fixed deployment rule.
${DAILY_REVIEW_PROMPT}`;

type ConfirmedCannotJudge =
  | { unreadableFact: string; deploymentRuleHasNoClause?: never }
  | { deploymentRuleHasNoClause: true; unreadableFact?: never };

export interface LateVerdictContext extends Pick<JudgeArgumentChoices, "option_labels"> {
  argument: string;
  item: string;
  kind?: JudgeActionKind;
  multiple?: boolean;
}

type VerdictRestrictions = Pick<LateVerdictContext, "kind" | "option_labels" | "multiple"> &
  (ConfirmedCannotJudge | { unreadableFact?: never; deploymentRuleHasNoClause?: never });

const allActions: readonly string[] = Object.values(JUDGE_ACTIONS).flat();

function readEvidence(value: unknown, { allowBlankQuote = false } = {}): Evidence[] {
  if (!Array.isArray(value)) throw new Error("A verdict must carry its evidence list");
  return value.map((point: unknown) => {
    const link = stringField(point, "link");
    const quote = field(point, "quote");
    if (!link.trim() || typeof quote !== "string" || (!allowBlankQuote && !quote.trim())) {
      throw new Error("Evidence requires a link and a quotation");
    }
    return { link, quote };
  });
}

export class UnrecognizedHold extends InvalidJudgement {
  constructor(readonly proposedReason: string) {
    super("A hold must name a mandatory category or an always_ask entry");
  }
}

function holdReason(raw: Record<string, unknown>, alwaysAsk: readonly string[]): string {
  const reason = stringField(raw, "hold_reason");
  if (alwaysAsk.includes(reason)) return reason;
  const category = reason.trim().toLowerCase().replace(/\s+/g, "-");
  if (HOLD_CATEGORIES.has(category)) return category;
  throw new UnrecognizedHold(reason);
}

export function routeDeploymentRule(
  value: unknown,
  apply: (evidence: Evidence[]) => JudgeVerdict
): JudgeVerdict | undefined {
  const raw = asObject(value);
  if (raw?.verdict === "cannot_judge" && raw.cannot_judge_reason === "apply deployment rule") {
    return apply(readEvidence(raw.evidence));
  }
}

export function parseVerdict(
  value: unknown,
  alwaysAsk: readonly string[],
  restrictions?: VerdictRestrictions
): JudgeVerdict {
  const raw = asObject(value);
  if (!raw) throw new Error("A verdict must carry its evidence list");
  const evidence = readEvidence(raw.evidence);
  switch (raw.verdict) {
    case "act": {
      const text = withAttribution(stringField(raw, "act_text"));
      const action = stringField(raw, "action");
      const actions: readonly string[] = restrictions?.kind
        ? JUDGE_ACTIONS[restrictions.kind]
        : allActions;
      if (!actions.includes(action)) throw new Error("The action is not allowed for this item");
      if (text === ATTRIBUTION || evidence.length === 0)
        throw new Error("An act requires text beyond its disclosure and evidence");
      const selected = raw.selected;
      if (selected !== undefined) {
        const optionLabels = restrictions?.option_labels;
        if (
          !Array.isArray(selected) ||
          restrictions?.kind !== "questions" ||
          !optionLabels ||
          selected.some(
            (label) => typeof label !== "string" || !label.trim() || !optionLabels.includes(label)
          ) ||
          new Set(selected).size !== selected.length
        ) {
          throw new Error("Select only distinct labels offered by the sealed question");
        }
        if (selected.length === 0)
          throw new Error("Select at least one label for the sealed question");
        if (selected.length > 1 && restrictions.multiple !== true)
          throw new Error("Select only one label for a choose-one question");
      }
      const review = parseDailyReviewEvidence(raw.review);
      return {
        verdict: "act",
        action,
        evidence,
        act_text: text,
        ...(selected === undefined ? {} : { selected: selected as string[] }),
        ...(review && { review }),
      };
    }
    case "hold":
      return { verdict: "hold", hold_reason: holdReason(raw, alwaysAsk), evidence };
    case "cannot_judge": {
      const cannot_judge_reason = stringField(raw, "cannot_judge_reason").trim();
      const confirmedReason = restrictions?.deploymentRuleHasNoClause
        ? "rule with no clause"
        : restrictions?.unreadableFact?.trim();
      if (!confirmedReason || cannot_judge_reason !== confirmedReason)
        throw new Error(
          "A cannot-judge verdict needs an established unreadable fact or deployment rule gap"
        );
      return { verdict: "cannot_judge", cannot_judge_reason, evidence };
    }
    default:
      throw new Error("Use act, hold or an established cannot_judge reason");
  }
}

export function parseLateVerdict(
  value: unknown,
  alwaysAsk: readonly string[],
  late: LateVerdictContext
): JudgeVerdict {
  const raw = asObject(value);
  if (raw?.verdict !== "hold") return parseVerdict(value, alwaysAsk, late);
  const reason = holdReason(raw, alwaysAsk);
  const evidence = readEvidence(raw.evidence, { allowBlankQuote: true }).flatMap(({ quote }) =>
    quote.trim() && late.argument.includes(quote) ? [{ link: late.item, quote }] : []
  );
  return { verdict: "hold", hold_reason: reason, evidence };
}

export async function readFirstJudgement(
  logPath: string,
  prompt: () => Promise<unknown>,
  alwaysAsk: readonly string[],
  {
    kind,
    unreadableFact,
    decode,
  }: {
    kind: JudgeActionKind;
    unreadableFact?: string;
    decode?: (output: unknown) => JudgeVerdict;
  }
) {
  if (unreadableFact) {
    const verdict = parseVerdict(
      { verdict: "cannot_judge", cannot_judge_reason: unreadableFact, evidence: [] },
      alwaysAsk,
      { unreadableFact }
    );
    return { verdict, reads: "" };
  }
  const readLog = () =>
    readFile(logPath, "utf8").catch((error: unknown) => {
      if (field(error, "code") === "ENOENT") return "";
      throw error;
    });
  const previous = (await readLog()).length;
  const output = await prompt();
  const reads = (await readLog()).slice(previous);
  const tools = reads
    .trimEnd()
    .split("\n")
    .filter(Boolean)
    .map((line) => field(JSON.parse(line), "name"));
  let prior = -1;
  for (const name of firstReads) {
    const index = tools.indexOf(name, prior + 1);
    if (index < 0) throw new InvalidJudgement(`The judge omitted the required first read ${name}`);
    prior = index;
  }
  try {
    return { verdict: decode ? decode(output) : parseVerdict(output, alwaysAsk, { kind }), reads };
  } catch (error) {
    if (error instanceof InvalidJudgement) throw error;
    throw new InvalidJudgement(error instanceof Error ? error.message : String(error), {
      cause: error,
    });
  }
}
