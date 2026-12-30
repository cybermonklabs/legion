import { pullRequestIdOf } from "@legion/dispatch-e2e/fake-github-ids";

export const project = "RMH";
export const own = "acme/many-heads-own";
const linkA = "acme/many-heads-linked-a";
const linkB = "acme/many-heads-linked-b";
export const repos = [own, linkA, linkB] as const;
type Repository = (typeof repos)[number];

export const installations: Readonly<Record<string, number>> = {
  [linkA]: 802,
  [linkB]: 803,
  [own]: 801,
};

const repositoryIds: Readonly<Record<string, number>> = {
  [linkA]: 802_001,
  [linkB]: 803_001,
  [own]: 801_001,
};

export function repositoryId(repository: string): number {
  const id = repositoryIds[repository];
  if (id === undefined) throw new Error(`the fixture names no GitHub id for ${repository}`);
  return id;
}

const ciRun = "proof";

export type IssueRole = "main" | "merged_only";

function sha(label: string): string {
  return new Bun.CryptoHasher("sha1").update(`results-many-heads:${label}`).digest("hex");
}

export interface Pull {
  readonly issue: IssueRole;
  readonly repo: Repository;
  readonly number: number;
  readonly state: "open" | "merged" | "closed";
  readonly announced: boolean;
  readonly head: string;
  readonly head_ref: string;
  readonly title: string;
  readonly body: string;
  readonly updated_at: string;
  readonly commit_messages: readonly string[];
  readonly merge_commit?: string;
  readonly merged_at?: string;
  readonly history: readonly string[];
}

const epoch = Date.parse("2026-11-01T00:00:00Z");
const at = (minutes: number) => new Date(epoch + minutes * 60_000).toISOString();
const historyOf = (label: string, count: number) =>
  Array.from({ length: count }, (_, index) => sha(`${label}-history-${index}`));

export function pullsOf(key: string, mergedOnlyKey: string): Pull[] {
  const pulls: Pull[] = [];
  for (const [index, number] of [401, 402, 403].entries()) {
    pulls.push({
      announced: true,
      body: `Part ${index + 1} of ${key}.`,
      commit_messages: [`Part ${index + 1} of the work`],
      head: sha(`own-open-${number}-head`),
      head_ref: `legion/${key}${index === 0 ? "" : `-${"bc"[index - 1]}`}`,
      history: historyOf(`own-open-${number}`, number === 401 ? 60 : 30),
      issue: "main",
      number,
      repo: own,
      state: "open",
      title: `${key}: open part ${index + 1}`,
      updated_at: at(10_000 + number),
    });
  }
  pulls.push({
    announced: false,
    body: "Carries a shared piece of the cache.",
    commit_messages: [`Carry the shared cache piece\n\nDispatch: ${key}`],
    head: sha("own-open-404-head"),
    head_ref: "work/shared-cache",
    history: [],
    issue: "main",
    number: 404,
    repo: own,
    state: "open",
    title: "Shared cache piece",
    updated_at: at(10_404),
  });
  for (let index = 0; index < 196; index++) {
    const number = 1001 + index;
    pulls.push({
      announced: true,
      body: `Merged work of ${key}.`,
      commit_messages: [`Merged change ${number}`],
      head: sha(`own-merged-${number}-head`),
      head_ref: `legion/${key}-m${number}`,
      history: historyOf(`own-merged-${number}`, index < 130 ? 2 : 1),
      issue: "main",
      merge_commit: sha(`own-merged-${number}-merge`),
      merged_at: at(index * 10),
      number,
      repo: own,
      state: "merged",
      title: `${key}: merged change ${number}`,
      updated_at: at(index * 10 + 1),
    });
  }
  for (let index = 0; index < 36; index++) {
    const number = 1201 + index;
    pulls.push({
      announced: true,
      body: `Abandoned work of ${key}.`,
      commit_messages: [`Closed change ${number}`],
      head: sha(`own-closed-${number}-head`),
      head_ref: `legion/${key}-x${number}`,
      history: index < 5 ? historyOf(`own-closed-${number}`, 1) : [],
      issue: "main",
      number,
      repo: own,
      state: "closed",
      title: `${key}: closed change ${number}`,
      updated_at: at(5_000 + index),
    });
  }
  for (const [repo, numbers, tag] of [
    [linkA, [501, 502, 503], "linked-a"],
    [linkB, [601, 602, 603], "linked-b"],
  ] as const) {
    for (const [index, number] of numbers.entries()) {
      pulls.push({
        announced: true,
        body: "Work in another repository.",
        commit_messages: ["Work in another repository"],
        head: sha(`${tag}-open-${number}-head`),
        head_ref: `work/${tag}-${number}`,
        history: historyOf(`${tag}-open-${number}`, index < 2 ? 7 : 6),
        issue: "main",
        number,
        repo,
        state: "open",
        title: `Linked work ${number}`,
        updated_at: at(20_000 + number),
      });
    }
  }
  for (const [index, number] of [2001, 2002, 2003].entries()) {
    pulls.push({
      announced: true,
      body: `Merged work of ${mergedOnlyKey}.`,
      commit_messages: [`Merged change ${number}`],
      head: sha(`merged-only-${number}-head`),
      head_ref: `legion/${mergedOnlyKey}-${"abc"[index]}`,
      history: [],
      issue: "merged_only",
      merge_commit: sha(`merged-only-${number}-merge`),
      merged_at: at(30_000 + index * 10),
      number,
      repo: own,
      state: "merged",
      title: `${mergedOnlyKey}: merged change ${number}`,
      updated_at: at(30_001 + index * 10),
    });
  }
  pulls.push({
    announced: false,
    body: "Follow-up work.",
    commit_messages: [`Tidy the shared cache\n\nDispatch: ${mergedOnlyKey}`],
    head: sha("merged-only-2010-head"),
    head_ref: "work/cache-tidy",
    history: historyOf("merged-only-2010", 1),
    issue: "merged_only",
    number: 2010,
    repo: own,
    state: "open",
    title: "Tidy the shared cache",
    updated_at: at(30_100),
  });
  return pulls;
}

export interface CheckPlan {
  readonly issue: IssueRole;
  readonly id: string;
  readonly when: "before_merge" | "after_merge" | "default_branch";
  readonly ci?: string;
  readonly pass: "yes" | "no" | null;
}

const historyChecks = [
  "h-selectors",
  "h-root",
  "h-deletes",
  "h-app-edit",
  "h-grants",
  "h-view-scope",
] as const;

function checksOf(): CheckPlan[] {
  const main = (id: string, pass: "yes" | "no" | null, extra: Partial<CheckPlan> = {}) => ({
    id,
    issue: "main" as const,
    pass,
    when: "before_merge" as const,
    ...extra,
  });
  const checks: CheckPlan[] = [
    main("h-selectors", "no"),
    main("h-root", "yes"),
    main("h-deletes", "no"),
    main("h-app-edit", "no"),
    main("h-grants", "no"),
    main("h-view-scope", "no"),
    main("c-left-behind", "no"),
    main("c-retracted", "no"),
    main("c-closed", "no"),
    main("c-ci", null, { ci: ciRun }),
    main("c-after", null, { when: "after_merge" }),
    main("c-default", null, { when: "default_branch" }),
  ];
  for (let index = 1; index <= 22; index++) {
    checks.push(main(`q-${String(index).padStart(2, "0")}`, "no"));
  }
  checks.push({ id: "m-final", issue: "merged_only", pass: "no", when: "before_merge" });
  return checks;
}

export interface PlannedResult {
  readonly issue: IssueRole;
  readonly check: string;
  readonly commit: string;
  readonly repo: string;
  readonly verdict: "pass" | "fail";
  readonly stands: "at_basis" | "other_commit" | null;
  readonly retract?: boolean;
}

function pullOf(pulls: readonly Pull[], repo: string, number: number): Pull {
  const found = pulls.find((each) => each.repo === repo && each.number === number);
  if (found === undefined) throw new Error(`no pull request ${repo}#${number}`);
  return found;
}

export function resultsOf(pulls: readonly Pull[]): PlannedResult[] {
  const ofIssue = pulls.filter((each) => each.issue === "main");
  const open = ofIssue.filter((each) => each.state === "open");
  const merged = ofIssue.filter((each) => each.state === "merged");
  const history = ofIssue
    .filter((each) => each.state !== "closed")
    .flatMap((each) => each.history.map((commit) => ({ commit, repo: each.repo })));
  const out: PlannedResult[] = [];
  const add = (
    check: string,
    at: { readonly commit: string; readonly repo: string },
    stands: PlannedResult["stands"],
    verdict: "pass" | "fail" = "pass"
  ) => out.push({ check, commit: at.commit, issue: "main", repo: at.repo, stands, verdict });
  const head = (each: Pull) => ({ commit: each.head, repo: each.repo });

  for (const commit of history.slice(0, 14)) add("h-selectors", commit, "other_commit", "fail");
  for (const commit of history) add("h-selectors", commit, "other_commit");
  for (const each of merged.slice(0, 20)) add("h-selectors", head(each), "at_basis");
  for (const each of open.filter((one) => one.announced))
    add("h-selectors", head(each), "at_basis");

  const rootHistory = history.filter((commit) => commit.repo === own).slice(120, 150);
  for (const commit of rootHistory) add("h-root", commit, "other_commit");
  for (const commit of rootHistory.slice(0, 10)) add("h-root", commit, "other_commit");
  for (const each of open) add("h-root", head(each), "at_basis");

  const deletes = [
    ...pullOf(pulls, own, 402).history.map((commit) => ({ commit, repo: own })),
    ...pullOf(pulls, linkA, 501).history.map((commit) => ({ commit, repo: linkA })),
  ];
  for (const commit of deletes) add("h-deletes", commit, "other_commit");
  add("h-deletes", deletes[0] ?? { commit: "", repo: own }, "other_commit");

  const appEdit = pullOf(pulls, own, 403)
    .history.slice(0, 3)
    .map((commit) => ({ commit, repo: own }));
  for (const commit of appEdit) add("h-app-edit", commit, "other_commit", "fail");
  for (const commit of appEdit) add("h-app-edit", commit, "other_commit");
  add("h-app-edit", head(pullOf(pulls, own, 401)), "at_basis");

  for (const commit of pullOf(pulls, linkB, 601).history.slice(0, 4)) {
    add("h-grants", { commit, repo: linkB }, "other_commit");
  }

  add("h-view-scope", head(pullOf(pulls, own, 401)), "at_basis");
  add("h-view-scope", head(pullOf(pulls, own, 402)), "at_basis", "fail");

  const leftBehind = pullOf(pulls, own, 401).history.at(-1) ?? "";
  add("c-left-behind", { commit: leftBehind, repo: own }, "other_commit");

  for (const each of open) {
    out.push({
      check: "c-retracted",
      commit: each.head,
      issue: "main",
      repo: each.repo,
      retract: each.repo === own && each.number === 402,
      stands: "at_basis",
      verdict: "pass",
    });
  }

  for (const each of ofIssue.filter((one) => one.state === "closed" && one.history.length > 0)) {
    add("c-closed", { commit: each.history[0] ?? "", repo: own }, "other_commit");
  }

  add("c-after", { commit: pullOf(pulls, own, 1196).merge_commit ?? "", repo: own }, null);
  add("c-default", { commit: pullOf(pulls, own, 1100).merge_commit ?? "", repo: own }, null);

  const finalHead = pullOf(pulls, own, 2003).head;
  const revealing = pullOf(pulls, own, 2010).history[0] ?? "";
  out.push(
    {
      check: "m-final",
      commit: finalHead,
      issue: "merged_only",
      repo: own,
      stands: "at_basis",
      verdict: "pass",
    },
    {
      check: "m-final",
      commit: revealing,
      issue: "merged_only",
      repo: own,
      stands: "other_commit",
      verdict: "pass",
    }
  );
  return out;
}

export interface Cardinality {
  readonly all_results: number;
  readonly distinct_commits: number;
  readonly per_check: Readonly<
    Record<string, { readonly rows: number; readonly distinct: number }>
  >;
  readonly rows: number;
}

function cardinalityOf(results: readonly PlannedResult[]): Cardinality {
  const perCheck: Record<string, { rows: number; distinct: number }> = {};
  const ofSix = results.filter((result) =>
    (historyChecks as readonly string[]).includes(result.check)
  );
  for (const check of historyChecks) {
    const rows = ofSix.filter((result) => result.check === check);
    perCheck[check] = { distinct: new Set(rows.map((row) => row.commit)).size, rows: rows.length };
  }
  return {
    all_results: results.length,
    distinct_commits: new Set(ofSix.map((result) => result.commit)).size,
    per_check: perCheck,
    rows: ofSix.length,
  };
}

export function githubSeedOf(
  pulls: readonly Pull[],
  phase: "record" | "read"
): Record<string, unknown> {
  const seed: Record<string, unknown> = {};
  for (const repo of repos) {
    const mine = pulls.filter((each) => each.repo === repo);
    const mainHead = sha(`${repo}-main-head`);
    const commitPulls: Record<string, number[]> = {};
    const withheld: string[] = [];
    for (const each of mine) {
      for (const commit of [...each.history, each.head]) {
        if (phase === "record" && !each.announced) withheld.push(commit);
        else commitPulls[commit] = [each.number];
      }
    }
    const checkRuns: Record<string, unknown[]> = {};
    for (const run of ciRunsOf(pulls).filter((each) => each.repo === repo)) {
      checkRuns[run.head] = [
        {
          check_suite_id: run.suite,
          completed_at: run.completed_at,
          conclusion: "success",
          id: run.id,
          name: ciRun,
          status: "completed",
        },
      ];
    }
    seed[repo] = {
      actions: "read",
      branch_commits: {
        main: [
          ...mine.filter((each) => each.state === "merged").map((each) => each.merge_commit ?? ""),
          mainHead,
        ],
      },
      check_runs: checkRuns,
      commit_pulls: commitPulls,
      commits: [mainHead, ...withheld],
      contents: "read",
      database_id: repositoryId(repo),
      default_branch: "main",
      installation_id: installations[repo],
      pull_requests: "read",
      pulls: Object.fromEntries(
        mine.map((each) => [
          String(each.number),
          {
            base_ref: "main",
            body: each.body,
            messages: each.commit_messages,
            head_ref: each.head_ref,
            head_repo: each.repo,
            head_sha: each.head,
            merge_commit_sha: each.merge_commit,
            merged: each.state === "merged",
            merged_at: each.merged_at,
            state: each.state === "open" ? "open" : "closed",
            title: each.title,
            updated_at: each.updated_at,
          },
        ])
      ),
    };
  }
  return seed;
}

export interface CIRun {
  readonly repo: Repository;
  readonly number: number;
  readonly head: string;
  readonly id: number;
  readonly suite: number;
  readonly workflow_run: number;
  readonly completed_at: string;
}

export function ciRunsOf(pulls: readonly Pull[]): CIRun[] {
  return repos.flatMap((repo) =>
    pulls
      .filter((each) => each.repo === repo && each.issue === "main" && each.state === "open")
      .map((each, index) => ({
        completed_at: at(40_000 + index),
        head: each.head,
        id: 7000 + each.number,
        number: each.number,
        repo,
        suite: 9000 + each.number,
        workflow_run: 8000 + each.number,
      }))
  );
}

export function checkRunLink(run: CIRun): string {
  return `https://github.com/${run.repo}/runs/${run.id}`;
}

function repositoryPayloadOf(fullName: string) {
  const [owner = "", name = ""] = fullName.split("/");
  return {
    default_branch: "main",
    full_name: fullName,
    id: repositoryId(fullName),
    name,
    owner: { login: owner },
  };
}

export function ciDeliveriesOf(
  run: CIRun
): readonly { readonly event: string; readonly body: Record<string, unknown> }[] {
  const ended = Date.parse(run.completed_at);
  const minutes = (count: number) => new Date(ended + count * 60_000).toISOString();
  const suiteCreated = minutes(-2);
  const app = { id: 15368, slug: "github-actions" };
  const repository = repositoryPayloadOf(run.repo);
  const sender = { login: "github-actions[bot]", type: "Bot" };
  const branch = `pr-${run.number}`;
  return [
    {
      body: {
        action: "completed",
        check_run: {
          app,
          check_suite: {
            created_at: suiteCreated,
            head_branch: branch,
            head_sha: run.head,
            id: run.suite,
          },
          completed_at: run.completed_at,
          conclusion: "success",
          head_sha: run.head,
          html_url: checkRunLink(run),
          id: run.id,
          name: ciRun,
          output: { summary: null, title: null },
          pull_requests: [],
          started_at: minutes(-1),
          status: "completed",
        },
        repository,
        sender,
      },
      event: "check_run",
    },
    {
      body: {
        action: "completed",
        repository,
        sender,
        workflow_run: {
          check_suite_id: run.suite,
          conclusion: "success",
          event: "pull_request",
          head_branch: branch,
          head_repository: repository,
          head_sha: run.head,
          html_url: `https://github.com/${run.repo}/actions/runs/${run.workflow_run}`,
          id: run.workflow_run,
          name: "ci.yaml",
          path: ".github/workflows/ci.yaml",
          pull_requests: [],
          repository,
          run_attempt: 1,
          run_started_at: suiteCreated,
          status: "completed",
        },
      },
      event: "workflow_run",
    },
    {
      body: {
        action: "completed",
        check_suite: {
          app,
          conclusion: "success",
          created_at: suiteCreated,
          head_branch: branch,
          head_sha: run.head,
          id: run.suite,
          latest_check_runs_count: 1,
          pull_requests: [],
          status: "completed",
          updated_at: minutes(1),
        },
        repository,
        sender,
      },
      event: "check_suite",
    },
  ];
}

export function envelopeOf(pull: Pull): Record<string, string> {
  const payload: Record<string, string> = {
    action: pull.state === "open" ? "opened" : "closed",
    base_ref: "main",
    base_sha: sha(`${pull.repo}-main-head`),
    body: pull.body,
    head_ref: pull.head_ref,
    head_repo: pull.repo,
    head_sha: pull.head,
    kind: "pr",
    merged: pull.state === "merged" ? "true" : "false",
    number: String(pull.number),
    pull_repository_id: String(repositoryId(pull.repo)),
    pull_request_id: String(pullRequestIdOf(repositoryId(pull.repo), pull.number)),
    repo: pull.repo,
    state: pull.state === "open" ? "open" : "closed",
    title: pull.title,
    updated_at: pull.updated_at,
    url: `https://github.com/${pull.repo}/pull/${pull.number}`,
  };
  if (pull.merge_commit !== undefined) payload.merge_commit_sha = pull.merge_commit;
  if (pull.merged_at !== undefined) payload.merged_at = pull.merged_at;
  return payload;
}

function checkBlockOf(key: string, check: Pick<CheckPlan, "id" | "when" | "ci">): string {
  const attributes = [
    `#${check.id}`,
    ...(check.when === "before_merge" ? [] : [`when="${check.when}"`]),
    `serves="dispatch://${key}/spec#b-r1"`,
    'surface="cli"',
    ...(check.ci === undefined
      ? ['run="bash scripts/e2e/results-many-heads.sh"']
      : [`ci_check="${check.ci}"`]),
    'negative_control="Break what the check proves and its run fails."',
  ];
  return `:::check{${attributes.join(" ")}}\nThe synthetic check ${check.id}.\n:::\n`;
}

export function verificationOf(key: string, issue: IssueRole): string {
  const blocks = checksOf()
    .filter((check) => check.issue === issue)
    .map((check) => checkBlockOf(key, check));
  return `How ${key} is proved.\n\n${blocks.join("\n")}`;
}

export const cutRoles = ["credited", "other", "unrelated"] as const;
export type CutRole = (typeof cutRoles)[number];

export const cutCheck = "w-cut";
export const cutAuthor = "cache-keeper";

const cutCommits = 300;
const cutTrailers: Readonly<Record<number, CutRole>> = { 20: "other", 280: "credited" };

export interface CutPull {
  readonly repo: Repository;
  readonly number: number;
  readonly url: string;
  readonly title: string;
  readonly body: string;
  readonly head: string;
  readonly head_ref: string;
  readonly base_sha: string;
  readonly merge_commit: string;
  readonly merged_at: string;
  readonly messages: readonly string[];
}

export function cutPullOf(keys: Readonly<Record<CutRole, string>>): CutPull {
  return {
    base_sha: sha(`${own}-main-head`),
    body: "Moves every cache file into one layout.",
    head: sha("cut-list-head"),
    head_ref: "work/cache-layout",
    merge_commit: sha("cut-list-merge"),
    merged_at: at(50_000),
    messages: Array.from({ length: cutCommits }, (_, index) => {
      const step = `Lay out the cache, step ${index + 1}`;
      const role = cutTrailers[index + 1];
      return role === undefined ? step : `${step}\n\nDispatch: ${keys[role]}`;
    }),
    number: 3001,
    repo: own,
    title: "Lay out the cache",
    url: `https://github.com/${own}/pull/3001`,
  };
}

export function cutResultCommitOf(role: CutRole, pull: CutPull): string {
  return role === "credited" ? pull.head : sha(`cut-list-${role}-result`);
}

export function cutVerificationOf(key: string): string {
  return `How ${key} is proved.\n\n${checkBlockOf(key, { id: cutCheck, when: "before_merge" })}`;
}

export type CutEvent = "closed" | "labeled" | "linked";

const cutEvents: Readonly<
  Record<CutEvent, { action: string; labels: readonly string[]; updated_at: string }>
> = {
  closed: { action: "closed", labels: ["non-task"], updated_at: at(50_000) },
  labeled: { action: "labeled", labels: ["non-task", "follow-up"], updated_at: at(50_010) },
  linked: {
    action: "labeled",
    labels: ["non-task", "follow-up", "cache"],
    updated_at: at(50_020),
  },
};

export function cutRepoPatchOf(
  seed: Record<string, unknown>,
  pull: CutPull,
  event: CutEvent
): Record<string, unknown> {
  const repo = seed[pull.repo] as {
    readonly branch_commits: { readonly main: readonly string[] };
    readonly pulls: Readonly<Record<string, unknown>>;
  };
  const { labels, updated_at } = cutEvents[event];
  return {
    branch_commits: {
      main: [
        cutResultCommitOf("other", pull),
        cutResultCommitOf("unrelated", pull),
        pull.merge_commit,
        ...repo.branch_commits.main,
      ],
    },
    pulls: {
      ...repo.pulls,
      [String(pull.number)]: {
        author: cutAuthor,
        base_ref: "main",
        base_sha: pull.base_sha,
        body: pull.body,
        head_ref: pull.head_ref,
        head_repo: pull.repo,
        head_sha: pull.head,
        labels,
        merge_commit_sha: pull.merge_commit,
        merged: true,
        merged_at: pull.merged_at,
        messages: pull.messages,
        state: "closed",
        title: pull.title,
        updated_at,
      },
    },
  };
}

export function cutWebhookOf(pull: CutPull, event: CutEvent): Record<string, unknown> {
  const { action, labels, updated_at } = cutEvents[event];
  const repository = repositoryPayloadOf(pull.repo);
  const author = { login: cutAuthor };
  return {
    action,
    ...(action === "labeled" ? { label: { name: labels.at(-1) } } : {}),
    number: pull.number,
    pull_request: {
      base: { ref: "main", repo: repository, sha: pull.base_sha },
      body: pull.body,
      commits: pull.messages.length,
      draft: false,
      head: { ref: pull.head_ref, repo: repository, sha: pull.head },
      html_url: pull.url,
      id: pullRequestIdOf(repositoryId(pull.repo), pull.number),
      labels: labels.map((name) => ({ name })),
      merge_commit_sha: pull.merge_commit,
      merged: true,
      merged_at: pull.merged_at,
      merged_by: author,
      number: pull.number,
      state: "closed",
      title: pull.title,
      updated_at,
      user: author,
    },
    repository,
    sender: author,
  };
}

export interface OpenHead {
  readonly repo: string;
  readonly number: number;
  readonly head: string;
  readonly announced: boolean;
}

export interface RecordedResult extends PlannedResult {
  readonly id: string;
}

export interface Manifest {
  readonly issue: string;
  readonly merged_only_issue: string;
  readonly own: string;
  readonly linked: readonly string[];
  readonly installations: Readonly<Record<string, number>>;
  readonly github_seed: Record<string, unknown>;
  readonly ci_runs: readonly CIRun[];
  readonly open_heads: readonly OpenHead[];
  readonly merged: number;
  readonly checks: readonly CheckPlan[];
  readonly recorded: readonly RecordedResult[];
  readonly at_open: string;
  readonly at_none: string;
  readonly merged_only: {
    readonly check: string;
    readonly final_head: string;
    readonly merged: readonly { readonly number: number; readonly head: string }[];
    readonly open: { readonly number: number; readonly head: string };
    readonly revealing_commit: string;
  };
  readonly targets: {
    readonly unannounced_head: string;
    readonly unannounced_commits: string;
    readonly closed_history: readonly string[];
    readonly ci_head: string;
    readonly merged_only_revealing: string;
  };
  readonly cardinality: Cardinality;
}

export function manifestOf(key: string, mergedOnlyKey: string, ids: readonly string[]): Manifest {
  const pulls = pullsOf(key, mergedOnlyKey);
  const planned = resultsOf(pulls);
  const open = pulls.filter((each) => each.issue === "main" && each.state === "open");
  const mergedOnly = pulls.filter((each) => each.issue === "merged_only");
  return {
    at_none: pullOf(pulls, own, 1001).history[0] ?? "",
    at_open: pullOf(pulls, own, 401).head,
    cardinality: cardinalityOf(planned),
    checks: checksOf(),
    ci_runs: ciRunsOf(pulls),
    github_seed: githubSeedOf(pulls, "read"),
    installations,
    issue: key,
    linked: [linkA, linkB],
    merged: pulls.filter((each) => each.issue === "main" && each.state === "merged").length,
    merged_only: {
      check: "m-final",
      final_head: pullOf(pulls, own, 2003).head,
      merged: mergedOnly
        .filter((each) => each.state === "merged")
        .map((each) => ({ head: each.head, number: each.number })),
      open: { head: pullOf(pulls, own, 2010).head, number: 2010 },
      revealing_commit: pullOf(pulls, own, 2010).history[0] ?? "",
    },
    merged_only_issue: mergedOnlyKey,
    open_heads: open.map((each) => ({
      announced: each.announced,
      head: each.head,
      number: each.number,
      repo: each.repo,
    })),
    own,
    recorded: planned.map((result, index) => ({ ...result, id: ids[index] ?? "" })),
    targets: {
      ci_head: `${own}@${pullOf(pulls, own, 401).head}`,
      closed_history: pulls
        .filter((each) => each.state === "closed" && each.history.length > 0)
        .map((each) => `${own}@${each.history[0]}`),
      merged_only_revealing: `${own}@${pullOf(pulls, own, 2010).history[0]}`,
      unannounced_commits: `${own}#404`,
      unannounced_head: `${own}@${pullOf(pulls, own, 404).head}`,
    },
  };
}
