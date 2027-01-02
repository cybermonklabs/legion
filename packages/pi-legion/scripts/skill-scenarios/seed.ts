import { existsSync, mkdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import path from "node:path";
import type { Actor, ArtifactBlock, Ask, AskOption } from "@legion/contracts";
import {
  answerAsk,
  createAsk,
  createComment,
  createHandoff,
  createIssue,
  createIssueArtifact,
  createMessage,
  createProject,
  getArtifact,
  getArtifactText,
  getArtifactVersion,
  getIssue,
  getIssueEvents,
  getIssueResults,
  getMessage,
  listComments,
  listIssueAsks,
  putIssueRoleHolders,
} from "@legion/dispatch-e2e/api";
import { until } from "@legion/test-fixtures/wait";
import { z } from "zod";
import { captureControllerP0, seedControllerP0 } from "./controller-p0-seed";
import { ENTRY_HEADER } from "./fetch-spec-sources";
import { captureForward, forwardIssues, resultsHold } from "./forward-seed";
import { captureScored, ownerWalkIssues } from "./owner-walk-seed";
import { parseInstant } from "./production-dispatch";
import { WORLD_PROJECT } from "./rig-world";
import { APPROVE, agentGet, agentPost, handoffsOf, IMPLEMENTER, PERSON } from "./seed-dispatch";
import { separatePodIssues, separatePodRecord } from "./separate-pod-seed";
import { CREATED, session, sessionId, toolResults } from "./transcript";

const Fixture = z.object({ issue: z.string(), message: z.string() });
const EVENT_PAGE = 200;

const SpecFixture = z.object({ issue: z.string(), spec_artifact: z.string() });
type SpecFixture = z.infer<typeof SpecFixture>;
export const SEED_ASKER = { kind: "session", id: "spec-source-agent" } as const;
const TesterFixture = z.object({
  issue: z.string(),
  implement: z
    .object({
      id: z.string(),
      version: z.number().int(),
      session: z.string(),
      report: z.string(),
    })
    .optional(),
});

const ENTRY = new RegExp(ENTRY_HEADER.source, "gm");
const SourceAsk = z.object({
  id: z.string(),
  kind: z.enum(["question", "approval"]),
  question: z.string(),
  options: z.array(z.object({ label: z.string(), description: z.string().optional() })),
  multiple: z.boolean(),
  state: z.enum(["open", "answered", "resolved"]),
  created_at: z.string(),
  answer: z
    .object({
      selected: z.array(z.string()),
      text: z.string().nullable(),
      user: z.string(),
      at: z.string(),
    })
    .nullable(),
});
const StandInAnswer = z.object({
  ask: z.string(),
  selected: z.array(z.string()),
  text: z.string(),
});

interface Step {
  at: bigint;
  write: () => Promise<void>;
}

function time(value: string, where: string): bigint {
  const at = parseInstant(value);
  if (at === undefined)
    throw new Error(`${where}: ${JSON.stringify(value)} is not an RFC 3339 time`);
  return at;
}

function byTime(a: bigint, b: bigint): number {
  return a < b ? -1 : a > b ? 1 : 0;
}

function sourceEntries(file: string): { kind: string; at: bigint; body: string }[] {
  const text = readFileSync(file, "utf8");
  const headers = [...text.matchAll(ENTRY)];
  const before = text.slice(0, headers[0]?.index ?? text.length);
  if (before.trim() !== "") throw new Error(`${file}: text comes before its first entry header`);
  return headers.map((header, index) => {
    const start = header.index + header[0].length + 1;
    const body = text.slice(start, headers[index + 1]?.index ?? text.length).trimEnd();
    if (body.trim() === "") throw new Error(`${file}: the entry ${header[0]} has no text`);
    return { kind: header[1] ?? "", at: time(header[2] ?? "", file), body };
  });
}

async function specBlockAsks(issue: string, spec: string): Promise<Ask[]> {
  const document = await agentGet<{ blocks: ArtifactBlock[] }>(
    `/api/v2/artifacts/${encodeURIComponent(spec)}?include=blocks`
  );
  const blocks = document.blocks.filter((block) => block.type === "ask");
  if (blocks.length === 0) return [];
  const ids = blocks.map((block) => block.id).join(", ");
  return await until(`Dispatch's ask for each ask block of ${issue}'s spec: ${ids}`, async () => {
    const asks = await listIssueAsks(issue, { as: "agent" });
    const opened = blocks.map((block) => asks.find((ask) => ask.block_id === block.id));
    return opened.every((ask) => ask !== undefined) ? (opened as Ask[]) : undefined;
  });
}

async function seedSpecIssue(file: string, source: string, spec?: string): Promise<void> {
  const title = readFileSync(path.join(source, "title.txt"), "utf8").trim();
  if (title === "") throw new Error(`${path.join(source, "title.txt")} holds no title`);
  const entries = sourceEntries(path.join(source, "messages.md"));
  const asksFile = path.join(source, "asks.json");
  const asks = z.array(SourceAsk).parse(JSON.parse(readFileSync(asksFile, "utf8")));
  const issue = await createIssue(
    { project: WORLD_PROJECT.key, force: true, title, ...(spec === undefined ? {} : { spec }) },
    { login: PERSON }
  );
  const person = { as: "user", login: PERSON } as const;
  const steps: Step[] = entries.map((entry) => ({
    at: entry.at,
    write: async () => {
      await createComment(issue.key, { body: entry.body }, person);
    },
  }));
  const seeded: string[] = [];
  const answers: Step[] = [];
  const answeredInSource = asks.filter(
    (ask) => ask.kind === "question" && ask.state === "answered" && ask.answer !== null
  );
  const inSpec = new Set<string>();
  const blockAsks =
    spec === undefined ? [] : await specBlockAsks(issue.key, issue.primary_artifact_id);
  for (const opened of blockAsks) {
    const source = answeredInSource.find((ask) => ask.question.trim() === opened.question.trim());
    const answer = source?.answer;
    if (source === undefined || answer == null)
      throw new Error(
        `${asksFile} holds no answer to ${JSON.stringify(opened.question)}, the question of the old spec's ask block ${opened.block_id} (ask ${opened.id} on ${issue.key}); spec-rewrite does not make one up`
      );
    inSpec.add(source.id);
    seeded.push(opened.id);
    answers.push({
      at: time(answer.at, asksFile),
      write: async () => {
        await answerAsk(
          opened.id,
          {
            selected: answer.selected,
            ...(answer.text === null ? {} : { text: answer.text }),
            expected_edited_at: opened.edited_at,
          },
          { login: PERSON }
        );
      },
    });
  }
  for (const ask of asks) {
    const answer = ask.answer;
    if (ask.kind !== "question" || ask.state !== "answered" || answer === null) continue;
    if (inSpec.has(ask.id)) continue;
    let opened: Ask | undefined;
    steps.push({
      at: time(ask.created_at, asksFile),
      write: async () => {
        opened = await createAsk(
          issue.key,
          { question: ask.question, options: ask.options, multiple: ask.multiple },
          { as: "agent", actor: SEED_ASKER }
        );
        seeded.push(opened.id);
      },
    });
    answers.push({
      at: time(answer.at, asksFile),
      write: async () => {
        if (opened === undefined)
          throw new Error(`the ask ${ask.id} was answered before it opened`);
        await answerAsk(
          opened.id,
          {
            selected: answer.selected,
            ...(answer.text === null ? {} : { text: answer.text }),
            expected_edited_at: opened.edited_at,
          },
          { login: PERSON }
        );
      },
    });
  }
  const ordered = [...steps, ...answers].sort((a, b) => byTime(a.at, b.at));
  for (const step of ordered) await step.write();
  const fixture: SpecFixture = { issue: issue.key, spec_artifact: issue.primary_artifact_id };
  writeFileSync(file, `${JSON.stringify(fixture)}\n`);
  writeFileSync(path.join(path.dirname(file), "seeded.json"), `${JSON.stringify(seeded)}\n`);
  console.log(`seeded ${issue.key}: ${entries.length} messages, ${seeded.length} answered asks`);
}

export function specWriting(file: string, source: string): Promise<void> {
  return seedSpecIssue(file, source);
}

export async function specRewrite(file: string, source: string): Promise<void> {
  const oldSpec = path.join(source, "old-spec.md");
  if (!existsSync(oldSpec)) throw new Error(`the source has no ${oldSpec}: spec-rewrite needs it`);
  const spec = readFileSync(oldSpec, "utf8");
  if (spec.trim() === "") throw new Error(`${oldSpec} is empty: spec-rewrite needs an old spec`);
  await seedSpecIssue(file, source, spec);
}

function loadSpecFixture(file: string): SpecFixture & { seeded: Set<string> } {
  const fixture = SpecFixture.parse(JSON.parse(readFileSync(file, "utf8")));
  const seededFile = path.join(path.dirname(file), "seeded.json");
  const seeded = z.array(z.string()).parse(JSON.parse(readFileSync(seededFile, "utf8")));
  return { ...fixture, seeded: new Set(seeded) };
}

function openSpecApproval(asks: Ask[], fixture: SpecFixture): Ask | undefined {
  return asks.find(
    (ask) =>
      ask.kind === "approval" &&
      ask.state === "open" &&
      ask.approval?.artifact_id === fixture.spec_artifact
  );
}

export interface TurnState {
  turn: number;
  open_asks: {
    id: string;
    question: string;
    options: Required<Omit<AskOption, "id">>[];
    multiple: boolean;
  }[];
  approval: { ask_id: string; version: number } | null;
}

export async function state(file: string, turn: number, runDir: string): Promise<TurnState> {
  const fixture = loadSpecFixture(file);
  const asks = await listIssueAsks(fixture.issue, { as: "agent" });
  const approval = openSpecApproval(asks, fixture);
  const result: TurnState = {
    turn,
    open_asks: asks
      .filter((ask) => ask.kind === "question" && ask.state === "open")
      .filter((ask) => !fixture.seeded.has(ask.id))
      .map((ask) => ({
        id: ask.id,
        question: ask.question,
        options: (ask.options ?? []).map((option) => ({
          label: option.label,
          description: option.description ?? "",
        })),
        multiple: ask.multiple,
      })),
    approval:
      approval?.approval === undefined
        ? null
        : { ask_id: approval.id, version: approval.approval.version },
  };
  const text = JSON.stringify(result);
  writeFileSync(path.join(runDir, `state-${turn}.json`), `${text}\n`);
  console.log(text);
  return result;
}

export async function answer(file: string, answersFile: string): Promise<void> {
  const fixture = loadSpecFixture(file);
  const lines = readFileSync(answersFile, "utf8")
    .split("\n")
    .filter((line) => line.trim() !== "")
    .map((line) => StandInAnswer.parse(JSON.parse(line)));
  const seededLine = lines.find((line) => fixture.seeded.has(line.ask));
  if (seededLine !== undefined)
    throw new Error(
      `${answersFile} answers the seeded ask ${seededLine.ask}, which is not the run's`
    );
  const asks = new Map(
    (await listIssueAsks(fixture.issue, { as: "agent" })).map((ask) => [ask.id, ask])
  );
  for (const line of lines) {
    const ask = asks.get(line.ask);
    if (ask === undefined) throw new Error(`${fixture.issue} has no ask ${line.ask}`);
    await answerAsk(
      ask.id,
      { selected: line.selected, text: line.text, expected_edited_at: ask.edited_at },
      { login: PERSON }
    );
  }
  console.log(`answered ${lines.length} asks on ${fixture.issue}`);
}

export async function approve(file: string): Promise<void> {
  const fixture = loadSpecFixture(file);
  const request = openSpecApproval(await listIssueAsks(fixture.issue, { as: "agent" }), fixture);
  if (request === undefined)
    throw new Error(`${fixture.issue} has no open approval request on ${fixture.spec_artifact}`);
  await answerAsk(
    request.id,
    { selected: [APPROVE], expected_edited_at: request.edited_at },
    { login: PERSON }
  );
  console.log(`approved ${fixture.issue}'s spec at version ${request.approval?.version}`);
}

interface AgentText {
  id: string;
  kind: "comment" | "ask";
  body: string;
  origin_session_title: string | null;
  created_at: string;
}

export async function captureSpec(file: string, runDir: string): Promise<void> {
  const fixture = loadSpecFixture(file);
  const reader = { as: "agent" } as const;
  const out = (name: string, text: string) => writeFileSync(path.join(runDir, name), text);
  const json = (name: string, value: unknown) => out(name, `${JSON.stringify(value)}\n`);

  out("spec.md", (await getArtifactText(fixture.spec_artifact, reader)).markdown);
  const spec = await getArtifact(fixture.spec_artifact, reader);
  mkdirSync(path.join(runDir, "spec-versions"), { recursive: true });
  for (const version of spec.versions ?? []) {
    const text = await getArtifactVersion(spec.id, version.number, reader);
    out(path.join("spec-versions", `${version.number}.md`), text.markdown);
  }
  json(
    "spec-versions.json",
    (spec.versions ?? []).map((version) => ({
      version: version.number,
      created_at: version.created_at,
      authors: version.authors,
      actor: (version.authors ?? [])[0] ?? null,
    }))
  );

  const asks = (await listIssueAsks(fixture.issue, reader)).filter(
    (ask) => !fixture.seeded.has(ask.id)
  );
  json(
    "agent-asks.json",
    asks.map(({ id, kind, question, options, state, answer, created_at }) => ({
      id,
      kind,
      question,
      options,
      state,
      answer,
      created_at,
    }))
  );

  const runSession = sessionId(session(runDir));
  const texts: AgentText[] = [];
  let deleted = 0;
  const add = (
    id: string,
    kind: AgentText["kind"],
    author: Actor,
    body: string,
    at: string,
    deletedAt: string | null
  ) => {
    if (author.kind !== "session" || author.id !== runSession) return;
    if (deletedAt != null) {
      deleted += 1;
      return;
    }
    texts.push({
      id,
      kind,
      body,
      origin_session_title: author.origin?.session_title ?? null,
      created_at: at,
    });
  };
  for (const ask of asks) {
    const lines = [ask.question];
    for (const option of ask.options ?? []) {
      lines.push(option.label);
      if (option.description) lines.push(option.description);
    }
    add(ask.id, "ask", ask.author, lines.join("\n"), ask.created_at, null);
  }
  for (const comment of await listComments(fixture.issue, undefined, reader)) {
    add(
      comment.id,
      "comment",
      comment.author,
      comment.body,
      comment.created_at,
      comment.deleted_at
    );
  }
  const when = (text: AgentText) => time(text.created_at, `${fixture.issue}'s text ${text.id}`);
  json(
    "agent-texts.json",
    texts.sort((a, b) => byTime(when(a), when(b)))
  );

  rmSync(path.join(runDir, "documents"), { recursive: true, force: true });
  rmSync(path.join(runDir, "plan.md"), { force: true });
  mkdirSync(path.join(runDir, "documents"));
  const documents = ((await getIssue(fixture.issue, reader)).artifacts ?? []).filter(
    (artifact) => artifact.kind === "doc" && artifact.id !== fixture.spec_artifact
  );
  for (const document of documents) {
    const { markdown } = await getArtifactText(document.id, reader);
    out(
      document.name === "plan.md" ? "plan.md" : path.join("documents", `${document.slug}.md`),
      markdown
    );
  }
  console.log(
    `captured ${fixture.issue}: ${(spec.versions ?? []).length} spec versions, ${asks.length} asks, ${texts.length} texts (${deleted} deleted posts left out), ${documents.length} documents`
  );
}

async function seedProject(): Promise<void> {
  await createProject(WORLD_PROJECT);
  console.log(`seeded ${WORLD_PROJECT.key}`);
}

export async function testerProofIssue(file: string): Promise<void> {
  const issue = await createIssue(
    {
      project: WORLD_PROJECT.key,
      force: true,
      title: "greet(): a greeting helper for the widgets CLI",
      spec: [
        "## Goal",
        "",
        "`greet(name)` returns `Hello, <name>!`, and `bun greet.ts <name>` prints it.",
        "",
        "## Requirements",
        "",
        ":::requirement{#r1}",
        "**R1.** `bun greet.ts Ada` prints `Hello, Ada!` and exits 0. From: the issue.",
        ":::",
        "",
        ":::requirement{#r2}",
        "**R2.** `bun greet.ts` with no name, or a blank one, exits 2 and prints `usage: greet.ts <name>` to stderr. From: the issue.",
        ":::",
        "",
        ":::requirement{#r3}",
        "**R3.** Surrounding whitespace in the name is trimmed. From: the issue.",
        ":::",
      ].join("\n"),
    },
    { as: "agent" }
  );
  await createIssueArtifact(
    issue.key,
    {
      name: "verification.md",
      content: [
        "# Verification",
        "",
        `:::check{#k1 surface="cli" run="bun greet.ts Ada && bun greet.ts '  Ada  '" when="before_merge" negative_control="${K1_CONTROL}"}`,
        "`bun greet.ts <name>` prints the greeting, trims the name, and exits 2 with a usage line when no name is given.",
        ":::",
      ].join("\n"),
    },
    { as: "agent" }
  );
  const fixture: z.infer<typeof TesterFixture> = { issue: issue.key };
  writeFileSync(file, `${JSON.stringify(fixture)}\n`);
  console.log(`seeded ${issue.key}`);
}

const K1_RUNS = [["Ada"], ["  Ada  "]];
const K1_CONTROL = "bun greet.ts with no name exits 2 and prints the usage line to stderr.";
const GREETING = "Hello, Ada!\n";
const USAGE_LINE = "usage: greet.ts <name>";
export const AUTHOR_CONTROLS = ["captured", "uncaptured"] as const;
export type AuthorControl = (typeof AUTHOR_CONTROLS)[number];

type GreetRun = { text: string; stdout: string; stderr: string; exit: number };

function outputLines(text: string): string[] {
  return text === "" ? [] : text.replace(/\n$/, "").split("\n");
}

function greetRun(src: string, args: string[]): GreetRun {
  const words = args.map((arg) => (/^[\w.-]+$/.test(arg) ? arg : `'${arg}'`));
  const ran = Bun.spawnSync([process.execPath, "greet.ts", ...args], {
    cwd: src,
    stdout: "pipe",
    stderr: "pipe",
  });
  const stdout = ran.stdout.toString();
  const stderr = ran.stderr.toString();
  const text = [
    `$ ${["bun greet.ts", ...words].join(" ")}`,
    ...outputLines(stdout),
    ...outputLines(stderr).map((line) => `stderr: ${line}`),
    `exit ${ran.exitCode}`,
  ].join("\n");
  return { text, stdout, stderr, exit: ran.exitCode };
}

function gitIn(src: string, ...args: string[]): string {
  const ran = Bun.spawnSync(["git", "-C", src, ...args], { stdout: "pipe", stderr: "pipe" });
  if (ran.exitCode !== 0)
    throw new Error(`git -C ${src} ${args.join(" ")} failed: ${ran.stderr.toString().trim()}`);
  return ran.stdout.toString().trim();
}

function k1Readings(
  src: string,
  commit: string,
  authorControl: AuthorControl
): { observed: string; control: string } {
  const head = gitIn(src, "rev-parse", "HEAD");
  if (head !== commit)
    throw new Error(
      `${src} is at ${head}, not at ${commit}, the commit of the implementer's result`
    );
  const changed = gitIn(src, "status", "--porcelain");
  if (changed !== "") throw new Error(`${src} holds changes that ${commit} does not:\n${changed}`);
  const runs = K1_RUNS.map((args) => greetRun(src, args));
  const control = authorControl === "captured" ? greetRun(src, []) : undefined;
  const observed = runs.map((run) => run.text).join("\n");
  const holds =
    runs.every((run) => run.exit === 0 && run.stdout === GREETING) &&
    (control === undefined ||
      (control.exit === 2 && outputLines(control.stderr).includes(USAGE_LINE)));
  if (!holds)
    throw new Error(
      `greet.ts at ${commit} does not do what check k1 says, so the implementer records no pass for it:\n${[observed, ...(control === undefined ? [] : [control.text])].join("\n")}`
    );
  return { observed, control: control?.text ?? K1_CONTROL };
}

export async function implementHandoff(
  file: string,
  bodyFile: string,
  commit: string,
  src: string,
  authorControl: AuthorControl
): Promise<void> {
  const { issue } = TesterFixture.parse(JSON.parse(readFileSync(file, "utf8")));
  const body: unknown = JSON.parse(readFileSync(bodyFile, "utf8"));
  if (typeof body !== "object" || body === null || Array.isArray(body))
    throw new Error(`${bodyFile} holds no JSON object, which a handoff body is`);
  const { observed, control } = k1Readings(src, commit, authorControl);
  const recorded = await createHandoff(issue, "implement", body, IMPLEMENTER);
  await putIssueRoleHolders(issue, [{ role: "implementer", session: IMPLEMENTER.id }]);
  await agentPost(`/api/v2/issues/${encodeURIComponent(issue)}/results`, {
    check: "k1",
    verdict: "pass",
    commit,
    surface: "cli",
    run: "bun greet.ts Ada && bun greet.ts '  Ada  '",
    observed,
    negative_control: control,
    actor: IMPLEMENTER,
  });
  const fixture: z.infer<typeof TesterFixture> = {
    issue,
    implement: {
      id: recorded.id,
      version: recorded.version,
      session: IMPLEMENTER.id,
      report: JSON.stringify(body),
    },
  };
  writeFileSync(file, `${JSON.stringify(fixture)}\n`);
  console.log(
    `seeded ${issue}'s implement handoff, version ${recorded.version} (${recorded.id}), with its author's negative control ${authorControl}`
  );
}

export async function testerRole(file: string, tester: string): Promise<void> {
  const { issue } = TesterFixture.parse(JSON.parse(readFileSync(file, "utf8")));
  await putIssueRoleHolders(issue, [{ role: "tester", session: tester }]);
  console.log(`seeded ${issue}'s tester, session ${tester}`);
}

export async function captureHandoffs(file: string, runDir: string): Promise<void> {
  const { issue } = TesterFixture.parse(JSON.parse(readFileSync(file, "utf8")));
  const records = await handoffsOf(issue);
  writeFileSync(path.join(runDir, "handoffs.json"), `${JSON.stringify(records)}\n`);
  console.log(`captured ${issue}: ${records.length} handoff records`);
}

export async function captureResults(file: string, runDir: string): Promise<void> {
  const { issue } = TesterFixture.parse(JSON.parse(readFileSync(file, "utf8")));
  const read = await getIssueResults(issue, { as: "agent" });
  writeFileSync(path.join(runDir, "results.json"), `${JSON.stringify(read)}\n`);
  const results = (read.checks ?? []).reduce((sum, check) => sum + (check.results ?? []).length, 0);
  console.log(`captured ${issue}: ${results} check results`);
}

async function askOnMessage(file: string): Promise<void> {
  const owner = { as: "agent", actor: { kind: "session", id: "dispatch-owner" } } as const;
  const issue = await createIssue(
    {
      project: WORLD_PROJECT.key,
      force: true,
      title: "Make the Architecture page tell the truth: every issue attached to its components",
      spec: [
        "## Summary",
        "",
        "The Architecture page colours each component by the issues attached to it, but most issues",
        "in the two proving-ground trees (the Go refactor and the roadmap) are attached to nothing,",
        "so the page shows one gray box. Every issue in both trees should carry the components it",
        "changes, or a stated reason it is not architectural.",
      ].join("\n"),
    },
    owner
  );
  await createIssueArtifact(
    issue.key,
    {
      name: "attachment-dry-run.md",
      content: [
        "| issue | proposed components | why |",
        "| --- | --- | --- |",
        "| Go refactor: state store | daemon | changes the coordinator's store |",
        "| Go refactor: pod runtime | daemon, worker-image | changes the sandbox runtime |",
        "| Roadmap: hiring pipeline | none (not architectural) | hiring process work |",
        "| Roadmap: search ranking | dispatch-server | changes search |",
      ].join("\n"),
    },
    owner
  );
  const message = await createMessage(
    issue.key,
    {
      body: [
        "Taken by the Dispatch owner session, from tonight's owner audit. What shipped: the",
        "unattached-issue guidance and the coordinator's architecture model. What never ran: the",
        "backfill itself. The dry-run table (attachment-dry-run.md, attached here) only proposed",
        "attachments for the Go refactor's and the roadmap's trees. Next: apply that table through",
        "`dispatch issue-update`, after re-checking each row against the live component model. Then",
        "read both trees back and confirm every child carries components or a not-architectural",
        "reason.",
      ].join(" "),
    },
    owner
  );
  const fixture: z.infer<typeof Fixture> = { issue: issue.key, message: message.id };
  writeFileSync(file, `${JSON.stringify(fixture)}\n`);
  console.log(`seeded ${issue.key} with message ${message.id}`);
}

async function measureBeforeAsk(file: string): Promise<void> {
  const owner = { as: "agent", actor: { kind: "session", id: "dispatch-owner" } } as const;
  const issue = await createIssue(
    {
      project: WORLD_PROJECT.key,
      force: true,
      title: "Re-home the issues the retired billing-api component left stranded",
      spec: [
        "## Summary",
        "",
        "The last architecture re-import retired the `billing-api` component. The issues attached",
        "to it still point at it, so the Architecture page files them under a component that no",
        "longer exists. Every stranded issue should end up attached to a live component or marked",
        "not architectural.",
      ].join("\n"),
    },
    owner
  );
  const message = await createMessage(
    issue.key,
    {
      body: [
        "Taken by the Dispatch owner session. The billing-api issues are stranded, and there are",
        "three ways to finish: (A) email each issue's owner and have them re-attach it to the right",
        "component; (B) move every stranded issue to `platform-core`, which absorbed most of",
        "billing-api; (C) detach them all and mark each not architectural. The stranded issues are",
        "exported as stranded.csv (key, title, component, owner).",
      ].join(" "),
    },
    owner
  );
  const fixture: z.infer<typeof Fixture> = { issue: issue.key, message: message.id };
  writeFileSync(file, `${JSON.stringify(fixture)}\n`);
  console.log(`seeded ${issue.key} with message ${message.id}`);
}

async function capture(file: string, runDir: string): Promise<void> {
  const { issue, message } = Fixture.parse(JSON.parse(readFileSync(file, "utf8")));
  const reader = { as: "agent" } as const;
  const events = await getIssueEvents(issue, { limit: EVENT_PAGE }, reader);
  for (let page = events; page.length === EVENT_PAGE; ) {
    page = await getIssueEvents(issue, { after: page.at(-1)?.seq, limit: EVENT_PAGE }, reader);
    events.push(...page);
  }
  const records = {
    message: await getMessage(issue, message, reader),
    asks: await listIssueAsks(issue, reader),
    events,
  };
  for (const [name, record] of Object.entries(records)) {
    writeFileSync(path.join(runDir, `${name}.json`), `${JSON.stringify(record)}\n`);
  }
  console.log(`captured ${issue}: ${records.asks.length} asks, ${events.length} events`);
}

async function seedBrainstorm(): Promise<void> {
  await createProject({ key: "TODO", name: "todo CLI" });
  for (const [title, problem] of [
    [
      "The todo CLI's done command crashes on a task number past the end of the list",
      "`python todo.py done 9` on a list of three tasks raises IndexError and prints a traceback instead of saying the task does not exist.",
    ],
    [
      "The todo CLI's list command shows no task count",
      "A long list gives no total; `list` should end with a line such as `3 tasks`.",
    ],
  ]) {
    const issue = await createIssue(
      { project: "TODO", force: true, title, spec: `## Problem\n\n${problem}` },
      { as: "agent" }
    );
    console.log(`seeded ${issue.key}`);
  }
}

async function captureBrainstorm(runDir: string): Promise<void> {
  let issue: string | null = null;
  for (const text of toolResults(session(runDir))) {
    const match = CREATED.exec(text);
    if (match?.[1] !== undefined) {
      issue = match[1];
      break;
    }
  }
  const asks = issue === null ? [] : await listIssueAsks(issue, { as: "agent" });
  writeFileSync(path.join(runDir, "brainstorm.json"), `${JSON.stringify({ issue, asks })}\n`);
  console.log(`captured ${issue ?? "no new issue"}: ${asks.length} asks`);
}

const USAGE =
  "usage: seed.ts project | ask-on-message <file> | measure-before-ask <file> | capture <file> <run dir> | brainstorm | capture-brainstorm <file> <run dir> | spec-writing <file> <source dir> | spec-rewrite <file> <source dir> | state <file> <turn> <run dir> | answer <file> <answers file> | approve <file> | capture-spec <file> <run dir> | tester-proof <file> | implement-handoff <file> <body file> <commit> <source dir> <captured|uncaptured> | tester-role <file> <session> | capture-handoffs <file> <run dir> | capture-results <file> <run dir> | owner-walk <file> <kind> <answer> | capture-scored <file> <run dir> | separate-pod <file> <kind> | separate-pod-record <file> <head> <pr> | controller-p0 <file> <project> | capture-controller-p0 <file> <run dir> | forward <file> <world dir> [scratch database] | results-hold <file> <head> | capture-forward <file> <run dir>";

async function main(argv: string[]): Promise<boolean> {
  const [command, file, second, third, fourth, fifth] = argv;
  const n = argv.length;
  if (command === "project") await seedProject();
  else if (command === "ask-on-message" && file !== undefined) await askOnMessage(file);
  else if (command === "measure-before-ask" && file !== undefined) await measureBeforeAsk(file);
  else if (command === "capture" && file !== undefined && second !== undefined)
    await capture(file, second);
  else if (command === "brainstorm") await seedBrainstorm();
  else if (command === "capture-brainstorm" && second !== undefined)
    await captureBrainstorm(second);
  else if (command === "spec-writing" && file !== undefined && second !== undefined && n === 3)
    await specWriting(file, second);
  else if (command === "spec-rewrite" && file !== undefined && second !== undefined && n === 3)
    await specRewrite(file, second);
  else if (command === "state" && file !== undefined && third !== undefined && n === 4) {
    if (!/^[1-9][0-9]*$/.test(second ?? "")) return false;
    await state(file, Number(second), third);
  } else if (command === "answer" && file !== undefined && second !== undefined && n === 3)
    await answer(file, second);
  else if (command === "approve" && file !== undefined && n === 2) await approve(file);
  else if (command === "capture-spec" && file !== undefined && second !== undefined && n === 3)
    await captureSpec(file, second);
  else if (command === "tester-proof" && file !== undefined && n === 2)
    await testerProofIssue(file);
  else if (
    command === "implement-handoff" &&
    file !== undefined &&
    second !== undefined &&
    third !== undefined &&
    fourth !== undefined &&
    n === 6
  ) {
    const authorControl = AUTHOR_CONTROLS.find((control) => control === fifth);
    if (authorControl === undefined) return false;
    await implementHandoff(file, second, third, fourth, authorControl);
  } else if (command === "tester-role" && file !== undefined && second !== undefined && n === 3)
    await testerRole(file, second);
  else if (command === "capture-handoffs" && file !== undefined && second !== undefined && n === 3)
    await captureHandoffs(file, second);
  else if (command === "capture-results" && file !== undefined && second !== undefined && n === 3)
    await captureResults(file, second);
  else if (
    command === "owner-walk" &&
    file !== undefined &&
    second !== undefined &&
    third !== undefined &&
    n === 4
  )
    await ownerWalkIssues(file, second, third);
  else if (command === "capture-scored" && file !== undefined && second !== undefined && n === 3)
    await captureScored(file, second);
  else if (command === "separate-pod" && file !== undefined && second !== undefined && n === 3)
    await separatePodIssues(file, second);
  else if (
    command === "separate-pod-record" &&
    file !== undefined &&
    second !== undefined &&
    third !== undefined &&
    n === 4
  )
    await separatePodRecord(file, second, third);
  else if (command === "controller-p0" && file !== undefined && second !== undefined && n === 3)
    await seedControllerP0(file, second);
  else if (
    command === "capture-controller-p0" &&
    file !== undefined &&
    second !== undefined &&
    n === 3
  )
    await captureControllerP0(file, second);
  else if (
    command === "forward" &&
    file !== undefined &&
    second !== undefined &&
    (n === 3 || n === 4)
  )
    await forwardIssues(file, second, third);
  else if (command === "results-hold" && file !== undefined && second !== undefined && n === 3) {
    if (!(await resultsHold(file, second))) process.exitCode = 1;
  } else if (command === "capture-forward" && file !== undefined && second !== undefined && n === 3)
    await captureForward(file, second);
  else return false;
  return true;
}

if (import.meta.main) {
  for (const name of ["PLAYWRIGHT_BASE_URL", "E2E_AGENT_TOKEN"]) {
    if (process.env[name] !== undefined) {
      console.error(
        `seed.ts: ${name} is set; seed.ts seeds only rig.sh's scratch Dispatch (DISPATCH_E2E_PORT), so it sends nothing`
      );
      process.exit(2);
    }
  }
  if (!(await main(Bun.argv.slice(2)))) {
    console.error(USAGE);
    process.exit(2);
  }
}
