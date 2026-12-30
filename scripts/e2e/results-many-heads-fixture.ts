import { hashedId, pullRequestIdOf } from "@legion/dispatch-e2e/fake-github-ids";

export const project = "RMH";
export const own = "acme/many-heads-own";
const linkA = "acme/many-heads-linked-a";
const linkB = "acme/many-heads-linked-b";
export const repos = [own, linkA, linkB] as const;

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
  readonly repo: string;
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

const offBranchChecks = ["d-branch-1", "d-branch-2", "d-branch-3", "d-branch-4"] as const;

const ownOffBranchCommits = Array.from({ length: 43 }, (_, index) =>
  sha(`own-off-branch-${index}`)
);

function offBranchCommitsOf(pulls: readonly Pull[]): string[] {
  const closed = pulls
    .filter((each) => each.issue === "main" && each.state === "closed" && each.history.length > 0)
    .map((each) => each.history[0] ?? "");
  return [...closed, ...ownOffBranchCommits];
}

function titleCreditedOf(pulls: readonly Pull[]): number[] {
  return pulls
    .filter((each) => each.issue === "main" && each.state === "merged")
    .slice(100, 141)
    .map((each) => each.number);
}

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
    ...offBranchChecks.map((id) => main(id, "no", { when: "default_branch" })),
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

  const offBranch = offBranchCommitsOf(pulls).map((commit) => ({ commit, repo: own }));
  for (const [index, check] of offBranchChecks.entries()) {
    const at =
      index < 3
        ? offBranch.slice(index * 16, index * 16 + 16)
        : offBranch.filter((_, place) => place % 3 === 0);
    for (const commit of at) add(check, commit, "other_commit");
  }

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
  phase: "record" | "read",
  history: HistoryCase
): Record<string, unknown> {
  const seed: Record<string, unknown> = { [historyRepo]: historySeedOf(history, phase) };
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
      branch_commits: mainAncestry(mine, mainHead),
      check_runs: checkRuns,
      commit_pulls: commitPulls,
      commits: [mainHead, ...withheld, ...(repo === own ? ownOffBranchCommits : [])],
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

function mainAncestry(
  pulls: readonly { state: string; merge_commit?: string }[],
  mainHead: string
): Record<string, readonly string[]> {
  const refTip = new Bun.CryptoHasher("sha1").update("{}").digest("hex");
  const main = pulls.flatMap((pull) =>
    pull.state === "merged" && pull.merge_commit ? [pull.merge_commit] : []
  );
  main.push(mainHead, refTip);
  return { main, [refTip]: main };
}

export interface CIRun {
  readonly repo: string;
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

export function ciDeliveriesOf(
  run: CIRun,
  expectedRuns = 1
): readonly { readonly event: string; readonly body: Record<string, unknown> }[] {
  const [owner = "", name = ""] = run.repo.split("/");
  const ended = Date.parse(run.completed_at);
  const minutes = (count: number) => new Date(ended + count * 60_000).toISOString();
  const suiteCreated = minutes(-2);
  const app = { id: 15368, slug: "github-actions" };
  const repository = {
    default_branch: "main",
    full_name: run.repo,
    id: repositoryId(run.repo),
    name,
    owner: { login: owner },
  };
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
          latest_check_runs_count: expectedRuns,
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
    default_branch: "main",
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

export function verificationOf(key: string, issue: IssueRole): string {
  const blocks = checksOf()
    .filter((check) => check.issue === issue)
    .map((check) => {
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
    });
  return `How ${key} is proved.\n\n${blocks.join("\n")}`;
}

export interface OpenHead {
  readonly repo: string;
  readonly number: number;
  readonly head: string;
  readonly announced: boolean;
}

export interface LinkedHead {
  readonly commit: string;
  readonly pull: string;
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
    readonly merged_reread: number;
    readonly linked_heads: readonly LinkedHead[];
  };
  readonly cardinality: Cardinality;
  readonly cold_read: {
    readonly off_branch_commits: readonly string[];
    readonly title_credited: readonly number[];
  };
  readonly history: HistoryManifest;
}

export function manifestOf(
  key: string,
  mergedOnlyKey: string,
  ids: readonly string[],
  historyKeys: HistoryKeys
): Manifest {
  const history = historyCaseOf(historyKeys);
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
    cold_read: {
      off_branch_commits: offBranchCommitsOf(pulls),
      title_credited: titleCreditedOf(pulls),
    },
    github_seed: githubSeedOf(pulls, "read", history),
    history: historyManifestOf(history),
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
      linked_heads: open
        .filter((each) => each.repo !== own)
        .map((each) => ({
          commit: `${each.repo}@${each.head}`,
          pull: `${each.repo}#${each.number}`,
        })),
      merged_only_revealing: `${own}@${pullOf(pulls, own, 2010).history[0]}`,
      merged_reread: pullOf(pulls, own, 1001).number,
      unannounced_commits: `${own}#404`,
      unannounced_head: `${own}@${pullOf(pulls, own, 404).head}`,
    },
  };
}

export const historyProject = "RMHH";
export const historyRepo = "acme/many-heads-history";
export const historyInstallation = 804;

export const historyRoles = [
  "merged31",
  "held_newest",
  "held_oldest",
  "held_branch",
  "sized",
  "y3",
  "y4",
  "x5",
  "y7",
  "y10",
  "w8",
  "w10",
  "x_seeded",
  "y_seeded",
  "y15",
] as const;
export type HistoryRole = (typeof historyRoles)[number];
export type HistoryKeys = Readonly<Record<HistoryRole, string>>;

export const historyTitles: Readonly<Record<HistoryRole, string>> = {
  held_branch: "The issue the branches of 28 open pull requests name",
  held_newest: "The issue a trailer in the newest commits of long histories names",
  held_oldest: "The issue a trailer in the oldest commits of long histories names",
  merged31: "A merged issue whose result commits 31 open pull requests hold",
  sized: "An issue whose one result commit a 6,829-commit history holds",
  w10: "An issue beside a closed pull request whose history passes the commit bound",
  w8: "An issue beside a closed pull request whose history does not add up",
  x5: "The issue the newest commits name, which no older commit contradicts",
  x_seeded: "The issue an older commit of a cut list names",
  y10: "An issue an open pull request past the commit bound may hold",
  y15: "An issue whose pull request's history the intake read past its deadline",
  y3: "The issue an older commit names past a newer trailer",
  y4: "The issue only an older commit names",
  y7: "The issue an older commit names past a compare page over 1 MiB",
  y_seeded: "The issue the newest commits of a cut list credit",
};

export const comparePageCommits = 250;

const sizedCommits = 6_829;

const earlierPageBytes = [
  1_074_200, 1_016_186, 1_014_315, 988_774, 1_134_695, 1_285_277, 1_236_990, 1_202_839, 1_267_823,
  1_234_857, 1_195_343, 1_218_847, 1_271_283, 965_022, 732_960, 359_029,
] as const;

const sizedPageBytes: readonly number[] = (() => {
  const full = earlierPageBytes.slice(0, -1);
  const fullPages = Math.floor(sizedCommits / comparePageCommits);
  return [
    1_347_317,
    ...Array.from({ length: fullPages - 1 }, (_, index) => full[index % full.length] ?? 0),
    earlierPageBytes.at(-1) ?? 0,
  ];
})();

const secondPageOneBytes = 1_055_087;

const widthCommits = 9_999;

const sharedBodyBytes = 47_400;
const sharedBody = "This pull request carries a share of the long-running work. "
  .repeat(Math.ceil(sharedBodyBytes / 60))
  .slice(0, sharedBodyBytes);

export type HistoryPullName =
  | "merged31"
  | "long_a"
  | "long_b"
  | "long_c"
  | "sized"
  | "a3"
  | "a4"
  | "a5"
  | "a7"
  | "a10"
  | "a15"
  | "closed_a8"
  | "closed_a10"
  | "seeded"
  | "own_w8"
  | "own_w10"
  | "own_y10"
  | "width";

export type Announce = "seed" | "prior" | "cell" | "never";

export interface HistoryShape {
  readonly base_sha: string;
  readonly commits?: number;
  readonly total_commits?: number;
  readonly status?: string;
  readonly files?: number;
  readonly page_bytes?: readonly number[];
}

export interface HistoryPull {
  readonly name: HistoryPullName | null;
  readonly number: number;
  readonly state: "open" | "merged" | "closed";
  readonly announce: Announce;
  readonly head: string;
  readonly head_ref: string;
  readonly title: string;
  readonly body: string;
  readonly messages: readonly string[];
  readonly history?: HistoryShape;
  readonly merge_commit?: string;
  readonly merged_at?: string;
  readonly updated_at: string;
  readonly earlier_heads: readonly string[];
}

function historyCommitOf(number: number, index: number): string {
  return `${number.toString(16).padStart(32, "0")}${(index + 1).toString(16).padStart(8, "0")}`;
}

export interface HistoryResult {
  readonly issue: HistoryRole;
  readonly check: string;
  readonly commit: string;
}

export interface HistoryCase {
  readonly keys: HistoryKeys;
  readonly pulls: readonly HistoryPull[];
  readonly commitPulls: Readonly<Record<string, readonly number[]>>;
  readonly checks: Readonly<Partial<Record<HistoryRole, readonly string[]>>>;
  readonly results: readonly HistoryResult[];
}

function trailered(
  messages: readonly string[],
  oldest: string | null,
  newest: string | null
): string[] {
  const out = [...messages];
  const last = out.length - 1;
  if (oldest !== null) out[0] = `${out[0]}\n\nDispatch: ${oldest}`;
  if (newest !== null) out[last] = `${out[last]}\n\nDispatch: ${newest}`;
  return out;
}

export function historyPullOf(pulls: readonly HistoryPull[], name: HistoryPullName): HistoryPull {
  const found = pulls.find((each) => each.name === name);
  if (found === undefined) throw new Error(`the history case holds no pull request ${name}`);
  return found;
}

export function historyCaseOf(keys: HistoryKeys): HistoryCase {
  const base = (number: number) => sha(`history-${number}-base`);
  const head = (number: number) => sha(`history-${number}-head`);
  const updated = (number: number) => at(31_000 + (number % 10_000));
  const plain = (count: number) =>
    Array.from({ length: count }, (_, index) => `Change ${index + 1} of the work`);
  const open = (
    name: HistoryPullName | null,
    number: number,
    announce: Announce,
    fields: Pick<HistoryPull, "head_ref" | "title" | "body" | "messages"> & {
      readonly history?: Omit<HistoryShape, "base_sha">;
    }
  ): HistoryPull => ({
    announce,
    body: fields.body,
    earlier_heads: [],
    head: head(number),
    head_ref: fields.head_ref,
    history:
      fields.history === undefined ? undefined : { base_sha: base(number), ...fields.history },
    messages: fields.messages,
    name,
    number,
    state: "open",
    title: fields.title,
    updated_at: updated(number),
  });
  const long = (
    name: HistoryPullName,
    number: number,
    count: number,
    shape: Omit<HistoryShape, "base_sha">
  ) =>
    open(name, number, "never", {
      body: sharedBody,
      head_ref: `work/history-${number}`,
      history: shape,
      messages: trailered(plain(count), keys.held_oldest, keys.held_newest),
      title: `Long-running work ${number}`,
    });
  const cut = (
    name: HistoryPullName,
    number: number,
    announce: Announce,
    oldest: string | null,
    newest: string | null,
    shape: Omit<HistoryShape, "base_sha"> = {}
  ) =>
    open(name, number, announce, {
      body: "A change in the history repository.",
      head_ref: `work/change-${number}`,
      history: shape,
      messages: trailered(plain(300), oldest, newest),
      title: `A change of ${number} commits' history`,
    });
  const own = (name: HistoryPullName, number: number, key: string) =>
    open(name, number, "seed", {
      body: "Own work.",
      head_ref: `legion/${key}`,
      messages: ["Own work"],
      title: `${key}: own work`,
    });

  const merged31: HistoryPull = {
    announce: "seed",
    body: "The merged change.",
    earlier_heads: [1, 2, 3, 4].map((index) => sha(`history-13001-earlier-${index}`)),
    head: head(13001),
    head_ref: `legion/${keys.merged31}`,
    merge_commit: sha("history-13001-merge"),
    merged_at: at(31_000),
    messages: ["Land the change"],
    name: "merged31",
    number: 13001,
    state: "merged",
    title: `${keys.merged31}: the merged change`,
    updated_at: at(31_001),
  };
  const sized: HistoryPull = {
    announce: "never",
    body: "Work of a long history.",
    earlier_heads: [],
    head: head(10900),
    head_ref: "work/sized-history",
    history: { base_sha: base(10900), files: 19, page_bytes: sizedPageBytes },
    merge_commit: sha("history-10900-merge"),
    merged_at: at(31_100),
    messages: plain(sizedCommits),
    name: "sized",
    number: 10900,
    state: "merged",
    title: "A long history",
    updated_at: at(31_101),
  };
  const shared = Array.from({ length: 28 }, (_, index) =>
    open(null, 11001 + index, "never", {
      body: sharedBody,
      head_ref: `legion/${keys.held_branch}-s${index + 1}`,
      messages: ["Shared work"],
      title: `Shared work ${index + 1}`,
    })
  );
  const pulls: HistoryPull[] = [
    merged31,
    long("long_a", 10241, sizedCommits, { files: 19, page_bytes: sizedPageBytes }),
    long("long_b", 10593, 2292, { files: 7, page_bytes: [secondPageOneBytes] }),
    long("long_c", 10759, 2313, {}),
    ...shared,
    sized,
    cut("a3", 12003, "cell", keys.y3, keys.held_newest),
    cut("a4", 12004, "cell", keys.y4, null),
    cut("a5", 12005, "cell", null, keys.x5),
    cut("a7", 12007, "never", keys.y7, keys.held_newest, { files: 300, page_bytes: [1_200_000] }),
    cut("a10", 12010, "never", keys.y10, keys.held_newest, {
      commits: 10_001,
      total_commits: 10_001,
    }),
    cut("a15", 12015, "cell", keys.y15, keys.held_newest),
    open("width", 12020, "cell", {
      body: "A change in the history repository.",
      head_ref: "work/change-12020",
      history: {},
      messages: plain(widthCommits),
      title: "A change of 9,999 commits' history",
    }),
    {
      ...cut("closed_a8", 12108, "never", keys.w8, keys.held_newest, { total_commits: 299 }),
      state: "closed",
    },
    {
      ...cut("closed_a10", 12110, "never", keys.w10, keys.held_newest, {
        commits: 10_001,
        total_commits: 10_001,
      }),
      state: "closed",
    },
    cut("seeded", 12200, "prior", keys.x_seeded, keys.y_seeded),
    own("own_w8", 13008, keys.w8),
    own("own_w10", 13010, keys.w10),
    own("own_y10", 13020, keys.y10),
  ];
  const named = (name: HistoryPullName) => historyPullOf(pulls, name);

  const wide = [
    merged31.number,
    named("long_a").number,
    named("long_b").number,
    named("long_c").number,
    ...shared.map((each) => each.number),
  ];
  const commitPulls: Record<string, readonly number[]> = { [merged31.head]: [merged31.number] };
  for (const [index, commit] of merged31.earlier_heads.entries()) {
    commitPulls[commit] = index === 0 ? [...wide, sized.number] : wide;
  }
  commitPulls[historyCommitOf(sized.number, 0)] = [sized.number];
  const seeded = named("seeded");
  commitPulls[historyCommitOf(seeded.number, 0)] = [seeded.number];
  for (const name of [
    "a3",
    "a4",
    "a5",
    "a7",
    "a10",
    "a15",
    "closed_a8",
    "closed_a10",
    "seeded",
    "own_w8",
    "own_w10",
    "own_y10",
  ] as const) {
    const pull = named(name);
    commitPulls[pull.head] = [pull.number];
  }

  const one = ["a-check"];
  const checks: Partial<Record<HistoryRole, readonly string[]>> = {
    merged31: ["w-one", "w-two", "w-three", "w-four"],
    sized: ["s-walk"],
    w10: one,
    w8: one,
    x5: one,
    x_seeded: one,
    y10: one,
    y15: one,
    y3: one,
    y4: one,
    y7: one,
    y_seeded: one,
  };
  const results: HistoryResult[] = [];
  const pass = (issue: HistoryRole, commit: string) => {
    for (const check of checks[issue] ?? []) results.push({ check, commit, issue });
  };
  for (const commit of [merged31.head, ...merged31.earlier_heads]) pass("merged31", commit);
  pass("sized", historyCommitOf(sized.number, 0));
  pass("y3", named("a3").head);
  pass("y4", named("a4").head);
  pass("x5", named("a5").head);
  pass("y7", named("a7").head);
  pass("y10", named("own_y10").head);
  pass("y10", named("a10").head);
  pass("w8", named("own_w8").head);
  pass("w8", named("closed_a8").head);
  pass("w10", named("own_w10").head);
  pass("w10", named("closed_a10").head);
  pass("x_seeded", historyCommitOf(seeded.number, 0));
  pass("y_seeded", seeded.head);
  pass("y15", named("a15").head);
  return { checks, commitPulls, keys, pulls, results };
}

function historySeedOf(history: HistoryCase, phase: "record" | "read"): Record<string, unknown> {
  const announced = new Set(
    history.pulls.filter((each) => each.announce === "seed").map((each) => each.number)
  );
  const commitPulls: Record<string, readonly number[]> = {};
  const withheld: string[] = [];
  for (const [commit, numbers] of Object.entries(history.commitPulls)) {
    const named = phase === "read" ? numbers : numbers.filter((number) => announced.has(number));
    if (named.length > 0) commitPulls[commit] = named;
    else withheld.push(commit);
  }
  const mainHead = sha(`${historyRepo}-main-head`);
  return {
    actions: "read",
    branch_commits: mainAncestry(history.pulls, mainHead),
    commit_pulls: commitPulls,
    commit_pulls_paged: true,
    commits: [mainHead, ...withheld],
    contents: "read",
    default_branch: "main",
    installation_id: historyInstallation,
    pull_requests: "read",
    pulls: Object.fromEntries(
      history.pulls.map((each) => [
        String(each.number),
        {
          base_ref: "main",
          body: each.body,
          head_ref: each.head_ref,
          head_repo: historyRepo,
          head_sha: each.head,
          ...(each.history === undefined ? {} : { history: each.history }),
          merge_commit_sha: each.merge_commit,
          merged: each.state === "merged",
          merged_at: each.merged_at,
          messages: each.messages,
          state: each.state === "open" ? "open" : "closed",
          title: each.title,
          updated_at: each.updated_at,
        },
      ])
    ),
  };
}

export function historyEnvelopeOf(pull: HistoryPull): Record<string, string> {
  const repoId = hashedId(historyRepo);
  const payload: Record<string, string> = {
    action: pull.state === "open" ? "opened" : "closed",
    base_ref: "main",
    body: pull.body,
    head_ref: pull.head_ref,
    head_repo: historyRepo,
    default_branch: "main",
    head_sha: pull.head,
    kind: "pr",
    merged: pull.state === "merged" ? "true" : "false",
    number: String(pull.number),
    pull_repository_id: String(repoId),
    pull_request_id: String(pullRequestIdOf(repoId, pull.number)),
    repo: historyRepo,
    state: pull.state === "open" ? "open" : "closed",
    title: pull.title,
    updated_at: pull.updated_at,
    url: `https://github.com/${historyRepo}/pull/${pull.number}`,
  };
  if (pull.merge_commit !== undefined) payload.merge_commit_sha = pull.merge_commit;
  if (pull.merged_at !== undefined) payload.merged_at = pull.merged_at;
  return payload;
}

export function historyVerificationOf(key: string, checks: readonly string[]): string {
  const blocks = checks.map(
    (id) =>
      `:::check{#${id} serves="dispatch://${key}/spec#b-r1" surface="cli" run="bash scripts/e2e/results-many-heads.sh" negative_control="Break what the check proves and its run fails."}\nThe synthetic check ${id}.\n:::\n`
  );
  return `How ${key} is proved.\n\n${blocks.join("\n")}`;
}

export const coldHistoryCheck = "w-after";
export const coldHistoryMissCount = 6;

export function coldHistoryOf(history: HistoryCase) {
  const selected = historyPullOf(history.pulls, "merged31");
  const merge = selected.merge_commit;
  if (merge === undefined) throw new Error("the cold history case has no merge commit");
  const companions = Array.from({ length: coldHistoryMissCount + 1 }, (_, index): HistoryPull => {
    const number = 13100 + index;
    const commit = historyCommitOf(number, 0);
    return {
      ...selected,
      earlier_heads: [],
      head: commit,
      head_ref: `legion/${history.keys.held_branch}-m${number}`,
      merge_commit: commit,
      merged_at: at(32_000 + index),
      name: null,
      number,
      title: `${history.keys.held_branch}: a later merge`,
      updated_at: at(32_001 + index),
    };
  });
  const [stored, ...missing] = companions.map((pull) => pull.head);
  if (stored === undefined) throw new Error("the cold history case has no stored comparison");
  const seed = historySeedOf(
    {
      ...history,
      pulls: [...history.pulls, ...companions],
      commitPulls: {
        ...history.commitPulls,
        ...Object.fromEntries(companions.map((pull) => [pull.head, [pull.number]])),
      },
    },
    "read"
  );
  const branch = seed.branch_commits as Record<string, readonly string[]>;
  for (const { head } of companions) branch[head] = [merge, head];
  const checks = history.checks.merged31 ?? [];
  return {
    bases: {
      ...Object.fromEntries(
        checks.map((check) => [
          check,
          [
            {
              commit: selected.head,
              kind: "pull_request",
              merged: true,
              pull_request: selected.number,
            },
          ],
        ])
      ),
      [coldHistoryCheck]: [{ branch: "main", kind: "branch", merge_commit: merge }],
    },
    companions,
    merge,
    missing,
    seed,
    stored,
    verification: historyVerificationOf(history.keys.merged31, [
      ...checks,
      coldHistoryCheck,
    ]).replace(`#${coldHistoryCheck} serves=`, `#${coldHistoryCheck} when="after_merge" serves=`),
  };
}

export interface HistoryPullFacts {
  readonly number: number;
  readonly head: string;
  readonly state: "open" | "merged" | "closed";
  readonly announce: Announce;
  readonly key: string;
  readonly compare_key: string | null;
  readonly pages: number;
}

export interface HistoryManifest {
  readonly project: string;
  readonly repo: string;
  readonly installation: number;
  readonly issues: HistoryKeys;
  readonly pulls: Readonly<Record<HistoryPullName, HistoryPullFacts>>;
  readonly shared: readonly number[];
  readonly checks: Readonly<Partial<Record<HistoryRole, readonly string[]>>>;
  readonly results: readonly HistoryResult[];
  readonly merged31_final_head: string;
  readonly merged31_earlier: readonly string[];
  readonly sized_result: string;
  readonly seeded_result: string;
}

export function historyManifestOf(history: HistoryCase): HistoryManifest {
  const facts = {} as Record<HistoryPullName, HistoryPullFacts>;
  for (const pull of history.pulls) {
    if (pull.name === null) continue;
    facts[pull.name] = {
      announce: pull.announce,
      compare_key:
        pull.history === undefined
          ? null
          : `${historyRepo}:${pull.history.base_sha}...${pull.head}`,
      head: pull.head,
      key: `${historyRepo}#${pull.number}`,
      number: pull.number,
      pages: Math.ceil(pull.messages.length / comparePageCommits),
      state: pull.state,
    };
  }
  const merged31 = historyPullOf(history.pulls, "merged31");
  return {
    checks: history.checks,
    installation: historyInstallation,
    issues: history.keys,
    merged31_earlier: merged31.earlier_heads,
    merged31_final_head: merged31.head,
    project: historyProject,
    pulls: facts,
    repo: historyRepo,
    results: history.results,
    seeded_result: historyCommitOf(historyPullOf(history.pulls, "seeded").number, 0),
    shared: history.pulls.filter((each) => each.name === null).map((each) => each.number),
    sized_result: historyCommitOf(historyPullOf(history.pulls, "sized").number, 0),
  };
}

export const middleMerge = {
  project: "RMHM",
  own: "acme/widgets",
  linked: "acme/tools",
  main: "00000000000000000000000000000000000003f2",
  linkedMain: "00000000000000000000000000000000000007da",
  checks: [
    { id: "k5", scoped: false, when: "after_merge", pass: "unknown:not_placed" },
    { id: "k6", scoped: false, when: "default_branch", pass: "unknown:not_placed" },
    { id: "k7", scoped: true, when: "after_merge", pass: "unknown:read_failed" },
    { id: "k8", scoped: true, when: "default_branch", pass: "unknown:not_placed" },
  ],
  merges: [
    {
      number: 69,
      base: "side-a",
      merge: "00000000000000000000000000000000000003f1",
      proven: true,
      time: "09:00:00",
    },
    {
      number: 70,
      base: "main",
      merge: "00000000000000000000000000000000000003f2",
      proven: false,
      time: "10:00:00",
    },
    {
      number: 71,
      base: "side-b",
      merge: "00000000000000000000000000000000000003f3",
      proven: false,
      time: "11:00:00",
    },
  ],
} as const;

export function middleMergeSeedOf(): Record<string, unknown> {
  return Object.fromEntries(
    (
      [
        [middleMerge.own, 805, middleMerge.main],
        [middleMerge.linked, 806, middleMerge.linkedMain],
      ] as const
    ).map(([repo, installation, commit]) => [
      repo,
      {
        actions: "read",
        branch_commits: { main: [commit] },
        commit_pulls: { [String(commit)]: [] },
        commits: [commit],
        contents: "read",
        default_branch: "main",
        installation_id: installation,
        pull_requests: "read",
        pulls:
          repo === middleMerge.own
            ? {}
            : {
                "9": {
                  base_ref: "main",
                  head_ref: "work/9",
                  head_sha: "0000000000000000000000000000000000000009",
                  merge_commit_sha: middleMerge.linkedMain,
                  merged: true,
                  merged_at: "2026-12-01T12:00:00Z",
                  messages: ["Tidy linked work"],
                  state: "closed",
                  title: "Linked work",
                },
              },
      },
    ])
  );
}

export function middleMergeVerificationOf(): string {
  return middleMerge.checks
    .map(
      (check) =>
        `:::check{#${check.id} when="${check.when}"${check.scoped ? ` ci_repo="${middleMerge.own}"` : ""} surface="cli" run="Read the branch result." negative_control="An independently possible merge changes the standing result."}\nThe current branch result stands.\n:::\n`
    )
    .join("\n");
}
