import { randomUUID } from "node:crypto";
import { mkdir, readFile, writeFile } from "node:fs/promises";
import { join } from "node:path";
import type { ArchitectureAtRevision } from "../kinds/github/architecture.ts";
import { captureCommand } from "./commands.ts";
import { utcTime } from "./entry.ts";
import { field, stringField } from "./json.ts";
import type { JudgedItem } from "./judge-files.ts";
import { judgeModel } from "./judge-model.ts";
import { dispatchGet, type JudgeFacts } from "./judge-packet.ts";
import { type DecisionEvidence, evidenceList } from "./judge-reader-tools.ts";

interface ReaderOptions {
  directory: string;
  model: string;
  timeoutMs: number;
}

const readerInstructions = `Start with decision_read_skill for skill://dispatch-decision-support and skill://using-dispatch. Use that tool for their references too. Follow the installed Decision Support fresh-reader procedure. Use decision_identity to identify the owner and caller and obtain the fixed evidence cutoff. Use decision_dispatch_read for Dispatch reads and search, and decision_architecture for dated repository principles. Follow artifact:// continuations with read. Where the question has a repository and project but no Dispatch issue, use those for scope. Validate the list as the skill directs for a reader without command execution. Return only the JSON list.`;

async function exactDecisions(
  work: JudgedItem,
  subject: string,
  owner: string
): Promise<DecisionEvidence[]> {
  const query = subject
    .match(/[a-z][\w-]{3,}/gi)
    ?.slice(0, 6)
    .join(" ");
  if (!query || work.project.startsWith("github:")) return [];
  const params = new URLSearchParams({ q: query, project: work.project, kind: "ask", limit: "20" });
  const answer = await dispatchGet(`/api/v1/search?${params}`, work.evidence_at);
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

async function git(worktree: string, ...args: string[]): Promise<string | undefined> {
  const result = await captureCommand(["git", "-C", worktree, ...args], { timeoutMs: 10_000 });
  return result.code === 0 ? result.stdout.trimEnd() : undefined;
}

async function architecture(
  repo: string,
  checkout: string,
  cut?: string
): Promise<DecisionEvidence[]> {
  const remote = await git(checkout, "remote", "get-url", "origin");
  if (!repo || !remote?.replace(/\.git$/, "").endsWith(`/${repo}`)) return [];
  const head = cut ? await git(checkout, "rev-list", "-1", `--before=${cut}`, "HEAD") : "HEAD";
  if (!head) return [];
  const revision = await git(checkout, "show", "-s", "--format=%H %cI", head);
  if (!revision) return [];
  const [sha, date] = revision.split(" ");
  if (!sha || !date) return [];
  const path = "ARCHITECTURE.md";
  const markdown = await git(checkout, "show", `${sha}:${path}`);
  if (!markdown) return [];
  return architectureLines({
    repository: repo,
    path,
    revision: sha,
    date,
    text: markdown,
    link: path,
  });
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
  const cut = new Date(
    Math.min(Date.parse(evidenceAt) - 1, Date.parse(work.evidence_at ?? evidenceAt))
  ).toISOString();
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
        OWNER_PROXY_READER_LINKED_DECISIONS: JSON.stringify(field(facts, "linkedDecisions") ?? []),
      },
    },
  });
  const limits: string[] = [];
  let records: DecisionEvidence[];
  try {
    const scope = {
      ...(work.issue ? { issue: work.issue } : { project: work.project, item: work.item }),
      ...("repository" in work && {
        repository: work.repository,
        architecture_paths: documents?.map(({ path }) => path),
      }),
    };
    records = evidenceList(
      await reader.prompt(JSON.stringify({ question: facts.subject, ...scope }))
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
    const issue = facts.evidence.find((item) => item.link === `dispatch://${work.issue}`);
    const repo =
      "repository" in work
        ? work.repository
        : issue
          ? stringField(JSON.parse(issue.text), "resolved_repo")
          : "";
    records.push(
      ...(documents?.length
        ? documents.flatMap(architectureLines)
        : await architecture(repo, checkout, cut))
    );
  } catch (error) {
    limits.push(`Architecture could not be read: ${String(error)}`);
  }
  try {
    records.push(...(await exactDecisions(historical, facts.subject, owner)));
  } catch (error) {
    limits.push(`Decision search could not be read: ${String(error)}`);
  }
  records.sort((left, right) => Date.parse(right.date) - Date.parse(left.date));
  return { session, records, limits };
}
