import { mkdir, readFile, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { isDeepStrictEqual } from "node:util";
import { describeDispatchItem, dispatchArgument, dispatchFacts, type DispatchItem, type JudgeFacts } from "./judge-packet.ts";
import type { JudgeJob } from "./judge-work.ts";

interface WithheldField { source: string; id: string; field: string }
interface FactsFile { item: DispatchItem; facts: JudgeFacts; withheld: WithheldField[] }
interface ArgumentFile { argument: string; entries: (WithheldField & { text: string })[] }

export async function prepareJudgePacket(job: JudgeJob, owner: string, directory: string): Promise<void> {
  if (job.work.packetDir) return;
  const item = await describeDispatchItem(job.work.item);
  if (item.kind !== job.work.kind || !isDeepStrictEqual(item.revision, job.work.revision)) {
    throw new Error("The Dispatch item revision moved before judgement");
  }
  if (!job.standalone) item.evidence_at = undefined;
  const facts = await dispatchFacts(item, owner);
  const argument = await dispatchArgument(item);
  const binding = { source: item.item, id: item.id, field: "argument" };
  const packet: FactsFile = { item, facts, withheld: argument ? [binding] : [] };
  const late: ArgumentFile = { argument, entries: argument ? [{ ...binding, text: argument }] : [] };
  const packetDir = join(directory, "packet");
  await mkdir(packetDir, { recursive: true, mode: 0o700 });
  await Promise.all([
    writeFile(join(packetDir, "facts.json"), JSON.stringify(packet), { mode: 0o600 }),
    writeFile(join(packetDir, "argument.json"), JSON.stringify(late), { mode: 0o600 }),
  ]);
  job.work.packetDir = packetDir;
}

export async function readJudgeFacts(job: JudgeJob): Promise<FactsFile> {
  if (!job.work.packetDir) throw new Error("No private facts packet was supplied");
  const packet: FactsFile = JSON.parse(await readFile(join(job.work.packetDir, "facts.json"), "utf8"));
  if (packet.item?.item !== job.work.item || packet.item.kind !== job.work.kind ||
      !isDeepStrictEqual(packet.item.revision, job.work.revision) || !Array.isArray(packet.facts?.evidence) ||
      !Array.isArray(packet.withheld)) {
    throw new Error("The facts packet does not bind to the current work item and revision");
  }
  return packet;
}

export async function readJudgeArgument(job: JudgeJob): Promise<ArgumentFile> {
  if (!job.work.packetDir) throw new Error("No private argument packet was supplied");
  const packet: ArgumentFile = JSON.parse(await readFile(join(job.work.packetDir, "argument.json"), "utf8"));
  if (typeof packet.argument !== "string" || !Array.isArray(packet.entries)) {
    throw new Error("The argument packet is unreadable");
  }
  return packet;
}
