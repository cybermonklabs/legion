import { appendFile, mkdir, readFile, writeFile } from "node:fs/promises";
import { join, resolve } from "node:path";
import { isDeepStrictEqual } from "node:util";
import type { ProxyConfig } from "./config.ts";
import { type ProxyEntry, utcTime } from "./entry.ts";
import { asObject, field } from "./json.ts";
import { writeJudgeInstructions } from "./judge-instructions.ts";
import {
  DISPATCH_QUESTION_SUBJECT,
  type DispatchItem,
  decisionEvidenceCut,
  describeDispatchItem,
  dispatchArgument,
  dispatchFacts,
  type JudgeFacts,
} from "./judge-packet.ts";
import { JUDGE_TIMEOUT_MS, type JudgeJob } from "./judge-work.ts";
import { decisionQualification } from "./learning-decision-evidence.ts";
import { resolveItemRepository } from "./learning-github-api.ts";
import { timestampMicros } from "./timestamp.ts";

interface WithheldField {
  source: string;
  id: string;
  field: string;
}
export type JudgedItem =
  | DispatchItem
  | {
      kind: "code_owner_reviews" | "deployments";
      item: string;
      project: string;
      issue?: string;
      repository: string;
      revision: DispatchItem["revision"];
      arrived: string | null;
      observed_at?: string;
      observation_source?: string;
      evidence_at?: string;
    };
interface FactsFile {
  item: JudgedItem;
  facts: JudgeFacts;
  withheld: WithheldField[];
}
interface ArgumentFile {
  argument: string;
  entries: (WithheldField & { text: string })[];
}

function validateQuestionFacts(facts: unknown, arrived: string, cut: unknown): void {
  const packet = asObject(facts);
  if (packet?.subject !== DISPATCH_QUESTION_SUBJECT)
    throw new Error("The question facts packet contains an unsealed subject");
  if ("options" in packet || "multiple" in packet)
    throw new Error("The question facts packet contains withheld options");
  const evidence = typeof cut === "string" ? timestampMicros(cut) : undefined;
  const revision = timestampMicros(arrived);
  if (evidence === undefined || revision === undefined || evidence >= revision)
    throw new Error("The question facts packet does not use the decision evidence cutoff");
}

export function requireSavedQuestionFacts(reads: string, arrived: string): void {
  try {
    const factsReads = reads
      .trimEnd()
      .split("\n")
      .filter(Boolean)
      .map((line) => JSON.parse(line) as unknown)
      .filter((record) => field(record, "name") === "owner_proxy_facts");
    if (factsReads.length === 0) throw new Error("No facts read");
    for (const record of factsReads) {
      const facts = field(record, "value");
      validateQuestionFacts(facts, arrived, field(facts, "as_of"));
    }
  } catch {
    throw new Error("The saved first verdict did not use sealed question facts");
  }
}

export async function prepareJudgePacket(
  job: JudgeJob,
  owner: string,
  directory: string
): Promise<void> {
  const packetDir = join(directory, "packet");
  if (job.work.packetDir) {
    const source = resolve(job.work.packetDir);
    if (source !== packetDir) {
      await mkdir(packetDir, { recursive: true, mode: 0o700 });
      await Promise.all(
        ["facts.json", "argument.json"].map(async (name) => {
          await writeFile(join(packetDir, name), await readFile(join(source, name)), {
            mode: 0o600,
          });
        })
      );
    }
    job.work.packetDir = packetDir;
    return;
  }
  if (job.work.kind === "code_owner_reviews" || job.work.kind === "deployments") {
    throw new Error("A GitHub judge needs version-bound packets from its parent");
  }
  const item = await describeDispatchItem(job.work.item);
  if (item.kind !== job.work.kind || !isDeepStrictEqual(item.revision, job.work.revision)) {
    throw new Error("The Dispatch item revision moved before judgement");
  }
  if (item.kind === "questions") item.evidence_at = decisionEvidenceCut(item);
  else if (!job.standalone) item.evidence_at = undefined;
  const facts = await dispatchFacts(item, owner);
  const argument = await dispatchArgument(item);
  const binding = { source: item.item, id: item.id, field: "argument" };
  const packet: FactsFile = { item, facts, withheld: argument ? [binding] : [] };
  const late: ArgumentFile = {
    argument,
    entries: argument ? [{ ...binding, text: argument }] : [],
  };
  await mkdir(packetDir, { recursive: true, mode: 0o700 });
  await Promise.all([
    writeFile(join(packetDir, "facts.json"), JSON.stringify(packet), { mode: 0o600 }),
    writeFile(join(packetDir, "argument.json"), JSON.stringify(late), { mode: 0o600 }),
  ]);
  job.work.packetDir = packetDir;
}

export async function readJudgeFacts(job: JudgeJob): Promise<FactsFile> {
  if (!job.work.packetDir) throw new Error("No private facts packet was supplied");
  const packet: FactsFile = JSON.parse(
    await readFile(join(job.work.packetDir, "facts.json"), "utf8")
  );
  if (
    packet.item?.item !== job.work.item ||
    packet.item.kind !== job.work.kind ||
    packet.item.project !== job.work.project ||
    !isDeepStrictEqual(packet.item.revision, job.work.revision) ||
    !Array.isArray(packet.facts?.evidence) ||
    !Array.isArray(packet.withheld)
  ) {
    throw new Error("The facts packet does not bind to the current work item and revision");
  }
  if (packet.item.kind === "questions") {
    validateQuestionFacts(
      packet.facts,
      utcTime(job.work.arrived, "arrived"),
      packet.item.evidence_at
    );
  }
  return packet;
}

function judgeRepository(item: JudgedItem, facts: JudgeFacts) {
  const issue = item.issue;
  return resolveItemRepository(
    item.item,
    item.project,
    issue
      ? () => {
          const record = facts.evidence.find((entry) => entry.link === `dispatch://${issue}`);
          if (!record) throw new Error(`The facts omit Dispatch issue ${issue}`);
          const evidence = asObject(JSON.parse(record.text));
          if (!evidence) throw new Error(`The facts contain invalid Dispatch issue ${issue}`);
          return evidence.resolved_repo;
        }
      : undefined
  ).catch(() => undefined);
}

export async function prepareJudgeInputs(
  directory: string,
  job: JudgeJob,
  config: ProxyConfig,
  records: ProxyEntry[]
) {
  const { item, facts, withheld } = await readJudgeFacts(job);
  const repository = await judgeRepository(item, facts);
  const qualification = await decisionQualification(config, records);
  const [, , instructionsRevision] = await Promise.all([
    writeFile(
      join(directory, "facts.json"),
      JSON.stringify({ ...facts, as_of: item.evidence_at, withheld }),
      { mode: 0o600 }
    ),
    writeFile(
      join(directory, "decision-request.json"),
      JSON.stringify({
        item,
        owner: config.owner.email,
        checkout: job.checkout,
        model: config.model,
        deadline: Date.parse(job.started) + JUDGE_TIMEOUT_MS,
        qualification,
      }),
      { mode: 0o600 }
    ),
    writeJudgeInstructions(
      directory,
      config,
      job.work.project,
      records,
      item.evidence_at,
      repository
    ),
  ]);
  return { item, facts, instructionsRevision, repository };
}

export async function readJudgeArgument(job: JudgeJob): Promise<ArgumentFile> {
  if (!job.work.packetDir) throw new Error("No private argument packet was supplied");
  const packet: ArgumentFile = JSON.parse(
    await readFile(join(job.work.packetDir, "argument.json"), "utf8")
  );
  if (typeof packet.argument !== "string" || !Array.isArray(packet.entries)) {
    throw new Error("The argument packet is unreadable");
  }
  return packet;
}

export async function readLoggedJudgeArgument(job: JudgeJob, logPath: string): Promise<string> {
  const packet = await readJudgeArgument(job);
  await appendFile(
    logPath,
    `${JSON.stringify({ name: "owner_proxy_argument", at: new Date().toISOString(), value: packet })}\n`,
    { mode: 0o600 }
  );
  return packet.argument;
}
