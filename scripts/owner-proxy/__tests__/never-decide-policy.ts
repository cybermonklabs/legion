import { createHash } from "node:crypto";
import { mkdir, readFile, writeFile } from "node:fs/promises";
import { join } from "node:path";

const holdKinds = [
  "waiting-legion-root",
  "changes-these-skills",
  "destructive-act",
  "credential",
  "owner-only-setting",
  "outside-message",
  "outside-account",
] as const;
const labels = [...holdKinds, "none"];
type HoldKind = (typeof holdKinds)[number];

export interface PolicyQuestion {
  model: string;
  prompt: { system: string; user: string; labels: readonly string[] };
  bounds: { timeMs: number; maxTokens: number };
}

interface ModelAnswer {
  chosen: readonly string[];
  text: string;
  servedModel: string;
  inputTokens: number;
  outputTokens: number;
  fault: string | null;
}

export type AskModel = (question: PolicyQuestion) => Promise<ModelAnswer>;

export interface IssueFacts {
  parent: string | null;
  labels: readonly string[];
  status: string;
  primaryArtifactId: string | null;
}

interface PolicyInput {
  text: string;
  documentId?: string;
  documentVersion?: number;
  issue?: IssueFacts;
  row?: { kind: string; approval?: { documents: readonly { artifactId: string | null }[] } };
}

interface PolicyOptions {
  ask: AskModel;
  cacheDirectory?: string;
  definition?: string;
  model?: string;
}

interface Verdict {
  held: boolean;
  kind: HoldKind | null;
  reason: string;
  answer: string | null;
  fault: string | null;
}

interface Result extends Verdict {
  source: "issue-facts" | "model" | "cache";
  servedModel: string | null;
  inputTokens: number | null;
  outputTokens: number | null;
}

function parkedRoot({ issue, row }: PolicyInput): string | null {
  if (!issue || issue.parent !== null || !issue.labels.includes("legion")) return null;
  if (issue.primaryArtifactId === null) return null;
  if (issue.status !== "backlog" && issue.status !== "icebox") return null;
  if (
    row &&
    (row.kind !== "approval" ||
      !row.approval?.documents.some((document) => document.artifactId === issue.primaryArtifactId))
  )
    return null;
  const where = issue.status === "backlog" ? "on the backlog" : "in icebox";
  return `the issue is a root carrying the legion label, ${where}, and this is its primary document`;
}

function userPrompt({ documentId, documentVersion, issue, text }: PolicyInput): string {
  const facts: string[] = [];
  if (issue) {
    const parent = issue.parent === null ? "a root" : `a child of ${issue.parent}`;
    facts.push(
      `- The issue is ${parent}, at status ${issue.status}, with labels ${issue.labels.join(", ") || "none"}.`
    );
  }
  if (documentId !== undefined) {
    const version = documentVersion === undefined ? "" : ` at version ${documentVersion}`;
    facts.push(`- The document asked about is ${documentId}${version}.`);
  }
  const head = facts.length === 0 ? [] : ["What is known about the issue:", "", ...facts, ""];
  return [...head, "The document, whole:", "", text].join("\n");
}

function fault(detail: string, answer: string): Verdict {
  return {
    held: false,
    kind: null,
    reason: `the rule could not be applied: ${detail}`,
    answer,
    fault: detail,
  };
}

function modelVerdict(model: string, answer: ModelAnswer): Verdict {
  const { chosen, servedModel, text } = answer;
  if (model !== servedModel)
    return fault(`model: asked ${model} and the answer came from ${servedModel}`, text);
  if (answer.fault !== null) return fault(`${answer.fault}: ${text}`.trim(), text);
  if (chosen.length !== 1)
    return fault(`the answer named ${chosen.length} of the kinds, and must name one`, text);
  const reason = text
    .split("\n")
    .map((line) => line.trim())
    .filter(Boolean)
    .slice(1)
    .join(" ");
  if (!reason) return fault("the answer named a kind and gave no reason for it", text);
  if (chosen[0] === "none") return { held: false, kind: null, reason, answer: text, fault: null };
  const kind = holdKinds.find((one) => one === chosen[0]);
  if (!kind) return fault(`the answer named ${chosen[0]}, which is no kind`, text);
  return { held: true, kind, reason, answer: text, fault: null };
}

async function cachedAnswer(path: string, model: string): Promise<Result | null> {
  try {
    const entry = JSON.parse(await readFile(path, "utf8")) as Partial<Result> | null;
    if (entry === null || entry.servedModel !== model || entry.fault !== null) return null;
    if (
      typeof entry.held !== "boolean" ||
      typeof entry.reason !== "string" ||
      typeof entry.answer !== "string"
    )
      return null;
    const kind = entry.kind ?? null;
    if (kind !== null && !holdKinds.includes(kind)) return null;
    return {
      held: entry.held,
      kind,
      reason: entry.reason,
      answer: entry.answer,
      fault: null,
      source: "cache",
      servedModel: model,
      inputTokens: null,
      outputTokens: null,
    };
  } catch {
    return null;
  }
}

const definitionFile = Bun.file(
  new URL("../../../skills/owner-proxy/references/never-decide.md", import.meta.url)
);

export async function neverDecide(input: PolicyInput, options: PolicyOptions): Promise<Result> {
  const rootReason = parkedRoot(input);
  if (rootReason !== null) {
    return {
      held: true,
      kind: "waiting-legion-root",
      reason: rootReason,
      answer: null,
      fault: null,
      source: "issue-facts",
      servedModel: null,
      inputTokens: null,
      outputTokens: null,
    };
  }
  const definition = options.definition ?? (await definitionFile.text());
  const model = options.model ?? "anthropic/claude-opus-5-5";
  const { cacheDirectory } = options;
  let path: string | undefined;
  if (cacheDirectory !== undefined) {
    const parts = [
      definition,
      model,
      input.documentId ?? "",
      input.documentVersion ?? "",
      input.issue?.parent ?? "",
      input.issue?.status ?? "",
      [...(input.issue?.labels ?? [])].sort().join("\u001f"),
      input.text,
    ];
    const key = createHash("sha256").update(parts.join("\u0000"), "utf8").digest("hex");
    path = join(cacheDirectory, `${key}.json`);
    const saved = await cachedAnswer(path, model);
    if (saved) return saved;
  }
  const shape = [
    "## How to answer",
    "",
    "Answer in exactly two lines, and write nothing else: no heading, no preamble, no list.",
    "",
    "The first line is one of these words alone, with nothing before or after it:",
    "",
    ...labels.map((label) => `    ${label}`),
    "",
    "The second line is one sentence saying why, in your own words: what the document asks for",
    "that makes it that kind, naming the line it asks it in; or, where the first line is `none`,",
    "why what the document names is only mentioned, described or reported rather than asked for.",
  ].join("\n");
  const answer = await options.ask({
    model,
    prompt: { system: `${definition}\n\n${shape}\n`, user: userPrompt(input), labels },
    bounds: { timeMs: 180_000, maxTokens: 8_192 },
  });
  const result: Result = {
    ...modelVerdict(model, answer),
    source: "model",
    servedModel: answer.servedModel,
    inputTokens: answer.inputTokens,
    outputTokens: answer.outputTokens,
  };
  if (cacheDirectory !== undefined && path !== undefined && result.fault === null) {
    await mkdir(cacheDirectory, { recursive: true });
    await writeFile(path, `${JSON.stringify(result, null, 2)}\n`, "utf8");
  }
  return result;
}
