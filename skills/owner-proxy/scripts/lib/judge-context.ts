import { randomUUID } from "node:crypto";
import { mkdir, readFile } from "node:fs/promises";
import { join } from "node:path";
import { exactDecisions } from "./decision-read-evidence.ts";
import { dispatchGet, readAsk } from "./dispatch-ask.ts";
import { utcTime } from "./entry.ts";
import { stringField } from "./json.ts";
import { type RepositoryPrinciples, readRepositoryPrinciples } from "./judge-architecture.ts";
import type { JudgedItem } from "./judge-files.ts";
import { judgeModel } from "./judge-model.ts";
import { type DispatchItem, decisionEvidenceCut, type JudgeFacts } from "./judge-packet.ts";
import { type DecisionEvidence, evidenceList } from "./judge-reader-tools.ts";

interface ReaderOptions {
  directory: string;
  model: string;
  timeoutMs: number;
}

const readerInstructions = `Use decision_read_skill to read skill://dispatch-decision-support, skill://using-dispatch and their references. Follow the fresh-reader procedure. Get the owner, caller and cutoff from decision_identity. Read Dispatch through decision_dispatch_read and repository principles through decision_architecture. Follow artifact:// continuations with read. Use repository and project scope when there is no issue. Return only the validated JSON list.`;

function architecture(snapshot: RepositoryPrinciples): DecisionEvidence[] {
  const records: DecisionEvidence[] = [];
  for (const file of snapshot.files) {
    let inPrinciples = false;
    for (const [line, text] of file.text.split("\n").entries()) {
      if (text.startsWith("## ")) inPrinciples = text === "## Design principles";
      if (inPrinciples && text.startsWith("- ")) {
        records.push({
          kind: "principle",
          link: `${file.path}#L${line + 1}`,
          date: file.date,
          quotes: [text.slice(2)],
          context: `Repository ${snapshot.repository} at ${file.revision}`,
          same_question: false,
        });
      }
    }
  }
  return records;
}

async function questionLookup(work: DispatchItem, cut: string) {
  if (work.issue) {
    const issue = await dispatchGet(`/api/v1/issues/${work.issue}`, cut).catch(() => null);
    return { question: stringField(issue, "title").trim() || work.issue, issue: work.issue };
  }
  const document = (await readAsk(work, dispatchGet, cut, work.arrived).catch(() => null))
    ?.document;
  return {
    question: stringField(document, "name").trim() || work.project,
    project: work.project,
    artifact: stringField(document, "id") || undefined,
  };
}

export async function decisionContext(
  work: JudgedItem,
  facts: JudgeFacts,
  owner: string,
  checkout: string,
  options: ReaderOptions
) {
  const session = randomUUID();
  const directory = join(options.directory, "decision-support", session);
  await mkdir(directory, { recursive: true, mode: 0o700 });
  const evidenceAt =
    work.arrived ?? utcTime("observed_at" in work ? work.observed_at : undefined, "observed_at");
  const cut = decisionEvidenceCut({ arrived: evidenceAt, evidence_at: work.evidence_at });
  const instructionsPath = join(options.directory, "instructions.json");
  const instructions = (await Bun.file(instructionsPath).exists()) ? instructionsPath : undefined;
  const stored: { repository_principles?: RepositoryPrinciples } | undefined = instructions
    ? await Bun.file(instructions).json()
    : undefined;
  const repository =
    stored?.repository_principles?.repository ??
    ("repository" in work ? work.repository : undefined);
  const request =
    work.kind === "questions"
      ? {
          ...(await questionLookup(work, cut)),
          ...(!work.issue && repository ? { repository } : {}),
        }
      : work.issue
        ? { question: facts.subject, issue: work.issue }
        : {
            question: facts.subject,
            project: work.project,
            item: work.item,
            repository,
          };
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
        OWNER_PROXY_READER_ASK: "id" in work ? work.id : "",
        OWNER_PROXY_READER_INSTRUCTIONS: instructions ?? "",
      },
    },
  });
  const limits: string[] = [];
  let records: DecisionEvidence[];
  try {
    records = evidenceList(await reader.prompt(JSON.stringify(request)));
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
  } finally {
    await reader.close();
  }
  if (records.length > 0) return { session, records, limits };

  const historical = { ...work, evidence_at: cut };
  try {
    if (stored) {
      if (stored.repository_principles) records.push(...architecture(stored.repository_principles));
    } else {
      const issue = facts.evidence.find((item) => item.link === `dispatch://${work.issue}`);
      const repository =
        "repository" in work
          ? work.repository
          : issue
            ? stringField(JSON.parse(issue.text), "resolved_repo")
            : "";
      if (repository) {
        records.push(
          ...architecture(await readRepositoryPrinciples({ repository, checkout }, cut))
        );
      }
    }
  } catch (error) {
    limits.push(`Architecture could not be read: ${String(error)}`);
  }
  try {
    records.push(...(await exactDecisions(historical, request.question, owner)));
  } catch (error) {
    limits.push(`Decision search could not be read: ${String(error)}`);
  }
  records.sort((left, right) => Date.parse(right.date) - Date.parse(left.date));
  return { session, records, limits };
}
