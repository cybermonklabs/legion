import { dirname, join, resolve } from "node:path";
import { captureCommand } from "./commands.ts";
import type { Principles, ProxyConfig } from "./config.ts";
import { dispatchGet, type DispatchItem, type JudgeFacts } from "./judge-packet.ts";
import { field, stringField } from "./json.ts";

interface DecisionEvidence {
  kind: "answer" | "principle";
  link: string;
  date: string;
  quotes: string[];
  context: string;
  same_question: false;
}

export interface JudgeContext {
  skill: string;
  records: DecisionEvidence[];
  limits: string[];
}

export interface JudgeInstructions {
  skill?: string;
  mandatory_holds?: string;
  instructions?: string;
  principles?: { source: string; text: string };
  always_ask?: string[];
}

async function exactDecisions(work: DispatchItem, subject: string, owner: string): Promise<DecisionEvidence[]> {
  const query = subject.match(/[a-z][\w-]{3,}/gi)?.slice(0, 6).join(" ");
  if (!query) return [];
  const params = new URLSearchParams({ q: query, project: work.project, kind: "ask", limit: "20" });
  const answer = await dispatchGet(`/api/v1/search?${params}`, work.evidence_at);
  const results = field(answer, "results");
  if (!Array.isArray(results)) throw new Error("Dispatch search returned no result list");
  const exact: DecisionEvidence[] = [];
  for (const hit of results) {
    const id = stringField(hit, "id");
    if (id === work.id || !/^[0-9a-f-]{36}$/.test(id)) continue;
    const preview = field(field(hit, "ask"), "answer");
    if (stringField(preview, "user").toLowerCase() !== owner.toLowerCase()) continue;
    const envelope = await dispatchGet(`/api/v1/asks/${id}`, work.evidence_at);
    const ask = field(envelope, "ask");
    const decision = field(ask, "answer");
    const issue = stringField(ask, "issue_key");
    const date = stringField(decision, "at");
    if (!issue || !date || stringField(decision, "user").toLowerCase() !== owner.toLowerCase()) continue;
    const selected = field(decision, "selected");
    const quotes = Array.isArray(selected) ? selected.filter((option): option is string => typeof option === "string") : [];
    const words = stringField(decision, "text");
    if (words) quotes.push(words);
    if (quotes.length === 0) continue;
    exact.push({
      kind: "answer", link: `dispatch://${issue}/ask/${id}`, date, quotes,
      context: stringField(ask, "question"), same_question: false,
    });
    if (exact.length === 8) break;
  }
  return exact;
}

async function git(worktree: string, ...args: string[]): Promise<string | undefined> {
  const result = await captureCommand(["git", "-C", worktree, ...args], { timeoutMs: 10_000 });
  return result.code === 0 ? result.stdout.trimEnd() : undefined;
}

async function architecture(repo: string, checkout: string, cut?: string): Promise<DecisionEvidence[]> {
  const remote = await git(checkout, "remote", "get-url", "origin");
  if (!repo || !remote || !remote.replace(/\.git$/, "").endsWith(`/${repo}`)) return [];
  const head = cut ? await git(checkout, "rev-list", "-1", `--before=${cut}`, "HEAD") : "HEAD";
  if (!head) return [];
  const revision = await git(checkout, "show", "-s", "--format=%H %cI", head);
  if (!revision) return [];
  const [sha, date] = revision.split(" ");
  if (!sha || !date) return [];
  const path = "ARCHITECTURE.md";
  const markdown = await git(checkout, "show", `${sha}:${path}`);
  if (!markdown) return [];
  const records: DecisionEvidence[] = [];
  let inPrinciples = false;
  for (const [line, text] of markdown.split("\n").entries()) {
    if (text.startsWith("## ")) inPrinciples = text === "## Design principles";
    if (inPrinciples && text.startsWith("- ")) {
      records.push({
        kind: "principle", link: `${path}#L${line + 1}`, date, quotes: [text.slice(2)],
        context: `Repository ${repo} at ${sha}`, same_question: false,
      });
    }
  }
  return records;
}

export async function decisionContext(work: DispatchItem, facts: JudgeFacts, owner: string, checkout: string): Promise<JudgeContext> {
  const skill = await Bun.file(join(import.meta.dir, "../../../dispatch-decision-support/SKILL.md")).text();
  const limits: string[] = [];
  const records: DecisionEvidence[] = [];
  try {
    const issue = facts.evidence.find((item) => item.link === `dispatch://${work.issue}`);
    const repo = issue ? stringField(JSON.parse(issue.text), "resolved_repo") : "";
    records.push(...await architecture(repo, checkout, work.evidence_at));
  } catch (error) {
    limits.push(`Architecture could not be read: ${String(error)}`);
  }
  try {
    records.push(...await exactDecisions(work, facts.subject, owner));
  } catch (error) {
    limits.push(`Decision search could not be read: ${String(error)}`);
  }
  records.sort((left, right) => Date.parse(right.date) - Date.parse(left.date));
  return { skill, records, limits };
}

async function principleText(value: Principles, path: string, cut?: string) {
  if (value.text !== undefined) return { source: `${path}#principles.text`, text: value.text };
  if (value.path !== undefined) {
    const source = resolve(dirname(path), value.path);
    return { source, text: await Bun.file(source).text() };
  }
  const args = ["dispatch", "doc-read", "--ref", value.document];
  if (cut) args.push("--as-of", cut);
  const result = await captureCommand(args, { timeoutMs: 45_000 });
  if (result.code !== 0) throw new Error(`Could not read ${value.document}`);
  return { source: value.document, text: result.stdout };
}

export async function judgeInstructions(config: ProxyConfig, project: string, cut?: string): Promise<JudgeInstructions> {
  const local = config.projects[project];
  const override = local?.principles ?? config.principles;
  return {
    skill: await Bun.file(join(import.meta.dir, "../../SKILL.md")).text(),
    mandatory_holds: await Bun.file(join(import.meta.dir, "../../references/never-decide.md")).text(),
    instructions: local?.instructions ?? config.instructions,
    principles: override ? await principleText(override, config.path, cut) : undefined,
    always_ask: config.always_ask,
  };
}
