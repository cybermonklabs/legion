// The represented case of results-many-heads.sh (scripts/e2e/docs/results-many-heads.md): the one
// definition of its pull requests, checks and results, of the fake GitHub's seed, and of what a
// whole read of them must answer. The seed writes it through Dispatch's routes, and every cell is
// judged against the manifest the seed writes from it. Every name and commit here is synthetic.
//
// Its sizes are a large issue's: ten open pull requests in three repositories (four of the issue's
// own repository, three in each of two linked ones), 196 merged and 36 closed pull requests in the
// own repository, and six checks that hold 630 results at 516 distinct commits (529 at 515, 50 at
// 40, 38 at 37, 7 at 4, 4 at 4 and 2 at 2), with commits repeated across sibling checks. Of the
// ten, the own repository's #404 is announced by no `pull_request` envelope: its head is the
// commit of recorded results, the commit-pulls answer of that commit names it, its title, body and
// branch name no issue, and its commit message names the issue, so only the results read's
// discovery and attribution make it one of the ten. Beside the six checks the issue has a check
// whose pass is at a head a push left behind, one whose pass at a head is retracted, one whose
// passes are at earlier heads of closed pull requests only, one CI proves from runs at the heads,
// an `after_merge` and a `default_branch` check, and empty checks to make 34. A second issue of
// the same project has merged pull requests only, as far as Dispatch's envelopes tell it, and one
// open pull request that only the discovery of one historical result's commit reveals.

/** The project both issues are in, which resolves to the own repository. */
export const project = "RMH";
export const own = "acme/many-heads-own";
const linkA = "acme/many-heads-linked-a";
const linkB = "acme/many-heads-linked-b";
export const repos = [own, linkA, linkB] as const;

/** The installation the fake answers for each repository; a token names it (`ghs_fake_<id>`). */
export const installations: Readonly<Record<string, number>> = {
  [linkA]: 802,
  [linkB]: 803,
  [own]: 801,
};

/** The check run the CI-proved check names (`ci_check`), which passes at every open head. */
const ciRun = "proof";

export type IssueRole = "main" | "merged_only";

/** A deterministic 40-hex commit for a label. */
function sha(label: string): string {
  return new Bun.CryptoHasher("sha1").update(`results-many-heads:${label}`).digest("hex");
}

export interface Pull {
  readonly issue: IssueRole;
  readonly repo: string;
  readonly number: number;
  readonly state: "open" | "merged" | "closed";
  /** Whether the seed publishes the pull request's `pull_request` envelope. */
  readonly announced: boolean;
  readonly head: string;
  readonly head_ref: string;
  readonly title: string;
  readonly body: string;
  readonly updated_at: string;
  readonly commit_messages: readonly string[];
  readonly merge_commit?: string;
  readonly merged_at?: string;
  /** The heads the pull request had before its current one: GitHub's `commits/{sha}/pulls` names
   *  the pull request for each of them, as for its head. */
  readonly history: readonly string[];
}

const epoch = Date.parse("2026-11-01T00:00:00Z");
const at = (minutes: number) => new Date(epoch + minutes * 60_000).toISOString();
const historyOf = (label: string, count: number) =>
  Array.from({ length: count }, (_, index) => sha(`${label}-history-${index}`));

/** Every pull request of the case, `key` the main issue's key and `mergedOnlyKey` the second's. */
export function pullsOf(key: string, mergedOnlyKey: string): Pull[] {
  const pulls: Pull[] = [];
  // The own repository's three announced open pull requests, each on a branch that names the
  // issue; #401 has the history the unannounced #404 leaves out, so the history stays 486 commits.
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
  // The unannounced open pull request: only its commit message names the issue, as a trailer.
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
  // 196 merged, the first 130 with two earlier heads and the rest with one.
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
  // 36 closed without a merge, which are no basis; the first five had one earlier head each.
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
  // Two linked repositories, three open pull requests each, which the issue's external links
  // claim: their branches, titles and bodies name no issue.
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
  // The second issue: three merged pull requests, #2003 the last to merge, and an open one no
  // envelope announces, whose earlier head is the commit of one of the issue's results.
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
  /** The check run a CI-proved check names, which no role records a result for. */
  readonly ci?: string;
  /** The `pass_stands.answer` a healthy default read gives, or null where only the oracle says. */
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

/** Every check of both issues, each issue's in its document's order. */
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
    // What CI derives at each head is the oracle's to say; the manifest holds its bases and subjects.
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
  /** Where the result's commit stands in a healthy default read: at a basis, at another commit,
   *  or null where only the oracle says. */
  readonly stands: "at_basis" | "other_commit" | null;
  /** The seed retracts this result once every result is recorded. */
  readonly retract?: boolean;
}

/** The pull request repo#number of pulls; one the case does not hold throws. */
function pullOf(pulls: readonly Pull[], repo: string, number: number): Pull {
  const found = pulls.find((each) => each.repo === repo && each.number === number);
  if (found === undefined) throw new Error(`no pull request ${repo}#${number}`);
  return found;
}

/** The results in the order the seed records them; the newest at a commit decides there. */
export function resultsOf(pulls: readonly Pull[]): PlannedResult[] {
  const ofIssue = pulls.filter((each) => each.issue === "main");
  const open = ofIssue.filter((each) => each.state === "open");
  const merged = ofIssue.filter((each) => each.state === "merged");
  // Every earlier head of the issue's open and merged pull requests, 486 of them; the closed ones'
  // earlier heads are only c-closed's.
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

  // h-selectors: 529 results at 515 commits. Every earlier head (486), 14 of them failed first
  // and then passed, the final heads of 20 merged pull requests, and a pass at nine of the ten
  // open heads: none at the unannounced #404, so no pass of it stands, and a read that misses that
  // head reads a pass it must not.
  for (const commit of history.slice(0, 14)) add("h-selectors", commit, "other_commit", "fail");
  for (const commit of history) add("h-selectors", commit, "other_commit");
  for (const each of merged.slice(0, 20)) add("h-selectors", head(each), "at_basis");
  for (const each of open.filter((one) => one.announced))
    add("h-selectors", head(each), "at_basis");

  // h-root: 50 results at 40 commits. 30 earlier heads of merged pull requests, ten of them twice,
  // and a pass at every open head, #404's among them, the result whose commit only discovery
  // places.
  const rootHistory = history.filter((commit) => commit.repo === own).slice(120, 150);
  for (const commit of rootHistory) add("h-root", commit, "other_commit");
  for (const commit of rootHistory.slice(0, 10)) add("h-root", commit, "other_commit");
  for (const each of open) add("h-root", head(each), "at_basis");

  // h-deletes: 38 results at 37 earlier heads, #402's and seven of linked-a #501's.
  const deletes = [
    ...pullOf(pulls, own, 402).history.map((commit) => ({ commit, repo: own })),
    ...pullOf(pulls, linkA, 501).history.map((commit) => ({ commit, repo: linkA })),
  ];
  for (const commit of deletes) add("h-deletes", commit, "other_commit");
  add("h-deletes", deletes[0] ?? { commit: "", repo: own }, "other_commit");

  // h-app-edit: 7 results at 4 commits: three earlier heads, each failed then passed, and a pass
  // at #401's head.
  const appEdit = pullOf(pulls, own, 403)
    .history.slice(0, 3)
    .map((commit) => ({ commit, repo: own }));
  for (const commit of appEdit) add("h-app-edit", commit, "other_commit", "fail");
  for (const commit of appEdit) add("h-app-edit", commit, "other_commit");
  add("h-app-edit", head(pullOf(pulls, own, 401)), "at_basis");

  // h-grants: 4 results at 4 earlier heads of linked-b #601.
  for (const commit of pullOf(pulls, linkB, 601).history.slice(0, 4)) {
    add("h-grants", { commit, repo: linkB }, "other_commit");
  }

  // h-view-scope: a pass at #401's head beside a fail at #402's.
  add("h-view-scope", head(pullOf(pulls, own, 401)), "at_basis");
  add("h-view-scope", head(pullOf(pulls, own, 402)), "at_basis", "fail");

  // c-left-behind: a pass at the head #401 had before its last push.
  const leftBehind = pullOf(pulls, own, 401).history.at(-1) ?? "";
  add("c-left-behind", { commit: leftBehind, repo: own }, "other_commit");

  // c-retracted: a pass at every open head, and the one at #402's retracted after.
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

  // c-closed: a pass at each earlier head of the five closed pull requests that had one.
  for (const each of ofIssue.filter((one) => one.state === "closed" && one.history.length > 0)) {
    add("c-closed", { commit: each.history[0] ?? "", repo: own }, "other_commit");
  }

  // c-after and c-default: a pass at a merge commit the default branch holds.
  add("c-after", { commit: pullOf(pulls, own, 1196).merge_commit ?? "", repo: own }, null);
  add("c-default", { commit: pullOf(pulls, own, 1100).merge_commit ?? "", repo: own }, null);

  // m-final, of the second issue: a pass at the final head of its last merge, and a pass at the
  // earlier head of the open pull request no envelope announced.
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

/** The counts the six history checks are built to: each check's results and distinct commits,
 *  the six together, and every planned result of both issues. */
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

/** The fake GitHub's whole seed for the three repositories (PUT /__fixture/repos). In the
 *  `record` phase, while the seed records results, no commit-pulls answer names a pull request
 *  the seed announces nothing for, and those commits are held as bare commits instead: a
 *  recorded result reads the commit's pull requests through, and would otherwise teach Dispatch
 *  the head that only the results read must find. The `read` phase is the whole seed, every
 *  cell's. */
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

/** The one check run of the CI-proved check at an open head of the main issue, as GitHub holds it:
 *  run `id` of GitHub Actions in check suite `suite` of workflow run `workflow_run`, completed
 *  success at `completed_at`. */
export interface CIRun {
  readonly repo: string;
  readonly number: number;
  readonly head: string;
  readonly id: number;
  readonly suite: number;
  readonly workflow_run: number;
  readonly completed_at: string;
}

/** Each CI run of the case, one at each open head of the main issue: run 7000, suite 9000 and
 *  workflow run 8000 plus the pull request's number, which differs across the three repositories,
 *  so each id is GitHub's one id for its object, as Dispatch's CI record keys it. The base build
 *  lists them at the fake GitHub (githubSeedOf); the head build reads them from Dispatch's CI
 *  record, which the driver fills with each one's deliveries (ciDeliveriesOf). */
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

/** The deliveries GitHub sends of `run`, a whole head of Dispatch's CI record, in the order the
 *  driver posts them: the run's completed check_run, as the base build's listing answers it (the
 *  fake's `html_url` and empty output), with a start a minute before its end; its suite's
 *  workflow_run, attempt 1 of the pull_request run of `.github/workflows/ci.yaml`, completed; and
 *  the suite's completed check_suite, which counts the one run. Without the workflow_run or the
 *  check_suite the record holds a gap at the head, and the check reads unread for read_failed. The
 *  check_run and the check_suite carry the suite's `created_at`, as GitHub's do: the start of the
 *  workflow run, before the run started, which is the GitHub time Dispatch's CI record holds the run
 *  and the suite made at, long after the lane's activation (feedCIRecord). */
export function ciDeliveriesOf(
  run: CIRun
): readonly { readonly event: string; readonly body: Record<string, unknown> }[] {
  const [owner = "", name = ""] = run.repo.split("/");
  const ended = Date.parse(run.completed_at);
  const minutes = (count: number) => new Date(ended + count * 60_000).toISOString();
  const suiteCreated = minutes(-2);
  const app = { id: 15368, slug: "github-actions" };
  const repository = {
    default_branch: "main",
    full_name: run.repo,
    id: (installations[run.repo] ?? 0) * 1000,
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
          html_url: `https://github.com/${run.repo}/runs/${run.id}`,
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

/** The normalized `pull_request` envelope's flat payload for one announced pull request. */
export function envelopeOf(pull: Pull): Record<string, string> {
  const payload: Record<string, string> = {
    action: pull.state === "open" ? "opened" : "closed",
    base_ref: "main",
    body: pull.body,
    head_ref: pull.head_ref,
    head_repo: pull.repo,
    head_sha: pull.head,
    kind: "pr",
    merged: pull.state === "merged" ? "true" : "false",
    number: String(pull.number),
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

/** The verification.md of one issue: its checks, each serving the spec's one requirement. */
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

/** One open head a whole read of the main issue must name as a basis and a subject. */
export interface OpenHead {
  readonly repo: string;
  readonly number: number;
  readonly head: string;
  readonly announced: boolean;
}

/** One result the seed recorded, with what a healthy default read must say of it. */
export interface RecordedResult extends PlannedResult {
  readonly id: string;
}

/** What the seed writes and every cell reads: the issues, the read-phase seed, the CI runs a head
 *  cell feeds Dispatch's CI record, the expectations of a whole read, and the keys each fault cell
 *  sets its fault on. */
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
    /** commit_pulls of the commit whose discovery names the unannounced #404. */
    readonly unannounced_head: string;
    /** pull_commits of #404, its attribution's read. */
    readonly unannounced_commits: string;
    /** commit_pulls of the five earlier heads of closed pull requests. */
    readonly closed_history: readonly string[];
    /** check_runs of #401's head, which only the base build lists at GitHub. */
    readonly ci_head: string;
    /** commit_pulls of the commit whose discovery reveals the second issue's open head. */
    readonly merged_only_revealing: string;
  };
  readonly cardinality: Cardinality;
}

/** The manifest of a seeded case, given the keys and the ids the record route gave each result. */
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
