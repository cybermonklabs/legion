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
// an `after_merge` and a `default_branch` check, four `default_branch` checks holding 64 results at
// 48 commits the default branch does not hold, and empty checks to make 38. A second issue of
// the same project has merged pull requests only, as far as Dispatch's envelopes tell it, and one
// open pull request that only the discovery of one historical result's commit reveals.
//
// The history case, below the ten-head case, is a project of its own with one repository: pull
// requests whose history is longer than the 250 commits GitHub lists, the issues whose results
// they hold, and the measured sizes of such a history's compare pages (historyCaseOf).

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

/** The `default_branch` checks of the main issue's answer phase: 64 results at the 48 commits
 *  offBranchCommitsOf names, none of which the default branch holds, so no pass of them stands and
 *  a cold read compares each of those commits with the branch. */
const offBranchChecks = ["d-branch-1", "d-branch-2", "d-branch-3", "d-branch-4"] as const;

/** 43 commits of the own repository that no pull request holds, among the 48. */
const ownOffBranchCommits = Array.from({ length: 43 }, (_, index) =>
  sha(`own-off-branch-${index}`)
);

/** The 48 commits the default_branch checks' results are at: the earlier heads of the five
 *  closed pull requests that had one, and ownOffBranchCommits. */
function offBranchCommitsOf(pulls: readonly Pull[]): string[] {
  const closed = pulls
    .filter((each) => each.issue === "main" && each.state === "closed" && each.history.length > 0)
    .map((each) => each.history[0] ?? "");
  return [...closed, ...ownOffBranchCommits];
}

/** The merged pull requests the first cold-read cell credits by title (Manifest.cold_read): 41 of
 *  the 196, #1101 to #1141, among which neither c-after's merge (#1196) nor c-default's (#1100)
 *  is. */
function titleCreditedOf(pulls: readonly Pull[]): number[] {
  return pulls
    .filter((each) => each.issue === "main" && each.state === "merged")
    .slice(100, 141)
    .map((each) => each.number);
}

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

  // The four default_branch checks: 64 passes at the 48 commits off the default branch, a third of
  // them for each of the first three checks and every third for the fourth.
  const offBranch = offBranchCommitsOf(pulls).map((commit) => ({ commit, repo: own }));
  for (const [index, check] of offBranchChecks.entries()) {
    const at =
      index < 3
        ? offBranch.slice(index * 16, index * 16 + 16)
        : offBranch.filter((_, place) => place % 3 === 0);
    for (const commit of at) add(check, commit, "other_commit");
  }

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

/** The fake GitHub's whole seed for the three repositories and the history case's
 *  (PUT /__fixture/repos). In the `record` phase, while the seed records results, no commit-pulls
 *  answer names a pull request the seed announces nothing for, and those commits are held as bare
 *  commits instead: a recorded result reads the commit's pull requests through, and would
 *  otherwise teach Dispatch the head that only the results read must find. The `read` phase is
 *  the whole seed, every cell's. */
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
    for (const [index, each] of mine
      .filter((one) => one.issue === "main" && one.state === "open")
      .entries()) {
      checkRuns[each.head] = [
        {
          check_suite_id: 9000 + each.number,
          completed_at: at(40_000 + index),
          conclusion: "success",
          id: 7000 + each.number,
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
      commits: [mainHead, ...withheld, ...(repo === own ? ownOffBranchCommits : [])],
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

/** The keys the fake GitHub counts a read of one open pull request of a linked repository under:
 *  its head commit's pull requests (`commit`, `repo@head`), and the pull request and its commits
 *  (`pull`, `repo#number`). */
export interface LinkedHead {
  readonly commit: string;
  readonly pull: string;
}

/** One result the seed recorded, with what a healthy default read must say of it. */
export interface RecordedResult extends PlannedResult {
  readonly id: string;
}

/** What the seed writes and every cell reads: the issues, the read-phase seed, the expectations
 *  of a whole read, the keys each fault cell sets its fault on, and the keys under which no read
 *  may ask GitHub about a linked head. */
export interface Manifest {
  readonly issue: string;
  readonly merged_only_issue: string;
  readonly own: string;
  readonly linked: readonly string[];
  readonly installations: Readonly<Record<string, number>>;
  readonly github_seed: Record<string, unknown>;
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
    /** check_runs of #401's head. */
    readonly ci_head: string;
    /** commit_pulls of the commit whose discovery reveals the second issue's open head. */
    readonly merged_only_revealing: string;
    /** The number of the own repository's merged pull request whose final head h-selectors
     *  passes at, which the cells of 9m and 9o read again: one a read that names no commit takes
     *  as unproven, or one whose time of merge it refreshes. */
    readonly merged_reread: number;
    /** The six open pull requests of the two linked repositories. The issue's links make each one
     *  its head whatever credit its row holds, so a read of the issue asks GitHub neither for the
     *  pull requests of its head commit nor for the pull request or its commit list. */
    readonly linked_heads: readonly LinkedHead[];
  };
  readonly cardinality: Cardinality;
  /** What the cold-read cells read of the main issue (docs/results-many-heads.md, "The cold-read
   *  cells"). */
  readonly cold_read: {
    /** The 48 commits off the default branch the four default_branch checks' results are at. */
    readonly off_branch_commits: readonly string[];
    /** The 41 merged pull requests cell 9k credits by title with no whole read's marker, and whose
     *  branch, links and body the fake then serves naming no issue. */
    readonly title_credited: readonly number[];
  };
  /** The history case (historyCaseOf), as the history cells read it. */
  readonly history: HistoryManifest;
}

/** The manifest of a seeded case, given the keys, the ids the record route gave each result, and
 *  the keys of the history case's issues. */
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

// --- the history case ---------------------------------------------------------------------------

/** The history case's project, which resolves to its own repository, so no read of the ten-head
 *  case meets one of its pull requests, issues or results. */
export const historyProject = "RMHH";
export const historyRepo = "acme/many-heads-history";
/** The installation the fake answers the history repository under, one of its own. */
export const historyInstallation = 804;

/** The issues of the history case, in the order the seed creates them (historyTitles says what
 *  each one is). */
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

/** Each history issue's title. */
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

/** The commits GitHub's compare serves on a page at the `per_page` Dispatch asks for, which the
 *  fake serves too (fake-github.ts, comparePerPageMost). */
export const comparePageCommits = 250;

/** The commits of cybermonklabs/legion's pull request 10241 once it merged. */
const sizedCommits = 6_829;

/** The bytes of compare pages 2 to 17 of pull request 10241's history when it held 4,205
 *  commits, as GitHub served them at 250 commits a page, the last of them its last page. */
const earlierPageBytes = [
  1_074_200, 1_016_186, 1_014_315, 988_774, 1_134_695, 1_285_277, 1_236_990, 1_202_839, 1_267_823,
  1_234_857, 1_195_343, 1_218_847, 1_271_283, 965_022, 732_960, 359_029,
] as const;

/** The bytes of each compare page, page 1 first, of pull request 10241's history of sizedCommits
 *  at 250 commits a page, 28 pages: page 1 as GitHub served it, 1,347,317 bytes; each full page
 *  after it one of the earlier history's full pages in turn, since only page 1 of the merged
 *  history was measured; and the last page, its 79 commits, the earlier history's last page, as
 *  the Go tests' copies (api/results_history_cost_test.go and delivery/reconcile_test.go,
 *  sizedPageBytes) give it. */
const sizedPageBytes: readonly number[] = (() => {
  const full = earlierPageBytes.slice(0, -1);
  const fullPages = Math.floor(sizedCommits / comparePageCommits);
  return [
    1_347_317,
    ...Array.from({ length: fullPages - 1 }, (_, index) => full[index % full.length] ?? 0),
    earlierPageBytes.at(-1) ?? 0,
  ];
})();

/** The bytes of page 1, with its 7 files, of a 2,292-commit history's compare of
 *  cybermonklabs/legion (pull request 10593) at 250 commits a page. */
const secondPageOneBytes = 1_055_087;

/** The commits of the pull request the 9q cell announces: the most a history read reads whole, one
 *  under GitHub's cap of 10,000 on a comparison's total, at which delivery refuses the history as
 *  cut (githubCommitCap), 40 compare pages at comparePageCommits. */
const widthCommits = 9_999;

/** The bytes of each shared open pull request's body. Page 1 of a commit-pulls answer that names
 *  29 of them beside the merged pull request, at GitHub's 30 a page, comes to about 1.4 MB, past
 *  the 1 MiB the prior build reads one page of that answer within. */
const sharedBodyBytes = 47_400;
const sharedBody = "This pull request carries a share of the long-running work. "
  .repeat(Math.ceil(sharedBodyBytes / 60))
  .slice(0, sharedBodyBytes);

/** The pull requests of the history case a cell names. */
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

/** When the run publishes a history pull request's `pull_request` envelope: in the baseline's
 *  seed, in the prior build's seed, in a cell of its own, or never, so only a read's discovery or
 *  a cell's SQL finds it. */
export type Announce = "seed" | "prior" | "cell" | "never";

/** What GitHub answers past the 250 commits it lists of a pull request (fake-github.ts's
 *  FakeHistory): its base, and where one differs from what its messages make, its count of
 *  commits, its compare's total and status, its compare page 1's files and each compare page's
 *  bytes. */
export interface HistoryShape {
  readonly base_sha: string;
  readonly commits?: number;
  readonly total_commits?: number;
  readonly status?: string;
  readonly files?: number;
  readonly page_bytes?: readonly number[];
}

export interface HistoryPull {
  /** The name a cell gives it, or null for one of the 28 shared open pull requests. */
  readonly name: HistoryPullName | null;
  readonly number: number;
  readonly state: "open" | "merged" | "closed";
  readonly announce: Announce;
  readonly head: string;
  readonly head_ref: string;
  readonly title: string;
  readonly body: string;
  /** Its commits' messages, oldest first. The fake derives each commit's sha from the pull
   *  request's number and the commit's place (historyCommitOf), and the last one's is `head`. */
  readonly messages: readonly string[];
  readonly history?: HistoryShape;
  readonly merge_commit?: string;
  readonly merged_at?: string;
  readonly updated_at: string;
  /** The heads it had before its current one, each of which GitHub's commit-pulls names it for. */
  readonly earlier_heads: readonly string[];
}

/** The commit at `index` (0-based, oldest first) of pull request `number`'s messages, as the fake
 *  GitHub derives it (fake-github.ts, commitsOf); the last commit is the pull request's head
 *  instead. */
function historyCommitOf(number: number, index: number): string {
  return `${number.toString(16).padStart(32, "0")}${(index + 1).toString(16).padStart(8, "0")}`;
}

/** One result of the history case: a pass at `commit` of `check`, a check of `issue`. */
export interface HistoryResult {
  readonly issue: HistoryRole;
  readonly check: string;
  readonly commit: string;
}

/** The whole history case: its issues' keys, its pull requests, the pull requests each commit's
 *  commit-pulls answer names in the `read` phase, each issue's checks, and its results in the
 *  order the seed records them. */
export interface HistoryCase {
  readonly keys: HistoryKeys;
  readonly pulls: readonly HistoryPull[];
  readonly commitPulls: Readonly<Record<string, readonly number[]>>;
  readonly checks: Readonly<Partial<Record<HistoryRole, readonly string[]>>>;
  readonly results: readonly HistoryResult[];
}

/** `messages` with a `Dispatch:` trailer naming `oldest` on the oldest commit and one naming
 *  `newest` on the newest, the head, where each is given. */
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

/** The named pull request of the history case; a name the case does not hold throws. */
export function historyPullOf(pulls: readonly HistoryPull[], name: HistoryPullName): HistoryPull {
  const found = pulls.find((each) => each.name === name);
  if (found === undefined) throw new Error(`the history case holds no pull request ${name}`);
  return found;
}

/** The history case of the issues `keys` names.
 *
 *  - merged31's merged pull request #13001 has a final head, at which each of its four checks
 *    passes, and four earlier heads its other results are at. Each earlier head's commit-pulls
 *    answer names #13001 and 31 open pull requests of other issues, 30 a page, and page 1 passes
 *    1 MiB. 28 of the 31 name held_branch by their branches; three, #10241, #10593 and #10759,
 *    hold 6,829, 2,292 and 2,313 commits whose oldest trailers held_oldest and newest
 *    held_newest. The first earlier head's answer names the sized pull request too.
 *  - The sized pull request #10900, merged, holds #10241's 6,829 commits, whose compare pages
 *    are #10241's (sizedPageBytes), and names no issue anywhere; the sized issue's one result is
 *    at its oldest commit, which no other pull request holds.
 *  - #12003, #12004, #12005 and #12007 hold 300 commits, of which GitHub lists the newest 250:
 *    #12003's newest trailers held_newest and its oldest y3; #12004's oldest alone trailers y4;
 *    #12005's newest alone trailers x5; #12007 is #12003's case for y7, with a compare page 1
 *    over 1 MiB and 300 files. Each issue passes at its pull request's head.
 *  - #12010, open, and #12110, closed, answer a compare total past the 9,999 commits Dispatch
 *    reads; #12108, closed, answers a total one short of its count. y10 passes at #12010's head
 *    and at its own open pull request's; w8 and w10 pass at their closed pull request's head and
 *    at their own open one's.
 *  - #12200, which the prior build's seed announces, is #12003's case for x_seeded and y_seeded:
 *    x_seeded passes at its oldest commit and y_seeded at its head.
 *  - #12015, which the 9i cell announces, is #12003's case for y15, passing at its head.
 *  - #12020, which the 9q cell announces, holds widthCommits, and its title, body, branch and
 *    commits name no issue, so only a whole read of its history completes its row. */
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

/** The fake GitHub's seed of the history repository (githubSeedOf): in the `record` phase each
 *  commit-pulls answer names only the pull requests the baseline's seed announces, and a commit
 *  it then names none for is held as a bare commit. Its commits' pull requests come 30 a page. */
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
    branch_commits: {
      main: [
        ...history.pulls
          .filter((each) => each.state === "merged")
          .map((each) => each.merge_commit ?? ""),
        mainHead,
      ],
    },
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

/** The normalized `pull_request` envelope's flat payload for one history pull request. */
export function historyEnvelopeOf(pull: HistoryPull): Record<string, string> {
  const payload: Record<string, string> = {
    action: pull.state === "open" ? "opened" : "closed",
    base_ref: "main",
    body: pull.body,
    head_ref: pull.head_ref,
    head_repo: historyRepo,
    head_sha: pull.head,
    kind: "pr",
    merged: pull.state === "merged" ? "true" : "false",
    number: String(pull.number),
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

/** The verification.md of one history issue: its checks, each serving the spec's one
 *  requirement. */
export function historyVerificationOf(key: string, checks: readonly string[]): string {
  const blocks = checks.map(
    (id) =>
      `:::check{#${id} serves="dispatch://${key}/spec#b-r1" surface="cli" run="bash scripts/e2e/results-many-heads.sh" negative_control="Break what the check proves and its run fails."}\nThe synthetic check ${id}.\n:::\n`
  );
  return `How ${key} is proved.\n\n${blocks.join("\n")}`;
}

/** What a history cell reads of one named history pull request. */
export interface HistoryPullFacts {
  readonly number: number;
  readonly head: string;
  readonly state: "open" | "merged" | "closed";
  readonly announce: Announce;
  /** The key the fake counts the pull request's own reads by, `<repo>#<number>`. */
  readonly key: string;
  /** The key the fake counts its history's compare pages by, `<repo>:<base>...<head>`
   *  (compare_history), or null for one with no history. */
  readonly compare_key: string | null;
  /** The compare pages a whole read of its history walks, its commits at 250 a page. */
  readonly pages: number;
}

/** What the manifest keeps of the history case. */
export interface HistoryManifest {
  readonly project: string;
  readonly repo: string;
  readonly installation: number;
  readonly issues: HistoryKeys;
  readonly pulls: Readonly<Record<HistoryPullName, HistoryPullFacts>>;
  /** The 28 shared open pull requests, whose branches name held_branch. */
  readonly shared: readonly number[];
  readonly checks: Readonly<Partial<Record<HistoryRole, readonly string[]>>>;
  readonly results: readonly HistoryResult[];
  /** merged31's merged pull request's final head, and the four earlier heads its other results
   *  are at. */
  readonly merged31_final_head: string;
  readonly merged31_earlier: readonly string[];
  /** The sized issue's one result commit, the sized pull request's oldest commit. */
  readonly sized_result: string;
  /** x_seeded's result commit, the seeded pull request's oldest commit. */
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
