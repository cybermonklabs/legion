import { captureCommand } from "./commands.ts";
import { asObject, isStrings, parseModelReply } from "./json.ts";
import { documentPacket, plainLine } from "./learning-daily-find-check-input.ts";
import { checkPrompt, findPrompt } from "./learning-daily-find-check-prompts.ts";
import { DailyReadFailure } from "./learning-daily-history-read.ts";
import type { OwnerWords } from "./learning-daily-sources.ts";
import { checkWakeDeadline, remainingWakeMs } from "./wake-deadline.ts";

interface DailySpecSnapshot {
  markdown: string;
  paragraphs: ReadonlyMap<string, string>;
  version: number | null;
}

export interface DailySpecDocument extends DailySpecSnapshot {
  artifact: string;
  project: string;
  document: string;
  start: DailySpecSnapshot;
}

export interface DailyCitedContext {
  record: string;
  earlier: readonly OwnerWords[];
  later: readonly OwnerWords[];
  relatedReads?: { path: string; outcome: string }[];
}

export interface DailyEditProposal {
  artifact: string;
  block: string | null;
  source: string;
  text: string;
}

function jsonFieldCount(json: string): number {
  const strings = json.match(/"(?:[^"\\]|\\.)*"\s*:?/g) ?? [];
  return strings.filter((token) => token.endsWith(":")).length;
}

async function runPhase(model: string, phase: "find" | "check", input: object): Promise<unknown> {
  checkWakeDeadline();
  const prompt = phase === "find" ? findPrompt : checkPrompt;
  const result = await captureCommand(
    [
      "omp",
      "--model",
      model,
      "--no-tools",
      "--no-extensions",
      "--no-skills",
      "--no-context-files",
      "--no-session",
      "-p",
    ],
    {
      timeoutMs: Math.min(5 * 60_000, remainingWakeMs()),
      stdin: `${prompt}\n${JSON.stringify({ phase, ...input })}`,
    }
  );
  if (result.timedOut || result.code !== 0) {
    const status = result.timedOut ? "timed out" : `failed with exit code ${result.code}`;
    throw new Error(`The daily learning ${phase} command ${status}`);
  }
  checkWakeDeadline();
  let value: unknown;
  try {
    value = parseModelReply(result.stdout);
  } catch {
    throw new Error(`The daily learning ${phase} returned invalid JSON`);
  }
  const fenced = /^```(?:json)?[ \t]*\r?\n([\s\S]*?)\r?\n```[ \t]*$/im.exec(result.stdout.trim());
  if (jsonFieldCount(fenced?.[1] ?? result.stdout) !== jsonFieldCount(JSON.stringify(value))) {
    throw new Error(`The daily learning ${phase} repeated a JSON field`);
  }
  return value;
}

interface FoundDecision {
  decision: string;
  links: string[];
  timesSaid: number;
  coverage: "covered" | "none" | "contradicts";
  line: { artifact: string; quote: string } | null;
}

function findReport(
  value: unknown,
  sources: ReadonlyMap<string, OwnerWords>,
  documents: ReadonlyMap<string, DailySpecDocument>
) {
  const entry = asObject(value);
  const { decisions, omitted } = entry ?? {};
  if (
    !entry ||
    Object.keys(entry).length !== 2 ||
    !Array.isArray(decisions) ||
    !isStrings(omitted)
  ) {
    throw new Error("The daily learning find returned no decision report");
  }
  const checked = decisions.flatMap<FoundDecision>((value) => {
    const entry = asObject(value);
    const { decision, links, timesSaid, coverage, line } = entry ?? {};
    if (
      !entry ||
      Object.keys(entry).length !== 5 ||
      typeof decision !== "string" ||
      !decision.trim() ||
      /\p{Cc}/u.test(decision) ||
      !isStrings(links) ||
      !links.length ||
      links.some((link) => !sources.has(link)) ||
      new Set(links).size !== links.length ||
      timesSaid !== links.length
    ) {
      return [];
    }
    if (coverage === "none" && line === null) {
      return [{ decision, links, timesSaid, coverage, line }];
    }
    if (coverage !== "covered" && coverage !== "contradicts") return [];
    const claimedLine = asObject(line);
    const { artifact, quote } = claimedLine ?? {};
    if (
      !claimedLine ||
      Object.keys(claimedLine).length !== 2 ||
      typeof artifact !== "string" ||
      typeof quote !== "string" ||
      !quote.trim() ||
      !documents.get(artifact)?.markdown.split(/\r?\n/).includes(quote)
    ) {
      return [];
    }
    return [{ decision, links, timesSaid, coverage, line: { artifact, quote } }];
  });
  return { decisions: checked, omitted };
}

export async function findAndCheckDailyEdits(
  model: string,
  sources: readonly OwnerWords[],
  documents: readonly DailySpecDocument[],
  loadCitedContext: (source: OwnerWords, decision: string) => Promise<DailyCitedContext>,
  rejected?: (error: string) => void,
  protectedBlocks: ReadonlyMap<string, ReadonlySet<string>> = new Map(),
  failedRead?: (source: OwnerWords, error: DailyReadFailure) => void
): Promise<DailyEditProposal[]> {
  if (!sources.length || !documents.length) return [];
  const byArtifact = new Map(documents.map((doc) => [doc.artifact, doc]));
  const byLink = new Map(sources.map((source) => [source.link, source]));
  const howAgentsWork = "spec-how-agents-work.md";
  const docs = documents
    .toSorted(
      (left, right) =>
        Number(right.document.toLowerCase() === howAgentsWork) -
        Number(left.document.toLowerCase() === howAgentsWork)
    )
    .map(documentPacket);
  const found = await runPhase(model, "find", { sources, documents: docs });
  const report = findReport(found, byLink, byArtifact);
  const decisionsByLink = new Map<string, Set<string>>();
  for (const { coverage, decision, links } of report.decisions) {
    if (coverage === "covered") continue;
    for (const link of links) {
      const decisions = decisionsByLink.get(link) ?? new Set<string>();
      decisions.add(decision);
      decisionsByLink.set(link, decisions);
    }
  }
  if (!decisionsByLink.size) return [];
  const citedSources: OwnerWords[] = [];
  const citedContext: (DailyCitedContext & { link: string; decision: string })[] = [];
  const failedLinks = new Set<string>();
  for (const source of byLink.values()) {
    const decisions = decisionsByLink.get(source.link);
    if (!decisions) continue;
    const contexts: typeof citedContext = [];
    try {
      for (const decision of decisions) {
        checkWakeDeadline();
        const context = await loadCitedContext(source, decision);
        if (!context.record.trim()) throw new Error(`The cited record is empty for ${source.link}`);
        contexts.push({ link: source.link, decision, ...context });
      }
    } catch (error) {
      if (!failedRead || !(error instanceof DailyReadFailure)) throw error;
      failedRead(source, error);
      failedLinks.add(source.link);
      continue;
    }
    citedSources.push(source);
    citedContext.push(...contexts);
  }
  if (!citedSources.length) return [];
  const surviving = report.decisions.flatMap((entry) => {
    const links = entry.links.filter((link) => !failedLinks.has(link));
    return links.length ? [{ ...entry, links, timesSaid: links.length }] : [];
  });
  const checked = await runPhase(model, "check", {
    report: { ...report, decisions: surviving },
    sources: citedSources,
    documents: docs,
    citedContext,
    protectedBlocks: Object.fromEntries(
      [...protectedBlocks].map(([id, blocks]) => [id, [...blocks]])
    ),
  });
  if (!Array.isArray(checked)) throw new Error("The daily learning check returned no edit list");
  const targets = new Set<string>();
  return checked.flatMap((value) => {
    const entry = asObject(value);
    const { artifact, block, source, text } = entry ?? {};
    if (
      !entry ||
      Object.keys(entry).length !== 4 ||
      typeof artifact !== "string" ||
      typeof source !== "string" ||
      !decisionsByLink.has(source) ||
      failedLinks.has(source) ||
      !plainLine(text)
    ) {
      rejected?.("The daily learning check returned an invalid proposal or source");
      return [];
    }
    const doc = byArtifact.get(artifact);
    if (!doc || (block !== null && (typeof block !== "string" || !doc.paragraphs.has(block)))) {
      rejected?.("The daily learning check named an unknown Spec paragraph");
      return [];
    }
    if (typeof block === "string" && protectedBlocks.get(artifact)?.has(block)) return [];
    if ([...doc.paragraphs.values()].includes(text)) return [];
    const target = JSON.stringify([artifact, block, block === null ? text : null]);
    if (targets.has(target)) return [];
    targets.add(target);
    return [{ artifact, block, source, text }];
  });
}
