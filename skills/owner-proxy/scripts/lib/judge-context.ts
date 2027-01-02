import { randomUUID } from "node:crypto";
import { mkdir, readFile, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { decisionReadAnswer } from "./decision-read-answer.ts";
import {
  type DecisionQualification,
  qualifiedDecisionEvidence,
} from "./decision-read-qualification.ts";
import {
  askPath,
  dispatchGet,
  readAsk,
  requireDispatchCut,
  UnreadableDispatchFact,
} from "./dispatch-ask.ts";
import { field, stringField } from "./json.ts";
import type { JudgedItem } from "./judge-files.ts";
import { judgeModel } from "./judge-model.ts";
import { type DispatchItem, decisionEvidenceCut, type JudgeFacts } from "./judge-packet.ts";
import {
  DECISION_READ_FAILURE_FILE,
  type DecisionEvidence,
  evidenceList,
  LINKED_PRINCIPLE_READS_FILE,
  linkedPrincipleCatalog,
  linkedPrincipleEvidence,
} from "./judge-reader-tools.ts";
import { RequiredReadFailed } from "./judge-runtime.ts";

export { DECISION_READ_FAILURE_FILE } from "./judge-reader-tools.ts";

interface ReaderOptions {
  directory: string;
  model: string;
  timeoutMs: number;
  asOf?: string;
  readDispatch?: typeof dispatchGet;
  jobSession?: string;
  mainRevision?: string | null;
  architectureRepository?: string;
  architectureCutoff?: string;
  qualification?: DecisionQualification;
}

export interface DecisionContext {
  session: string;
  as_of: string;
  records: DecisionEvidence[];
}

const readerInstructions = `Use decision_read_skill to read skill://dispatch-decision-support, skill://using-dispatch and their references. Follow the fresh-reader procedure.
Get the owner, caller and cutoff from decision_identity. Read Dispatch through decision_dispatch_read. If a configured Spec version is withheld, use the returned approved_version when present.
When the request includes linked_principles, open the relevant versions through decision_linked_principle. Open at least one before returning evidence. Quote approved text with its source and approved_at date. Treat a draft as context the owner has yet to approve and omit it from evidence.
Read repository architecture through decision_architecture. Return relevant ARCHITECTURE.md excerpts as dated principle records with the source link and revision. Describe them as precedent in context and set same_question to false.
Follow artifact:// continuations with read. Use repository and project scope when there is no issue.
An owner decision comes from the owner's direct answer or comment. Omit delegated acts, including acts whose owner login matches. A comment qualifies when it states or changes a decision. Omit open thoughts and requests for facts. Note when a later decision explicitly replaces an earlier decision.
Return only the validated JSON list.`;

async function questionLookup(work: DispatchItem, cut: string, get = dispatchGet) {
  if (work.issue) {
    const path = `/api/v2/issues/${work.issue}`;
    const body = await get(path, cut);
    requireDispatchCut(body, cut, path);
    const issue = decisionReadAnswer(path, body);
    const question = stringField(issue, "title").trim();
    return { question, issue: work.issue };
  }
  const { document } = await readAsk(work, get, cut, work.arrived);
  const artifact = stringField(document, "id");
  const path = `/api/v2/artifacts/${artifact}`;
  requireDispatchCut(document, cut, path);
  const question = stringField(document, "name").trim();
  if (!question) throw new UnreadableDispatchFact(`Dispatch returned no readable name at ${path}`);
  return { question, project: work.project, artifact };
}

export async function decisionContext(
  work: JudgedItem,
  facts: JudgeFacts,
  owner: string,
  checkout: string,
  options: ReaderOptions
): Promise<DecisionContext> {
  const session = randomUUID();
  const directory = join(options.directory, "decision-support", session);
  await mkdir(directory, { recursive: true, mode: 0o700 });
  const caseCut = decisionEvidenceCut(work);
  const cut = options.asOf ?? caseCut;
  const dispatchItem = work.kind === "approvals" || work.kind === "questions" ? work : undefined;
  const repository = !dispatchItem && "repository" in work ? work.repository : undefined;
  const architecture = repository ? field(facts, "architecture") : undefined;
  if (architecture !== undefined) {
    await writeFile(join(directory, "architecture.json"), JSON.stringify(architecture), {
      mode: 0o600,
    });
  }
  const request =
    work.kind === "questions"
      ? await questionLookup(work, caseCut, options.readDispatch)
      : work.issue
        ? { question: facts.subject, issue: work.issue }
        : {
            question: facts.subject,
            project: work.project,
            item: work.item,
            repository,
          };
  const required = new Set<string>();
  if (work.issue) required.add(`/api/v2/issues/${work.issue}`);
  if (dispatchItem) {
    required.add(askPath(dispatchItem.id));
    for (const document of dispatchItem.documents)
      required.add(`/api/v2/artifacts/${document.artifact_id}`);
  }
  if ("artifact" in request && request.artifact)
    required.add(`/api/v2/artifacts/${request.artifact}`);
  for (const { link } of facts.evidence) {
    const comment = /\/comment\/([0-9a-f-]{36})$/.exec(link)?.[1];
    if (comment) required.add(`/api/v2/comments/${comment}`);
  }
  const qualification = options.qualification;
  if (qualification) {
    await writeFile(join(directory, "qualification.json"), JSON.stringify(qualification), {
      mode: 0o600,
    });
  }
  const instructionPath = options.jobSession ? join(options.directory, "instructions.json") : "";
  const instructions: unknown = instructionPath
    ? await Bun.file(instructionPath).json()
    : undefined;
  const linkedPrinciples = linkedPrincipleCatalog(instructions);
  const reader = judgeModel({
    ...options,
    directory,
    session,
    reader: {
      instructions: readerInstructions,
      env: {
        OWNER_PROXY_READER_CUT: cut,
        OWNER_PROXY_READER_CHECKOUT: checkout,
        OWNER_PROXY_READER_REVISION:
          "repository" in work && typeof work.revision === "string"
            ? work.revision
            : (options.mainRevision ?? ""),
        OWNER_PROXY_READER_REPOSITORY: architecture === undefined ? undefined : repository,
        OWNER_PROXY_READER_ARCHITECTURE_REPO: options.architectureRepository,
        OWNER_PROXY_READER_ARCHITECTURE_CUT: options.architectureCutoff,
        OWNER_PROXY_READER_OWNER: owner,
        OWNER_PROXY_READER_ASK: dispatchItem?.id ?? "",
        OWNER_PROXY_READER_JOB_SESSION: options.jobSession ?? "",
        OWNER_PROXY_READER_REQUIRED: JSON.stringify([...required]),
        OWNER_PROXY_READER_INSTRUCTIONS: instructionPath,
      },
    },
  });
  const reply = await reader
    .prompt(
      JSON.stringify({
        ...request,
        ...(Array.isArray(architecture) && {
          repository,
          architecture_paths: architecture.map((document) => stringField(document, "path")),
        }),
        ...(linkedPrinciples.length ? { linked_principles: linkedPrinciples } : {}),
      })
    )
    .finally(async () => {
      await reader.close();
      if (options.jobSession) {
        const failure = Bun.file(join(options.directory, DECISION_READ_FAILURE_FILE));
        if (await failure.exists()) {
          const receipt: unknown = await failure.json();
          const reason = stringField(receipt, "reason");
          if (field(receipt, "unreadable") === true) throw new UnreadableDispatchFact(reason);
          throw new RequiredReadFailed(reason);
        }
      }
    });
  if (
    linkedPrinciples.length &&
    !(await Bun.file(join(directory, LINKED_PRINCIPLE_READS_FILE)).exists())
  )
    throw new Error("The decision reader omitted the required linked principles read");
  const eligibleLinkedEvidence = linkedPrincipleEvidence(instructions);
  const records = evidenceList(reply).filter(
    (record) =>
      eligibleLinkedEvidence(record) &&
      (!qualification || qualifiedDecisionEvidence(record, qualification, cut))
  );
  const skills = (await readFile(join(directory, "skills.jsonl"), "utf8"))
    .trimEnd()
    .split("\n")
    .map((line) => JSON.parse(line) as { skill: string; path: string });
  if (
    !["dispatch-decision-support", "using-dispatch"].every((name) =>
      skills.some(({ skill, path }) => skill === name && path === "SKILL.md")
    )
  ) {
    throw new Error("The decision reader omitted a required installed skill");
  }
  return { session, as_of: cut, records };
}
