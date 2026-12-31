import { randomUUID } from "node:crypto";
import { mkdir, readFile } from "node:fs/promises";
import { join } from "node:path";
import { captureCommand } from "./commands.ts";
import { dispatchGet, matchingAsk, readAsk, UnreadableDispatchFact } from "./dispatch-ask.ts";
import { field, stringField } from "./json.ts";
import type { JudgedItem } from "./judge-files.ts";
import { judgeModel } from "./judge-model.ts";
import { type DispatchItem, decisionEvidenceCut, type JudgeFacts } from "./judge-packet.ts";
import {
  DECISION_READ_FAILURE_FILE,
  type DecisionEvidence,
  evidenceList,
} from "./judge-reader-tools.ts";

export { DECISION_READ_FAILURE_FILE } from "./judge-reader-tools.ts";

interface ReaderOptions {
  directory: string;
  model: string;
  timeoutMs: number;
  readDispatch?: typeof dispatchGet;
  jobSession?: string;
  readArchitecture?: <T>(repository: string, read: () => Promise<T>) => Promise<T>;
}

export interface DecisionContext {
  session: string;
  records: DecisionEvidence[];
  limits: string[];
  missing_architecture?: string;
}

const readerInstructions = `Use decision_read_skill to read skill://dispatch-decision-support, skill://using-dispatch and their references. Follow the fresh-reader procedure. Get the owner, caller and cutoff from decision_identity. Read Dispatch through decision_dispatch_read and dated principles through decision_architecture. Follow artifact:// continuations with read. Use repository and project scope when there is no issue. Return only the validated JSON list.`;

async function exactDecisions(
  work: JudgedItem,
  topic: string,
  owner: string,
  get = dispatchGet
): Promise<DecisionEvidence[]> {
  const query =
    topic
      .match(/[a-z][\w-]{3,}/gi)
      ?.slice(0, 6)
      .join(" ") ?? topic;
  if (!query) return [];
  const params = new URLSearchParams({ q: query, project: work.project, kind: "ask", limit: "20" });
  const path = `/api/v1/search?${params}`;
  const answer = await get(path, work.evidence_at);
  const results = field(answer, "results");
  if (!Array.isArray(results))
    throw new UnreadableDispatchFact(`Dispatch returned no result list at ${path}`);
  const exact: DecisionEvidence[] = [];
  for (const hit of results) {
    const id = stringField(hit, "id");
    if (("id" in work && id === work.id) || !/^[0-9a-f-]{36}$/.test(id)) continue;
    const preview = field(field(hit, "ask"), "answer");
    if (stringField(preview, "user").toLowerCase() !== owner.toLowerCase()) continue;
    const askPath = `/api/v1/asks/${id}`;
    const ask = matchingAsk(await get(askPath, work.evidence_at), id, askPath);
    const decision = field(ask, "answer");
    const issue = stringField(ask, "issue_key");
    const date = stringField(decision, "at");
    const question = stringField(ask, "question");
    if (
      !Number.isFinite(Date.parse(date)) ||
      !question.trim() ||
      stringField(decision, "user").toLowerCase() !== owner.toLowerCase()
    )
      throw new UnreadableDispatchFact(`Dispatch returned no readable owner answer at ${askPath}`);
    const selected = field(decision, "selected");
    const quotes = Array.isArray(selected)
      ? selected.filter((option): option is string => typeof option === "string" && !!option.trim())
      : [];
    const words = stringField(decision, "text");
    if (words.trim()) quotes.push(words);
    if (quotes.length === 0)
      throw new UnreadableDispatchFact(`Dispatch returned no readable owner answer at ${askPath}`);
    const scope = field(hit, "owner");
    const project = stringField(scope, "project");
    const artifact = stringField(scope, "artifact_id");
    const parent = issue
      ? `dispatch://${issue}`
      : field(ask, "issue_key") === null &&
          field(scope, "kind") === "document" &&
          artifact &&
          field(ask, "artifact_id") === artifact &&
          project
        ? `dispatch://${project}/artifact/${artifact}`
        : undefined;
    if (!parent)
      throw new UnreadableDispatchFact(`Dispatch returned no matching ask owner at ${askPath}`);
    exact.push({
      kind: "answer",
      link: `${parent}/ask/${id}`,
      date,
      quotes,
      context: question,
      same_question: false,
    });
    if (exact.length === 8) break;
  }
  return exact;
}

async function git(worktree: string, ...args: string[]): Promise<string> {
  const result = await captureCommand(["git", "-C", worktree, ...args], { timeoutMs: 10_000 });
  if (result.code !== 0) throw new Error(`Git could not read ${args.join(" ")} in ${worktree}`);
  return result.stdout;
}

async function architecture(repo: string, checkout: string, cut: string) {
  const remote = (await git(checkout, "remote", "get-url", "origin")).trim();
  if (!remote.replace(/\.git$/, "").endsWith(`/${repo}`))
    throw new Error(`The checkout does not identify repository ${repo}`);
  const head = (await git(checkout, "rev-list", "-1", `--before=${cut}`, "HEAD")).trim();
  if (!head) throw new Error(`No readable architecture revision for ${repo}`);
  const [sha, date] = (await git(checkout, "show", "-s", "--format=%H %cI", head))
    .trim()
    .split(" ");
  if (!sha || !date) throw new Error(`No provenance for architecture in ${repo}`);
  const paths = (await git(checkout, "ls-tree", "-r", "-z", "--name-only", sha))
    .split("\0")
    .filter((path) => path === "ARCHITECTURE.md" || path.endsWith("/ARCHITECTURE.md"));
  const records: DecisionEvidence[] = [];
  for (const path of paths) {
    const markdown = await git(checkout, "show", `${sha}:${path}`);
    let inPrinciples = false;
    for (const [line, text] of markdown.split("\n").entries()) {
      if (text.startsWith("## ")) inPrinciples = text === "## Design principles";
      if (inPrinciples && text.startsWith("- ")) {
        records.push({
          kind: "principle",
          link: `${path}#L${line + 1}`,
          date,
          quotes: [text.slice(2)],
          context: `Repository ${repo} at ${sha}`,
          same_question: false,
        });
      }
    }
  }
  return { records, missing: paths.length === 0 };
}

async function questionLookup(work: DispatchItem, cut: string, get = dispatchGet) {
  if (work.issue) {
    const path = `/api/v1/issues/${work.issue}`;
    const issue = await get(path, cut);
    const key = field(issue, "key");
    if (key !== undefined && key !== work.issue)
      throw new UnreadableDispatchFact(`Dispatch returned a different issue at ${path}`);
    const question = stringField(issue, "title").trim();
    if (!question)
      throw new UnreadableDispatchFact(`Dispatch returned no readable title at ${path}`);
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
  const cut = decisionEvidenceCut(work);
  const request =
    work.kind === "questions"
      ? await questionLookup(work, cut, options.readDispatch)
      : work.issue
        ? { question: facts.subject, issue: work.issue }
        : {
            question: facts.subject,
            project: work.project,
            item: work.item,
            repository: "repository" in work ? work.repository : undefined,
          };
  const required = new Set<string>();
  if (work.issue) required.add(`/api/v1/issues/${work.issue}`);
  if ("id" in work) {
    required.add(`/api/v1/asks/${work.id}`);
    for (const document of work.documents)
      required.add(`/api/v1/artifacts/${document.artifact_id}`);
  }
  if ("artifact" in request && request.artifact)
    required.add(`/api/v1/artifacts/${request.artifact}`);
  for (const { link } of facts.evidence) {
    const comment = /\/comment\/([0-9a-f-]{36})$/.exec(link)?.[1];
    if (comment) required.add(`/api/v1/comments/${comment}`);
  }
  const issueFacts = facts.evidence.find(
    ({ link, text }) => link === `dispatch://${work.issue}` && text.trimStart().startsWith("{")
  );
  const repository =
    "repository" in work
      ? work.repository
      : issueFacts
        ? stringField(JSON.parse(issueFacts.text), "resolved_repo")
        : "";
  const guidance = repository
    ? await (options.readArchitecture
        ? options.readArchitecture(repository, () => architecture(repository, checkout, cut))
        : architecture(repository, checkout, cut))
    : undefined;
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
        OWNER_PROXY_READER_JOB_SESSION: options.jobSession ?? "",
        OWNER_PROXY_READER_REQUIRED: JSON.stringify([...required]),
      },
    },
  });
  const reply = await reader.prompt(JSON.stringify(request)).finally(async () => {
    await reader.close();
    if (options.jobSession) {
      const failure = Bun.file(join(options.directory, DECISION_READ_FAILURE_FILE));
      if (await failure.exists()) throw new Error(stringField(await failure.json(), "reason"));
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
  if (records.length === 0) {
    const historical = { ...work, evidence_at: cut };
    records.push(
      ...(await exactDecisions(historical, request.question, owner, options.readDispatch))
    );
  }
  if (guidance) records.push(...guidance.records);
  records.sort((left, right) => Date.parse(right.date) - Date.parse(left.date));
  return {
    session,
    records,
    limits: [],
    ...(guidance?.missing ? { missing_architecture: repository } : {}),
  };
}
