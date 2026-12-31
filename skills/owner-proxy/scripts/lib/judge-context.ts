import { randomUUID } from "node:crypto";
import { mkdir, readFile, writeFile } from "node:fs/promises";
import { join } from "node:path";
import type { ArchitectureAtRevision } from "../kinds/github/architecture.ts";
import { withoutAskSearchSnippets, withoutCurrentAsk } from "./decision-read-evidence.ts";
import { dispatchGet, readAsk } from "./dispatch-ask.ts";
import { utcTime } from "./entry.ts";
import { field, stringField } from "./json.ts";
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

async function exactDecisions(
  work: JudgedItem,
  topic: string,
  owner: string
): Promise<DecisionEvidence[]> {
  if (work.project.startsWith("github:")) return [];
  const query =
    topic
      .match(/[a-z][\w-]{3,}/gi)
      ?.slice(0, 6)
      .join(" ") ?? topic;
  if (!query) return [];
  const params = new URLSearchParams({ q: query, project: work.project, kind: "ask", limit: "20" });
  const found = await dispatchGet(`/api/v1/search?${params}`, work.evidence_at);
  const answer =
    "id" in work
      ? withoutCurrentAsk(
          await withoutAskSearchSnippets(found, work.id, (id) =>
            dispatchGet(`/api/v1/comments/${id}`, work.evidence_at)
          ),
          work.id
        )
      : found;
  const results = field(answer, "results");
  if (!Array.isArray(results)) throw new Error("Dispatch search returned no result list");
  const exact: DecisionEvidence[] = [];
  for (const hit of results) {
    const id = stringField(hit, "id");
    if (("id" in work && id === work.id) || !/^[0-9a-f-]{36}$/.test(id)) continue;
    const preview = field(field(hit, "ask"), "answer");
    if (stringField(preview, "user").toLowerCase() !== owner.toLowerCase()) continue;
    const envelope = await dispatchGet(`/api/v1/asks/${id}`, work.evidence_at);
    const ask = field(envelope, "ask");
    const decision = field(ask, "answer");
    const issue = stringField(ask, "issue_key");
    const date = stringField(decision, "at");
    if (!issue || !date || stringField(decision, "user").toLowerCase() !== owner.toLowerCase())
      continue;
    const selected = field(decision, "selected");
    const quotes = Array.isArray(selected)
      ? selected.filter((option): option is string => typeof option === "string")
      : [];
    const words = stringField(decision, "text");
    if (words) quotes.push(words);
    if (quotes.length === 0) continue;
    exact.push({
      kind: "answer",
      link: `dispatch://${issue}/ask/${id}`,
      date,
      quotes,
      context:
        "repository" in work ? `Dispatch answer from ${issue}` : stringField(ask, "question"),
      same_question: false,
    });
    if (exact.length === 8) break;
  }
  return exact;
}

function architecture(snapshot: RepositoryPrinciples): DecisionEvidence[] {
  return snapshot.files.flatMap(({ path, ...file }) =>
    architectureLines({ ...file, repository: snapshot.repository, path, link: path })
  );
}

function architectureLines(document: ArchitectureAtRevision): DecisionEvidence[] {
  const records: DecisionEvidence[] = [];
  let inPrinciples = false;
  for (const [line, text] of document.text.split("\n").entries()) {
    if (text.startsWith("## ")) inPrinciples = text === "## Design principles";
    if (inPrinciples && text.startsWith("- ")) {
      records.push({
        kind: "principle",
        link: `${document.link}#L${line + 1}`,
        date: document.date,
        quotes: [text.slice(2)],
        context: `Repository ${document.repository} at ${document.revision}`,
        same_question: false,
      });
    }
  }
  return records;
}

async function questionLookup(work: DispatchItem, cut: string) {
  if (work.issue) {
    const issue = await dispatchGet(`/api/v1/issues/${work.issue}`, cut).catch(() => null);
    return { question: stringField(issue, "title").trim() || work.issue, issue: work.issue };
  }
  const document = (await readAsk(work, dispatchGet, cut).catch(() => null))?.document;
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
  const documents = field(facts, "architecture") as ArchitectureAtRevision[] | undefined;
  if (documents?.length) {
    await writeFile(join(directory, "architecture.json"), JSON.stringify(documents), {
      mode: 0o600,
    });
  }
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
        OWNER_PROXY_READER_LINKED_DECISIONS: JSON.stringify(field(facts, "linkedDecisions") ?? []),
      },
    },
  });
  const limits: string[] = [];
  let records: DecisionEvidence[];
  try {
    records = evidenceList(
      await reader.prompt(
        JSON.stringify({
          ...request,
          ...("repository" in work && {
            repository: work.repository,
            architecture_paths: documents?.map(({ path }) => path),
          }),
        })
      )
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
  } finally {
    await reader.close();
  }
  if (records.length > 0) return { session, records, limits };

  const historical = { ...work, evidence_at: cut };
  try {
    if (documents?.length) {
      records.push(...documents.flatMap(architectureLines));
    } else if (stored) {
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
