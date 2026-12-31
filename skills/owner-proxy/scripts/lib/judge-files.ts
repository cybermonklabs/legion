import { appendFile, mkdir, mkdtemp, readFile, writeFile } from "node:fs/promises";
import { join, resolve } from "node:path";
import { isDeepStrictEqual } from "node:util";
import {
  type DispatchItem,
  decisionEvidenceCut,
  describeDispatchItem,
  dispatchArgument,
  dispatchFacts,
  type JudgeFacts,
  sameDispatchRevision,
} from "./judge-packet.ts";
import { requestMicros } from "./judge-request.ts";
import {
  hasDecisionEvidenceCut,
  revisionArrival,
  validateQuestionFacts,
} from "./judge-saved-facts.ts";
import type { JudgeJob } from "./judge-work.ts";

export { requireSavedQuestionFacts } from "./judge-saved-facts.ts";

export type PrepareJudgePackets = () => Promise<string | undefined>;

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

export class DispatchRevisionMoved extends Error {}

export async function prepareJudgePacket(
  job: JudgeJob,
  owner: string,
  directory: string,
  { boundArrival = false } = {}
): Promise<void> {
  const { work } = job;
  let packetDir = join(directory, "packet");
  if (work.packetDir) {
    if (boundArrival && (work.kind === "questions" || work.kind === "approvals"))
      await readJudgeFacts(job, "replacement");
    const source = resolve(work.packetDir);
    if (source !== packetDir) {
      if (await Bun.file(join(packetDir, "facts.json")).exists())
        packetDir = await mkdtemp(join(directory, "packet-"));
      await mkdir(packetDir, { recursive: true, mode: 0o700 });
      await Promise.all(
        ["facts.json", "argument.json"].map(async (name) => {
          await writeFile(join(packetDir, name), await readFile(join(source, name)), {
            mode: 0o600,
          });
        })
      );
    }
    work.packetDir = packetDir;
    return;
  }
  if (work.kind === "code_owner_reviews" || work.kind === "deployments") {
    throw new Error("A GitHub judge needs version-bound packets from its parent");
  }
  const current = await describeDispatchItem(work.item);
  const expected = boundArrival
    ? { ...work, arrived: work.revision_arrived ?? revisionArrival(work) }
    : { ...work, arrived: current.arrived, request_seq: current.request_seq };
  if (!sameDispatchRevision(expected, current)) {
    throw new DispatchRevisionMoved("The Dispatch item revision moved before judgement");
  }
  const item = { ...current, evidence_at: decisionEvidenceCut(current) };
  const facts = await dispatchFacts(item, owner);
  const lateRead = await dispatchArgument(item).then(
    (argument) => ({ argument }),
    (error: unknown) => ({ error })
  );
  const latest = await describeDispatchItem(work.item);
  if (!sameDispatchRevision(current, latest)) {
    throw new DispatchRevisionMoved(
      "The Dispatch item revision moved while preparing judgement packets"
    );
  }
  if ("error" in lateRead) throw lateRead.error;
  const { argument } = lateRead;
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
  work.packetDir = packetDir;
}

export async function readJudgeFacts(
  job: JudgeJob,
  binding: "claim" | "newer" | "replacement" = "claim"
): Promise<FactsFile> {
  const { work } = job;
  if (!work.packetDir) throw new Error("No private facts packet was supplied");
  const packet: FactsFile = JSON.parse(await readFile(join(work.packetDir, "facts.json"), "utf8"));
  const { item } = packet;
  if (
    item?.item !== work.item ||
    item.kind !== work.kind ||
    item.project !== work.project ||
    !isDeepStrictEqual(item.revision, work.revision) ||
    !Array.isArray(packet.facts?.evidence) ||
    !Array.isArray(packet.withheld)
  ) {
    throw new Error("The facts packet does not bind to the current work item and revision");
  }
  if (item.kind === "questions" || item.kind === "approvals") {
    const at = requestMicros(item.arrived);
    const original = revisionArrival(work);
    const earliest = requestMicros(original);
    const expected = { ...work, arrived: work.revision_arrived ?? original };
    const queued = requestMicros(expected.arrived);
    if (binding === "replacement" && !sameDispatchRevision(expected, item)) {
      throw new DispatchRevisionMoved("The replacement packet does not match the claimed arrival");
    }
    if (
      at === undefined ||
      earliest === undefined ||
      queued === undefined ||
      at < earliest ||
      at < queued ||
      (work.request_seq !== undefined &&
        (item.request_seq === undefined || item.request_seq < work.request_seq))
    ) {
      throw new Error("The Dispatch packet arrival predates the queued revision");
    }
    const sequence = item.request_seq;
    const hasClaim = work.revision_arrived !== undefined || work.request_seq !== undefined;
    if (
      (sequence !== undefined &&
        (item.kind !== "approvals" || !Number.isSafeInteger(sequence) || sequence < 1)) ||
      (binding === "claim" && hasClaim && !sameDispatchRevision(expected, item)) ||
      (work.request_seq !== undefined && sequence === work.request_seq && at !== queued)
    ) {
      throw new Error("The Dispatch packet does not match the queued request");
    }
    if (item.kind === "questions") {
      validateQuestionFacts(packet.facts, item.arrived, item.evidence_at);
    } else if (!hasDecisionEvidenceCut(item.arrived, item.evidence_at)) {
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
