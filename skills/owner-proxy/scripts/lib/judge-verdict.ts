import { readFile } from "node:fs/promises";
import type { ProxyEntry } from "./entry.ts";
import { asObject, field, stringField } from "./json.ts";
import type { Evidence, FixedVerdict, JudgeVerdict } from "./judge-stages.ts";

export function savedFirstVerdict(first?: ProxyEntry): FixedVerdict | undefined {
  if (!first) return;
  return {
    verdict: first.verdict_before as JudgeVerdict,
    at: stringField(first, "verdict_before_at"),
    hash: stringField(first, "verdict_before_hash"),
  };
}

const V151_ATTRIBUTION = "Written by the owner's proxy, an agent that acts for the owner.";
export const LEGACY_ATTRIBUTION = "The owner's proxy wrote this.";
export const ATTRIBUTION = LEGACY_ATTRIBUTION;
export const LEGACY_ACT_FOOTER =
  /^Owner proxy act [0-7][0-9A-HJKMNP-TV-Z]{25} \(judge [^\r\n]+\)\.$/;

export function hasProxyAttribution(body: string): boolean {
  const lines = body.replace(/\r\n/g, "\n").split("\n");
  const last = lines.at(-1) ?? "";
  return (
    last === V151_ATTRIBUTION ||
    (lines.at(-3) === LEGACY_ATTRIBUTION && lines.at(-2) === "" && LEGACY_ACT_FOOTER.test(last))
  );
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

export const FIRST_PROMPT = `Judge this item using the owner's proxy skill. Call owner_proxy_facts, dispatch_decision_support, then owner_proxy_instructions. Follow each tool result's artifact:// continuation with read until you have the full result. Return JSON with verdict (act or hold) and evidence (objects with link and quote). For act include action and act_text. Use approve or request_changes for approvals, and answer in your own words for questions. For hold include hold_reason, the exact always_ask entry or one of ${[...HOLD_CATEGORIES].join(", ")}.`;

type ConfirmedCannotJudge =
  | { unreadableFact: string; deploymentRuleHasNoClause?: never }
  | { deploymentRuleHasNoClause: true; unreadableFact?: never };

function readEvidence(value: unknown): Evidence[] {
  if (!Array.isArray(value)) throw new Error("A verdict must carry its evidence list");
  return value.map((point: unknown) => {
    const link = stringField(point, "link");
    const quote = stringField(point, "quote");
    if (!link || !quote) throw new Error("Evidence requires a link and a quotation");
    return { link, quote };
  });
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
  limitation?: ConfirmedCannotJudge
): JudgeVerdict {
  const raw = asObject(value);
  if (!raw) throw new Error("A verdict must carry its evidence list");
  const evidence = readEvidence(raw.evidence);
  switch (raw.verdict) {
    case "act": {
      const text = stringField(raw, "act_text").trim();
      const action = stringField(raw, "action");
      if (!text || !action || evidence.length === 0)
        throw new Error("An act requires action, text and evidence");
      const selected = raw.selected;
      if (
        selected !== undefined &&
        (!Array.isArray(selected) || selected.some((label) => typeof label !== "string"))
      ) {
        throw new Error("Selected options must be an array of labels");
      }
      return {
        verdict: "act",
        action,
        evidence,
        act_text: text.endsWith(ATTRIBUTION) ? text : `${text}\n\n${ATTRIBUTION}`,
        ...(selected === undefined ? {} : { selected: selected as string[] }),
      };
    }
    case "hold": {
      const hold_reason = stringField(raw, "hold_reason");
      if (!HOLD_CATEGORIES.has(hold_reason) && !alwaysAsk.includes(hold_reason)) {
        throw new Error("A hold must name a mandatory category or an always_ask entry");
      }
      return { verdict: "hold", hold_reason, evidence };
    }
    case "cannot_judge": {
      const cannot_judge_reason = stringField(raw, "cannot_judge_reason").trim();
      const confirmedReason = limitation?.deploymentRuleHasNoClause
        ? "rule with no clause"
        : limitation?.unreadableFact?.trim();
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
  late: { argument: string; item: string }
): JudgeVerdict {
  const raw = asObject(value);
  if (raw?.verdict !== "hold") return parseVerdict(value, alwaysAsk);
  const evidence = (Array.isArray(raw.evidence) ? raw.evidence : []).flatMap((point: unknown) => {
    const quote = stringField(point, "quote");
    return quote.trim() && late.argument.includes(quote) ? [{ link: late.item, quote }] : [];
  });
  if (evidence.length > 0) {
    const hold_reason = stringField(raw, "hold_reason").trim() || "Unspecified late hold category";
    return { verdict: "hold", hold_reason, evidence };
  }
  return parseVerdict({ ...raw, evidence }, alwaysAsk);
}

export async function readFirstJudgement(
  logPath: string,
  prompt: () => Promise<unknown>,
  alwaysAsk: readonly string[],
  unreadableFact?: string
) {
  const previous = (await Bun.file(logPath).exists())
    ? (await readFile(logPath, "utf8")).length
    : 0;
  const output = await prompt();
  const reads = (await readFile(logPath, "utf8")).slice(previous);
  const tools = reads
    .trimEnd()
    .split("\n")
    .map((line) => field(JSON.parse(line), "name"));
  if (
    !["owner_proxy_facts", "dispatch_decision_support", "owner_proxy_instructions"].every((name) =>
      tools.includes(name)
    )
  ) {
    throw new Error("The judge omitted a required first read");
  }
  const verdict = unreadableFact
    ? parseVerdict(
        { verdict: "cannot_judge", cannot_judge_reason: unreadableFact, evidence: [] },
        alwaysAsk,
        { unreadableFact }
      )
    : parseVerdict(output, alwaysAsk);
  return { verdict, reads };
}
