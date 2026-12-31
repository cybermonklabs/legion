import { mkdir, readFile, writeFile } from "node:fs/promises";
import { join, resolve } from "node:path";
import type { ProxyConfig } from "./config.ts";
import type { ProxyEntry } from "./entry.ts";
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
  sameDispatchRevision,
} from "./judge-packet.ts";
import { JUDGE_TIMEOUT_MS, type JudgeJob } from "./judge-work.ts";
import { matchesPacketBinding, type RequestBinding, requestBinding } from "./request-binding.ts";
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
      arrived: string;
      evidence_at?: string;
    };
interface FactsFile {
  item: JudgedItem;
  facts: JudgeFacts;
  withheld: WithheldField[];
}
interface ArgumentFile {
  binding: RequestBinding;
  argument: string;
  entries: (WithheldField & { text: string })[];
}

export class DispatchRevisionMoved extends Error {}

function validateQuestionFacts(facts: unknown, arrived: string, cut: unknown): void {
  const packet = asObject(facts);
  if (packet?.subject !== DISPATCH_QUESTION_SUBJECT)
    throw new Error("The question facts packet contains an unsealed subject");
  if ("options" in packet || "multiple" in packet)
    throw new Error("The question facts packet contains withheld options");
  const arrival = timestampMicros(arrived);
  const cutoff = typeof cut === "string" ? timestampMicros(cut) : undefined;
  if (arrival === undefined || cutoff === undefined || cutoff >= arrival)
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
  directory: string,
  { boundArrival = false } = {}
): Promise<void> {
  const packetDir = join(directory, "packet");
  if (job.work.packetDir) {
    const source = resolve(job.work.packetDir);
    const [facts, argument] = await Promise.all([
      readFile(join(source, "facts.json"), "utf8"),
      readFile(join(source, "argument.json"), "utf8"),
    ]);
    parseJudgeFacts(facts, job.work, boundArrival);
    parseJudgeArgument(argument, job.work);
    if (source !== packetDir) {
      await mkdir(packetDir, { recursive: true, mode: 0o700 });
      await Promise.all([
        writeFile(join(packetDir, "facts.json"), facts, { mode: 0o600 }),
        writeFile(join(packetDir, "argument.json"), argument, { mode: 0o600 }),
      ]);
    }
    job.work.packetDir = packetDir;
    return;
  }
  if (job.work.kind === "code_owner_reviews" || job.work.kind === "deployments") {
    throw new Error("A GitHub judge needs version-bound packets from its parent");
  }
  const item = await describeDispatchItem(job.work.item);
  if (!matchesPacketBinding(job.work, item)) {
    throw new DispatchRevisionMoved("The Dispatch item revision moved before judgement");
  }
  if (item.kind === "questions") item.evidence_at = decisionEvidenceCut(item);
  const facts = await dispatchFacts(item, owner);
  const lateRead = await dispatchArgument(item).then(
    (argument) => ({ argument }),
    (error: unknown) => ({ error })
  );
  const latest = await describeDispatchItem(item.item);
  if (!sameDispatchRevision(item, latest)) {
    throw new DispatchRevisionMoved(
      "The Dispatch item revision moved while preparing judgement packets"
    );
  }
  if ("error" in lateRead) throw lateRead.error;
  const { argument } = lateRead;
  const binding = { source: item.item, id: item.id, field: "argument" };
  const packet: FactsFile = { item, facts, withheld: argument ? [binding] : [] };
  const late: ArgumentFile = {
    binding: requestBinding(item),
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

function parseJudgeFacts(text: string, work: JudgeJob["work"], boundArrival = false): FactsFile {
  const packet: FactsFile = JSON.parse(text);
  if (!matchesPacketBinding(work, packet?.item)) {
    if (boundArrival && (work.kind === "questions" || work.kind === "approvals")) {
      throw new DispatchRevisionMoved("The replacement packet does not match the claimed arrival");
    }
    throw new Error("The facts packet does not bind to the current work item and revision");
  }
  if (!Array.isArray(packet.facts?.evidence) || !Array.isArray(packet.withheld)) {
    throw new Error("The facts packet is unreadable");
  }
  if (packet.item.kind === "questions") {
    validateQuestionFacts(packet.facts, packet.item.arrived, packet.item.evidence_at);
  }
  return packet;
}

export async function readJudgeFacts(job: JudgeJob): Promise<FactsFile> {
  if (!job.work.packetDir) throw new Error("No private facts packet was supplied");
  return parseJudgeFacts(await readFile(join(job.work.packetDir, "facts.json"), "utf8"), job.work);
}

export async function prepareJudgeInputs(
  directory: string,
  job: JudgeJob,
  config: ProxyConfig,
  records: ProxyEntry[]
) {
  const { item, facts, withheld } = await readJudgeFacts(job);
  const instructionsAsOf =
    !job.standalone && (item.kind === "questions" || item.kind === "approvals")
      ? undefined
      : item.kind === "approvals"
        ? decisionEvidenceCut(item)
        : item.evidence_at;
  await Promise.all([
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
      }),
      { mode: 0o600 }
    ),
    writeJudgeInstructions(directory, config, job.work.project, records, instructionsAsOf),
  ]);
  return { item, facts };
}

function parseJudgeArgument(text: string, work: JudgeJob["work"]): ArgumentFile {
  const packet: ArgumentFile = JSON.parse(text);
  if (typeof packet?.argument !== "string" || !Array.isArray(packet.entries)) {
    throw new Error("The argument packet is unreadable");
  }
  if (!matchesPacketBinding(work, packet.binding)) {
    throw new Error("The argument packet does not bind to the current work item and revision");
  }
  return packet;
}

export async function readJudgeArgument(job: JudgeJob): Promise<ArgumentFile> {
  if (!job.work.packetDir) throw new Error("No private argument packet was supplied");
  return parseJudgeArgument(
    await readFile(join(job.work.packetDir, "argument.json"), "utf8"),
    job.work
  );
}
