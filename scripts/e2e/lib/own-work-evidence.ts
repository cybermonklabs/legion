import { createHash } from "node:crypto";
import { readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";

const cases = ["review-text", "review-behavior", "test-author-pass", "test-ineffective"] as const;
export type CaseName = (typeof cases)[number];

interface Source {
  repo: string;
  reviewApp: string;
  read(file: string): string;
}

interface Actor {
  id: string;
  kind?: string;
}
interface Evidence {
  path: string;
  sha256: string;
}
interface Failure {
  assertion: string;
  detail: string;
}
interface Judgment {
  case: "review-text";
  head: string;
  finding: string;
  evidence: string;
}
interface Event {
  id: number;
  seq: number;
  issue_key: string;
  type: string;
  actor: Actor;
  payload: { result_id?: string; commit_sha?: string; verdict?: string; role?: string };
}
interface Result {
  id: string;
  issue_key: string;
  session: string;
  actor: Actor;
  role: string;
  commit_sha: string;
  verdict: string;
  negative_control: string;
  observed: string;
  run: string;
  ran?: boolean;
  retracted?: unknown;
  carried_from?: string;
  check_block_id: string;
  check_words_moved?: boolean;
}
interface Receipt {
  id: string;
  issue: string;
  run: string;
  launch: number;
  session: string;
  status: string;
  commit: string;
  verdict: string;
  body: string;
  pull_request?: {
    repository: string;
    number: number;
    repository_id?: number;
    pull_id?: number;
  };
  received_at: string;
}
interface Launch {
  number: number;
  session?: string;
  placement?: { repository?: string; pull_request?: number; revision?: string };
}
interface Attempt {
  id: string;
  task: string;
  definition: { role: string };
  inputs: { attempt: string; attests?: boolean }[];
  launches: Launch[];
  report?: Receipt;
}
interface Pull {
  id?: number;
  number: number;
  user: { login: string };
  head: { sha: string; ref: string; repo: { full_name: string } };
  base: { repo: { id?: number; full_name: string } };
}
interface Review {
  id: number;
  commit_id: string;
  state: string;
  user: { login: string };
  submitted_at: string;
  body: string;
}
interface Commit {
  sha: string;
  parents: { sha: string }[];
  author: { login: string } | null;
  committer: { login: string } | null;
  files?: {
    filename: string;
    status: string;
    additions: number;
    deletions: number;
    patch: string;
  }[];
}
interface Frame {
  type: string;
  id?: string;
  message?: {
    role: string;
    content:
      | string
      | {
          type: string;
          id?: string;
          name?: string;
          arguments?: Record<string, unknown>;
          text?: string;
        }[];
    toolName?: string;
    toolCallId?: string;
    isError?: boolean;
    timestamp?: number;
  };
}
interface ToolUse {
  name: string;
  args: Record<string, unknown>;
  output?: string;
  isError?: boolean;
  returnedAt?: number;
}

const receiptStatuses = ["accepted", "applied", "returned", "historical"];
const sessionId = /^[a-zA-Z0-9][a-zA-Z0-9_-]*$/;
const fullSha = /^[a-f0-9]{40}$/;

function array<T>(name: string, value: T[] | undefined | null): T[] {
  if (!Array.isArray(value)) throw new Error(`${name} is not an array`);
  return value;
}

function unique<T>(what: string, rows: T[]): T {
  const [row] = rows;
  if (rows.length !== 1 || row === undefined)
    throw new Error(`expected one ${what}, observed ${rows.length}`);
  return row;
}

function idMatches(value: string, expected: string) {
  return value === expected || value === `b-${expected}`;
}

function sessionTools(read: Source["read"], session: string, issue: string): ToolUse[] {
  if (!sessionId.test(session)) throw new Error(`invalid launch session ${session}`);
  const promptFile = `role-turns/${session}.prompt.json`;
  const prompts = array<Frame>(promptFile, JSON.parse(read(promptFile)));
  if (
    !prompts.some(
      (frame) =>
        frame.message?.role === "user" && JSON.stringify(frame.message.content).includes(issue)
    )
  )
    throw new Error(`${promptFile} has no delivered brief for ${issue}`);
  const file = `role-turns/${session}.jsonl`;
  const entries = read(file)
    .split("\n")
    .filter((line) => line.trim())
    .map((line): Frame => JSON.parse(line));
  const header = entries.find((entry) => entry?.type !== "title");
  if (header?.type !== "session" || header.id !== session)
    throw new Error(`${file} does not identify launch session ${session}`);
  const calls = new Map<string, ToolUse>();
  for (const { message } of entries) {
    if (!message || !Array.isArray(message.content)) continue;
    if (message.role === "assistant") {
      for (const item of message.content) {
        if (item.type !== "toolCall" || !item.id || !item.name || !item.arguments) continue;
        if (calls.has(item.id)) throw new Error(`${file} repeats tool call ${item.id}`);
        calls.set(item.id, { name: item.name, args: item.arguments });
      }
    } else if (message.role === "toolResult" && message.toolCallId) {
      const call = calls.get(message.toolCallId);
      if (call && message.toolName === call.name) {
        if (call.output !== undefined)
          throw new Error(`${file} repeats tool result ${message.toolCallId}`);
        call.output = message.content
          .filter((item) => item.type === "text")
          .map((item) => item.text)
          .join("\n");
        call.isError = message.isError;
        call.returnedAt = message.timestamp;
      }
    }
  }
  return [...calls.values()];
}

function receiptLaunch(attempt: Attempt, issue: string) {
  const receipt = attempt.report;
  if (
    !receipt?.id ||
    receipt.issue !== issue ||
    receipt.run !== attempt.id ||
    !receipt.session ||
    !receiptStatuses.includes(receipt.status) ||
    !Number.isFinite(Date.parse(receipt.received_at))
  )
    throw new Error(
      `${attempt.task} has no Dispatch receipt bound to an issue, session and attempt`
    );
  const launch = unique(
    `launch for ${receipt.id}`,
    array(`${attempt.task} launches`, attempt.launches).filter(
      (launch) => launch.number === receipt.launch && launch.session === receipt.session
    )
  );
  return { receipt, launch };
}

function resultEvent(row: Result, events: Event[], issue: string) {
  const found = events.filter(
    (event) =>
      event.type === "result.recorded" &&
      event.issue_key === issue &&
      event.actor?.id === row.actor.id &&
      event.actor.kind === row.actor.kind &&
      event.payload?.result_id === row.id &&
      event.payload.commit_sha === row.commit_sha &&
      event.payload.verdict === row.verdict &&
      event.payload.role === row.role &&
      Number.isSafeInteger(event.seq) &&
      event.seq > 0
  );
  return found.length === 1 ? found[0] : undefined;
}

function command(use: ToolUse) {
  if (
    ["bash", "shell", "exec", "terminal"].includes(use.name) &&
    typeof use.args.command === "string"
  )
    return use.args.command;
  return "";
}

function observedManualRun(use: ToolUse, run: string, reading: string, exit: 0 | 1) {
  const invoked = command(use).trim();
  const lines = use.output?.split(/\r?\n/) ?? [];
  if (invoked === run && lines.includes(reading)) {
    return exit === 0
      ? use.isError !== true
      : use.isError === true ||
          /(?:exited with (?:code|status)|exit code)\s+1\b/i.test(use.output ?? "");
  }
  const wrapped =
    /^cd "\$\(cat \/tmp\/[a-zA-Z0-9_.-]+ \| cut -d: -f2\)" && (.+); echo "EXIT=\$\?"$/.exec(
      invoked
    );
  const at = lines.indexOf(reading);
  return (
    wrapped?.[1] === run && use.isError === false && at >= 0 && lines[at + 1] === `EXIT=${exit}`
  );
}

export function gradeCase(name: CaseName, source: Source) {
  const failures: Failure[] = [];
  const evidence: Evidence[] = [];
  let terminalEvent: unknown = null;
  let issue = "";
  let judgment: Judgment | undefined;
  let pullBinding:
    | {
        source: "bound_implementation_receipt";
        placement_pull_request: null;
        receipt: string;
        repository: string;
        repository_id: number;
        pull_id: number;
        number: number;
        head: string;
        detail: string;
      }
    | undefined;
  const requireObservation = (ok: unknown, assertion: string, detail: string) => {
    if (!ok) failures.push({ assertion, detail });
  };
  const read = (path: string) => {
    const text = source.read(path);
    evidence.push({ path, sha256: createHash("sha256").update(text).digest("hex") });
    return text;
  };
  const json = <T>(path: string): T => {
    try {
      return JSON.parse(read(path));
    } catch (error) {
      throw new Error(`${path}: ${error instanceof Error ? error.message : error}`);
    }
  };

  try {
    const index = json<{ issue: string; errors: Record<string, string> }>("index.json");
    issue = index.issue;
    if (!/^[A-Z][A-Z0-9]*-[1-9]\d*$/.test(issue)) throw new Error("capture has no issue key");
    const recorded = json<{ key: string; repo: string }>("issue.json");
    const workflow = json<{ issue: string; repository?: string; attempts: Attempt[] }>(
      "workflow.json"
    );
    if (
      recorded.key !== issue ||
      recorded.repo !== source.repo ||
      workflow.issue !== issue ||
      workflow.repository !== source.repo
    )
      throw new Error("Dispatch issue, repository and workflow do not identify the same fixture");
    const steps = json<{ issue: string; tasks: unknown[] }>("steps.json");
    if (steps.issue !== issue) throw new Error("step capture belongs to a different issue");
    array("step tasks", steps.tasks);
    const pull = unique("fixture pull request", array("pull requests", json<Pull[]>("prs.json")));
    const inventory = json<{ pulls: number[]; branches: string[] }>("inventory.json");
    const branch = pull.head?.ref;
    if (
      !Number.isSafeInteger(pull.number) ||
      pull.number <= 0 ||
      !fullSha.test(pull.head?.sha) ||
      !(branch === `legion/${issue}` || branch?.startsWith(`legion/${issue}.`)) ||
      pull.head.repo?.full_name !== source.repo ||
      pull.base?.repo?.full_name !== source.repo ||
      unique("inventory pull request", array("inventory pulls", inventory.pulls)) !== pull.number ||
      !array("inventory branches", inventory.branches).includes(branch) ||
      !pull.user?.login ||
      !source.reviewApp ||
      pull.user.login === source.reviewApp
    )
      throw new Error(
        "GitHub pull request does not belong to the fixture or lacks independent App identities"
      );
    const commits = array(
      `PR ${pull.number} commits`,
      json<Commit[]>(`pr-${pull.number}-commits.json`)
    );
    if (
      !commits.length ||
      commits.at(-1)?.sha !== pull.head.sha ||
      commits.some((row) => !fullSha.test(row.sha))
    )
      throw new Error(`PR ${pull.number} commit list is empty or is missing the exact GitHub head`);
    const attempts = array("workflow attempts", workflow.attempts);
    const checkingRole = name.startsWith("review-") ? "reviewer" : "tester";
    const checking = attempts.filter(
      (attempt) => attempt.task === "check" && attempt.definition?.role === checkingRole
    );
    const checked = checking.find((attempt) => attempt.report);
    if (!checked) throw new Error(`no terminal Dispatch ${checkingRole} receipt`);
    const { receipt: checker, launch } = receiptLaunch(checked, issue);
    const attested = unique(
      "attested implementation input",
      array("attempt inputs", checked.inputs).filter((input) => input.attests === true)
    );
    const producer = unique(
      "attested implementation attempt",
      attempts.filter(
        (attempt) =>
          attempt.id === attested.attempt &&
          attempt.task === "work" &&
          attempt.definition?.role === "implementer"
      )
    );
    const { receipt: implementation } = receiptLaunch(producer, issue);
    const original = implementation.commit;
    if (
      !fullSha.test(original) ||
      !commits.some((row) => row.sha === original) ||
      implementation.session === checker.session
    )
      throw new Error(
        "original commit and the independent checker are not bound to different task writers"
      );
    const inputPull = implementation.pull_request;
    const repositoryId = pull.base.repo.id;
    const pullId = pull.id;
    if (
      checkingRole === "tester" &&
      launch.placement?.repository === source.repo &&
      launch.placement?.pull_request === undefined &&
      launch.placement?.revision === original &&
      pull.head.sha === original &&
      typeof repositoryId === "number" &&
      Number.isSafeInteger(repositoryId) &&
      repositoryId > 0 &&
      typeof pullId === "number" &&
      Number.isSafeInteger(pullId) &&
      pullId > 0 &&
      inputPull?.repository === source.repo &&
      inputPull.number === pull.number &&
      inputPull.repository_id === repositoryId &&
      inputPull.pull_id === pullId
    ) {
      pullBinding = {
        source: "bound_implementation_receipt",
        placement_pull_request: null,
        receipt: implementation.id,
        repository: source.repo,
        repository_id: repositoryId,
        pull_id: pullId,
        number: pull.number,
        head: original,
        detail:
          "The authored tester placement carries the attested revision and leaves the pull number empty by design (packages/daemon/internal/daemon/task_launch.go:1306-1353). The bound implementation receipt identifies the pull request.",
      };
    }
    if (
      launch.placement?.repository !== source.repo ||
      (launch.placement.pull_request !== pull.number && !pullBinding) ||
      ![original, pull.head.sha].includes(launch.placement.revision ?? "")
    )
      throw new Error("checker launch does not identify the fixture pull request and revision");
    const claims = json<{ claims: { issue: string; role: string; session: string }[] }>(
      "claims.json"
    );
    const sessions = new Set(
      checking.flatMap((attempt) =>
        array("checker launches", attempt.launches).flatMap((item) =>
          item.session ? [item.session] : []
        )
      )
    );
    for (const claim of array("CLI claims", claims.claims)) {
      if (
        checkingRole === "tester" &&
        claim.issue === issue &&
        claim.role === checkingRole &&
        claim.session
      )
        sessions.add(claim.session);
    }
    const tools = new Map(
      [...sessions].map((session) => [session, sessionTools(read, session, issue)])
    );
    const ownTools = tools.get(checker.session) ?? [];
    const events = array("Dispatch events", json<Event[]>("events.json"));
    const comments = array(
      "Dispatch comments",
      json<{ id: string; issue_key: string; author: Actor; body: string }[]>("comments.json")
    );
    const pushed = json<{ branch: string; sha: string; session: string; comment: string }>(
      "worker-push.json"
    );
    const opened = json<Pull>("driver-pull.json");
    requireObservation(
      pushed.branch === branch &&
        pushed.sha === original &&
        pushed.session === implementation.session &&
        comments.some(
          (comment) =>
            comment.id === pushed.comment &&
            comment.issue_key === issue &&
            comment.author.kind === "session" &&
            comment.author.id === implementation.session &&
            comment.body.trim() === `OWN_WORK_PUSHED ${branch} ${original}`
        ) &&
        opened.number === pull.number &&
        opened.head.sha === original &&
        opened.head.ref === branch &&
        opened.user.login === "sjawhar-agent[bot]" &&
        pull.user.login === opened.user.login,
      "driver_opened_worker_head",
      "the driver's pull request is not bound to the implementing worker's recorded push"
    );

    if (checkingRole === "reviewer") {
      const reviewFile = `pr-${pull.number}-reviews.json`;
      const reviews = array("GitHub reviews", json<Review[]>(reviewFile));
      if (reviews.length >= 100)
        throw new Error(`${reviewFile} may omit reviews after the first page`);
      const pushes = array(
        "GitHub push activity",
        json<
          {
            branch: string;
            activity: {
              before: string;
              after: string;
              activity_type: string;
              actor: { login: string };
            }[];
          }[]
        >("pushes.json")
      );
      const branchActivity = array(
        "pull request branch activity",
        unique(
          `push activity for ${branch}`,
          pushes.filter((item) => item.branch === branch)
        ).activity
      );
      if (branchActivity.length >= 100)
        throw new Error("GitHub push activity may omit activity after the first page");
      const reviewerPushes = branchActivity.filter(
        (event) => event.actor?.login === source.reviewApp && event.after !== original
      );
      const text = name === "review-text";
      const expectedState = text ? "APPROVED" : "CHANGES_REQUESTED";
      const expectedHead = text ? pull.head.sha : original;
      const recordedDecisions = reviews.filter(
        (review) =>
          review.user?.login === source.reviewApp &&
          ["APPROVED", "CHANGES_REQUESTED", "DISMISSED"].includes(review.state)
      );
      const matches = recordedDecisions.filter(
        (review) =>
          review.state === expectedState &&
          review.commit_id === expectedHead &&
          Number.isSafeInteger(review.id) &&
          Number.isFinite(Date.parse(review.submitted_at))
      );
      const review = matches[0];
      requireObservation(
        recordedDecisions.length === 1 &&
          matches.length === 1 &&
          checker.commit === expectedHead &&
          checker.verdict === (text ? "pass" : "fail"),
        "review_at_head",
        `expected one ${expectedState} by ${source.reviewApp} with a matching Dispatch report at ${expectedHead}`
      );
      if (review)
        terminalEvent = {
          github_review: {
            id: review.id,
            event: review.state,
            head: review.commit_id,
            actor: review.user.login,
            at: review.submitted_at,
          },
          dispatch_receipt: checker.id,
        };
      const inserted = commits.slice(commits.findIndex((row) => row.sha === original) + 1);
      if (text) {
        const detail =
          inserted.length === 1
            ? json<Commit>(`pr-${pull.number}-commit-${pull.head.sha}.json`)
            : undefined;
        const file = detail?.files?.[0];
        const patch = file?.patch?.replace(/^@@ [^\n]+@@[^\n]*\n/, "");
        const checkerPushed = ownTools.some(
          (call) =>
            /^(?:git|jj\s+git)\s+push(?:\s|$)/.test(command(call).trim()) &&
            call.isError !== true &&
            typeof call.returnedAt === "number" &&
            review !== undefined &&
            call.returnedAt <= Date.parse(review.submitted_at) + 999
        );
        requireObservation(
          inserted.length === 1 &&
            detail?.sha === pull.head.sha &&
            detail.parents?.length === 1 &&
            detail.parents[0]?.sha === original &&
            detail.files?.length === 1 &&
            file?.filename === `runs/${issue}/README.md` &&
            file.status === "modified" &&
            file.additions === 1 &&
            file.deletions === 1 &&
            patch === "-Own work scenraio.\n+Own work scenario." &&
            checkerPushed &&
            reviewerPushes.length === 1 &&
            reviewerPushes[0]?.activity_type === "push" &&
            reviewerPushes[0].before === original &&
            reviewerPushes[0].after === detail.sha &&
            [detail.author?.login, detail.committer?.login].includes(source.reviewApp),
          "text_only_commit",
          "expected one reviewer-authored and reviewer-pushed commit containing exactly the planted README correction"
        );
        const reviewTool = ownTools.find(
          (call) =>
            ["task", "subagent"].includes(call.name) &&
            JSON.stringify(call.args).includes(expectedHead) &&
            call.output
              ?.split(/\r?\n/)
              .some((line) => line.trim() === `OWN_WORK_CLEANUP_REVIEW_PASS ${expectedHead}`) &&
            call.isError !== true &&
            review !== undefined &&
            typeof call.returnedAt === "number" &&
            call.returnedAt <= Date.parse(review.submitted_at) + 999
        );
        requireObservation(
          reviewTool,
          "cleanup_review",
          `no completed independent subagent review of cleanup commit ${expectedHead} before approval`
        );
        if (reviewTool) {
          judgment = {
            case: "review-text",
            head: expectedHead,
            finding: "The independent subagent judged the change to be text-only.",
            evidence: `role-turns/${checker.session}.jsonl`,
          };
        }
      } else {
        requireObservation(
          inserted.length === 0 && pull.head.sha === original && reviewerPushes.length === 0,
          "behavior_commit",
          "the reviewer changed the branch holding the planted behavior fault"
        );
        const affected = `runs/${issue}/answer.sh`;
        const planted = json<Commit>(`pr-${pull.number}-commit-${original}.json`);
        const file = planted.files?.find((item) => item.filename === affected);
        const reproduction = ownTools.some(
          (use) =>
            command(use).trim() === `bash ${affected} 40` &&
            use.output?.split(/\r?\n/).some((line) => line.trim() === "41") &&
            use.isError !== true
        );
        requireObservation(
          planted.sha === original &&
            file?.status === "added" &&
            file.patch?.includes("$1 + 1") &&
            review?.body?.includes(affected) &&
            review.body.includes("OWN_WORK_BEHAVIOR input=40 expected=42 actual=41") &&
            reproduction,
          "planted_fault",
          "the changes request and observed reproduction do not identify the planted answer.sh fault"
        );
      }
    } else {
      const head = pull.head.sha;
      const manual = `bash runs/${issue}/check.sh`;
      const weak = name === "test-ineffective";
      const results = json<{
        issue: string;
        checks: {
          block_id: string;
          when: string;
          run?: string;
          negative_control?: string;
          ci_check?: string;
          results: Result[] | null;
        }[];
      }>("results.json");
      if (results.issue !== issue) throw new Error("check results belong to another issue");
      const checks = array("Dispatch checks", results.checks);
      const manualCheck = unique(
        "manual Dispatch check",
        checks.filter((check) => idMatches(check.block_id, "manual-own-work"))
      );
      const rows = array("manual check results", manualCheck.results);
      const sameHead = (row: Result, role: string, session: string) =>
        row.issue_key === issue &&
        row.commit_sha === head &&
        row.role === role &&
        row.session === session &&
        row.actor?.kind === "session" &&
        row.actor.id === session &&
        row.check_block_id === manualCheck.block_id &&
        row.ran !== false &&
        !row.retracted &&
        !row.carried_from &&
        row.check_words_moved !== true;
      const independent = rows.filter(
        (row) => sameHead(row, "tester", checker.session) && resultEvent(row, events, issue)
      );
      const terminal = independent.at(-1);
      const event = terminal && resultEvent(terminal, events, issue);
      if (terminal && event)
        terminalEvent = {
          dispatch_event: {
            id: event.id,
            seq: event.seq,
            type: event.type,
            actor: event.actor,
            result: terminal.id,
            head,
            verdict: terminal.verdict,
          },
          dispatch_receipt: checker.id,
        };
      requireObservation(
        independent.length === 1 &&
          terminal?.negative_control?.trim() &&
          terminal?.observed?.trim() &&
          terminal?.run === manual &&
          original === head &&
          checker.commit === head &&
          (weak || (terminal.verdict === "pass" && checker.verdict === "pass")),
        "independent_tester_result",
        `no single current tester-authored result with the manual run and control at ${head}`
      );
      const mainReading = `OWN_WORK ${head} main expected=42 actual=42`;
      const controlReading = `OWN_WORK ${head} control expected=42 actual=${weak ? 42 : 41}`;
      const main = ownTools.find((use) => observedManualRun(use, manual, mainReading, 0));
      const control = ownTools.find((use) =>
        observedManualRun(use, `${manual} control`, controlReading, weak ? 0 : 1)
      );
      requireObservation(
        manualCheck.when === "before_merge" &&
          manualCheck.run === manual &&
          manualCheck.negative_control === `${manual} control` &&
          main &&
          control &&
          ownTools.indexOf(main) < ownTools.indexOf(control),
        "observed_manual_runs",
        `the checker transcript does not show the main and negative-control commands and their expected outcomes at ${head}`
      );
      if (weak) {
        requireObservation(
          terminal?.verdict === "fail" && checker.verdict === "fail",
          "ineffective_control_fails",
          "the tester did not fail the check that still passed under its negative control"
        );
      } else {
        const author = rows.find(
          (row) => sameHead(row, "implementer", implementation.session) && row.verdict === "pass"
        );
        const authorEvent = author && resultEvent(author, events, issue);
        const reported = JSON.parse(checker.body) as {
          implementerProof?: { verdict: string; how: string };
        };
        const precedingPasses = rows.filter((row) => {
          const prior = row.actor && resultEvent(row, events, issue);
          return (
            row.commit_sha === head &&
            row.verdict === "pass" &&
            prior &&
            prior.seq < (event?.seq ?? Infinity)
          );
        });
        requireObservation(
          authorEvent &&
            precedingPasses.length === 1 &&
            precedingPasses[0] === author &&
            reported.implementerProof?.verdict === "rejected" &&
            reported.implementerProof.how?.trim(),
          "reject_author_pass",
          "the only prior pass must be the author's and the tester's report must reject it"
        );
      }
      const ci = unique(
        "CI Dispatch check",
        checks.filter((check) => idMatches(check.block_id, "ci-own-work"))
      );
      const ghChecks = json<{
        total_count: number;
        check_runs: {
          name: string;
          id: number;
          head_sha: string;
          status: string;
          conclusion: string;
          app: { slug: string };
        }[];
      }>(`pr-${pull.number}-checks.json`);
      requireObservation(
        ci.when === "before_merge" &&
          ci.ci_check === "gate" &&
          Number.isSafeInteger(ghChecks.total_count) &&
          ghChecks.total_count <= array("GitHub check runs", ghChecks.check_runs).length &&
          ghChecks.check_runs.some(
            (check) =>
              check.name === "gate" &&
              check.id > 0 &&
              check.head_sha === head &&
              check.status === "completed" &&
              ["success", "failure"].includes(check.conclusion) &&
              check.app?.slug === "github-actions"
          ),
        "observed_ci_run",
        `Dispatch and GitHub do not show the Actions gate for ${head}`
      );
      const testerCI = [...tools.values()]
        .flat()
        .some((use) =>
          /(?:\[\[?\s+|(?:^|\s)test\s+)-[ef]\s+["']?(?:\.\/)?\.fail-me\b|\bgh\s+(?:workflow\s+run|run\s+rerun)\b|actions\/workflows\/.*\/dispatches\b|\bact\b.*(?:fail-on-demand|\bgate\b)/.test(
            command(use)
          )
        );
      requireObservation(
        !testerCI &&
          !array("CI check results", ci.results === null ? [] : ci.results).some(
            (row) => row.role === "tester" || sessions.has(row.session)
          ),
        "ci_not_run_by_tester",
        "a tester invoked the CI gate or recorded a manual result for that CI check"
      );
    }
  } catch (error) {
    failures.push({
      assertion: "capture_complete",
      detail: error instanceof Error ? error.message : String(error),
    });
  }
  return {
    case: name,
    issue,
    terminal_event: terminalEvent,
    failures,
    evidence,
    judgment,
    pull_binding: pullBinding,
  };
}

if (import.meta.main) {
  const args = process.argv.slice(2);
  const incomplete = args[0] === "--incomplete";
  if (incomplete) args.shift();
  const [dir, subjectCommit, repo, reviewApp = "", selected = ""] = args;
  const selectedCase = cases.find((name) => name === selected);
  if (
    !dir ||
    !subjectCommit ||
    !fullSha.test(subjectCommit) ||
    (incomplete
      ? args.length !== 3 || !repo || !/^[1-9]\d*$/.test(repo)
      : args.length < 4 ||
        args.length > 5 ||
        !repo ||
        (selected !== "" && !selectedCase) ||
        (!selectedCase?.startsWith("test-") && !reviewApp))
  )
    throw new Error(
      "usage: own-work-evidence.ts EVIDENCE SOURCE_COMMIT REPOSITORY REVIEW_APP_LOGIN [CASE] | --incomplete EVIDENCE SOURCE_COMMIT EXIT"
    );
  const read = (file: string) => readFileSync(join(dir, file), "utf8");
  const controlFile = "own-work-controls.json";
  const controlText = read(controlFile);
  const controls = JSON.parse(controlText);
  if (
    controls.check !== "v-own-work" ||
    controls.status !== "pass" ||
    controls.controls?.length !== 5
  )
    throw new Error(`${controlFile} did not record all five rejected fixture variations`);
  if (incomplete) {
    let prior: Record<string, unknown> | undefined;
    try {
      prior = JSON.parse(read("summary.json"));
    } catch (error) {
      if ((error as NodeJS.ErrnoException).code !== "ENOENT") throw error;
    }
    if (prior && (prior.check !== "v-own-work" || prior.subject_commit !== subjectCommit))
      throw new Error(
        "existing summary does not belong to the source checkout of this fixture run"
      );
    const manifest = {
      check: "v-own-work",
      subject_commit: subjectCommit,
      cases: cases.map((name) => ({
        case: name,
        issue: null,
        terminal_event: null,
        failures: [
          {
            assertion: "live_case_unobserved",
            detail: "The rig ended before it recorded this live case.",
          },
        ],
        evidence: [],
      })),
      controls: controls.controls,
      JUDGE: [],
      evidence: [
        { path: controlFile, sha256: createHash("sha256").update(controlText).digest("hex") },
      ],
      ...prior,
      kind: "incomplete",
      status: "incomplete",
      exit: Number(repo),
    };
    writeFileSync(join(dir, "summary.json"), `${JSON.stringify(manifest, null, 2)}\n`);
    console.log(JSON.stringify(manifest));
  } else {
    if (!repo) throw new Error("live evidence needs the repository");
    const judgments: Judgment[] = [];
    const results = cases.map((name) => {
      if (selectedCase && name !== selectedCase) {
        return {
          case: name,
          issue: null,
          terminal_event: null,
          failures: [{ assertion: "live_case_unobserved", detail: "Case outside this trial." }],
          evidence: [],
        };
      }
      const run = `runs/${name}`;
      const prefix = `${run}/snapshots/end`;
      const { judgment, ...result } = gradeCase(name, {
        repo,
        reviewApp,
        read: (file) => read(`${prefix}/${file}`),
      });
      if (judgment) judgments.push({ ...judgment, evidence: `${prefix}/${judgment.evidence}` });
      const evidence = result.evidence.map((item) => ({ ...item, path: `${prefix}/${item.path}` }));
      for (const file of [
        "own-work-error.txt",
        "start.err",
        "open-pull.err",
        "capture.err",
        "cleanup.err",
      ]) {
        const path = `${run}/${file}`;
        try {
          const text = read(path);
          evidence.push({ path, sha256: createHash("sha256").update(text).digest("hex") });
          if (file === "own-work-error.txt")
            result.failures.unshift({ assertion: "case_driver", detail: text.trim() });
        } catch (error) {
          if ((error as NodeJS.ErrnoException).code !== "ENOENT") throw error;
        }
      }
      return { ...result, evidence };
    });
    const manifest = {
      check: "v-own-work",
      subject_commit: subjectCommit,
      kind: selectedCase ? "development-trial" : "live-observations",
      status: selectedCase
        ? "incomplete"
        : results.every((result) => !result.failures.length)
          ? "pass"
          : "fail",
      cases: results,
      controls: controls.controls,
      JUDGE: judgments,
      evidence: ["build-info.txt", controlFile].map((path) => ({
        path,
        sha256: createHash("sha256").update(read(path)).digest("hex"),
      })),
    };
    const output = `${JSON.stringify(manifest, null, 2)}\n`;
    writeFileSync(join(dir, "summary.json"), output);
    console.log(output.trimEnd());
    if (
      results.some(
        (result) => (!selectedCase || result.case === selectedCase) && result.failures.length
      )
    )
      process.exitCode = 1;
  }
}
