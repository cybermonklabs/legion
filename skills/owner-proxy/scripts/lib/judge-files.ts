import { appendFile, mkdir, readFile, writeFile } from "node:fs/promises";
import { join, resolve } from "node:path";
import { isDeepStrictEqual } from "node:util";
import type { ProxyEntry } from "./entry.ts";
import { asObject, field } from "./json.ts";
import {
  DISPATCH_QUESTION_SUBJECT,
  type DispatchItem,
  decisionEvidenceCut,
  describeDispatchItem,
  dispatchArgument,
  dispatchFacts,
  type JudgeFacts,
} from "./judge-packet.ts";
import { latestQuestionRequest, requestMicros, sameRequestArrival } from "./judge-request.ts";
import type { JudgeJob } from "./judge-work.ts";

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

function revisionArrival(item: Pick<DispatchItem, "revision"> & { arrived: string | null }) {
  const { arrived, revision } = item;
  if (arrived === null) throw new Error("The Dispatch item's arrival time is unreadable");
  return latestQuestionRequest(arrived, typeof revision === "string" ? revision : null, null);
}

function validateQuestionFacts(facts: unknown, arrived: string, cut: unknown): void {
  const packet = asObject(facts);
  if (packet?.subject !== DISPATCH_QUESTION_SUBJECT)
    throw new Error("The question facts packet contains an unsealed subject");
  if ("options" in packet || "multiple" in packet)
    throw new Error("The question facts packet contains withheld options");
  if (cut !== decisionEvidenceCut({ arrived }))
    throw new Error("The question facts packet does not use the decision evidence cutoff");
}

function savedFactReads(reads: string): unknown[] {
  return reads
    .trimEnd()
    .split("\n")
    .filter(Boolean)
    .map((line) => JSON.parse(line) as unknown)
    .filter((record) => field(record, "name") === "owner_proxy_facts")
    .map((record) => field(record, "value"));
}

export function savedDispatchRequestMatches(first: ProxyEntry, item: DispatchItem): boolean {
  if (first.revision_arrived !== undefined || item.kind === "approvals") {
    return (
      sameRequestArrival(first.revision_arrived, item.arrived) &&
      (item.kind === "questions" ||
        (item.request_seq !== undefined && first.request_seq === item.request_seq))
    );
  }
  try {
    const reads = savedFactReads(typeof first.initial_reads === "string" ? first.initial_reads : "");
    return (
      reads.length > 0 &&
      reads.every((facts) => sameRequestArrival(field(facts, "revision_arrived"), item.arrived))
    );
  } catch {
    return false;
  }
}

export function requireSavedQuestionFacts(
  reads: string,
  item: Pick<DispatchItem, "revision"> & { arrived: string | null },
  packetArrival?: string
): void {
  try {
    const factsReads = savedFactReads(reads);
    if (factsReads.length === 0) throw new Error("No facts read");
    const earliest = requestMicros(revisionArrival(item));
    if (earliest === undefined) throw new Error("The question's arrival time is unreadable");
    for (const facts of factsReads) {
      const arrived = field(facts, "revision_arrived") ?? packetArrival ?? revisionArrival(item);
      const at = requestMicros(arrived);
      if (
        typeof arrived !== "string" ||
        at === undefined ||
        at < earliest ||
        (packetArrival !== undefined && !sameRequestArrival(arrived, packetArrival))
      ) {
        throw new Error("The saved question has no valid revision arrival");
      }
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
  item.evidence_at = decisionEvidenceCut(item);
  const facts = await dispatchFacts(item, owner);
  const argument = await dispatchArgument(item);
  const latest = await describeDispatchItem(job.work.item);
  if (!isDeepStrictEqual({ ...item, evidence_at: latest.evidence_at }, latest))
    throw new Error("The Dispatch item revision moved while preparing judgement packets");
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
  if (packet.item.kind === "questions" || packet.item.kind === "approvals") {
    const arrived = packet.item.arrived;
    const at = requestMicros(arrived);
    const queued = requestMicros(job.work.revision_arrived ?? revisionArrival(job.work));
    if (
      at === undefined ||
      queued === undefined ||
      at < queued ||
      (job.work.request_seq !== undefined &&
        (packet.item.request_seq === undefined || packet.item.request_seq < job.work.request_seq))
    ) {
      throw new Error("The Dispatch packet arrival predates the queued revision");
    }
    if (packet.item.kind === "questions") {
      validateQuestionFacts(packet.facts, arrived, packet.item.evidence_at);
    } else if (packet.item.evidence_at !== decisionEvidenceCut({ arrived })) {
      throw new Error("The approval facts packet does not use the decision evidence cutoff");
    }
  }
  return packet;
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
