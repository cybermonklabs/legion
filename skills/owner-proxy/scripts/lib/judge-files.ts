import { mkdir, mkdtemp, readFile, writeFile } from "node:fs/promises";
import { join, resolve } from "node:path";
import { isDeepStrictEqual } from "node:util";
import type { ProxyConfig } from "./config.ts";
import type { ProxyEntry } from "./entry.ts";
import { asObject, field, stringField } from "./json.ts";
import { JUDGE_ACTIONS, type JudgeArgumentChoices } from "./judge-actions.ts";
import { manualCoverStoppedAt } from "./judge-established-evidence.ts";
import {
  type InstructionScope,
  readProjectRepository,
  writeJudgeInstructions,
} from "./judge-instructions.ts";
import {
  DISPATCH_QUESTION_SUBJECT,
  type DispatchItem,
  decisionEvidenceCut,
  describeDispatchItem,
  dispatchArgumentPacket,
  dispatchAskTarget,
  dispatchFacts,
  type dispatchGet,
  type JudgeFacts,
  sameDispatchRevision,
  UnreadableDispatchFact,
} from "./judge-packet.ts";
import {
  PersistentJudgeReadFailure,
  UnreadableJudgeFact,
  withJudgeRead,
} from "./judge-read-failures.ts";
import { JUDGE_TIMEOUT_MS, type JudgeJob } from "./judge-work.ts";
import { matchesPacketBinding, type RequestBinding, requestBinding } from "./request-binding.ts";
import { timestampMicros } from "./timestamp.ts";

export type PrepareJudgePackets = () => Promise<string | undefined>;
export type JudgeQualifier = (
  config: ProxyConfig,
  records: readonly ProxyEntry[],
  work: JudgeJob["work"]
) => Promise<unknown>;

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

function isDispatchItem(item: JudgedItem | undefined): item is DispatchItem {
  return item?.kind === "approvals" || item?.kind === "questions";
}

interface FactsFile {
  item: JudgedItem;
  facts: JudgeFacts;
  withheld: WithheldField[];
}
interface ArgumentFile extends JudgeArgumentChoices {
  binding: RequestBinding;
  argument: string;
  entries: (WithheldField & { text: string })[];
}

export class DispatchRevisionMoved extends Error {}

function validateQuestionFacts(facts: unknown, arrived: string, cut: unknown): void {
  const packet = asObject(facts);
  if (packet?.subject !== DISPATCH_QUESTION_SUBJECT)
    throw new Error("The question facts packet contains an unsealed subject");
  if ("options" in packet || "multiple" in packet || "option_labels" in packet)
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
  {
    boundArrival = false,
    readFacts,
    readClosing = readFacts,
    readArgument = readFacts,
  }: {
    boundArrival?: boolean;
    readFacts?: typeof dispatchGet;
    readClosing?: typeof dispatchGet;
    readArgument?: typeof dispatchGet;
  } = {}
): Promise<void> {
  let packetDir = join(directory, "packet");
  if (job.work.packetDir) {
    const source = resolve(job.work.packetDir);
    const [facts, argument] = await Promise.all([
      readFile(join(source, "facts.json"), "utf8"),
      readFile(join(source, "argument.json"), "utf8"),
    ]);
    const { item } = parseJudgeFacts(facts, job.work, boundArrival ? "replacement" : "newer");
    parseJudgeArgument(argument, {
      ...job.work,
      arrived: item.arrived,
      revision_arrived: undefined,
      request_seq: isDispatchItem(item) ? item.request_seq : undefined,
    });
    if (source !== packetDir) {
      if (await Bun.file(join(packetDir, "facts.json")).exists())
        packetDir = await mkdtemp(join(directory, "packet-"));
      await mkdir(packetDir, { recursive: true, mode: 0o700 });
      await Promise.all([
        writeFile(join(packetDir, "facts.json"), facts, { mode: 0o600 }),
        writeFile(join(packetDir, "argument.json"), argument, { mode: 0o600 }),
      ]);
    }
    job.work.packetDir = packetDir;
    return;
  }
  const { work } = job;
  if (work.kind === "code_owner_reviews" || work.kind === "deployments") {
    throw new Error("A GitHub judge needs version-bound packets from its parent");
  }
  const arrived = work.revision_arrived ?? work.arrived;
  if (!arrived) throw new Error("The Dispatch judgement needs a readable arrival");
  let item: DispatchItem = {
    ...dispatchAskTarget(work.item),
    kind: work.kind,
    item: work.item,
    arrived,
    revision: work.revision,
    request_seq: work.request_seq,
    documents: [],
  };
  let facts: JudgeFacts;
  const unreadableArgument: Pick<ArgumentFile, "argument" | "option_labels" | "multiple"> = {
    argument: "",
    option_labels: [],
  };
  let argument = unreadableArgument;
  try {
    const described = await describeDispatchItem(work.item, readFacts);
    if (!matchesPacketBinding(work, described)) {
      throw new DispatchRevisionMoved("The Dispatch item revision moved before judgement");
    }
    item = described;
    if (item.kind === "questions") item.evidence_at = decisionEvidenceCut(item);
    facts = await dispatchFacts(item, owner, readFacts);
    if (!facts.cannotRead) argument = await dispatchArgumentPacket(item, readArgument);
    const latest = await describeDispatchItem(item.item, readClosing);
    if (!sameDispatchRevision(item, latest)) {
      throw new DispatchRevisionMoved(
        "The Dispatch item revision moved while preparing judgement packets"
      );
    }
  } catch (error) {
    if (!(error instanceof UnreadableDispatchFact || error instanceof PersistentJudgeReadFailure))
      throw error;
    if (item.kind === "questions") item.evidence_at = decisionEvidenceCut(item);
    facts = {
      subject:
        item.kind === "questions"
          ? DISPATCH_QUESTION_SUBJECT
          : "Assess the Dispatch approval request.",
      evidence: [],
      cannotRead: error.message,
    };
    argument = unreadableArgument;
  }
  const binding = { source: item.item, id: item.id, field: "argument" };
  const text = argument.argument;
  const packet: FactsFile = { item, facts, withheld: text ? [binding] : [] };
  const late: ArgumentFile = {
    binding: requestBinding(item),
    ...argument,
    allowedActions: JUDGE_ACTIONS[item.kind],
    entries: text ? [{ ...binding, text }] : [],
  };
  await mkdir(packetDir, { recursive: true, mode: 0o700 });
  await Promise.all([
    writeFile(join(packetDir, "facts.json"), JSON.stringify(packet), { mode: 0o600 }),
    writeFile(join(packetDir, "argument.json"), JSON.stringify(late), { mode: 0o600 }),
  ]);
  job.work.packetDir = packetDir;
}

type FactsBinding = "claim" | "newer" | "replacement";

function validateFactsBinding(item: JudgedItem, work: JudgeJob["work"], binding: FactsBinding) {
  if (matchesPacketBinding(work, item)) return;
  const dispatch = isDispatchItem(item);
  if (binding === "replacement" && dispatch)
    throw new DispatchRevisionMoved("The replacement packet does not match the claimed arrival");
  if (binding === "newer" && dispatch) {
    const at = timestampMicros(item.arrived);
    const queued = timestampMicros(work.revision_arrived ?? work.arrived);
    const expectedSequence = work.request_seq;
    const actualSequence = item.request_seq;
    if (
      at !== undefined &&
      queued !== undefined &&
      at >= queued &&
      (actualSequence === undefined ||
        (item.kind === "approvals" &&
          Number.isSafeInteger(actualSequence) &&
          actualSequence > 0)) &&
      (expectedSequence === undefined ||
        (actualSequence !== undefined &&
          (actualSequence > expectedSequence ||
            (actualSequence === expectedSequence && at === queued)))) &&
      matchesPacketBinding(
        {
          ...work,
          arrived: item.arrived,
          revision_arrived: undefined,
          request_seq: actualSequence,
        },
        item
      )
    )
      return;
  }
  throw new Error("The facts packet does not bind to the current work item and revision");
}

function parseJudgeFacts(
  text: string,
  work: JudgeJob["work"],
  binding: FactsBinding = "claim"
): FactsFile {
  const packet: FactsFile = JSON.parse(text);
  validateFactsBinding(packet?.item, work, binding);
  if (isDispatchItem(packet.item)) {
    const arrival = timestampMicros(packet.item.arrived);
    const original = timestampMicros(work.arrived);
    if (arrival === undefined || original === undefined || arrival < original)
      throw new Error("The Dispatch packet arrival predates the queued revision");
  }
  if (!Array.isArray(packet.facts?.evidence) || !Array.isArray(packet.withheld)) {
    throw new Error("The facts packet is unreadable");
  }
  if (
    packet.facts.cannotRead !== undefined &&
    (typeof packet.facts.cannotRead !== "string" || !packet.facts.cannotRead.trim())
  ) {
    throw new Error("The unreadable fact in the packet needs a reason");
  }
  if (packet.item.kind === "questions") {
    validateQuestionFacts(packet.facts, packet.item.arrived, packet.item.evidence_at);
  }
  return packet;
}

export async function readJudgeFacts(job: JudgeJob, binding?: FactsBinding): Promise<FactsFile> {
  if (!job.work.packetDir) throw new Error("No private facts packet was supplied");
  return parseJudgeFacts(
    await readFile(join(job.work.packetDir, "facts.json"), "utf8"),
    job.work,
    binding
  );
}

export function judgeInstructionScope(
  config: ProxyConfig,
  job: JudgeJob,
  item: JudgedItem,
  facts: FactsFile["facts"],
  decisionAsOf: string,
  trackRepositoryRead = true
): InstructionScope {
  const issueEvidence = facts.evidence.find(
    ({ link, text }) =>
      item.issue && link === `dispatch://${item.issue}` && text.trimStart().startsWith("{")
  );
  const issueFacts: unknown = issueEvidence ? JSON.parse(issueEvidence.text) : undefined;
  const dispatch = isDispatchItem(item);
  const repo = dispatch ? stringField(issueFacts, "resolved_repo") : item.repository;
  function source(repo: string) {
    return {
      repo,
      checkout: job.checkout,
      cutoff: decisionAsOf,
      ...(item.kind === "code_owner_reviews" && {
        pullRequest: { item: item.item, revision: item.revision },
      }),
    };
  }
  const repository = repo
    ? source(repo)
    : dispatch && !item.issue && !job.replayGuidance
      ? async () => {
          const mapped = await readProjectRepository(
            config,
            item.project,
            trackRepositoryRead ? job.work : undefined
          );
          return mapped ? source(mapped) : undefined;
        }
      : undefined;
  const spec =
    item.kind === "approvals" && item.issue
      ? item.documents.find(
          ({ artifact_id, name }) =>
            artifact_id === field(issueFacts, "primary_artifact_id") || /^spec\.md$/i.test(name)
        )
      : undefined;
  const issueSpec = spec
    ? facts.evidence.find(
        ({ link }) =>
          link === `dispatch://${item.issue}/artifact/${spec.artifact_id}@v${spec.version}`
      )
    : undefined;
  return { repository, issueSpec };
}

export async function prepareJudgeInputs(
  directory: string,
  job: JudgeJob,
  config: ProxyConfig,
  records: ProxyEntry[],
  qualify?: JudgeQualifier
) {
  const { item, facts, withheld } = await readJudgeFacts(job);
  if (facts.cannotRead) return { item, facts };
  const decisionAsOf = job.replayGuidance ? decisionEvidenceCut(item) : new Date().toISOString();
  const instructionsAsOf = job.replayGuidance ? decisionAsOf : undefined;
  const dispatch = isDispatchItem(item);
  const scope = judgeInstructionScope(config, job, item, facts, decisionAsOf);
  let guidanceReceipt: Awaited<ReturnType<typeof writeJudgeInstructions>>;
  let qualification: unknown;
  try {
    if (qualify) {
      qualification = await withJudgeRead(config, job.work, "qualification", () =>
        qualify(config, records, job.work)
      );
    }
    guidanceReceipt = await writeJudgeInstructions(
      directory,
      config,
      job.work.project,
      records,
      instructionsAsOf,
      job.work,
      job.replayGuidance,
      scope
    );
  } catch (error) {
    if (!(error instanceof PersistentJudgeReadFailure || error instanceof UnreadableJudgeFact))
      throw error;
    return { item, facts: { ...facts, cannotRead: error.message } };
  }
  await Promise.all([
    writeFile(
      join(directory, "facts.json"),
      JSON.stringify({
        ...facts,
        as_of: item.evidence_at,
        ...(dispatch ? { revision_arrived: item.arrived, request_seq: item.request_seq } : {}),
        withheld,
      }),
      { mode: 0o600 }
    ),
    writeFile(
      join(directory, "decision-request.json"),
      JSON.stringify({
        item,
        as_of: decisionAsOf,
        owner: config.owner.email,
        ownerGitHub: config.owner.github,
        coverStoppedAt: manualCoverStoppedAt(item, records),
        qualification,
        proxyReviewIds: records.flatMap((row) =>
          row.kind === "code_owner_reviews" &&
          row.item === item.item &&
          row.source_id_kind === "native" &&
          typeof row.source_id === "string"
            ? [row.source_id]
            : []
        ),
        checkout: job.checkout,
        model: config.model,
        deadline: Date.parse(job.started) + JUDGE_TIMEOUT_MS,
      }),
      { mode: 0o600 }
    ),
  ]);
  return { item, facts, guidanceReceipt, scope };
}

function parseJudgeArgument(
  text: string,
  work: RequestBinding & { kind: keyof typeof JUDGE_ACTIONS; revision_arrived?: string }
): ArgumentFile {
  const packet: ArgumentFile = JSON.parse(text);
  if (typeof packet?.argument !== "string" || !Array.isArray(packet.entries)) {
    throw new Error("The argument packet is unreadable");
  }
  if (!matchesPacketBinding(work, packet.binding)) {
    throw new Error("The argument packet does not bind to the current work item and revision");
  }
  if (
    packet.option_labels !== undefined &&
    (!Array.isArray(packet.option_labels) ||
      packet.option_labels.some((label) => typeof label !== "string") ||
      (work.kind !== "questions" && packet.option_labels.length > 0))
  ) {
    throw new Error("The argument packet does not contain a list of question option labels");
  }
  if (
    packet.multiple !== undefined &&
    (work.kind !== "questions" || typeof packet.multiple !== "boolean")
  ) {
    throw new Error("The argument packet has invalid question multiplicity");
  }
  if (
    packet.allowedActions !== undefined &&
    !isDeepStrictEqual(packet.allowedActions, JUDGE_ACTIONS[work.kind])
  ) {
    throw new Error("The argument packet actions do not match the kind");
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
