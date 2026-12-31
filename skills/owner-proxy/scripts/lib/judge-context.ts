import { randomUUID } from "node:crypto";
import { mkdir, readFile, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { dispatchGet, readAsk } from "./dispatch-ask.ts";
import { utcTime } from "./entry.ts";
import { field, stringField } from "./json.ts";
import type { JudgedItem } from "./judge-files.ts";
import { judgeModel } from "./judge-model.ts";
import { type DispatchItem, decisionEvidenceCut, type JudgeFacts } from "./judge-packet.ts";
import { type DecisionEvidence, evidenceList } from "./judge-reader-tools.ts";
import {
  type DecisionQualification,
  filterDecisionRead,
  qualifiedDecisionEvidence,
} from "./learning-decision-evidence.ts";

interface ReaderOptions {
  directory: string;
  model: string;
  timeoutMs: number;
  qualification?: DecisionQualification;
  spec?: { source: string; text: string };
}

const readerInstructions = `Use decision_read_skill to read skill://dispatch-decision-support, skill://using-dispatch and their references. Follow the fresh-reader procedure. Get the owner, caller and cutoff from decision_identity. Read the owner's Dispatch decisions through decision_dispatch_read and the configured Spec snapshot through decision_spec. Follow artifact:// continuations with read. Use repository and project scope when there is no issue. Return only the validated JSON list.`;

async function exactDecisions(
  work: JudgedItem,
  topic: string,
  owner: string,
  cut: string,
  qualification?: DecisionQualification
): Promise<DecisionEvidence[]> {
  const query =
    topic
      .match(/[a-z][\w-]{3,}/gi)
      ?.slice(0, 6)
      .join(" ") ?? topic;
  if (!query) return [];
  const params = new URLSearchParams({ q: query, project: work.project, kind: "ask", limit: "20" });
  const answer = await dispatchGet(`/api/v1/search/results?${params}`, cut);
  const results = field(answer, "results");
  if (!Array.isArray(results)) throw new Error("Dispatch search returned no result list");
  const exact: DecisionEvidence[] = [];
  for (const hit of results) {
    const id = stringField(hit, "id");
    if (("id" in work && id === work.id) || !/^[0-9a-f-]{36}$/.test(id)) continue;
    const preview = field(field(hit, "ask"), "answer");
    if (stringField(preview, "user").toLowerCase() !== owner.toLowerCase()) continue;
    const envelope = filterDecisionRead(
      await dispatchGet(`/api/v1/asks/${id}`, cut),
      qualification,
      cut
    );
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
      context: stringField(ask, "question"),
      same_question: false,
    });
    if (exact.length === 8) break;
  }
  return exact;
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
  _checkout: string,
  options: ReaderOptions
) {
  const session = randomUUID();
  const directory = join(options.directory, "decision-support", session);
  await mkdir(directory, { recursive: true, mode: 0o700 });
  const arrived =
    work.arrived ?? utcTime("observed_at" in work ? work.observed_at : undefined, "observed_at");
  const cut = decisionEvidenceCut({ arrived, evidence_at: work.evidence_at });
  await writeFile(
    join(directory, "decision-inputs.json"),
    JSON.stringify({
      qualification: options.qualification,
      spec: options.spec,
    }),
    { mode: 0o600 }
  );
  const request =
    work.kind === "questions"
      ? await questionLookup(work, cut)
      : work.issue
        ? { question: facts.subject, issue: work.issue }
        : {
            question: facts.subject,
            project: work.project,
            item: work.item,
            repository: "repository" in work ? work.repository : undefined,
          };
  const reader = judgeModel({
    ...options,
    directory,
    session,
    reader: {
      instructions: readerInstructions,
      env: {
        OWNER_PROXY_READER_CUT: cut,
        OWNER_PROXY_READER_OWNER: owner,
        OWNER_PROXY_READER_ASK: "id" in work ? work.id : "",
      },
    },
  });
  const limits: string[] = options.qualification?.unreadable
    ? [`Decision attribution could not be read: ${options.qualification.unreadable}`]
    : [];
  let records: DecisionEvidence[];
  try {
    records = evidenceList(await reader.prompt(JSON.stringify(request))).filter((row) =>
      qualifiedDecisionEvidence(row, options.qualification, cut)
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

  try {
    records.push(
      ...(await exactDecisions(work, request.question, owner, cut, options.qualification))
    );
  } catch (error) {
    limits.push(`Decision search could not be read: ${String(error)}`);
  }
  records.sort((left, right) => Date.parse(right.date) - Date.parse(left.date));
  return { session, records, limits };
}
