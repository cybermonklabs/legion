import { appendFile, mkdir, readFile, writeFile } from "node:fs/promises";
import { join, resolve } from "node:path";
import { isDeepStrictEqual } from "node:util";
import type { DispatchRead } from "../kinds/dispatch/transport.ts";
import type { ProxyConfig } from "./config.ts";
import type { ProxyEntry } from "./entry.ts";
import { asObject, field } from "./json.ts";
import type { RepositoryPrinciplesScope } from "./judge-architecture.ts";
import { readProjectRepository, writeJudgeInstructions } from "./judge-instructions.ts";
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
  const time = Date.parse(arrived ?? "");
  if (arrived === null || !Number.isFinite(time)) {
    throw new Error("The question's arrival time is unreadable");
  }
  return typeof revision === "string" && Date.parse(revision) > time ? revision : arrived;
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

export function requireSavedQuestionFacts(
  reads: string,
  item: Pick<DispatchItem, "revision"> & { arrived: string | null },
  packetArrival?: string
): void {
  try {
    const factsReads = reads
      .trimEnd()
      .split("\n")
      .filter(Boolean)
      .map((line) => JSON.parse(line) as unknown)
      .filter((record) => field(record, "name") === "owner_proxy_facts");
    if (factsReads.length === 0) throw new Error("No facts read");
    const earliest = revisionArrival(item);
    for (const record of factsReads) {
      const facts = field(record, "value");
      const recordedArrival = field(facts, "revision_arrived");
      const arrived = packetArrival ?? recordedArrival ?? earliest;
      if (typeof arrived !== "string" || !(Date.parse(arrived) >= Date.parse(earliest))) {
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
    const arrived = packet.item.arrived;
    if (!(Date.parse(arrived) >= Date.parse(revisionArrival(job.work)))) {
      throw new Error("The question packet arrival predates the queued revision");
    }
    validateQuestionFacts(packet.facts, arrived, packet.item.evidence_at);
  } else if (
    packet.item.kind === "approvals" &&
    packet.item.evidence_at !== decisionEvidenceCut({ arrived: packet.item.arrived })
  ) {
    throw new Error("The approval facts packet does not use the decision evidence cutoff");
  }
  return packet;
}

async function repositoryScope(
  item: JudgedItem,
  facts: JudgeFacts,
  job: JudgeJob,
  config: ProxyConfig,
  ownerRead?: DispatchRead
): Promise<RepositoryPrinciplesScope | undefined> {
  const { checkout } = job;
  if ("repository" in item) return { repository: item.repository, checkout };
  if (!item.issue) {
    if (job.standalone) {
      throw new Error(`No version-bound repository mapping for project ${item.project}`);
    }
    const repository = await readProjectRepository(config, item.project, ownerRead);
    return repository === null ? undefined : { repository, checkout };
  }
  const issue = facts.evidence.find(({ link }) => link === `dispatch://${item.issue}`);
  const repository = issue && field(JSON.parse(issue.text), "resolved_repo");
  if (repository === null) return undefined;
  if (typeof repository !== "string" || !repository) {
    throw new Error(`No version-bound repository mapping for issue ${item.issue}`);
  }
  return { repository, checkout };
}

export async function prepareJudgeInputs(
  directory: string,
  job: JudgeJob,
  config: ProxyConfig,
  records: ProxyEntry[],
  ownerRead?: DispatchRead
) {
  const { item, facts, withheld } = await readJudgeFacts(job);
  let scope: RepositoryPrinciplesScope | undefined;
  let instructionsRevision: string | undefined;
  try {
    scope = await repositoryScope(item, facts, job, config, ownerRead);
    instructionsRevision = await writeJudgeInstructions(
      directory,
      config,
      job.work.project,
      records,
      job.standalone ? item.evidence_at : undefined,
      scope
    );
  } catch (error) {
    facts.cannotRead ??= error instanceof Error ? error.message : String(error);
    await writeFile(
      join(directory, "instructions.json"),
      JSON.stringify({ cannotRead: facts.cannotRead }),
      { mode: 0o600 }
    );
  }
  await Promise.all([
    writeFile(
      join(directory, "facts.json"),
      JSON.stringify({
        ...facts,
        as_of: item.evidence_at,
        revision_arrived: item.arrived,
        withheld,
      }),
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
  ]);
  return { item, facts, instructionsRevision, scope };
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
