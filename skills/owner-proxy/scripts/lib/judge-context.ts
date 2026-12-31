import { randomUUID } from "node:crypto";
import { mkdir, readFile, writeFile } from "node:fs/promises";
import { join } from "node:path";
import type { ArchitectureAtRevision } from "../kinds/github/architecture.ts";
import { decisionReadAnswer } from "./decision-read-answer.ts";
import { dispatchGet, readAsk, UnreadableDispatchFact } from "./dispatch-ask.ts";
import { field, stringField } from "./json.ts";
import type { JudgedItem } from "./judge-files.ts";
import { judgeModel } from "./judge-model.ts";
import { type DispatchItem, decisionEvidenceCut, type JudgeFacts } from "./judge-packet.ts";
import {
  DECISION_READ_FAILURE_FILE,
  type DecisionEvidence,
  evidenceList,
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
}

export interface DecisionContext {
  session: string;
  as_of: string;
  records: DecisionEvidence[];
}

const readerInstructions = `Use decision_read_skill to read skill://dispatch-decision-support, skill://using-dispatch and their references. Follow the fresh-reader procedure. Get the owner, caller and cutoff from decision_identity. Read Dispatch through decision_dispatch_read and dated principles through decision_architecture. Follow artifact:// continuations with read. Use repository and project scope when there is no issue. An owner decision comes from the owner's direct answer or comment. Omit delegated acts, including acts whose owner login matches. A comment qualifies when it states or changes a decision. Omit open thoughts and requests for facts. Note when a later decision explicitly replaces an earlier decision. Return only the validated JSON list.`;

async function questionLookup(work: DispatchItem, cut: string, get = dispatchGet) {
  if (work.issue) {
    const path = `/api/v1/issues/${work.issue}`;
    const issue = decisionReadAnswer(path, await get(path, cut));
    const question = stringField(issue, "title").trim();
    return { question, issue: work.issue };
  }
  const { document } = await readAsk(work, get, cut, work.arrived);
  const artifact = stringField(document, "id");
  const question = stringField(document, "name").trim();
  if (!question)
    throw new UnreadableDispatchFact(
      `Dispatch returned no readable name at /api/v1/artifacts/${artifact}`
    );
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
  const dispatch = work.kind === "questions" || work.kind === "approvals";
  const repository = "repository" in work ? work.repository : undefined;
  const documents = repository
    ? (field(facts, "architecture") as ArchitectureAtRevision[] | undefined)
    : undefined;
  if (repository) {
    await writeFile(join(directory, "architecture.json"), JSON.stringify(documents ?? []), {
      mode: 0o600,
    });
  }
  const caseCut = decisionEvidenceCut(work);
  const cut = options.asOf ?? caseCut;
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
  if (work.issue) required.add(`/api/v1/issues/${work.issue}`);
  if (dispatch) {
    required.add(`/api/v1/asks/${work.id}`);
    for (const document of work.documents)
      required.add(`/api/v1/artifacts/${document.artifact_id}`);
  }
  const linked = field(facts, "linkedDecisions");
  if (Array.isArray(linked)) {
    for (const decision of linked) {
      const id = stringField(decision, "id");
      const issue = stringField(decision, "issue");
      if (id) required.add(`/api/v1/asks/${id}`);
      if (issue) required.add(`/api/v1/issues/${issue}`);
    }
  }
  if ("artifact" in request && request.artifact)
    required.add(`/api/v1/artifacts/${request.artifact}`);
  for (const { link } of facts.evidence) {
    const comment = /\/comment\/([0-9a-f-]{36})$/.exec(link)?.[1];
    if (comment) required.add(`/api/v1/comments/${comment}`);
  }
  const reader = judgeModel({
    ...options,
    directory,
    session,
    reader: {
      instructions: readerInstructions,
      env: {
        OWNER_PROXY_READER_CUT: cut,
        OWNER_PROXY_READER_CHECKOUT: checkout,
        OWNER_PROXY_READER_OWNER: owner,
        OWNER_PROXY_READER_ASK: dispatch ? work.id : "",
        OWNER_PROXY_READER_REPOSITORY: repository ?? "",
        OWNER_PROXY_READER_LINKED_DECISIONS: JSON.stringify(linked ?? []),
        OWNER_PROXY_READER_JOB_SESSION: options.jobSession ?? "",
        OWNER_PROXY_READER_REQUIRED: JSON.stringify([...required]),
      },
    },
  });
  const reply = await reader
    .prompt(
      JSON.stringify({
        ...request,
        ...(repository && { repository, architecture_paths: documents?.map(({ path }) => path) }),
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
  const records = evidenceList(reply);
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
