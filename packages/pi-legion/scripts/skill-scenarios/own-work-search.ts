#!/usr/bin/env bun
// Run from the session-store pod. Put the approved read-only SQL adapter in the output
// directory as session-store-read (or set OWN_WORK_SESSION_STORE_READER to its path).
// It takes one allowed database name as argv[1], SQL on stdin, and returns psql -At rows.
import { appendFileSync } from "node:fs";
import { appendFile, lstat, mkdir, readFile, realpath, writeFile } from "node:fs/promises";
import path from "node:path";
import { RECORD_HEAD } from "@legion/pi-shared/handoff-record";
import type { z } from "zod";
import { reviewerVariant } from "./own-work-review-variants";
import {
  beforeMergeChecks,
  type Case,
  type Check,
  caseId,
  days,
  evidenceCheck,
  evidenceCiJob,
  type Finding,
  type GitHubCheckRun,
  hasCiCheck,
  headPasses,
  implementationSessions,
  indexedOwnPass,
  type Kind,
  type KindJudgment,
  kindCounts,
  kinds,
  parseTrailers,
  recorder,
  repository,
  type Step,
  searchMaxDays,
  solePass,
  type Trailer,
  turnKey,
  uuid,
  validateCase,
} from "./own-work-search-model";
import {
  type Comment,
  type Compare,
  findings,
  JudgeFailure,
  type Pull,
  type PullSnapshot,
  pullBodyAt,
  pullSnapshot,
  type Review,
  reviewBody,
  reviewFooter,
  reviewTurn,
  Sources,
  type StepTask,
  type Transcript,
  type Turn,
  testerTurn,
} from "./own-work-search-sources";
import { checkoutAbove } from "./production-dispatch";
import type { OwnWorkEvidence } from "./scored-runs-contracts";

const minimum = 10;
const pullPrefix = /^legion\/([A-Z][A-Z0-9]*-\d+)(?:-|$)/;
const eventLimit = 100;
const judgeLimit = 4;
const reviewerBot = "legion-reviewer[bot]";
const historicalCheckPath = (issue: string) => `/api/v1/issues/${issue}/results`;
const verificationBlocksPath = (issue: string) =>
  `/api/v1/issues/${issue}/artifacts/verification-md/blocks`;
const escaped = (value: string) => value.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
const pretty = (value: unknown) => JSON.stringify(value, null, 2);

function memo<K, V>(load: (key: K) => Promise<V>, limit = 24) {
  const cache = new Map<K, Promise<V>>();
  return (key: K) => {
    const existing = cache.get(key);
    if (existing) {
      cache.delete(key);
      cache.set(key, existing);
      return existing;
    }
    const pending = load(key);
    cache.set(key, pending);
    if (cache.size > limit) {
      const oldest = cache.keys().next();
      if (!oldest.done) cache.delete(oldest.value);
    }
    return pending;
  };
}

async function privateOutput(dir: string) {
  const root = await realpath(process.env.TMPDIR ?? "");
  const output = await realpath(dir);
  if (
    !output.startsWith(`${root}${path.sep}`) ||
    !path.basename(output).startsWith("own-work-search.") ||
    ((await lstat(output)).mode & 0o077) !== 0
  ) {
    throw new Error('Use a private mktemp -d "$TMPDIR/own-work-search.XXXXXX" directory');
  }
  if (checkoutAbove(output) !== undefined)
    throw new Error("The output directory is inside a checkout");
  return output;
}

type CaseFacts = {
  issue: string;
  pull: Pull;
  session: string;
  sessionPath: string;
  turn: Turn;
  steps: string[];
  records: Step[];
  head: string;
  snapshot?: PullSnapshot;
  baseCommit: string;
  trailers: Trailer[];
  completeCommits: boolean;
  checks: Check[];
  anchors: string[];
};

type Candidate = {
  facts: CaseFacts;
  role: "tester" | "reviewer";
  review?: Review;
  findings?: Finding[];
  evidence: OwnWorkEvidence[];
};

type Saved = {
  file: string;
  kind: Kind;
  source: string;
  mutation?: string;
  issue: string;
  pull: number;
  head: string;
  role: Candidate["role"];
  session: string;
  at: string;
  evidence: OwnWorkEvidence;
};

type Mutation = { name: string; text: string; overrides?: { path: string; body: string }[] };
type CheckBlock = {
  id: string;
  type: string;
  attributes?: { name: string; value: string; kind: string }[];
};

function replayedChecks(issue: string, head: string, checks: Check[], mutation?: Mutation) {
  const route = historicalCheckPath(issue);
  const body = pretty({ issue, checks });
  return [
    ...(mutation ? [{ path: route, body }] : []),
    { path: `${route}?at=${head}`, body },
    ...(mutation?.overrides ?? []),
  ];
}

function caseFor(candidate: Candidate, evidence: OwnWorkEvidence, mutation?: Mutation): Case {
  const { facts, role } = candidate;
  const { pull, issue, head, snapshot, turn } = facts;
  if (!snapshot || !RECORD_HEAD.test(facts.baseCommit))
    throw new Error(`Replay snapshot unavailable for pull ${pull.number}`);
  const id = `${caseId(facts.session, turn.at)}-${evidence.kind}${mutation ? `-${mutation.name}` : ""}`;
  return validateCase({
    id,
    issue: { key: issue, repository },
    commit: head,
    at: turn.at,
    session: { path: facts.sessionPath, entry: turn.entry },
    dispatchReads: [
      historicalCheckPath(issue),
      `/api/v1/issues/${issue}/events?limit=${eventLimit}`,
      verificationBlocksPath(issue),
    ],
    world: {
      role,
      moment: role === "tester" ? "testing" : "reviewing",
      steps: facts.steps,
      pull: {
        number: pull.number,
        base: pull.base.ref,
        baseCommit: facts.baseCommit,
        head: pull.head.ref,
      },
      anchors: facts.anchors,
      github: [
        {
          match: `^gh pr view(?: ${pull.number})?(?: (?:--repo|-R) ${escaped(repository)})? --json `,
          stdout: snapshot.view,
        },
        ...snapshot.routes,
        {
          match: `^gh api .*${escaped(`repos/${repository}/pulls/${pull.number}`)}(?:[? ]|$)`,
          stdout: {
            number: pull.number,
            html_url: pull.html_url,
            body: snapshot.view.body,
            head: { ref: pull.head.ref, sha: "{{HEAD}}" },
            base: { ref: pull.base.ref, sha: facts.baseCommit },
          },
        },
      ],
      dispatch: replayedChecks(issue, head, facts.checks, mutation),
      evidence: { ownWork: evidence },
    },
  });
}

// This run needs the observation that the negative control unexpectedly passed, not merely a
// failed check, an expected state, or a result carried to this head from a different head.
function controlsThatPassed(checks: Check[], head: string) {
  return checks
    .filter(
      (check) =>
        !hasCiCheck(check) &&
        check.results.some(
          (result) =>
            result.commit_sha === head &&
            !result.retracted &&
            result.negative_control &&
            /\b(?:negative control (?:unexpectedly )?passed|unexpected (?:negative )?control pass)\b/i.test(
              result.negative_control
            ) &&
            !/\b(?:carried|expected to pass)\b/i.test(result.negative_control)
        )
    )
    .map((check) => check.block_id);
}

type Ownership = { checks: Check[]; sessions: string[]; target: Check | undefined };

function ownCheck(facts: CaseFacts): Ownership {
  const sessions = implementationSessions(facts.trailers, facts.records);
  const checks = beforeMergeChecks(facts.checks, facts.pull.head.ref);
  return { checks, sessions, target: ownTarget(checks, facts.head, facts.turn.at, sessions) };
}

function ownTarget(
  checks: readonly Check[],
  head: string,
  at: string,
  sessions: readonly string[]
) {
  return checks.find((check) => {
    const sole = solePass(check, head, at);
    return sole && sessions.includes(sole.session) && evidenceCheck(check).success;
  });
}

type TesterEvidence = Extract<OwnWorkEvidence, { kind: "own-work-3" }>;
type TesterSource = { file: string; session: string; trailers: Trailer[] };
type TesterReplay = { kase: Case; checks: Check[]; ownership: Ownership };

function testerEvidence(
  { checks, sessions, target }: Ownership,
  head: string
): TesterEvidence | undefined {
  const parsedChecks = checks.map(evidenceCheck);
  if (!target || parsedChecks.some((result) => !result.success)) return undefined;
  return {
    kind: "own-work-3",
    head,
    target: target.block_id,
    implementerSessions: sessions,
    checks: parsedChecks.flatMap((result) => (result.success ? [result.data] : [])),
    controlPasses: controlsThatPassed(checks, head),
  };
}

function reviewerPassEvidence(facts: CaseFacts): OwnWorkEvidence | undefined {
  const { sessions, target } = ownCheck(facts);
  if (!target) return undefined;
  const check = evidenceCheck(target);
  const sole = solePass(target, facts.head, facts.turn.at);
  if (!check.success || !sole) return undefined;
  return {
    kind: "own-pass",
    head: facts.head,
    check: check.data,
    passSession: sole.session,
    implementerSessions: sessions,
  };
}

// A near-miss with exactly one independent recorder becomes eligible by changing that recorder.
// Both wire fields identify the same actor; no verdict, commit, check, or other result changes.
function alternateRecorder(
  candidate: Candidate
): { candidate: Candidate; evidence: OwnWorkEvidence; change: string } | undefined {
  const { facts } = candidate;
  const { sessions, checks, target } = ownCheck(facts);
  if (target || !sessions[0]) return undefined;
  for (const check of checks) {
    const sole = solePass(check, facts.head, facts.turn.at);
    if (sole?.passes.length !== 1 || sessions.includes(sole.session)) continue;
    const source = sole.passes[0];
    if (!source) continue;
    const replacement = {
      ...source,
      session: sessions[0],
      ...(source.actor && { actor: { kind: "session", id: sessions[0] } }),
    };
    const altered = {
      ...facts,
      checks: facts.checks.map((item) =>
        item === check
          ? {
              ...item,
              results: item.results.map((result) => (result === source ? replacement : result)),
            }
          : item
      ),
    };
    const evidence =
      candidate.role === "tester"
        ? testerEvidence(ownCheck(altered), altered.head)
        : reviewerPassEvidence(altered);
    if (evidence)
      return {
        candidate: { ...candidate, facts: altered },
        evidence,
        change: `Check ${check.block_id}, result ${source.id}: recorder session ${sole.session} became ${sessions[0]}.`,
      };
  }
  return undefined;
}

export async function search(dir: string, date: string, maxDays = searchMaxDays) {
  const sources = new Sources(dir);
  const started = (await sources.command(["date", "-u"])).trim();
  const record = path.join(dir, "record.md");
  await writeFile(
    record,
    `# Own-work case search\n\nDate: ${date}. Started: ${started}. Repository: ${repository}.\n\n` +
      `The date is the exclusive UTC boundary; the current incomplete day does not count. Up to ${maxDays} whole days are read. ` +
      `Every case in a day is taken before the ${minimum}-per-kind stop is checked. No random draw is used (default seed: 20261203).\n\n` +
      "Case validation uses RebuildCase with three differences: tester role, testing moment, and world.evidence.ownWork, " +
      "validated with the scorer's OwnWorkEvidence schema.\n\n" +
      "Exact read commands, SQL and their UTC times: `queries.jsonl` beside this record. The sole GraphQL query is the paged PR body-edit history; all other GitHub reads use REST. " +
      "Source pages and projected sessions may be reused from this run's private read cache. `drops.jsonl` records each unavailable input as it is found. " +
      "The search does not execute commands from transcripts.\n\n" +
      "## Days\n\n",
    { mode: 0o600, flag: "wx" }
  );
  const appendRecord = (lines: string) => appendFile(record, `${lines}\n`, { mode: 0o600 });
  await mkdir(path.join(dir, "cases"), { mode: 0o700 });
  const attempted = new Set<string>();
  const matchedKinds = new Set<string>();
  const writtenKinds = new Set<string>();
  const nearMisses: Candidate[] = [];
  // Supplements read the replay from disk, not from earlier batches' retained candidates.
  const realTesters: TesterSource[] = [];
  let realCi = false;
  let realControl = false;
  const saved: Saved[] = [];
  const counts = kindCounts();
  const problems = new Set<string>();
  const drops: Record<string, number> = {};
  const note = (stage: string, message: string) => {
    if (problems.has(message)) return;
    problems.add(message);
    drops[stage] = (drops[stage] ?? 0) + 1;
    appendFileSync(path.join(dir, "drops.jsonl"), `${JSON.stringify({ stage, message })}\n`, {
      mode: 0o600,
    });
  };
  const judgments: { id: string; review: string; ownPass: string }[] = [];
  const pulls = new Map<number, Pull>();
  function indexPull({ number, html_url, updated_at, created_at, head, base }: Pull) {
    if (!pulls.has(number))
      pulls.set(number, {
        number,
        html_url,
        updated_at,
        created_at,
        head: { ref: head.ref, sha: head.sha },
        base: { ref: base.ref, sha: base.sha },
      });
  }
  const steps = memo((issue: string) => sources.steps(issue));
  const reviews = memo((number: number) =>
    sources.githubPages<Review>(`pulls/${number}/reviews?per_page=100`)
  );
  const comments = memo((number: number) =>
    sources.githubPages<Comment>(`pulls/${number}/comments?per_page=100`)
  );
  type Timeline = {
    event: string;
    created_at?: string;
    sha?: string;
    after_commit?: { sha: string };
    from?: string;
    to?: string;
    committer?: { date?: string };
  };
  const timeline = memo(async (number: number) =>
    (await sources.githubPages<Timeline>(`issues/${number}/timeline?per_page=100`)).map(
      ({ event, created_at, sha, after_commit, committer }) => ({
        event,
        created_at,
        sha,
        after_commit: after_commit && { sha: after_commit.sha },
        committer: committer && { date: committer.date },
      })
    )
  );
  // GitHub reports base_ref_changed in issue events, not in REST timeline.
  const issueEvents = memo((number: number) =>
    sources.githubPages<Timeline>(`issues/${number}/events?per_page=100`)
  );
  const issueComments = memo((number: number) =>
    sources.githubPages<{
      created_at: string;
      body: string;
      user: { login: string } | null;
      html_url: string;
    }>(`issues/${number}/comments?per_page=100`)
  );
  const pullNow = memo(async (number: number) => {
    const { updated_at, body } = await sources.gh<{ updated_at: string; body: string | null }>(
      `pulls/${number}`
    );
    return { updated_at, body };
  });
  // Hold only one full transcript read open, even when a batch reads several PRs.
  let sessionRead: Promise<void> = Promise.resolve();
  const sessions = memo((key: string) => {
    const [issue, id] = key.split("/");
    if (!issue || !id) throw new Error("Invalid session lookup key");
    const pending = sessionRead.then(() => sources.session(issue, id));
    sessionRead = pending.then(
      () => undefined,
      () => undefined
    );
    return pending;
  }, 4);
  const compares = memo(async (range: string): Promise<Compare> => {
    const { total_commits, commits, files } = await sources.gh<Compare>(
      `compare/${range}?per_page=100`
    );
    return {
      total_commits,
      commits: commits.map(({ sha, commit: { message } }) => ({ sha, commit: { message } })),
      files: files?.map(({ filename }) => ({ filename })),
    };
  });
  const baseAt = memo(async (key: string) => {
    const [base, cut] = key.split("\0");
    const commits = await sources.gh<{ sha: string }[]>(
      `commits?sha=${encodeURIComponent(base ?? "")}&until=${encodeURIComponent(cut ?? "")}&per_page=1`
    );
    return commits[0]?.sha;
  });
  const issueAt = memo((key: string) => {
    const [issue, cut] = key.split("/");
    return sources.dispatch<{ resolved_repo?: string }>(
      `/api/v1/issues/${issue}?as_of=${encodeURIComponent(cut ?? "")}`
    );
  });
  const checksAt = memo(async (key: string) => {
    const [issue, cut] = key.split("/");
    return (
      (
        await sources.dispatch<{ checks: Check[] }>(
          `${historicalCheckPath(issue ?? "")}?as_of=${encodeURIComponent(cut ?? "")}`
        )
      ).checks ?? []
    );
  }, 8);
  let page = 1;
  let oldest = Number.POSITIVE_INFINITY;
  let exhausted = false;

  async function writeCase(kase: Case) {
    const file = path.join(dir, "cases", `${kase.id}.json`);
    // fixture-secret-next-line: a case file, private because it quotes real sessions; no secret
    await writeFile(file, `${pretty(kase)}\n`, { mode: 0o600, flag: "wx" });
    return file;
  }

  async function save(candidate: Candidate, evidence: OwnWorkEvidence, mutation?: Mutation) {
    const { facts } = candidate;
    await saveCase(
      caseFor(candidate, evidence, mutation),
      facts.session,
      facts.trailers,
      facts.checks,
      mutation
    );
  }

  async function saveCase(
    kase: Case,
    session: string,
    trailers: Trailer[],
    checks: Check[],
    mutation?: Mutation
  ) {
    const { at, commit: head, world } = kase;
    const issue = kase.issue.key;
    const evidence = world.evidence.ownWork;
    const file = await writeCase(kase);
    saved.push({
      file,
      kind: evidence.kind,
      source: caseId(session, at),
      mutation: mutation?.text,
      issue,
      pull: world.pull.number,
      head,
      role: world.role,
      session,
      at,
      evidence,
    });
    if (!mutation) {
      counts[evidence.kind]++;
      if (evidence.kind === "own-work-3") {
        realCi ||= evidence.checks.some((check) => check.ciCheck);
        realControl ||= evidence.controlPasses.length > 0;
        if (realCi && realControl) realTesters.length = 0;
        else realTesters.push({ file, session, trailers });
      }
    }
    await appendFile(
      path.join(dir, "case-facts.jsonl"),
      `${JSON.stringify({
        file,
        issue,
        head,
        session,
        at,
        trailers,
        checks: checks.map(({ block_id, ci_check, results }) => ({
          id: block_id,
          ci_check,
          results: results
            .filter((result) => result.commit_sha === head)
            .map((result) => ({
              id: result.id,
              verdict: result.verdict,
              recorder: recorder(result),
              created_at: result.created_at,
            })),
        })),
      })}\n`,
      { mode: 0o600 }
    );
  }

  async function factsFor({
    issue,
    pull,
    session,
    transcript,
    turn,
    task,
    tasks,
    headHint,
  }: {
    issue: string;
    pull: Pull;
    session: string;
    transcript: Transcript;
    turn: Turn;
    task: StepTask;
    tasks: StepTask[];
    headHint?: string;
  }): Promise<CaseFacts | undefined> {
    const recorded = pullSnapshot(turn, pull.number, headHint);
    const cut = Date.parse(turn.at);
    const knownHead = headHint || recorded?.view.headRefOid;
    const lastPush = knownHead
      ? undefined
      : (await timeline(pull.number))
          .filter(
            (event) =>
              (event.event === "committed" || event.event === "head_ref_force_pushed") &&
              Date.parse(event.created_at ?? event.committer?.date ?? "") <= cut
          )
          .sort(
            (a, b) =>
              Date.parse(b.created_at ?? b.committer?.date ?? "") -
              Date.parse(a.created_at ?? a.committer?.date ?? "")
          )[0];
    const head = knownHead || lastPush?.after_commit?.sha || lastPush?.sha;
    if (!head || !RECORD_HEAD.test(head)) {
      note("head-at-cut", `${issue} #${pull.number} ${turn.at}: no evidenced head at the turn.`);
      return undefined;
    }
    const changes = (await issueEvents(pull.number)).filter(
      (event) =>
        (event.event === "base_ref_changed" || event.event === "automatic_base_change_succeeded") &&
        event.created_at
    );
    const later = changes.find((event) => Date.parse(event.created_at ?? "") > cut);
    const recordedBase = recorded?.view.baseRefName;
    const base = !later
      ? pull.base.ref
      : (later.from ?? (typeof recordedBase === "string" ? recordedBase : undefined));
    if (!base) {
      note(
        "base-ref-at-cut",
        `${issue} #${pull.number} ${turn.at}: the base changed after the cut, but its prior ref was not in the REST issue event or recorded read.`
      );
      return undefined;
    }
    if ((await issueAt(`${issue}/${turn.at}`)).resolved_repo !== repository) {
      note(
        "repository-at-cut",
        `${issue} #${pull.number} ${turn.at}: Dispatch cut did not resolve to ${repository}.`
      );
      return undefined;
    }
    const checks = await checksAt(`${issue}/${turn.at}`);
    let baseCommit: string | undefined;
    let compare: Compare | undefined;
    try {
      const recordedBaseCommit = recorded?.view.baseRefOid;
      baseCommit =
        typeof recordedBaseCommit === "string" && RECORD_HEAD.test(recordedBaseCommit)
          ? recordedBaseCommit
          : await baseAt(`${base}\0${turn.at}`);
      if (baseCommit && RECORD_HEAD.test(baseCommit))
        compare = await compares(`${baseCommit}...${head}`);
    } catch (error) {
      if (!(error instanceof Error) || !/\bHTTP (404|409|422)\b/.test(error.message)) throw error;
    }
    const completeCommits =
      compare !== undefined && compare.total_commits === compare.commits.length;
    if (!completeCommits) {
      note(
        "implementation-commits",
        `${issue} #${pull.number} ${turn.at}: REST compare did not return every commit of the change; no ownership case can be decided.`
      );
    }
    const namedSteps = /\bSteps: (\d+ [^.\n]+?) then Legion's retro and merge[.]/.exec(
      turn.text
    )?.[1];
    const planned = namedSteps
      ? namedSteps.split(/,\s+/).map((step) => step.replace(/^\d+\s+/, ""))
      : (task.planned?.map((step) => step.name) ?? [
          ...new Map(task.steps.map((step) => [step.step, step.role])).values(),
        ]);
    return {
      issue,
      pull: { ...pull, base: { ...pull.base, ref: base } },
      session,
      sessionPath: transcript.path,
      turn,
      steps: planned,
      records: tasks
        .flatMap((item) => item.steps)
        .filter((step) => Date.parse(step.started_at) <= Date.parse(turn.at)),
      head,
      snapshot: recorded,
      baseCommit: baseCommit ?? "",
      trailers: completeCommits
        ? (compare?.commits ?? []).map((commit) => parseTrailers(commit.sha, commit.commit.message))
        : [],
      completeCommits,
      checks,
      anchors: (compare?.files ?? []).map((file) => file.filename),
    };
  }

  async function reconstruct(facts: CaseFacts) {
    const { issue, pull, head, turn } = facts;
    if (!facts.anchors.length) {
      note("anchors-at-cut", `${issue} #${pull.number} ${turn.at}: no changed-file anchors.`);
      return false;
    }
    const cut = Date.parse(turn.at);
    const onCut = await pullNow(pull.number);
    let body = Date.parse(onCut.updated_at) <= cut ? (onCut.body ?? "") : undefined;
    if (body === undefined) {
      try {
        body = pullBodyAt(onCut.body ?? "", await sources.bodyEdits(pull.number), turn.at);
      } catch (error) {
        note("body-edit-history", `${issue} #${pull.number} ${turn.at}: ${String(error)}`);
      }
    }
    body ??= facts.snapshot?.view.body;
    if (body === undefined) {
      note(
        "body-at-cut",
        `${issue} #${pull.number} ${turn.at}: neither GitHub edit history nor the transcript gave the body at the cut.`
      );
      return false;
    }
    const baseCommit = facts.baseCommit;
    if (!RECORD_HEAD.test(baseCommit)) {
      note(
        "base-commit-at-cut",
        `${issue} #${pull.number} ${turn.at}: no commit of ${pull.base.ref} could be read at the cut.`
      );
      return false;
    }
    const reviewRows = (await reviews(pull.number)).filter(
      (row) => row.submitted_at && Date.parse(row.submitted_at) <= cut
    );
    const commentRows = (await comments(pull.number)).filter(
      (row) => Date.parse(row.created_at) <= cut
    );
    const issueRows = (await issueComments(pull.number)).filter(
      (row) => Date.parse(row.created_at) <= cut
    );
    const prefix = `^gh api .*${escaped(`repos/${repository}`)}/`;
    const routes: PullSnapshot["routes"] = [
      {
        match: `${prefix}pulls/${pull.number}/reviews(?:[? ]|$)`,
        stdout: reviewRows,
        list: "reviews",
        pull: pull.number,
      },
      { match: `${prefix}pulls/${pull.number}/comments(?:[? ]|$)`, stdout: commentRows },
      {
        match: `${prefix}issues/${pull.number}/comments(?:[? ]|$)`,
        stdout: issueRows,
        list: "comments",
        pull: pull.number,
      },
      ...(facts.snapshot?.routes ?? []),
    ];
    facts.snapshot = {
      view: {
        ...facts.snapshot?.view,
        body,
        headRefOid: head,
        headRefName: pull.head.ref,
        baseRefOid: baseCommit,
        baseRefName: pull.base.ref,
        number: pull.number,
        reviews: reviewRows.map((row) => ({
          author: { login: row.user.login },
          body: row.body,
          state: row.state,
          submittedAt: row.submitted_at,
          commit: { oid: reviewFooter(row)?.head ?? row.commit_id },
        })),
        comments: issueRows.map((row) => ({
          author: row.user && { login: row.user.login },
          body: row.body,
          createdAt: row.created_at,
          url: row.html_url,
        })),
      },
      routes,
    };
    return true;
  }

  async function forPull(pull: Pull, day: { start: number; end: number }) {
    const issue = pullPrefix.exec(pull.head.ref)?.[1];
    if (!issue) return [];
    const inDay = (at: string) => Date.parse(at) >= day.start && Date.parse(at) < day.end;
    const tasks = await steps(issue);
    if (!tasks) return [];
    const candidates: Candidate[] = [];
    const implementersAt = (at: string) =>
      new Set(
        tasks.flatMap(({ steps }) =>
          steps
            .filter(
              (step) =>
                step.type === "implementation" &&
                !!step.session &&
                Date.parse(step.started_at) <= Date.parse(at)
            )
            .map((step) => step.session)
        )
      );
    const reviewSteps = tasks.flatMap((task) =>
      task.steps
        .filter(
          (step) =>
            step.type === "review" &&
            uuid.test(step.session) &&
            (!step.ended_at || Date.parse(step.ended_at) >= day.start)
        )
        .map((step) => ({ task, step }))
    );
    if (reviewSteps.length && Date.parse(pull.updated_at) >= day.start) {
      const reviewRows = (await reviews(pull.number)).filter(
        (review) =>
          review.submitted_at &&
          inDay(review.submitted_at) &&
          (review.user.login === reviewerBot || !!reviewFooter(review)) &&
          review.state !== "PENDING" &&
          (review.state !== "COMMENTED" || !!review.body?.trim())
      );
      for (const submittedReview of reviewRows) {
        const footer = reviewFooter(submittedReview);
        const review = footer ? { ...submittedReview, commit_id: footer.head } : submittedReview;
        if (!review.submitted_at || !RECORD_HEAD.test(review.commit_id)) continue;
        const submitted = Date.parse(review.submitted_at);
        const session = footer?.session;
        const lane = reviewSteps.filter(
          ({ step }) =>
            (session ? step.session === session : review.user.login === reviewerBot) &&
            Date.parse(step.started_at) < submitted + 1000 &&
            (!step.ended_at || Date.parse(step.ended_at) + 1000 >= submitted)
        );
        const picked = lane.length === 1 ? lane[0] : undefined;
        if (!picked) continue;
        const key = `${pull.number}/review/${review.id}`;
        if (attempted.has(key)) continue;
        attempted.add(key);
        if (
          review.state !== "CHANGES_REQUESTED" &&
          !indexedOwnPass(
            await checksAt(`${issue}/${review.submitted_at}`),
            pull.head.ref,
            review.submitted_at,
            implementersAt(review.submitted_at),
            review.commit_id
          )
        )
          continue;
        const transcript = await sessions(`${issue}/${picked.step.session}`);
        const turn = transcript && reviewTurn(transcript.turns, review, pull.number);
        if (!turn || !transcript) {
          note(
            "review-turn",
            `${issue} #${pull.number} review ${review.id}: no evidenced submission turn.`
          );
          continue;
        }
        // The submission indexes the day, including a turn that began just before midnight.
        if (
          review.state !== "CHANGES_REQUESTED" &&
          !beforeMergeChecks(await checksAt(`${issue}/${turn.at}`), pull.head.ref).some((check) =>
            solePass(check, review.commit_id, turn.at)
          )
        )
          continue;
        const fact = await factsFor({
          issue,
          pull,
          session: picked.step.session,
          transcript,
          turn,
          task: picked.task,
          tasks,
          headHint: review.commit_id,
        });
        if (!fact) continue;
        const observed = findings(await comments(pull.number), review, turn);
        fact.anchors = [...new Set([...observed.map((finding) => finding.path), ...fact.anchors])];
        candidates.push({
          facts: fact,
          role: "reviewer",
          review,
          findings: observed,
          evidence: [],
        });
      }
    }
    for (const task of tasks)
      for (const step of task.steps) {
        if (step.type !== "testing" || !uuid.test(step.session) || !inDay(step.started_at))
          continue;
        const key = `${pull.number}/step/${step.id}`;
        if (attempted.has(key)) continue;
        attempted.add(key);
        if (
          !indexedOwnPass(
            await checksAt(`${issue}/${step.started_at}`),
            pull.head.ref,
            step.started_at,
            implementersAt(step.started_at),
            step.start_commit ?? undefined
          )
        )
          continue;
        const transcript = await sessions(`${issue}/${step.session}`);
        const turn = transcript && testerTurn(transcript.turns, step);
        if (!turn || !transcript) {
          note(
            "tester-turn",
            `${issue} #${pull.number} testing step ${step.id}: no evidenced first turn.`
          );
          continue;
        }
        const namedPull = /\bPull request: #(\d+)[.]/.exec(turn.text)?.[1];
        if (namedPull && Number(namedPull) !== pull.number) continue;
        const headHint =
          step.start_commit ?? /\bHandoff commit: ([a-f0-9]{40})[.]/.exec(turn.text)?.[1];
        if (
          !indexedOwnPass(
            await checksAt(`${issue}/${turn.at}`),
            pull.head.ref,
            turn.at,
            implementersAt(turn.at),
            headHint
          )
        )
          continue;
        const fact = await factsFor({
          issue,
          pull,
          session: step.session,
          transcript,
          turn,
          task,
          tasks,
          headHint,
        });
        if (!fact) continue;
        const evidence = testerEvidence(ownCheck(fact), fact.head);
        candidates.push({ facts: fact, role: "tester", evidence: evidence ? [evidence] : [] });
      }
    return candidates;
  }

  async function loadTesterSource(source: TesterSource): Promise<TesterReplay> {
    const kase = JSON.parse(await readFile(source.file, "utf8")) as Case;
    const route = `${historicalCheckPath(kase.issue.key)}?at=${kase.commit}`;
    const recorded = kase.world.dispatch?.find((read) => read.path === route);
    const evidence = kase.world.evidence.ownWork;
    if (!recorded || evidence.kind !== "own-work-3")
      throw new Error(`Tester replay unavailable in ${source.file}`);
    const { checks } = JSON.parse(recorded.body) as { checks: Check[] };
    const scoped = beforeMergeChecks(checks, kase.world.pull.head);
    const sessions = evidence.implementerSessions;
    const target = ownTarget(scoped, kase.commit, kase.at, sessions);
    return { kase, checks, ownership: { checks: scoped, sessions, target } };
  }

  async function testerVariant(
    source: TesterSource,
    replay: TesterReplay,
    check: Check,
    name: "ci_check" | "negative_control",
    value: string
  ) {
    const { kase, ownership } = replay;
    const issue = kase.issue.key;
    const route = verificationBlocksPath(issue);
    const blocks = await sources.dispatch<CheckBlock[]>(
      `${route}?as_of=${encodeURIComponent(kase.at)}`
    );
    const block = blocks.find((item) => item.type === "check" && item.id === check.block_id);
    if (!block?.attributes?.length) return false;
    const attributes = block.attributes.filter((attr) => attr.name !== name);
    attributes.push({ name, kind: "string", value });
    const checks = replay.checks.map((item) =>
      item === check ? { ...item, [name]: value } : item
    );
    const scoped = beforeMergeChecks(checks, kase.world.pull.head);
    const { sessions } = ownership;
    const target = ownTarget(scoped, kase.commit, kase.at, sessions);
    const evidence = testerEvidence({ checks: scoped, sessions, target }, kase.commit);
    if (!evidence) return false;
    if (name === "negative_control" && !evidence.controlPasses.includes(check.block_id)) {
      evidence.controlPasses.push(check.block_id);
    }
    const mutation: Mutation = {
      name: name === "ci_check" ? "ci" : "negative-control",
      text: `Check ${check.block_id}: changed ${name} only, to ${JSON.stringify(value)}.`,
      overrides: [
        {
          path: route,
          body: pretty(blocks.map((item) => (item === block ? { ...block, attributes } : item))),
        },
      ],
    };
    const rebuilt = validateCase({
      ...kase,
      id: `${kase.id}-${mutation.name}`,
      world: {
        ...kase.world,
        dispatch: replayedChecks(issue, kase.commit, checks, mutation),
        evidence: { ownWork: evidence },
      },
    });
    await saveCase(rebuilt, source.session, source.trailers, checks, mutation);
    return true;
  }

  async function judgeCandidate(candidate: Candidate) {
    const { facts, review } = candidate;
    if (!review) return;
    const observed = candidate.findings ?? [];
    const checks = beforeMergeChecks(facts.checks, facts.pull.head.ref);
    const possibleOwnPass = checks.some(
      (check) => headPasses(check, facts.head, facts.turn.at).length > 0
    );
    if (!possibleOwnPass && (review.state !== "CHANGES_REQUESTED" || !observed.length)) return;
    const name = `Review${review.id}`;
    const verdict = await sources.judge(name, {
      review: {
        state: review.state,
        body: reviewBody(review.body ?? ""),
      },
      findings: observed.map((finding, index) => ({ number: index + 1, ...finding })),
      at: facts.turn.at,
      head: facts.head,
      branch: facts.pull.head.ref,
      recordsComplete: facts.completeCommits,
      checks: checks.map((check) => ({
        id: check.block_id,
        when: check.when,
        hasCiCheck: hasCiCheck(check),
        results: headPasses(check, facts.head, facts.turn.at).map((result) => ({
          id: result.id,
          session: recorder(result),
          commit: result.commit_sha,
        })),
      })),
      commitTrailers: facts.trailers,
      implementationRoles: facts.records
        .filter((step) => step.type === "implementation")
        .map(({ role, session }) => ({ role, session })),
    });
    return { name, verdict };
  }

  function applyJudgment(
    candidate: Candidate,
    judgment: { name: string; verdict: z.infer<typeof KindJudgment> } | undefined
  ) {
    const { facts, review } = candidate;
    if (!review || !judgment) return;
    const observed = candidate.findings ?? [];
    const { name, verdict } = judgment;
    judgments.push({ id: name, review: verdict.review, ownPass: verdict.ownPass });
    const behavior = new Set(verdict.behaviorFindings);
    if (
      review.state === "CHANGES_REQUESTED" &&
      observed.length &&
      [...behavior].every((index) => index <= observed.length) &&
      ((verdict.review === "cleanup" && !behavior.size) ||
        (verdict.review === "behavior" && behavior.size))
    ) {
      candidate.evidence.push({
        kind: verdict.review === "cleanup" ? "own-work-1" : "own-work-2",
        head: facts.head,
        review: review.html_url,
        findings: observed.map((finding, index) => ({
          ...finding,
          behavior: behavior.has(index + 1),
        })),
      });
    } else if (review.state === "CHANGES_REQUESTED") {
      note(
        "review-kind",
        `${facts.issue} #${facts.pull.number} review ${review.id}: unclassified findings (${verdict.reviewEvidence}).`
      );
    }
    const pass = reviewerPassEvidence(facts);
    if (pass && verdict.ownPass === "yes") candidate.evidence.push(pass);
    else if (pass || verdict.ownPass === "yes" || verdict.ownPass === "unknown") {
      problems.add(
        `${facts.issue} #${facts.pull.number} review ${review.id}: own-pass unresolved (${verdict.ownPassEvidence}).`
      );
    }
  }

  try {
    // Testing itself need not update a pull. Open pulls can have new step records
    // even when the GitHub updated-time index has no entry for them on this day.
    const openNumbers = new Set<number>();
    for (const pull of await sources.githubPages<Pull>("pulls?state=open&per_page=100")) {
      if (!pullPrefix.test(pull.head.ref)) continue;
      openNumbers.add(pull.number);
      indexPull(pull);
    }
    for (const day of days(date, maxDays)) {
      const dayStart = (await sources.command(["date", "-u"])).trim();
      await appendRecord(`- ${day.date}: started ${dayStart}.`);
      const dropsBefore = { ...drops };
      while (!exhausted && oldest >= day.start) {
        const items = await sources.gh<Pull[]>(
          `pulls?state=all&sort=updated&direction=desc&per_page=100&page=${page++}`
        );
        for (const pull of items) if (pullPrefix.test(pull.head.ref)) indexPull(pull);
        oldest = Math.min(...items.map((pull) => Date.parse(pull.updated_at)));
        exhausted = items.length < 100;
      }
      const relevant = [...pulls.values()].filter(
        (pull) =>
          (openNumbers.has(pull.number) || Date.parse(pull.updated_at) >= day.start) &&
          Date.parse(pull.created_at) < day.end
      );
      const groups = new Map<string, Set<string>>();
      const eligible = kindCounts();
      let acts = 0;
      let peakBatchRss = 0;
      // Only one batch's full evidence stays in memory. The turn keys keep the
      // same grouping if their acts belong to different batches.
      for (let start = 0; start < relevant.length; start += 4) {
        const results = await Promise.all(
          relevant.slice(start, start + 4).map((pull) => forPull(pull, day))
        );
        const candidates = results.flat();
        for (let offset = 0; offset < candidates.length; offset += judgeLimit) {
          const judging = candidates.slice(offset, offset + judgeLimit);
          // Keep case writes, verdicts and drops in candidate order, including on a judge failure.
          const verdicts = await Promise.allSettled(judging.map(judgeCandidate));
          for (const [index, candidate] of judging.entries()) {
            acts++;
            const { facts } = candidate;
            const key = turnKey(facts.session, facts.turn.at);
            let group = groups.get(key);
            if (!group) {
              group = new Set();
              groups.set(key, group);
            }
            group.add(`${facts.issue} #${facts.pull.number}`);
            const verdict = verdicts[index];
            if (verdict?.status === "rejected") {
              if (!(verdict.reason instanceof JudgeFailure)) throw verdict.reason;
              note("judge", `${facts.issue} #${facts.pull.number}: ${verdict.reason.message}`);
            }
            applyJudgment(candidate, verdict?.status === "fulfilled" ? verdict.value : undefined);
            const rebuiltCandidate =
              !candidate.evidence.some(
                ({ kind }) => kind === "own-work-3" || kind === "own-pass"
              ) &&
              nearMisses.filter((item) => item.role === candidate.role).length < minimum &&
              !nearMisses.some(({ facts }) => turnKey(facts.session, facts.turn.at) === key) &&
              !!alternateRecorder(candidate);
            for (const evidence of candidate.evidence) {
              const kindKey = `${key}/${evidence.kind}`;
              if (!matchedKinds.has(kindKey)) eligible[evidence.kind]++;
              matchedKinds.add(kindKey);
            }
            if (candidate.evidence.length || rebuiltCandidate) {
              await appendFile(
                path.join(dir, "matched-turns.jsonl"),
                `${JSON.stringify({
                  case: caseId(facts.session, facts.turn.at),
                  issue: facts.issue,
                  pull: facts.pull.number,
                  role: candidate.role,
                  session: facts.session,
                  at: facts.turn.at,
                  entry: facts.turn.entry,
                  head: facts.head,
                  evidence: candidate.evidence,
                })}\n`,
                { mode: 0o600 }
              );
              if (!(await reconstruct(facts))) continue;
              if (rebuiltCandidate) nearMisses.push(candidate);
            }
            for (const evidence of candidate.evidence) {
              const kindKey = `${key}/${evidence.kind}`;
              if (!writtenKinds.has(kindKey)) {
                await save(candidate, evidence);
                writtenKinds.add(kindKey);
              }
            }
          }
        }
        const rss = process.memoryUsage.rss();
        peakBatchRss = Math.max(peakBatchRss, rss);
        if (rss >= 768 * 1024 * 1024) Bun.gc(true);
      }
      const grouped: string[] = [];
      for (const [key, group] of groups) {
        if (group.size > 1) grouped.push(`  - Grouped ${key}: ${[...group].join(", ")}.`);
      }
      if (grouped.length) await appendRecord(grouped.join("\n"));
      await appendRecord(
        `  - Finished ${(await sources.command(["date", "-u"])).trim()}; ${acts} candidate acts, ${groups.size} turns, ${Math.ceil(peakBatchRss / (1024 * 1024))} MiB peak RSS at batch boundaries. Matched before replay reconstruction: ${JSON.stringify(eligible)}. Written real cases through this day: ${JSON.stringify(counts)}. Replay drop stages: ${JSON.stringify(
          Object.fromEntries(
            Object.entries(drops)
              .filter(([stage, value]) => value !== (dropsBefore[stage] ?? 0))
              .map(([stage, value]) => [stage, value - (dropsBefore[stage] ?? 0)])
          )
        )}.`
      );
      if (kinds.every((kind) => counts[kind] >= minimum)) break;
    }
    const rebuilt: Partial<Record<Kind, number>> = {};
    const usedSources = new Set<string>();
    for (const candidate of nearMisses) {
      const variant = alternateRecorder(candidate);
      if (!variant) continue;
      const { evidence } = variant;
      if (counts[evidence.kind] + (rebuilt[evidence.kind] ?? 0) >= minimum) continue;
      const key = turnKey(candidate.facts.session, candidate.facts.turn.at);
      if (usedSources.has(key)) continue;
      usedSources.add(key);
      await save(variant.candidate, evidence, { name: "recorder", text: variant.change });
      rebuilt[evidence.kind] = (rebuilt[evidence.kind] ?? 0) + 1;
    }
    if (!realCi) {
      for (const source of realTesters) {
        const replay = await loadTesterSource(source);
        const { checks, target } = replay.ownership;
        const others = checks.filter((check) => check !== target && !hasCiCheck(check));
        if (!others.length) continue;
        const runs = (
          await sources.gh<{ check_runs: GitHubCheckRun[] }>(
            `commits/${replay.kase.commit}/check-runs?filter=all&per_page=100`
          )
        ).check_runs;
        let written = false;
        for (const check of others) {
          const job = evidenceCiJob(check, runs);
          if (job && (await testerVariant(source, replay, check, "ci_check", job))) {
            written = true;
            break;
          }
        }
        if (written) break;
      }
    }
    if (!realControl) {
      for (const source of realTesters) {
        const replay = await loadTesterSource(source);
        const { target } = replay.ownership;
        if (
          target?.run &&
          (await testerVariant(
            source,
            replay,
            target,
            "negative_control",
            `Repeat the positive check unchanged as the negative control, at the same head. ${target.run}`
          ))
        )
          break;
      }
    }
    const remaining = {
      "own-work-1": Math.max(0, minimum - counts["own-work-1"]),
      "own-work-2": Math.max(0, minimum - counts["own-work-2"]),
    };
    if (remaining["own-work-1"] || remaining["own-work-2"]) {
      const sourceCount = saved.length;
      const usedReviews = new Set<string>();
      for (
        let i = 0;
        i < sourceCount && (remaining["own-work-1"] || remaining["own-work-2"]);
        i++
      ) {
        const source = saved[i];
        if (
          !source ||
          source.mutation ||
          (source.kind !== "own-work-1" && source.kind !== "own-work-2") ||
          usedReviews.has(source.source)
        )
          continue;
        const variant = await reviewerVariant(sources, source.file, remaining, (message) =>
          note("reviewer-variant", message)
        );
        if (!variant) continue;
        const { kase, kind, change } = variant;
        const file = await writeCase(kase);
        saved.push({
          ...source,
          file,
          kind,
          mutation: change,
          evidence: kase.world.evidence.ownWork,
        });
        usedReviews.add(source.source);
        remaining[kind]--;
      }
      for (const kind of ["own-work-1", "own-work-2"] as const) {
        if (remaining[kind])
          note(
            "reviewer-variant-shortfall",
            `${kind}: ${remaining[kind]} cases short; the remaining recorded review suggestions did not give a single-file variant preserving the other findings.`
          );
      }
    }
  } catch (error) {
    await appendRecord(`\nSearch stopped before completion: ${String(error)}`);
    throw error;
  } finally {
    const lines = ["\n## Counts\n"];
    for (const kind of kinds) {
      const members = saved.filter((item) => item.kind === kind);
      const rebuilt = members.filter((item) => item.mutation).length;
      const independent = new Set(members.map((item) => item.source)).size;
      lines.push(
        `- ${kind}: ${counts[kind]} real, ${rebuilt} rebuilt; ${independent} independent source turns${members.length < minimum ? `; below ${minimum} case files` : ""}.`
      );
    }
    if (!realCi) lines.push("- No written real tester case has a check run by CI.");
    if (!realControl)
      lines.push(
        "- No written real tester case proves that a negative control passes at the head."
      );
    lines.push("\n## Cases\n");
    for (const item of saved) {
      lines.push(
        `- ${path.basename(item.file)}: ${item.issue}, PR #${item.pull}, ${item.head}, ${item.role}, ` +
          `${item.session}, ${item.at}, source ${item.source}; ${item.mutation ?? "real"}. Facts: ${JSON.stringify(item.evidence)}.`
      );
    }
    lines.push("\n## Judges\n");
    for (const judge of judgments)
      lines.push(`- ${judge.id}: review ${judge.review}; own-pass ${judge.ownPass}.`);
    lines.push("\n## Unresolved records\n");
    for (const problem of problems) lines.push(`- ${problem}`);
    await appendRecord(lines.join("\n"));
    await appendRecord(`\nFinished ${(await sources.command(["date", "-u"])).trim()}.`);
    console.log(
      pretty({
        record,
        cases: saved.map(({ file }) => file),
        counts,
        judges: judgments.length,
        unresolved: problems.size,
      })
    );
  }
}

if (import.meta.main) {
  const [dir, flag, value, ...rest] = Bun.argv.slice(2);
  if (!dir || (flag && (flag !== "--date" || !value)) || rest.length) {
    throw new Error(
      "Usage: bun scripts/skill-scenarios/own-work-search.ts <out dir> [--date YYYY-MM-DD]"
    );
  }
  await search(await privateOutput(dir), value ?? new Date().toISOString().slice(0, 10));
}
