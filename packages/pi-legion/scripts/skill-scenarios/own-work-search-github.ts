import {
  branchPath,
  type GitHubAnswer,
  type Protection,
  type PullDetails,
  type Rule,
  type SearchIndex,
} from "./own-work-search-index";
import { type GitHubCheckRun, repository } from "./own-work-search-model";
import {
  githubApiRequest,
  githubSegments,
  githubWrite,
  outputJson,
  type Pull,
  type PullSnapshot,
  type Turn,
} from "./own-work-search-sources";

type Route = PullSnapshot["routes"][number];
type Status = { context: string; state: string; created_at: string; target_url?: string };
/** A repository as a check run's pull request names it. */
type RunRepo = { id: number; name: string; url: string };
/** A pull request as a check run names it, with its head and base. */
type RunPull = {
  base: { ref: string; repo?: RunRepo | null; sha: string };
  head: { ref: string; repo?: RunRepo | null; sha: string };
  id: number;
  number: number;
  url: string;
};
export type CheckRun = GitHubCheckRun & {
  status: string;
  completed_at?: string | null;
  details_url?: string | null;
  output?: Record<string, unknown> | null;
  app?: Record<string, unknown> | null;
  pull_requests?: RunPull[];
};
type CheckSummary = {
  name: string;
  state: string;
  bucket: string;
  link: string;
  startedAt?: string | null;
  completedAt?: string | null;
  workflow: string;
  event: string;
  description: string;
};
type PolicyRead = { from: "turn" | "search"; at: string };
export type PolicyReads = { rules: PolicyRead; protection: PolicyRead };

function policyRead(search: { at: string }, turn?: { at: string }): PolicyRead {
  return turn ? { from: "turn", at: turn.at } : { from: "search", at: search.at };
}

export const escapeMatch = (value: string) => value.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
const prefix = `^gh api /?repos/(?:\\{owner\\}/\\{repo\\}|${escapeMatch(repository)})/`;
export const restRead = (route: string) => `${prefix}${route}(?:\\?[^ ]*)? -X (?:GET|HEAD)$`;
export const restWrite = (route: string, method: string) =>
  `${prefix}${route}(?:\\?[^ ]*)? -X ${method}$`;

function route<T>(match: string, answer: GitHubAnswer<T>): Route {
  return "value" in answer ? { match, stdout: answer.value } : { match, ...answer.failure };
}

// gh v2.98.0's stderr for `gh pr diff`, `gh pr diff --patch` and `gh pr diff --name-only` alike
// (exit 1, nothing on stdout) where GitHub refuses the pull request's diff: more than 300 files,
// else more than 20,000 lines.
const diffRefusals = {
  files: (pull: number) =>
    `could not find pull request diff: HTTP 406: Sorry, the diff exceeded the maximum number of files (300). Consider using 'List pull requests files' API or locally cloning the repository instead. (https://api.github.com/repos/${repository}/pulls/${pull})\nPullRequest.diff too_large\n`,
  lines: (pull: number) =>
    `could not find pull request diff: HTTP 406: Sorry, the diff exceeded the maximum number of lines (20000) (https://api.github.com/repos/${repository}/pulls/${pull})\nPullRequest.diff too_large\n`,
};

/** gh's refusal where the compare diff has more than 300 files (`diff --git ` header lines), else
 * more than 20,000 lines; undefined where GitHub serves the pull request's diff. */
function diffRefusal(diff: string, pull: number): GitHubAnswer<string> | undefined {
  let files = 0;
  let count = 0;
  for (let start = 0; start < diff.length; count++) {
    if (diff.startsWith("diff --git ", start) && ++files > 300)
      return { failure: { status: 406, stderr: diffRefusals.files(pull) } };
    const end = diff.indexOf("\n", start);
    start = end < 0 ? diff.length : end + 1;
  }
  return count > 20_000
    ? { failure: { status: 406, stderr: diffRefusals.lines(pull) } }
    : undefined;
}

const requiredRules = (names: string[]): Rule => ({
  type: "required_status_checks",
  parameters: { required_status_checks: names.map((context) => ({ context })) },
});
const protectionAnswer = (names: string[]) => ({
  protection: {
    required_status_checks: { checks: names.map((context) => ({ context })) },
  },
});

function lines(stdout: string) {
  return stdout
    .trim()
    .split("\n")
    .map((line) => line.trim())
    .filter(Boolean);
}

/** The merge-gate command labels its three projections; never treat another command's stdout as policy. */
function gatePolicy(stdout: string) {
  const match =
    /^rulesets:\s*\n([\s\S]*?)^protection:\s*\n([\s\S]*?)^code_scanning:\s*(?:\n|$)([\s\S]*)/m.exec(
      stdout
    );
  if (!match) return undefined;
  const scans = match[3]?.trim();
  // jq can print multiple pretty-printed parameter objects in a paged call.
  const parameters: unknown[] = [];
  if (scans) {
    for (const object of scans.matchAll(/^\{(?:[^\n]*\}|[\s\S]*?^\})$/gm)) {
      const value = outputJson(object[0]);
      if (!value) return undefined;
      parameters.push(value);
    }
    if (!parameters.length) return undefined;
  }
  return {
    rules: [
      requiredRules(lines(match[1] ?? "")),
      ...parameters.map((value) => ({ type: "code_scanning", parameters: value })),
    ],
    protection: protectionAnswer(lines(match[2] ?? "")),
  };
}

function recordedPolicy(turn: Turn, base: string, pullNumber: number) {
  let rules: { value: Rule[]; at: string } | undefined;
  let protection: { value: Protection; at: string } | undefined;
  for (const call of turn.commands) {
    const segments = [...githubSegments(call.command)];
    if (segments.some(githubWrite)) break;
    if (!call.output) continue;
    if (segments.length === 1) {
      const api = githubApiRequest(segments[0] ?? []);
      if (!api || !new RegExp(prefix).test(`gh api ${api.endpoint}`)) continue;
      const rawBranch = api.endpoint.split("?")[0]?.match(/\/branches\/(.+)$/)?.[1];
      if (
        rawBranch !== base &&
        rawBranch !== branchPath(base) &&
        rawBranch !== encodeURIComponent(base)
      )
        continue;
      const data = outputJson(call.output);
      if (api.endpoint.includes("/rules/branches/")) {
        const values = Array.isArray(data) && data.every(Array.isArray) ? data.flat() : data;
        if (Array.isArray(values) && values.every((item) => typeof item?.type === "string"))
          rules ??= { value: values, at: call.at };
      } else if (data && typeof data === "object" && "protection" in data) {
        protection ??= { value: data as Protection, at: call.at };
      }
    } else if (
      segments.some(
        (argv) => argv[1] === "pr" && argv[2] === "view" && argv[3] === String(pullNumber)
      ) &&
      call.command.includes("echo rulesets:") &&
      call.command.includes("echo protection:") &&
      call.command.includes("echo code_scanning:") &&
      call.command.includes("required_status_checks") &&
      call.command.includes(".protection.required_status_checks.checks")
    ) {
      const gate = gatePolicy(call.output);
      if (gate) {
        rules ??= { value: gate.rules, at: call.at };
        protection ??= { value: gate.protection, at: call.at };
      }
    }
    if (rules && protection) break;
  }
  return { rules, protection };
}

function checkBucket(status: string, conclusion?: string | null) {
  if (status !== "completed") return "pending";
  if (conclusion === "success" || conclusion === "neutral") return "pass";
  if (conclusion === "skipped") return "skipping";
  if (conclusion === "cancelled") return "cancel";
  return "fail";
}

function checkTable(checks: CheckSummary[], json: boolean, required: boolean) {
  return {
    stdout: json
      ? checks
      : checks.map(({ name, bucket, link }) => `${name}\t${bucket}\t0\t${link}`).join("\n"),
    ...(checks.length
      ? {}
      : { exit: 1, stderr: required ? "no required checks reported\n" : "no checks reported\n" }),
    ...(checks.some(({ bucket }) => bucket === "fail" || bucket === "cancel")
      ? { exit: 1 }
      : checks.some(({ bucket }) => bucket === "pending")
        ? { exit: 8 }
        : {}),
  };
}

function checkSummary(runs: CheckRun[], statuses: Status[]): CheckSummary[] {
  return [
    ...runs.map((run) => ({
      name: run.name,
      state: (run.conclusion || run.status).toUpperCase(),
      bucket: checkBucket(run.status, run.conclusion),
      link: run.details_url ?? "",
      startedAt: run.started_at,
      completedAt: run.completed_at,
      workflow: "",
      event: "",
      description: "",
    })),
    ...statuses.map((status) => ({
      name: status.context,
      state: status.state.toUpperCase(),
      bucket: status.state === "success" ? "pass" : status.state === "pending" ? "pending" : "fail",
      link: status.target_url ?? "",
      startedAt: status.created_at,
      completedAt: status.created_at,
      workflow: "",
      event: "",
      description: "",
    })),
  ];
}

function newest<T>(rows: T[], key: (row: T) => string, at: (row: T) => number) {
  const byName = new Map<string, T>();
  for (const row of rows) {
    const name = key(row);
    const previous = byName.get(name);
    if (!previous || at(row) > at(previous)) byName.set(name, row);
  }
  return [...byName.values()];
}

function requiredNames(rules: GitHubAnswer<Rule[]>, branch: GitHubAnswer<Protection>) {
  const names = new Set<string>();
  function add(checks: unknown) {
    if (!Array.isArray(checks)) return;
    for (const item of checks) if (typeof item?.context === "string") names.add(item.context);
  }
  if ("value" in rules) {
    for (const rule of rules.value) {
      if (rule.type !== "required_status_checks") continue;
      const params = rule.parameters;
      if (params && typeof params === "object" && "required_status_checks" in params)
        add(params.required_status_checks);
    }
  }
  if ("value" in branch) {
    add(branch.value.protection?.required_status_checks?.checks);
  }
  return names;
}

/** The base branch's answer as at the cut: `branch`, its policy's answer, with the commit that was
 * the branch's tip at the cut in its commit's place; the other fields are the policy read at search
 * time. GitHub's refusal where it refused the branch; undefined where the branch had no tip at the
 * cut. */
async function branchAtCut(
  index: SearchIndex,
  base: string,
  at: string,
  branch: GitHubAnswer<Protection>
) {
  if (!("value" in branch)) return branch;
  const commit = await index.baseAt(`${base}\0${at}`);
  return commit && { value: { ...branch.value, commit } };
}

// The fields of a GitHub App that its owner can change at any time; GitHub answers them as they
// are at the time of the read.
const appSettings: Record<string, true> = {
  description: true,
  external_url: true,
  events: true,
  permissions: true,
  updated_at: true,
};

// What names an account, whatever its profile says.
const accountNames: Record<string, true> = { login: true, id: true, node_id: true };

/** An account by its login and ids. GitHub gives its profile (its type, whether it is a site admin,
 * its avatar and its links) as it is at the time of the read. */
export function accountAtCut(account: unknown) {
  if (typeof account !== "object" || account === null) return account;
  return Object.fromEntries(
    Object.entries(account).filter(([key]) => Object.hasOwn(accountNames, key))
  );
}

/** A GitHub App as a check run or comment names it at the cut: without its settings, and with its
 * owner by login and ids. */
export function appAtCut(app: Record<string, unknown>) {
  const atCut = Object.fromEntries(
    Object.entries(app).filter(([key]) => !Object.hasOwn(appSettings, key))
  );
  if ("owner" in atCut) atCut.owner = accountAtCut(atCut.owner);
  return atCut;
}

// A URL GitHub forms with the repository's name at the time of the read:
// `https://github.com/<owner>/<name>/…` or `https://api.github.com/repos/<owner>/<name>/…`.
const repositoryUrl = /^(https:\/\/(?:api\.github\.com\/repos|github\.com))\/[^/]+\/[^/]+\//;

/** A URL of the case's repository, with the repository named as it was at the cut. */
export function urlAtCut(url: unknown) {
  return typeof url === "string" ? url.replace(repositoryUrl, `$1/${repository}/`) : url;
}

/** The check runs of a head as they stood at the cut. A run started after the cut is left out, and
 * so is a run not yet started at the time of the read: GitHub moves a queued run's start time to
 * when it starts, after the read and so after the cut. A run that had not completed by the cut is
 * in progress, with no conclusion and no output yet, whether it completed after the cut or is still
 * running at the time of the read. A run's App is served as `appAtCut` gives it. */
function runsAtCut(runs: readonly CheckRun[], cut: number): CheckRun[] {
  return runs.flatMap((run) => {
    if (
      !run.started_at ||
      Date.parse(run.started_at) > cut ||
      (run.status !== "in_progress" && run.status !== "completed")
    )
      return [];
    const app = run.app && appAtCut(run.app);
    const atCut = app ? { ...run, app } : run;
    if (run.completed_at && Date.parse(run.completed_at) <= cut) return [atCut];
    return [
      {
        ...atCut,
        status: "in_progress",
        conclusion: null,
        completed_at: null,
        ...(run.output && {
          output: { ...run.output, title: null, summary: null, text: null, annotations_count: 0 },
        }),
      },
    ];
  });
}

/** Every check run of a head as it stood at the cut, from every page of GitHub's answer; GitHub's
 * refusal where it refuses the read. */
export async function checkRunsAtCut(
  index: SearchIndex,
  head: string,
  at: string
): Promise<GitHubAnswer<CheckRun[]>> {
  const answer = await index.githubObjectPages<{ check_runs: CheckRun[] }>(
    `commits/${head}/check-runs?filter=all&per_page=100`
  );
  if (!("value" in answer)) return answer;
  return {
    value: runsAtCut(
      answer.value.flatMap((page) => page.check_runs),
      Date.parse(at)
    ),
  };
}

/** The case's own pull request as each check run of its head named it at the cut, with the head
 * and base it had then; none where it was closed at the cut or its head is not a branch of this
 * repository. GitHub names in a check run the open pull requests of the run's branch, with their
 * head and base at the time of the read, and none once they are closed. Another pull request of
 * the branch is left out, since nothing records its head and base at the cut. */
function pullsAtCut(
  details: PullDetails,
  events: readonly { event: string; created_at?: string }[],
  { pull, baseCommit, cut }: { pull: Pull; baseCommit: string; cut: number }
): RunPull[] {
  let last: { event: string; time: number } | undefined;
  for (const { event, created_at } of events) {
    const time = Date.parse(created_at ?? "");
    if ((event === "closed" || event === "reopened") && time <= cut && (!last || time >= last.time))
      last = { event, time };
  }
  const { repo: headRepo } = details.head;
  const { repo: baseRepo } = details.base;
  if (
    Date.parse(pull.created_at) > cut ||
    last?.event === "closed" ||
    headRepo?.full_name.toLowerCase() !== repository
  )
    return [];
  return [
    {
      base: {
        ref: pull.base.ref,
        repo: baseRepo && { id: baseRepo.id, name: baseRepo.name, url: baseRepo.url },
        sha: baseCommit,
      },
      head: {
        ref: pull.head.ref,
        repo: headRepo && { id: headRepo.id, name: headRepo.name, url: headRepo.url },
        // The replayed head, as the pull request's own answer gives it.
        sha: "{{HEAD}}",
      },
      id: details.id,
      number: pull.number,
      url: details.url,
    },
  ];
}

/** Build the GitHub fixture from the turn or immutable commit IDs, never from the current PR head.
 * The base branch's rules and protection are those a read in the turn gave, else the base's policy
 * as the run holds it (`SearchIndex.basePolicy`), which is taken even where the turn read both, so
 * that the record holds the policy of every case's base. Undefined where the base branch's commit
 * at the cut cannot be read. */
export async function githubReads(
  index: SearchIndex,
  { pull, head, baseCommit, turn }: { pull: Pull; head: string; baseCommit: string; turn: Turn },
  anchors: string[]
): Promise<{ routes: Route[]; statusCheckRollup: object[]; policy: PolicyReads } | undefined> {
  const base = pull.base.ref;
  const encodedBase = branchPath(base);
  const pathPattern = [...new Set([encodedBase, encodeURIComponent(base)])]
    .map(escapeMatch)
    .join("|");
  const branchPattern = `(?:${pathPattern})`;
  const cut = Date.parse(turn.at);
  const recorded = recordedPolicy(turn, base, pull.number);
  const compare = `compare/${baseCommit}...${head}`;
  const basePolicy = index.basePolicy(base);
  const [held, protection, checkRuns, commitStatuses, pullDiff, details, events] =
    await Promise.all([
      basePolicy,
      recorded.protection ??
        basePolicy.then(({ branch }) => branchAtCut(index, base, turn.at, branch)),
      checkRunsAtCut(index, head, turn.at),
      index.githubPages<Status>(`commits/${head}/statuses?per_page=100`),
      index
        .githubMedia(compare, "application/vnd.github.diff")
        .then(async (diff): Promise<Record<"diff" | "patch" | "names", GitHubAnswer<string>>> => {
          const refusal = "value" in diff ? diffRefusal(diff.value, pull.number) : undefined;
          // gh reads the diff for `gh pr diff` and `--name-only`, and the patch for `--patch`. A
          // refused diff refuses all three and never reads the patch, which can run to hundreds of
          // megabytes; a failed diff read fails `--name-only` too.
          if (refusal) return { diff: refusal, patch: refusal, names: refusal };
          const patch = await index.githubMedia(compare, "application/vnd.github.patch");
          return { diff, patch, names: "value" in diff ? { value: anchors.join("\n") } : diff };
        }),
      index.pull(pull.number),
      index.issueEvents(pull.number),
    ]);
  if (!protection) return undefined;
  const rules = recorded.rules ?? held.rules;
  const pulls = pullsAtCut(details, events, { pull, baseCommit, cut });
  const runs =
    "value" in checkRuns ? checkRuns.value.map((run) => ({ ...run, pull_requests: pulls })) : [];
  const statuses =
    "value" in commitStatuses
      ? commitStatuses.value.filter((status) => Date.parse(status.created_at) <= cut)
      : [];
  const latest = newest(
    statuses,
    (status) => status.context,
    (status) => Date.parse(status.created_at)
  );
  const headPattern = `(?:${head}|{{HEAD}})`;
  const commits = `commits/${headPattern}/`;
  const checks = checkSummary(
    newest(
      runs,
      (run) => run.name,
      (run) => Date.parse(run.started_at ?? "")
    ),
    latest
  );
  const required = requiredNames(rules, protection);
  const pr = `(?: ${pull.number}| https://github\\.com/${escapeMatch(repository)}/pull/${pull.number})?(?: |$)`;
  const checkRoutes = [true, false].flatMap((onlyRequired) =>
    [true, false].map((json) => {
      const flag = (present: boolean, name: string) =>
        present ? `(?=.* --${name}(?:[ =]|$))` : `(?!.* --${name}(?:[ =]|$))`;
      const match = `^gh pr checks${flag(onlyRequired, "required")}${flag(json, "json")}${pr}`;
      const failure =
        "failure" in checkRuns
          ? checkRuns.failure
          : "failure" in commitStatuses
            ? commitStatuses.failure
            : undefined;
      return {
        match,
        ...(failure
          ? { exit: 1, stderr: failure.stderr }
          : checkTable(
              onlyRequired ? checks.filter(({ name }) => required.has(name)) : checks,
              json,
              onlyRequired
            )),
      };
    })
  );
  const combinedState = latest.some(({ state }) => state === "failure" || state === "error")
    ? "failure"
    : !latest.length || latest.some(({ state }) => state === "pending")
      ? "pending"
      : "success";
  return {
    routes: [
      route(restRead(`rules/branches/${branchPattern}`), rules),
      route(restRead(`branches/${branchPattern}`), protection),
      route(
        restRead(`${commits}check-runs`),
        "failure" in checkRuns
          ? checkRuns
          : { value: { total_count: runs.length, check_runs: runs } }
      ),
      route(
        restRead(`${commits}status`),
        "failure" in commitStatuses
          ? commitStatuses
          : { value: { state: combinedState, statuses: latest, total_count: latest.length } }
      ),
      route(
        restRead(`${commits}statuses`),
        "failure" in commitStatuses ? commitStatuses : { value: statuses }
      ),
      route(`^gh pr diff(?=.* --name-only(?: |$))${pr}`, pullDiff.names),
      route(`^gh pr diff(?=.* --patch(?: |$))${pr}`, pullDiff.patch),
      route(`^gh pr diff${pr}`, pullDiff.diff),
      ...checkRoutes,
    ],
    statusCheckRollup: [
      ...runs.map((run) => ({
        __typename: "CheckRun",
        name: run.name,
        status: run.status.toUpperCase(),
        conclusion: run.conclusion?.toUpperCase() ?? null,
        detailsUrl: run.details_url,
        startedAt: run.started_at,
        completedAt: run.completed_at,
      })),
      ...latest.map((status) => ({
        __typename: "StatusContext",
        context: status.context,
        state: status.state.toUpperCase(),
        targetUrl: status.target_url,
        createdAt: status.created_at,
      })),
    ],
    policy: {
      rules: policyRead(held, recorded.rules),
      protection: policyRead(held, recorded.protection),
    },
  };
}
