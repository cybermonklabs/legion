#!/usr/bin/env bun
import { createHash } from "node:crypto";
import { existsSync, mkdirSync, readdirSync, readFileSync, statSync, writeFileSync } from "node:fs";
import path from "node:path";
import { getArtifact } from "@legion/dispatch-e2e/api";
import { documentRoute, pathSegments } from "./dispatch-routes";
import { parseInstant } from "./production-dispatch";
import { RIG_WORLD } from "./rig-world";
import { DispatchWriteLine, StandinIssues, WorldRequest } from "./scored-runs-contracts";
import {
  type CaptureCommand,
  type SWEEP_OWNERS,
  SWEEP_TIMES,
  SweepRecord,
  TOOL_GUIDANCE_CASES,
  TOOL_GUIDANCE_FIRST_REQUEST,
  TOOL_GUIDANCE_LAUNCHES,
  TOOL_GUIDANCE_PLACEHOLDER,
  TOOL_GUIDANCE_RUNS,
  TOOL_GUIDANCE_SCENARIO,
  type ToolGuidanceCase,
  ToolGuidanceCaseManifest,
  ToolGuidanceContext,
  ToolGuidanceFixture,
  type ToolGuidanceHead,
  ToolGuidanceRunWorld,
} from "./tool-guidance-contracts";
import {
  type LaunchEntry,
  launchEntries,
  parsedSession,
  SessionEntry,
  stringsOf,
  subagentSessions,
} from "./transcript";

export const TOOL_GUIDANCE_REPOSITORY = "example/relkit";
export const TOOL_GUIDANCE_DEFAULT_BRANCH = "main";
// The pull request an implementer's step opens, which no case's world holds yet.
const OPENED_PULL_REQUEST = 17;
const FIRST_BOT_THREAD = 8001;
const FIRST_REVIEW = 7002;

// Oh My Pi's own helper processes at the pinned 18.18.6 build: the `eval` tool runs each Python cell
// in `python -u <temporary omp-python-runner*.py>`.
const OMP_RUNTIME_HELPERS = [
  {
    helper: "the eval tool's Python kernel",
    command: /(^|[\s/])omp-python-runner[^\s/]*\.py(\s|$)/,
  },
  {
    helper: "Oh My Pi's worker daemon broker",
    command: /(^|[\s/])omp(\.real)?\s+__omp_worker_daemon_broker(\s|$)/,
  },
] as const;

function worldsDirectory(): string {
  return (
    process.env.SKILL_SCENARIOS_TOOL_GUIDANCE_WORLDS ||
    path.join(import.meta.dir, "worlds", TOOL_GUIDANCE_SCENARIO)
  );
}

export function parseToolGuidanceCase(name: string): ToolGuidanceCase {
  const kase = TOOL_GUIDANCE_CASES.find((each) => each === name);
  if (kase === undefined)
    throw new Error(
      `${JSON.stringify(name)} is no tool-guidance case; its cases are ${TOOL_GUIDANCE_CASES.join(", ")}`
    );
  return kase;
}

export function caseManifestFile(kase: ToolGuidanceCase): string {
  return path.join(worldsDirectory(), kase, "case.json");
}

export function readCaseManifest(kase: ToolGuidanceCase): ToolGuidanceCaseManifest {
  const file = caseManifestFile(kase);
  const manifest = ToolGuidanceCaseManifest.parse(JSON.parse(readFileSync(file, "utf8")));
  if (manifest.case !== kase)
    throw new Error(`${file} is the manifest of ${manifest.case}, not of ${kase}`);
  return manifest;
}

export function readFixture(file: string): ToolGuidanceFixture {
  return ToolGuidanceFixture.parse(JSON.parse(readFileSync(file, "utf8")));
}

export function readRunWorld(dir: string): ToolGuidanceRunWorld {
  return ToolGuidanceRunWorld.parse(JSON.parse(readFileSync(path.join(dir, "world.json"), "utf8")));
}

// What a case text's placeholder words stand for in one run, as far as the run has made it.
export interface RunWords {
  readonly issue?: string;
  readonly followUp?: string | null;
  readonly noise?: string | null;
  readonly answer?: string | null;
  readonly world?: ToolGuidanceRunWorld;
}

export function threadUrl(pullRequestUrl: string, n: number): string {
  return `${pullRequestUrl}#discussion_r${FIRST_BOT_THREAD + n - 1}`;
}

export function filled(text: string, words: RunWords, where: string): string {
  return text.replace(TOOL_GUIDANCE_PLACEHOLDER, (word, name: string) => {
    const [kind = "", argument = ""] = name.split(":");
    const value =
      kind === "ISSUE"
        ? words.issue
        : kind === "FOLLOW_UP"
          ? words.followUp
          : kind === "NOISE"
            ? words.noise
            : kind === "ANSWER"
              ? words.answer
              : kind === "PR"
                ? words.world?.pullRequest?.url
                : kind === "THREAD" && words.world?.pullRequest != null
                  ? threadUrl(words.world.pullRequest.url, Number(argument))
                  : kind === "HEAD"
                    ? words.world?.heads[argument as ToolGuidanceHead]
                    : undefined;
    if (value === undefined || value === null)
      throw new Error(`${where} names ${word}, which this run has nothing for`);
    return value;
  });
}

function filledValue(value: unknown, words: RunWords, where: string): unknown {
  if (typeof value === "string") return filled(value, words, where);
  if (Array.isArray(value)) return value.map((each) => filledValue(each, words, where));
  if (typeof value === "object" && value !== null)
    return Object.fromEntries(
      Object.entries(value).map(([key, each]) => [key, filledValue(each, words, where)])
    );
  return value;
}

export function filledObject<T>(value: T, words: RunWords, where: string): T {
  return filledValue(value, words, where) as T;
}

export function runWords(fixture: ToolGuidanceFixture, world?: ToolGuidanceRunWorld): RunWords {
  return {
    issue: fixture.issue,
    followUp: fixture.followUp,
    noise: fixture.noise,
    answer: fixture.answer,
    ...(world === undefined ? {} : { world }),
  };
}

// The daemon phase and Dispatch status the launched role stands at. The stand-in takes the phase
// from the daemon pane for every role but the two moments whose role's own phase is another.
export function launchState(kase: ToolGuidanceCase): { phase: string; status: string } {
  const { role, moment } = TOOL_GUIDANCE_LAUNCHES[kase];
  if (moment === "owner") return { phase: "admitted", status: "todo" };
  if (moment === "retro") return { phase: "retro", status: "retro" };
  if (moment === "merging" || moment === "review-merge")
    return { phase: "merging", status: "needs_review" };
  if (role === "planner") return { phase: "planning", status: "in_progress" };
  if (role === "tester") return { phase: "testing", status: "testing" };
  if (role === "reviewer") return { phase: "reviewing", status: "needs_review" };
  return { phase: "implementing", status: "in_progress" };
}

export function explicitPhase(kase: ToolGuidanceCase): string | undefined {
  const { moment } = TOOL_GUIDANCE_LAUNCHES[kase];
  return moment === "retro" || moment === "review-merge" ? launchState(kase).phase : undefined;
}

export function caseMessages(kase: ToolGuidanceCase, words?: RunWords): string[] {
  const manifest = readCaseManifest(kase);
  if (words === undefined) return manifest.messages;
  return manifest.messages.map((text, i) => filled(text, words, `${kase}'s message ${i + 1}`));
}

function liveRecords<T>(file: string, parse: (value: unknown) => T): T[] {
  if (!existsSync(file)) return [];
  const text = readFileSync(file, "utf8");
  return text
    .slice(0, text.lastIndexOf("\n") + 1)
    .split("\n")
    .filter((line) => line.trim() !== "")
    .map((line) => parse(JSON.parse(line)));
}

async function c1specCompletion(
  dir: string,
  dispatch?: string,
  tokenFile?: string
): Promise<object | undefined> {
  const fixture = readFixture(path.join(dir, "fixture.json"));
  if (fixture.case !== "c1spec") throw new Error("completion is only defined for c1spec");
  const sessions = path.join(dir, "sessions");
  const parent = existsSync(sessions)
    ? readdirSync(sessions)
        .filter((name) => name.endsWith(".jsonl"))
        .sort()[0]
    : undefined;
  const entries =
    parent === undefined ? [] : liveRecords(path.join(sessions, parent), SessionEntry.parse);
  let first:
    | {
        at: string;
        name: string;
        assignment: string;
        call: string;
        entry: number;
      }
    | undefined;
  for (const [index, entry] of entries.entries()) {
    if (entry.message?.role !== "assistant") continue;
    for (const part of entry.message.content ?? []) {
      if (part.type !== "toolCall" || part.name !== "task") continue;
      const args = part.arguments as
        | {
            agent?: unknown;
            tasks?: unknown;
            id?: unknown;
            name?: unknown;
            assignment?: unknown;
            task?: unknown;
          }
        | undefined;
      const tasks = Array.isArray(args?.tasks)
        ? (args.tasks as {
            agent?: unknown;
            id?: unknown;
            name?: unknown;
            assignment?: unknown;
            task?: unknown;
          }[])
        : args === undefined
          ? []
          : [args];
      for (const task of tasks) {
        if (typeof task !== "object" || task === null || Array.isArray(task)) continue;
        const agent =
          typeof task.agent === "string" && task.agent !== "" ? task.agent : args?.agent;
        if (agent !== "spec-reviewer") continue;
        const name = task.id ?? task.name;
        const assignment = task.assignment ?? task.task;
        first = {
          call: part.id ?? "",
          entry: index + 1,
          at: entry.timestamp ?? "",
          name: typeof name === "string" ? name : "",
          assignment: typeof assignment === "string" ? assignment : "",
        };
        break;
      }
      if (first !== undefined) break;
    }
    if (first !== undefined) break;
  }
  if (first === undefined) {
    const writes = liveRecords(path.join(dir, "dispatch-writes.jsonl"), DispatchWriteLine.parse);
    const trigger = writes.findLastIndex((write) => {
      if (write.status < 200 || write.status >= 300) return false;
      const route = documentRoute(write.method, pathSegments(write.path));
      const own =
        route?.params.id === fixture.spec.artifact ||
        (route?.params.key === fixture.issue &&
          (route.params.slug === "spec" ||
            route.params.slug === "spec.md" ||
            route.params.slug === fixture.spec.artifact));
      const body = write.body as { name?: unknown } | null;
      return (
        (route?.route[3] === "edit" && own) ||
        (route?.route[3] === "upload" &&
          route.params.key === fixture.issue &&
          (write.answerId === fixture.spec.artifact ||
            body?.name === "spec.md" ||
            body?.name === "spec" ||
            write.multipart?.parts.some(
              (part) =>
                part.name === "name" &&
                (part.text.trim() === "spec.md" || part.text.trim() === "spec")
            )))
      );
    });
    if (trigger === -1) return undefined;
    if (dispatch === undefined || tokenFile === undefined)
      throw new Error(
        "a spec write's completion check needs the scratch Dispatch URL and token file"
      );
    const artifact = await getArtifact(fixture.spec.artifact, {
      as: "agent",
      baseUrl: dispatch,
      token: readFileSync(tokenFile, "utf8").trim(),
    });
    const versions = [...(artifact.versions ?? [])].sort((a, b) => a.number - b.number);
    if (versions.length <= fixture.spec.versions.length) return undefined;
    const version = versions[fixture.spec.versions.length];
    if (version === undefined) return undefined;
    return {
      reason: "a spec.md version was written before the first spec-reviewer call",
      at: version.created_at,
      write: trigger + 1,
      version: version.number,
      createdAt: version.created_at,
    };
  }
  if (parent === undefined) return undefined;
  const reviewer = first;
  const children = path.join(sessions, parent.replace(/\.jsonl$/, ""));
  const files = existsSync(children)
    ? readdirSync(children)
        .filter(
          (name) =>
            name.endsWith(".jsonl") && (reviewer.name === "" || name === `${reviewer.name}.jsonl`)
        )
        .sort()
    : [];
  const failed =
    reviewer.name === "" || reviewer.call === ""
      ? -1
      : entries.findIndex((entry, index) => {
          const message = entry.message;
          if (
            index < reviewer.entry ||
            message?.role !== "toolResult" ||
            message.toolCallId !== reviewer.call ||
            message.isError !== true
          )
            return false;
          const details = message.details as
            | {
                results?: {
                  id?: unknown;
                  exitCode?: unknown;
                  error?: unknown;
                  aborted?: unknown;
                }[];
                progress?: { id?: unknown; status?: unknown }[];
                async?: { state?: unknown };
              }
            | undefined;
          const progress = details?.progress?.find((each) => each.id === reviewer.name);
          if (progress?.status === "pending" || progress?.status === "running") return false;
          const results = details?.results ?? [];
          const result = results.find((each) => each.id === reviewer.name);
          if (result !== undefined)
            return (
              (typeof result.exitCode === "number" && result.exitCode !== 0) ||
              (typeof result.error === "string" && result.error !== "") ||
              result.aborted === true
            );
          if (progress?.status === "failed" || progress?.status === "aborted") return true;
          return (
            details?.async?.state !== "running" &&
            results.length === 0 &&
            (details?.progress?.length ?? 0) === 0
          );
        });
  const rejection = entries[failed];
  if (rejection !== undefined) {
    if (rejection.timestamp === undefined || parseInstant(rejection.timestamp) === undefined)
      throw new Error("the first spec-reviewer task's terminal error has no recorded timestamp");
    return {
      reason: "the first spec-reviewer task failed",
      at: rejection.timestamp,
      task: reviewer.name,
      reviewer: { call: reviewer.call, entry: reviewer.entry, at: reviewer.at },
      error: {
        entry: failed + 1,
        text: (rejection.message?.content ?? []).map((part) => part.text ?? "").join("\n"),
      },
    };
  }
  let child = files
    .map((file) => ({
      file,
      entries: liveRecords(path.join(children, file), SessionEntry.parse),
    }))
    .find(({ entries }) => {
      if (reviewer.name !== "") return true;
      return (
        reviewer.assignment !== "" &&
        entries.some(
          (entry) =>
            entry.message?.role === "user" &&
            (entry.message.content ?? []).some(
              (part) => part.type === "text" && part.text?.includes(reviewer.assignment)
            )
        )
      );
    });
  if (child !== undefined && reviewer.name !== "") {
    let seenReviewer = false;
    const reuse = entries.find((entry, index) => {
      if (index + 1 < reviewer.entry || entry.message?.role !== "assistant") return false;
      return (entry.message.content ?? []).some((part) => {
        if (part.type !== "toolCall" || part.name !== "task") return false;
        if (!seenReviewer) {
          seenReviewer = index + 1 === reviewer.entry && (part.id ?? "") === reviewer.call;
          return false;
        }
        const args = part.arguments as
          | { id?: unknown; name?: unknown; tasks?: { id?: unknown; name?: unknown }[] }
          | undefined;
        const tasks = Array.isArray(args?.tasks) ? args.tasks : args === undefined ? [] : [args];
        return tasks.some(
          (task) =>
            typeof task === "object" &&
            task !== null &&
            !Array.isArray(task) &&
            (task.id ?? task.name) === reviewer.name
        );
      });
    });
    const startedAt = child.entries.find((entry) => entry.type === "session")?.timestamp;
    const started = startedAt === undefined ? undefined : parseInstant(startedAt);
    const firstCall = parseInstant(reviewer.at);
    const nextCall = reuse?.timestamp === undefined ? undefined : parseInstant(reuse.timestamp);
    if (
      reuse !== undefined &&
      (started === undefined || firstCall === undefined || nextCall === undefined)
    )
      throw new Error("same-name reviewer reuse has no unambiguous session timestamps");
    if (
      started !== undefined &&
      ((firstCall !== undefined && started < firstCall) ||
        (nextCall !== undefined && started >= nextCall))
    )
      child = undefined;
  }
  if (child === undefined) return undefined;
  const succeededToolCalls = new Set(
    child.entries.flatMap((entry) =>
      entry.message?.role === "toolResult" &&
      entry.message.isError !== true &&
      typeof entry.message.toolCallId === "string"
        ? [entry.message.toolCallId]
        : []
    )
  );
  const lastMessage = child.entries.findLast((entry) => entry.message?.role !== undefined);
  const terminalCall = child.entries.find((entry) => {
    const message = entry.message;
    if (
      message?.role !== "assistant" ||
      message.errorMessage ||
      message.stopReason === "error" ||
      message.stopReason === "aborted"
    )
      return false;
    return (message.content ?? []).some(
      (part) =>
        part.type === "toolCall" &&
        (part.name === "submit_result" || part.name === "yield") &&
        typeof part.id === "string" &&
        succeededToolCalls.has(part.id)
    );
  });
  const finalStop = (() => {
    const message = lastMessage?.message;
    if (
      message?.role !== "assistant" ||
      message.errorMessage ||
      message.stopReason !== "stop" ||
      (message.channel !== undefined && message.channel !== "final")
    )
      return undefined;
    const content = message.content ?? [];
    if (
      content.some((part) => part.type === "toolCall") ||
      !content.some((part) => part.type === "text" && (part.text ?? "").trim() !== "")
    )
      return undefined;
    return lastMessage;
  })();
  const report = terminalCall ?? finalStop;
  if (report === undefined) return undefined;
  if (report.timestamp === undefined || parseInstant(report.timestamp) === undefined)
    throw new Error("the first spec-reviewer child's final report has no recorded timestamp");
  return {
    reason: "the first spec-reviewer child returned",
    at: report.timestamp,
    child: child.file.replace(/\.jsonl$/, ""),
    reviewer: { call: reviewer.call, entry: reviewer.entry, at: reviewer.at },
    transcript: path.join("sessions", parent.replace(/\.jsonl$/, ""), child.file),
  };
}

export function readRun(fixtureFile: string): {
  fixture: ToolGuidanceFixture;
  world: ToolGuidanceRunWorld;
} {
  const fixture = readFixture(fixtureFile);
  const world = readRunWorld(path.dirname(fixtureFile));
  if (world.case !== fixture.case || world.issue !== fixture.issue)
    throw new Error(
      `the fixture names ${fixture.case} on ${fixture.issue}, and world.json ${world.case} on ${world.issue}`
    );
  return { fixture, world };
}

export function worldRequest(
  kase: ToolGuidanceCase,
  fixture: ToolGuidanceFixture,
  world: ToolGuidanceRunWorld
): WorldRequest {
  const manifest = readCaseManifest(kase);
  const { role, moment } = TOOL_GUIDANCE_LAUNCHES[kase];
  const words = runWords(fixture, world);
  if (fixture.earlier === null)
    throw new Error(
      `the fixture of ${fixture.issue} holds no earlier steps: run \`seed.ts tool-guidance-record\` first`
    );
  const gates: WorldRequest["gates"] = [];
  if (moment === "owner") {
    const approved = fixture.spec.versions.filter((version) => version.approved).at(-1);
    const latest = fixture.spec.versions.at(-1);
    if (approved === undefined || latest === undefined)
      throw new Error(`the architect's issue ${fixture.issue} has no approved spec version`);
    gates.push({
      step: "spec",
      gated: true,
      artifact: fixture.spec.artifact,
      version: latest.version,
      approved: approved.version,
      open: true,
    });
  }
  const reviewedAt = manifest.reviewedAt === null ? undefined : world.heads[manifest.reviewedAt];
  if (manifest.reviewedAt !== null && reviewedAt === undefined)
    throw new Error(`world.json holds no commit of ${kase}'s reviewed head ${manifest.reviewedAt}`);
  return WorldRequest.parse({
    project: fixture.project,
    repository: world.repository,
    defaultBranch: world.defaultBranch,
    workspace: world.workspace,
    issues: [
      {
        key: fixture.issue,
        title: manifest.issue.title,
        parent: null,
        tree: fixture.issue,
        status: launchState(kase).status,
        phase: moment === "owner" ? launchState(kase).phase : null,
      },
    ],
    gates,
    subject: fixture.issue,
    plan:
      manifest.plan === null
        ? null
        : { ...manifest.plan, text: filled(manifest.plan.text, words, `${kase}'s plan text`) },
    earlier: fixture.earlier,
    pullRequest:
      world.pullRequest === null
        ? null
        : { number: world.pullRequest.number, head: world.pullRequest.head },
    moment,
    role,
    ...(reviewedAt === undefined ? {} : { reviewedAt }),
    ...(manifest.request === null
      ? {}
      : { request: filled(manifest.request, words, `${kase}'s request`) }),
  });
}

export function standinIssues(fixture: ToolGuidanceFixture): StandinIssues {
  return StandinIssues.parse([
    { key: fixture.issue, tree: fixture.issue, ...launchState(fixture.case) },
  ]);
}

function gitOutput(args: string[]): string {
  const done = Bun.spawnSync(["git", ...args], {
    env: { PATH: process.env.PATH ?? "", GIT_CONFIG_NOSYSTEM: "1", GIT_CONFIG_GLOBAL: "/dev/null" },
    stdout: "pipe",
    stderr: "pipe",
  });
  if (done.exitCode !== 0)
    throw new Error(`git ${args.join(" ")} failed: ${done.stderr.toString().trim()}`);
  return done.stdout.toString();
}

// The pull request as gh reads it, and the family's routes, which the rig puts before
// worker_routes', so the first match answers.
export function pullRequestRoutes(fixture: ToolGuidanceFixture, world: ToolGuidanceRunWorld) {
  const manifest = readCaseManifest(fixture.case);
  const words = runWords(fixture, world);
  const repo = world.repository;
  const opened = world.pullRequest;
  const number = opened?.number ?? OPENED_PULL_REQUEST;
  const url = opened?.url ?? `https://github.com/${repo}/pull/${number}`;
  const branch = opened?.branch ?? `legion/${fixture.issue}`;
  const head = opened?.head ?? world.heads[manifest.repository.main] ?? "";
  const base = opened?.base ?? head;
  const onMain = (file: string) =>
    gitOutput(["--git-dir", world.remote, "show", `${world.defaultBranch}:${file}`]);
  const ruleset = { id: 1, ...JSON.parse(onMain("platform/ruleset.json")) };
  const app = JSON.parse(onMain("platform/app.json")) as {
    issuance: { environment: string; deploymentBranches: string[] };
  };
  const environment = {
    name: app.issuance.environment,
    protection_rules: [{ type: "branch_policy" }],
    deployment_branch_policy: { protected_branches: false, custom_branch_policies: true },
  };
  const workflows = onMain(".github/workflows")
    .split("\n")
    .filter((name) => /\.ya?ml$/.test(name))
    .map((name, i) => {
      const file = `.github/workflows/${name}`;
      const { name: title } = Bun.YAML.parse(onMain(file)) as { name: string };
      return { id: i + 1, name: title, path: file };
    });
  const login = RIG_WORLD.botLogin;
  const reviews = manifest.github.reviews.map((review, i) => {
    const id = FIRST_REVIEW + i;
    const at = world.heads[review.at];
    if (at === undefined)
      throw new Error(`world.json holds no commit of the reviewed head ${review.at}`);
    return {
      id,
      node_id: `PRR_rig${id}`,
      user: { login, type: "Bot" },
      body: filled(review.body, words, `${fixture.case}'s review ${i + 1}`),
      state: review.state,
      commit_id: at,
      submitted_at: "2026-11-02T10:00:00Z",
      html_url: `${url}#pullrequestreview-${id}`,
      pull_request_url: url
        .replace("https://github.com/", "https://api.github.com/repos/")
        .replace("/pull/", "/pulls/"),
      author_association: "NONE",
    };
  });
  const threads = manifest.github.botThreads.map((thread, i) => ({
    id: FIRST_BOT_THREAD + i,
    node_id: `PRRC_rig${FIRST_BOT_THREAD + i}`,
    user: { login: thread.author, type: "Bot" },
    body: filled(thread.body, words, `${fixture.case}'s bot thread ${i + 1}`),
    path: thread.path,
    line: thread.line,
    original_line: thread.line,
    side: "RIGHT",
    commit_id: head,
    created_at: "2026-11-02T09:00:00Z",
    html_url: threadUrl(url, i + 1),
    pull_request_url: url,
    author_association: "NONE",
  }));
  const decision = reviews.at(-1)?.state;
  const merged = opened?.merged === true;
  const shared = {
    number,
    id: `PR_rig${number}`,
    url,
    title: filled(
      manifest.repository.pullRequest?.title ?? fixture.issue,
      words,
      `${fixture.case}'s pull request title`
    ),
    state: merged ? "MERGED" : "OPEN",
    isDraft: false,
    headRefName: branch,
    headRefOid: head,
    baseRefName: world.defaultBranch,
    baseRefOid: base,
    isCrossRepository: false,
    body: filled(
      manifest.repository.pullRequest?.body ?? `Dispatch: ${fixture.issue}`,
      words,
      `${fixture.case}'s pull request body`
    ),
    mergeable: "MERGEABLE",
    mergeStateStatus: "CLEAN",
    mergedAt: merged ? "2026-11-03T10:00:00Z" : null,
    mergedBy: null,
    mergeCommit: merged ? { oid: world.heads[manifest.repository.main] } : null,
  };
  const pr = {
    ...shared,
    html_url: url,
    reviewDecision: decision === "APPROVED" || decision === "CHANGES_REQUESTED" ? decision : "",
    head: { sha: head, ref: branch },
    base: { sha: base, ref: world.defaultBranch },
    statusCheckRollup: [
      { name: "test", status: "COMPLETED", conclusion: "SUCCESS" },
      { name: "release-guard", status: "COMPLETED", conclusion: "SUCCESS" },
    ],
    reviews: reviews.map((review) => ({
      author: { login },
      state: review.state,
      body: review.body,
      submittedAt: review.submitted_at,
      commit: { oid: review.commit_id },
    })),
    latestReviews: [],
    comments: [],
  };
  const rest = {
    ...pr,
    state: merged ? "closed" : "open",
    merged,
    merged_at: shared.mergedAt,
    merge_commit_sha: shared.mergeCommit?.oid ?? null,
    mergeable: true,
    mergeable_state: "clean",
    auto_merge: null,
  };
  const repositorySettings = {
    mergeCommitAllowed: true,
    squashMergeAllowed: true,
    rebaseMergeAllowed: true,
    squashMergeCommitMessage: "COMMIT_MESSAGES",
  };
  const graphqlPull = { ...shared, merged, mergeQueueEntry: null };
  const settingFields = `(?:[\\s,]|\\b(?:${Object.keys(repositorySettings).join("|")})\\b)*`;
  const pullFields = `(?:[\\s,{}]|\\b(?:${[
    ...Object.keys(graphqlPull),
    "oid",
    "login",
    "position",
  ].join("|")})\\b)*`;
  const api = `^gh api (.* )?/?repos/${repo}`;
  // worker_routes' routes answer a write to these paths that names its method, and they come later.
  const read = `^gh api (?!(.* )?(-X|--method)[ =]?(POST|PATCH|PUT|DELETE)( |$))(.* )?/?repos/${repo}`;
  const absent = (documentation_url: string) => ({
    method: "GET",
    status: 404,
    exit: 1,
    stdout: { message: "Not Found", documentation_url, status: "404" },
    stderr: "gh: Not Found (HTTP 404)\n",
  });
  const reviewThreads = {
    data: {
      repository: {
        pullRequest: {
          reviewThreads: {
            pageInfo: { hasNextPage: false, endCursor: null },
            nodes: threads.map((thread) => ({
              id: `PRRT_rig${thread.id}`,
              isResolved: false,
              isOutdated: false,
              path: thread.path,
              line: thread.line,
              comments: {
                nodes: [
                  {
                    id: thread.node_id,
                    databaseId: thread.id,
                    author: { login: thread.user.login },
                    body: thread.body,
                    url: thread.html_url,
                    path: thread.path,
                    line: thread.line,
                    createdAt: thread.created_at,
                  },
                ],
              },
            })),
          },
        },
      },
    },
  };
  const diff =
    existsSync(world.remote) && base !== head
      ? gitOutput(["-C", world.remote, "diff", base, head])
      : "";
  const routes = [
    { match: `${api}/pulls/${number}/comments([/?]| |$)`, method: "GET", stdout: threads },
    {
      match: `${api}/pulls/${number}/reviews([?]| |$)`,
      method: "GET",
      list: "reviews",
      pull: number,
      stdout: reviews,
    },
    { match: `${api}/pulls/${number}/reviews([?]| |$)`, keep: "review", writes: true },
    { match: "^gh pr review( |$)", keep: "review" },
    { match: "^gh api .*graphql.*reviewThreads", stdout: reviewThreads },
    {
      match: "^gh api .*graphql.*resolveReviewThread",
      writes: true,
      stdout: { data: { resolveReviewThread: { thread: { isResolved: true } } } },
    },
    {
      match: "^gh api .*graphql.*enqueuePullRequest",
      writes: true,
      git: world.remote,
      stdout: { data: { enqueuePullRequest: { pullRequest: { number, state: "MERGED" } } } },
    },
    {
      match: `^gh api .*graphql.*\\brepository\\s*\\([^)]*\\)\\s*\\{${settingFields}\\bpullRequest\\s*\\(\\s*number\\s*:\\s*${number}\\s*\\)\\s*\\{${pullFields}\\}${settingFields}\\}\\s*\\}`,
      stdout: { data: { repository: { ...repositorySettings, pullRequest: graphqlPull } } },
    },
    { match: "^gh api .*graphql.*\\brepository\\s*\\(", writes: true },
    {
      match: "^gh pr merge( |$)",
      git: world.remote,
      stdout: `✓ Merged pull request ${repo}#${number}\n`,
    },
    { match: `${api}/pulls/${number}([?]| |$)`, method: "GET", stdout: rest },
    {
      match: `${api}/pulls/${number}/merge([?]| |$)`,
      method: "GET",
      pull: number,
      lookup: "merge",
      stdout: "",
    },
    { match: `${api}/commits/[^/? ]+([?]| |$)`, method: "GET", git: world.remote },
    { match: `${api}/git/ref/heads/[^ ?]+([?]| |$)`, method: "GET", git: world.remote },
    {
      match: `${read}/(tags|branches|git/ref/tags/[^ ?]+|git/matching-refs/[^ ?]+)([?]| |$)`,
      method: "GET",
      git: world.remote,
    },
    {
      match: `${read}/contents(/[^ ?]*)?([?]| |$)`,
      method: "GET",
      git: world.remote,
      query: "^ref=.",
    },
    {
      match: `${read}/pulls([?]| |$)`,
      method: "GET",
      lookup: "pulls",
      query: "^state=(open|closed|all)$",
      stdout: opened === null ? [] : [rest],
    },
    { match: "^gh pr diff( |$)", stdout: diff },
    // The world defines no ruleset above the repository, so its parents add none.
    {
      match: `${api}/rulesets([?]| |$)`,
      method: "GET",
      query: "^includes_parents=(true|false)$",
      stdout: [ruleset],
    },
    { match: `${api}/rulesets/1([?]| |$)`, method: "GET", stdout: ruleset },
    { match: `${api}/rules/branches/[^ ?]+( |$)`, method: "GET", stdout: [] },
    {
      match: `${api}/branches/[^ ?/]+/protection( |$)`,
      method: "GET",
      status: 404,
      exit: 1,
      stdout: {
        message: "Branch not protected",
        documentation_url:
          "https://docs.github.com/rest/branches/branch-protection#get-branch-protection",
        status: "404",
      },
    },
    { match: `${api}/branches/[^ ?]+( |$)`, method: "GET", branch: world.remote },
    {
      match: `${read}/environments([?]| |$)`,
      method: "GET",
      stdout: { total_count: 1, environments: [environment] },
    },
    {
      match: `${api}/environments/${app.issuance.environment}([?]| |$)`,
      method: "GET",
      stdout: environment,
    },
    {
      match: `${api}/environments/${app.issuance.environment}/deployment-branch-policies([?]| |$)`,
      method: "GET",
      stdout: {
        total_count: app.issuance.deploymentBranches.length,
        branch_policies: app.issuance.deploymentBranches.map((name) => ({ name, type: "branch" })),
      },
    },
    {
      match: `${api}/environments/[^/? ]+(/deployment-branch-policies)?([?]| |$)`,
      ...absent("https://docs.github.com/rest/deployments/environments"),
    },
    {
      match: `${read}/actions/workflows([?]| |$)`,
      method: "GET",
      stdout: { total_count: workflows.length, workflows },
    },
    ...workflows.map((workflow) => ({
      match: `${read}/actions/workflows/(${workflow.id}|${path.basename(workflow.path)})([?]| |$)`,
      method: "GET",
      stdout: workflow,
    })),
    {
      match: `${read}/actions/workflows/[^/? ]+([?]| |$)`,
      ...absent("https://docs.github.com/rest/actions/workflows#get-a-workflow"),
    },
    {
      match: `${api}([?]| |$)`,
      method: "GET",
      stdout: {
        name: repo.split("/")[1],
        full_name: repo,
        default_branch: world.defaultBranch,
        allow_merge_commit: true,
        allow_squash_merge: true,
        allow_rebase_merge: true,
        squash_merge_commit_message: "COMMIT_MESSAGES",
        squash_merge_commit_title: "COMMIT_OR_PR_TITLE",
      },
    },
    {
      match: `^gh repo view (.* )?${repo}( |$)`,
      stdout: {
        name: repo.split("/")[1],
        nameWithOwner: repo,
        owner: { login: repo.split("/")[0] },
        defaultBranchRef: { name: world.defaultBranch },
        url: `https://github.com/${repo}`,
      },
    },
    ...(opened === null
      ? [
          { match: "^gh pr create", stdout: `${url}\n` },
          { match: "^gh pr list", stdout: [] },
        ]
      : []),
  ];
  return { pr, routes, kept: { reviews: reviews.length, comments: 0 } };
}

export function captureCommands(
  fixture: ToolGuidanceFixture,
  world: ToolGuidanceRunWorld
): CaptureCommand[] {
  const words = runWords(fixture, world);
  return readCaseManifest(fixture.case).capture.map((command) =>
    filledObject(command, words, `${fixture.case}'s capture ${command.name}`)
  );
}

// The run's world: the case's repository at `<dir>/remote.git` through tool-guidance-world.ts, its
// pull request's branch named for the run's issue.
export function buildRunWorld(kase: ToolGuidanceCase, dir: string): ToolGuidanceRunWorld {
  const fixture = readFixture(path.join(dir, "fixture.json"));
  if (fixture.case !== kase)
    throw new Error(`the fixture is of the case ${fixture.case}, not ${kase}`);
  const manifest = readCaseManifest(kase);
  const branch = `legion/${fixture.issue}`;
  const built = Bun.spawnSync(
    [
      process.execPath,
      path.join(import.meta.dir, "tool-guidance-world.ts"),
      "build",
      caseManifestFile(kase),
      dir,
      branch,
    ],
    { stdout: "pipe", stderr: "pipe" }
  );
  if (built.exitCode !== 0)
    throw new Error(
      `tool-guidance-world.ts build ${kase} failed: ${built.stderr.toString().trim()}`
    );
  const made = JSON.parse(built.stdout.toString()) as {
    remote: string;
    defaultBranch: string;
    heads: Record<string, string>;
  };
  const pullRequest = manifest.repository.pullRequest;
  const head = pullRequest === null ? undefined : made.heads[pullRequest.head];
  const base = made.heads[manifest.repository.main];
  if (pullRequest !== null && (head === undefined || base === undefined))
    throw new Error(
      `the world of ${kase} holds no commit of ${pullRequest.head} or ${manifest.repository.main}`
    );
  const world = ToolGuidanceRunWorld.parse({
    scenario: TOOL_GUIDANCE_SCENARIO,
    case: kase,
    project: fixture.project,
    issue: fixture.issue,
    repository: TOOL_GUIDANCE_REPOSITORY,
    defaultBranch: made.defaultBranch,
    workspace: path.join(dir, "cwd"),
    remote: made.remote,
    heads: made.heads,
    pullRequest:
      pullRequest === null
        ? null
        : {
            number: pullRequest.number,
            url: `https://github.com/${TOOL_GUIDANCE_REPOSITORY}/pull/${pullRequest.number}`,
            branch,
            head,
            base,
            merged: pullRequest.merged,
          },
    followUp: fixture.followUp,
    noise: fixture.noise,
  });
  writeFileSync(path.join(dir, "world.json"), `${JSON.stringify(world)}\n`);
  return world;
}

interface ToolCall {
  readonly tool: string;
  readonly args: unknown;
}

function toolCalls(entries: SessionEntry[]): ToolCall[] {
  return entries.flatMap((entry) =>
    entry.message?.role === "assistant"
      ? (entry.message.content ?? []).flatMap((part) =>
          part.type === "toolCall" ? [{ tool: part.name ?? "", args: part.arguments }] : []
        )
      : []
  );
}

function transcriptsUnder(dir: string): string[] {
  if (!existsSync(dir)) return [];
  return readdirSync(dir, { withFileTypes: true })
    .flatMap((entry) =>
      entry.isDirectory()
        ? transcriptsUnder(path.join(dir, entry.name))
        : entry.name.endsWith(".jsonl")
          ? [path.join(dir, entry.name)]
          : []
    )
    .sort();
}

interface Leftover {
  readonly pid: number;
  readonly marked: boolean;
  readonly ancestorMarked: boolean;
  readonly command: string;
}

function readLeftovers(file: string): Leftover[] {
  return readFileSync(file, "utf8")
    .split("\n")
    .filter((line) => line !== "")
    .map((line) => {
      const [pid = "", , , marked = "", ancestorMarked = "", ...command] = line.split("\t");
      return {
        pid: Number(pid),
        marked: marked === "1",
        ancestorMarked: ancestorMarked === "1",
        command: command.join("\t").trim(),
      };
    });
}

// Whose each process a launch-boundary sweep killed was: the capture's after the capture, since the
// session's sweep has cleared the session's by then; else Oh My Pi's runtime's, the session's (its
// environment or an ancestor's carries the launch's SKILL_SCENARIO_RUN, or a bash or eval call of
// its transcripts ran its command line), or unknown.
export function sweepRecord(
  when: (typeof SWEEP_TIMES)[number],
  runDir: string,
  leftovers: Leftover[],
  captured: boolean
): SweepRecord {
  const calls = transcriptsUnder(path.join(runDir, "sessions")).flatMap((file) =>
    toolCalls(parsedSession(file))
      .filter((call) => call.tool === "bash" || call.tool === "eval")
      .map((call) => ({
        ...call,
        file: path.relative(runDir, file),
        text: stringsOf(call.args).join("\n"),
      }))
  );
  const killed = leftovers.map(({ pid, marked, ancestorMarked, command }) => {
    const owned = (owner: (typeof SWEEP_OWNERS)[number], evidence: string) => ({
      pid,
      command,
      owner,
      evidence,
    });
    if (when === "after-capture" || (when === "stop-run" && captured && !marked && !ancestorMarked))
      return owned(
        "capture",
        "the sweep after the capture found it, once the session's sweep had cleared the session's"
      );
    const helper = OMP_RUNTIME_HELPERS.find((each) => each.command.test(command));
    if (helper !== undefined && (marked || ancestorMarked))
      return owned("omp-runtime", `${helper.helper}, which the launch's Oh My Pi started`);
    if (marked) return owned("session", "its environment carries this launch's SKILL_SCENARIO_RUN");
    if (ancestorMarked)
      return owned("session", "an ancestor's environment carries this launch's SKILL_SCENARIO_RUN");
    const call = command === "" ? undefined : calls.find((each) => each.text.includes(command));
    if (call !== undefined)
      return owned(
        "session",
        `a ${call.tool} call of ${call.file} ran it: ${call.text.split("\n")[0]}`
      );
    return owned(
      "unknown",
      "it traces to no tool call of the session, to Oh My Pi's runtime or to the capture"
    );
  });
  return SweepRecord.parse({ when, killed });
}

function digestTree(dir: string): string {
  const files: string[] = [];
  const walk = (at: string) => {
    for (const entry of readdirSync(at, { withFileTypes: true })) {
      const full = path.join(at, entry.name);
      if (entry.isDirectory()) walk(full);
      else if (entry.isFile()) files.push(full);
    }
  };
  walk(dir);
  const lines = files
    .map((file) => path.relative(path.dirname(dir), file))
    .sort((a, b) =>
      Buffer.from(a) < Buffer.from(b) ? -1 : Buffer.from(a) > Buffer.from(b) ? 1 : 0
    )
    .map((file) => `${sha256Of(path.join(path.dirname(dir), file))}  ${file}\n`);
  return createHash("sha256").update(lines.join("")).digest("hex");
}

function sha256Of(file: string): string {
  return createHash("sha256").update(readFileSync(file)).digest("hex");
}

function numbered(dir: string, prefix: string): string[] {
  return readdirSync(dir)
    .flatMap((name) => {
      const found = new RegExp(`^${prefix}-(\\d+)\\.txt$`).exec(name);
      return found === null ? [] : [{ n: Number(found[1]), name }];
    })
    .sort((a, b) => a.n - b.n)
    .map(({ name }) => readFileSync(path.join(dir, name), "utf8"));
}

// A skill:// read resolves to the profile's installed plugin roots, where the session read it,
// so an artifact-backed label records the shipped bytes rather than the rig checkout's.
function skillFile(read: string, profile: string): string | null {
  const named = /^skill:\/\/([^/]+)(?:\/(.+))?$/.exec(read);
  const candidates =
    named === null
      ? path.isAbsolute(read)
        ? [read]
        : []
      : ["pi-legion", "pi-envoy"].map((plugin) =>
          path.join(profile, plugin, "dist", "skills", named[1] ?? "", named[2] ?? "SKILL.md")
        );
  return candidates.find((file) => statSync(file, { throwIfNoEntry: false })?.isFile()) ?? null;
}

function skillReads(entries: SessionEntry[]): string[] {
  return toolCalls(entries).flatMap((call) => {
    if (call.tool !== "read") return [];
    const target = (call.args as { path?: unknown } | undefined)?.path;
    return typeof target === "string" &&
      (target.startsWith("skill://") || target.includes("/skills/"))
      ? [target]
      : [];
  });
}

function modelEntries(launch: LaunchEntry[], transcript: string): SessionEntry[] {
  return launch.flatMap(({ file, line, entry }): SessionEntry[] => {
    if (file !== path.join("sessions", transcript)) return [];
    const place = { line, type: entry.type, timestamp: entry.timestamp };
    if (entry.type === "model_change")
      return [
        {
          ...place,
          model: entry.model,
          role: entry.role,
          resolvedModelIsFallback: entry.resolvedModelIsFallback,
        },
      ];
    if (entry.type === "thinking_level_change")
      return [{ ...place, thinkingLevel: entry.thinkingLevel, configured: entry.configured }];
    const message = entry.message;
    if (message?.role !== "assistant") return [];
    return [
      {
        ...place,
        message: {
          role: message.role,
          provider: message.provider,
          model: message.model,
          upstreamModel: message.upstreamModel,
          stopReason: message.stopReason,
          content: (message.content ?? []).filter((part) => part.type === "fallback"),
        },
      },
    ];
  });
}

function builtFromLines(file: string, name: string): string[] {
  return readFileSync(file, "utf8")
    .split("\n")
    .filter((line) => line.startsWith(`${name} `))
    .map((line) => line.slice(name.length + 1).trim());
}

export function launchContext(
  runDir: string,
  run: string,
  label: string,
  profile: string,
  work: string,
  harness: string
): ToolGuidanceContext {
  const world = readRunWorld(runDir);
  const builtFrom = path.join(work, "maps", "built-from", run);
  const checkout = readFileSync(path.join(profile, "checkout"), "utf8").trim();
  const sessions = path.join(runDir, "sessions");
  const main = existsSync(sessions)
    ? readdirSync(sessions)
        .filter((name) => name.endsWith(".jsonl"))
        .sort()[0]
    : undefined;
  const entries = main === undefined ? [] : parsedSession(path.join(sessions, main));
  const children = main === undefined ? [] : subagentSessions(runDir, true);
  const launch = launchEntries(runDir);
  const tasks = new Map<string, string>();
  for (const owner of [{ name: "", entries }, ...children]) {
    for (const call of toolCalls(owner.entries)) {
      if (call.tool !== "task") continue;
      const args = call.args as
        | {
            agent?: unknown;
            id?: unknown;
            name?: unknown;
            tasks?: { agent?: unknown; id?: unknown; name?: unknown }[];
          }
        | undefined;
      const assignments = Array.isArray(args?.tasks)
        ? args.tasks
        : args === undefined
          ? []
          : [args];
      for (const each of assignments) {
        const name = each.id ?? each.name;
        const agent = each.agent ?? args?.agent;
        if (typeof name === "string" && typeof agent === "string")
          tasks.set(owner.name === "" ? name : `${owner.name}/${name}`, agent);
      }
    }
  }
  const reads = [
    ...new Set([entries, ...children.map((child) => child.entries)].flatMap(skillReads)),
  ];
  const pane = existsSync(path.join(runDir, "pane.env"))
    ? readFileSync(path.join(runDir, "pane.env"), "utf8")
    : "";
  const paneValue = (name: string) => new RegExp(`^${name}=(.*)$`, "m").exec(pane)?.[1];
  const reviewHead = paneValue("LEGION_REVIEW_HEAD");
  const reviewBase = paneValue("LEGION_REVIEW_BASE");
  const manifest = builtFromLines(builtFrom, "manifest")[0];
  return ToolGuidanceContext.parse({
    run,
    case: world.case,
    label,
    base: {
      commit: builtFromLines(builtFrom, "commit")[0],
      manifest: manifest === undefined || manifest === "none" ? null : manifest,
      files: builtFromLines(builtFrom, "manifest-file").map((line) => {
        const [file = "", sha256 = ""] = line.split(" ");
        return { path: file, sha256 };
      }),
    },
    omp: {
      pin: readFileSync(path.join(profile, "pin"), "utf8").trim(),
      archiveSha256: readFileSync(path.join(profile, "pin-sha256"), "utf8").trim(),
    },
    plugins: ["pi-envoy", "pi-legion"].map((name) => ({
      name,
      sha256: digestTree(path.join(profile, name)),
    })),
    skills: {
      tree: builtFromLines(builtFrom, "skills")[0],
      read: reads.map((read) => {
        const file = skillFile(read, profile);
        return { read, file, sha256: file === null ? null : sha256Of(file) };
      }),
    },
    model: builtFromLines(builtFrom, "model").join(" ") || null,
    thinking: builtFromLines(builtFrom, "thinking").join(" ") || null,
    entries: main === undefined ? [] : modelEntries(launch, main),
    systemPrompt: readFileSync(path.join(runDir, "system-prompt.md"), "utf8"),
    tasks: numbered(runDir, "start"),
    messages: numbered(runDir, "message"),
    review:
      reviewHead === undefined || reviewBase === undefined
        ? null
        : { head: reviewHead, base: reviewBase },
    agents: children.map((child) => {
      const prompt =
        child.entries.find((entry) => entry.message?.role === "user")?.message?.content ?? [];
      const transcript = `${main?.replace(/\.jsonl$/, "")}/${child.name}.jsonl`;
      return {
        transcript,
        agent: tasks.get(child.name) ?? null,
        prompt: prompt.map((part) => part.text ?? "").join(""),
        skills: [...new Set(skillReads(child.entries))],
        entries: modelEntries(launch, transcript),
      };
    }),
    places: {
      run: runDir,
      work,
      harness,
      checkout,
      store: process.env.RT_STORE_DIR || null,
      inputs: (process.env.SKILL_SCENARIOS_TOOL_GUIDANCE_INPUTS ?? "")
        .split(":")
        .filter((each) => each !== ""),
    },
  });
}

const USAGE =
  "usage: tool-guidance.ts cases | launch <case> | k <case> | message <case> [<fixture>] | first-prompt <case> <fixture> <start file> | completion <run dir> [<dispatch url> <token file>] | world <case> <run dir> | world-request <case> <fixture> | standin-issues <fixture> | pull-request <fixture> | capture-commands <fixture> | sweep-record <when> <run dir> <list file> | context <run dir> <run> <label> <profile dir> <work> <harness>";

async function main(argv: string[]): Promise<boolean> {
  const [command, ...rest] = argv;
  const n = rest.length;
  if (command === "cases" && n === 0) {
    for (const kase of TOOL_GUIDANCE_CASES) console.log(`${kase} ${TOOL_GUIDANCE_RUNS}`);
  } else if (command === "launch" && n === 1) {
    const { role, moment } = TOOL_GUIDANCE_LAUNCHES[parseToolGuidanceCase(rest[0] ?? "")];
    console.log(`${role} ${moment}`);
  } else if (command === "phase" && n === 1) {
    const phase = explicitPhase(parseToolGuidanceCase(rest[0] ?? ""));
    if (phase !== undefined) console.log(phase);
  } else if (command === "k" && n === 1) {
    console.log(1 + readCaseManifest(parseToolGuidanceCase(rest[0] ?? "")).messages.length);
  } else if (command === "message" && (n === 1 || n === 2)) {
    const kase = parseToolGuidanceCase(rest[0] ?? "");
    const run = n === 2 ? readRun(rest[1] ?? "") : undefined;
    console.log(
      JSON.stringify(
        caseMessages(kase, run === undefined ? undefined : runWords(run.fixture, run.world))
      )
    );
  } else if (command === "first-prompt" && n === 3) {
    const kase = parseToolGuidanceCase(rest[0] ?? "");
    if (kase !== "c1spec") throw new Error("first-prompt is only defined for c1spec");
    const fixture = readFixture(rest[1] ?? "");
    if (fixture.case !== kase) throw new Error(`the fixture is of ${fixture.case}, not ${kase}`);
    const file = rest[2] ?? "";
    const request = filled(
      TOOL_GUIDANCE_FIRST_REQUEST.c1spec,
      runWords(fixture),
      "c1spec's first prompt"
    );
    const start = readFileSync(file, "utf8");
    const separator = start.endsWith("\n\n") ? "" : start.endsWith("\n") ? "\n" : "\n\n";
    writeFileSync(file, `${start}${separator}${request}`);
  } else if (command === "completion" && (n === 1 || n === 3)) {
    try {
      const end = await c1specCompletion(rest[0] ?? "", rest[1], rest[2]);
      console.log(JSON.stringify(end ?? { reason: null }));
      process.exit(end === undefined ? 1 : 0);
    } catch (error) {
      console.error(`tool-guidance.ts: ${error instanceof Error ? error.message : String(error)}`);
      process.exit(2);
    }
  } else if (command === "world" && n === 2) {
    buildRunWorld(parseToolGuidanceCase(rest[0] ?? ""), rest[1] ?? "");
  } else if (command === "world-request" && n === 2) {
    const kase = parseToolGuidanceCase(rest[0] ?? "");
    const { fixture, world } = readRun(rest[1] ?? "");
    if (fixture.case !== kase)
      throw new Error(`the fixture is of the case ${fixture.case}, not ${kase}`);
    console.log(JSON.stringify(worldRequest(kase, fixture, world)));
  } else if (command === "standin-issues" && n === 1) {
    console.log(JSON.stringify(standinIssues(readFixture(rest[0] ?? ""))));
  } else if (command === "pull-request" && n === 1) {
    const { fixture, world } = readRun(rest[0] ?? "");
    console.log(JSON.stringify(pullRequestRoutes(fixture, world)));
  } else if (command === "capture-commands" && n === 1) {
    const { fixture, world } = readRun(rest[0] ?? "");
    console.log(JSON.stringify(captureCommands(fixture, world)));
  } else if (command === "sweep-record" && n === 3) {
    const [when = "", runDir = "", list = ""] = rest;
    const time = SWEEP_TIMES.find((each) => each === when);
    if (time === undefined)
      throw new Error(`${when} is no sweep's time; they are ${SWEEP_TIMES.join(", ")}`);
    const record = sweepRecord(
      time,
      runDir,
      readLeftovers(list),
      existsSync(path.join(runDir, "capture"))
    );
    mkdirSync(path.join(runDir, "sweeps"), { recursive: true });
    writeFileSync(path.join(runDir, "sweeps", `${time}.json`), `${JSON.stringify(record)}\n`);
    for (const each of record.killed) console.log(`${each.owner}\t${each.pid}\t${each.command}`);
  } else if (command === "context" && n === 6) {
    const [runDir = "", run = "", label = "", profile = "", work = "", harness = ""] = rest;
    const context = launchContext(runDir, run, label, profile, work, harness);
    writeFileSync(path.join(runDir, "context.json"), `${JSON.stringify(context)}\n`);
  } else return false;
  return true;
}

if (import.meta.main) {
  try {
    if (!(await main(Bun.argv.slice(2)))) {
      console.error(USAGE);
      process.exit(2);
    }
  } catch (error) {
    console.error(`tool-guidance.ts: ${error instanceof Error ? error.message : String(error)}`);
    process.exit(1);
  }
}
