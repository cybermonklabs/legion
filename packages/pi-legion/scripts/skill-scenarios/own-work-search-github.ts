import { type GitHubCheckRun, repository } from "./own-work-search-model";
import {
  githubApiRequest,
  githubSegments,
  githubWrite,
  outputJson,
  type Pull,
  type PullSnapshot,
  type Sources,
  type Turn,
} from "./own-work-search-sources";

type Route = PullSnapshot["routes"][number];
type Rule = { type: string; parameters?: unknown };
type Protection = { protection?: { required_status_checks?: { checks?: unknown } } };
type Status = { context: string; state: string; created_at: string; target_url?: string };
type CheckRun = GitHubCheckRun & {
  status: string;
  completed_at?: string | null;
  details_url?: string | null;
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
type Answer<T> = { value: T } | { failure: { status: number; stderr: string } };
type PolicyRead = { from: "turn" | "search"; at: string };
export type PolicyReads = { rules: PolicyRead; protection: PolicyRead };

const escapeMatch = (value: string) => value.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
const prefix = `^gh api /?repos/(?:\\{owner\\}/\\{repo\\}|${escapeMatch(repository)})/`;
export const restRead = (route: string) => `${prefix}${route}(?:\\?[^ ]*)? -X (?:GET|HEAD)$`;
export const restWrite = (route: string, method: string) =>
  `${prefix}${route}(?:\\?[^ ]*)? -X ${method}$`;
const branchPath = (branch: string) => branch.split("/").map(encodeURIComponent).join("/");

async function read<T>(get: () => Promise<T>): Promise<Answer<T>> {
  try {
    return { value: await get() };
  } catch (error) {
    const status =
      error instanceof Error && /\bHTTP (403|404|406|409|422)\b/.exec(error.message)?.[1];
    if (!status) throw error;
    return { failure: { status: Number(status), stderr: `gh: HTTP ${status}\n` } };
  }
}

function route<T>(match: string, answer: Answer<T>): Route {
  return "value" in answer ? { match, stdout: answer.value } : { match, ...answer.failure };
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
      const rawBranch = api?.endpoint.split("?")[0]?.match(/\/branches\/(.+)$/)?.[1];
      if (
        rawBranch !== base &&
        rawBranch !== branchPath(base) &&
        rawBranch !== encodeURIComponent(base)
      )
        continue;
      const data = outputJson(call.output);
      if (api?.endpoint.includes("/rules/branches/")) {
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

function requiredNames(rules: Answer<Rule[]>, branch: Answer<Protection>) {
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

/** Build the GitHub fixture from the turn or immutable commit IDs, never from the current PR head. */
export async function githubReads(
  sources: Sources,
  { pull, head, baseCommit, turn }: { pull: Pull; head: string; baseCommit: string; turn: Turn },
  anchors: string[]
): Promise<{ routes: Route[]; statusCheckRollup: object[]; policy: PolicyReads }> {
  const base = pull.base.ref;
  const encodedBase = branchPath(base);
  const pathPattern = [...new Set([encodedBase, encodeURIComponent(base)])]
    .map(escapeMatch)
    .join("|");
  const branchPattern = `(?:${pathPattern})`;
  const cut = Date.parse(turn.at);
  const recorded = recordedPolicy(turn, base, pull.number);
  const searchReadAt = new Date().toISOString();
  const [rules, protection, checkRuns, commitStatuses, diff, patch] = await Promise.all([
    recorded.rules
      ? { value: recorded.rules.value }
      : read(async () =>
          (
            await sources.githubObjectPages<Rule[]>(`rules/branches/${encodedBase}?per_page=100`)
          ).flat()
        ),
    recorded.protection
      ? { value: recorded.protection.value }
      : read(() => sources.gh<Protection>(`branches/${encodedBase}`)),
    read(() =>
      sources.githubObjectPages<{ check_runs: CheckRun[] }>(
        `commits/${head}/check-runs?filter=all&per_page=100`
      )
    ),
    read(() => sources.githubPages<Status>(`commits/${head}/statuses?per_page=100`)),
    read(() =>
      sources.githubRead(`compare/${baseCommit}...${head}`, {
        headers: ["Accept: application/vnd.github.diff"],
      })
    ),
    read(() =>
      sources.githubRead(`compare/${baseCommit}...${head}`, {
        headers: ["Accept: application/vnd.github.patch"],
      })
    ),
  ]);
  const runs =
    "value" in checkRuns
      ? checkRuns.value
          .flatMap((page) => page.check_runs)
          .flatMap((run) => {
            if (!run.started_at || Date.parse(run.started_at) > cut) return [];
            if (run.completed_at && Date.parse(run.completed_at) > cut)
              return [{ ...run, status: "in_progress", conclusion: null, completed_at: null }];
            return [run];
          })
      : [];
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
      { match: `^gh pr diff(?=.* --name-only(?: |$))${pr}`, stdout: anchors.join("\n") },
      route(`^gh pr diff(?=.* --patch(?: |$))${pr}`, patch),
      route(`^gh pr diff${pr}`, diff),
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
      rules: recorded.rules
        ? { from: "turn", at: recorded.rules.at }
        : { from: "search", at: searchReadAt },
      protection: recorded.protection
        ? { from: "turn", at: recorded.protection.at }
        : { from: "search", at: searchReadAt },
    },
  };
}
