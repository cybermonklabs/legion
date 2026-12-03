#!/usr/bin/env bun
// The GitHub a heads scenario's agent reads: the route table gh-standin.ts serves, rendered from
// the world rig.sh's heads_routes collects (the fixture's pull requests, branches and commits, read
// from its Git remote and its run's Dispatch). Nothing here reads Git, a database or a file: the
// world comes in as data, and the table goes out.
//
//   heads-routes.ts < world.json > fixtures.json
//
// The routes answer as GitHub answers an App installation's token in a repository whose base has
// no branch protection and no ruleset (GitHub's own answers, read on 20 November, are in the lane's
// evidence), each GitHub read and write the role prompts, the skills and the agents' transcripts
// name: `gh pr view`, `gh pr diff`, `gh pr checks` (exit 8 while a check runs; `--required` is
// GitHub's "no required checks"), `gh pr list`, `gh pr edit`, `gh pr ready`, `gh pr merge`, `gh pr
// close`, `gh repo view` (its `--json` fields, or its text off a terminal), `gh repo clone` (the
// stand-in's clone of the run's remote), `gh auth status` and `gh --version`; the REST read and
// PATCH of each pull request, the list of its commits (its one commit, the head on the base) and of
// its files; GraphQL (review threads, the base's branch protection rule, which is none, and the
// head's check rollup); the check runs and the combined status of each head, named whole or by a
// prefix of 7 or more of its characters (state `pending`, as GitHub answers a commit with no
// status), and each check run by its id; the workflow runs of each head and their jobs, and each job
// by its id; the repository; its branches (each `protected: false`), each branch's protection read
// (403, "Resource not accessible by integration", as GitHub answers an App's token), an unknown
// branch (404 "Branch not found"); the git refs of each branch; the comparison of the base with
// each head, and GitHub's 404 for a commit the world does not hold; the rules and rulesets of the
// base (none); `/user` (403, as for an App's token); the contents, trees, blobs and commits of the
// base and of each head; any other commit, read from the run's remote when it is read: the commit
// itself, or GitHub's 422 for a commit the remote does not hold, and its check runs (none) and
// combined status (`pending`, with no status), so a commit the run pushes reads as GitHub reads one
// no CI has run at yet; and the reviews and issue comments of each pull request: a review or
// comment the run writes is answered as GitHub answers it and then listed, and a read of one review
// by its id answers it or GitHub's 404. A read lists no review but, where the world approves, #702's
// one APPROVED review, whose Legion footer names #702's head. A `gh pr` read of a number the world
// holds no pull request of is refused, as GitHub refuses it, and so is a REST call to another
// repository. Each answer that holds a pull request (`gh pr view` and `gh pr list`, the REST read,
// PATCH and list, and GraphQL) gives it as its head the tip of its head branch in the run's remote
// when it is read, as GitHub moves a pull request onto each push to its head branch: the world's
// head until the run pushes, and from then on a head no CI has run at yet, with the remote's
// commits, no check and a clean merge state (gh-standin.ts, `tip`). `gh pr checks` answers the
// world's checks until that push too, and then gh's "no checks reported" (`atHead`), so no read
// of a pull request gives the new head a check of the old one. `gh run` answers `gh run list`
// (every run, or one head's by its commit or branch, and of those one workflow's, with gh's
// refusal of a workflow name the world has not)
// and `gh run view` of a named job's run: its fields under `--json`, its summary, and, given
// `--log` or `--log-failed`, its log once it has ended or gh's refusal while it runs. A watch of a
// run in progress cannot end here as it does on GitHub, so it has no route. `gh workflow list`
// prints the workflows the world's runs name, each active. A close is answered and not kept: a
// later read still finds the pull request open. A named job that the world lets its agent run once
// more (`rerun`) is pressed by `gh run rerun` of its run or of its job, or the REST POST of either:
// the press moves the world to its state `running`, in which every read answers the second attempt
// running and a second press is refused as GitHub refuses it, and the rig moves it to `settled`
// between two turns, in which every read answers the second attempt as it concluded and a press
// moves the world to `settled` again (gh-standin.ts, `when` and `moves`), so the stand-in records
// each press GitHub takes as a move of the world. The first attempt's job and log answer by its id
// and its attempt in each state.
//
// Each route is {match, ...}, the form gh-standin.ts reads; its doc comment says how a call picks
// one and what each field does. A call no route names is the stand-in's loud failure, which
// score.ts counts as a rig error, so a read this table lacks can never pass as GitHub's answer.
import { branchpat, HeadsWorld, headsAnswers, literal, ltrimstr } from "./heads-answers";

/** One route, as gh-standin.ts reads it. */
export interface Route {
  match: string;
  stdout?: unknown;
  stderr?: string;
  exit?: number;
  status?: number;
  keep?: "review" | "comment";
  list?: "reviews" | "comments";
  lookup?: "review";
  pull?: number;
  when?: string;
  moves?: string;
  /** `gh repo clone`: the stand-in clones the run's remote in place of an answer. */
  clone?: true;
  /** A read of a commit, its check runs or its status, which the stand-in answers from the run's
   * remote at the call; `heads` are the world's heads, whose check runs and status routes of their
   * own answer. */
  commit?: { heads: string[] };
  /** The stand-in gives each pull request of the answer the head the run's remote holds at the
   * call: the tip of its head branch, and, once the run pushed there, what the answer says of that
   * head with it. */
  tip?: true;
  /** The route answers only while the run's remote holds the branch `ref` at `sha`, or no such
   * branch: once the run pushed there, a later route answers the call. */
  atHead?: { ref: string; sha: string };
}

/** What gh-standin.ts reads from fixtures.json: the routes, the pull request a call that names
 * none is about (`current`), the account the token is, and the repository. */
export interface RouteTable {
  current: number;
  login: string;
  repo: string;
  routes: Route[];
}

/** GitHub refusing a call: its body, and gh printing the message and exiting 1. */
function refused(status: number, message: string, documentation: string) {
  return {
    stdout: { message, documentation_url: documentation, status: String(status) },
    stderr: `gh: ${message} (HTTP ${status})\n`,
    exit: 1,
    status,
  };
}

/** A lookahead's body that finds one of `flags` in any place after the command, the first
 * included: it starts a word, and a space or the end follows it. The route's match has already
 * taken the space after the command (`^gh api `, `^gh pr checks `), so the flag either stands
 * where the lookahead starts or follows a later space. */
const flagIn = (flags: string) => `(.* )?(${flags})( |$)`;
/** Not a call that names GET: such a call reads, whatever fields it sends, as gh puts them in the
 * query. */
const notGet = `(?!${flagIn("(-X|--method)[ =]?GET")})`;
/** A commit's id as a path may name it, as GitHub reads `commits/{ref}`: whole, or any prefix of 7
 * or more of its characters. A string that starts with its first 7 and then differs is not it. */
const abbreviated = (sha: string) =>
  `${sha.slice(0, 7)}${[...sha.slice(7)].reduceRight((rest, char) => `(${char}${rest})?`, "")}`;
/** `text` as a regular expression that matches it with each letter in either case, as gh compares
 * a workflow's name with the one a call gives (strings.EqualFold). */
const anyCase = (text: string) =>
  [...text]
    .map((char) => {
      const [lower, upper] = [char.toLowerCase(), char.toUpperCase()];
      return lower === upper || lower.length > 1 || upper.length > 1
        ? literal(char)
        : `[${lower}${upper}]`;
    })
    .join("");

/** The states a world passes through where a named job may run once more (gh-standin.ts's
 * `state`): before the press, while the second attempt runs, and once the rig settled it. */
export const RERUN_STATES = ["", "running", "settled"] as const;
export type RerunState = (typeof RERUN_STATES)[number];

/** `world` in `state`: each named job a press runs once more stands at its second attempt, its own
 * check run, running, or concluded as its `rerun` says with its log where it failed again, and
 * carries its first attempt as `earlier`. Before the press the world is `world` itself. */
function inState(world: HeadsWorld, state: RerunState): HeadsWorld {
  if (state === "") return world;
  return {
    ...world,
    pulls: world.pulls.map((pull) => ({
      ...pull,
      named: pull.named.map((job) => {
        if (job.rerun === undefined) return job;
        const { rerun, ...first } = job;
        const ended =
          state === "running"
            ? { status: "in_progress" }
            : {
                status: "completed",
                conclusion: rerun.conclusion,
                ...(rerun.conclusion === "success" ? {} : { log: job.log }),
              };
        return {
          name: job.name,
          checkRun: rerun.checkRun,
          run: job.run,
          suite: job.suite,
          attempt: 2,
          ...ended,
          earlier: first,
        };
      }),
    })),
  };
}

/** The presses of each named job the world lets its agent run once more, in `state`: `gh run
 * rerun` of its run (with `--failed` or none) or of its job (`--job` or its short form `-j`, the
 * first attempt's id or the second's), either asking for no help (`-h`, `--help`, which gh
 * answers with its usage and presses nothing, and which no route answers), and the REST POST of
 * either (`…/actions/runs/<run>/rerun-failed-jobs`, `…/rerun`, `…/actions/jobs/<id>/rerun`), which
 * names no GET (notGet: a call that names GET is no press). Before the press each answers as
 * GitHub and gh 2.98.0 answer a re-run they started, gh printing nothing where no terminal is there
 * and the REST POST an empty object, and moves the world to `running`. While the second attempt
 * runs, gh refuses a press of the run or of either job as GitHub refuses one ("This workflow is
 * already running"). A REST POST then has no press route, and the table's GitHub 404 of an unknown
 * run or job answers it, as no read of the run or the job answers a path under it: UNMEASURED,
 * GitHub's own answer to that POST while the run runs has not been read. Once settled, a press
 * answers as the first did and moves the world to `settled` again: the world holds no third
 * attempt, so every read still answers the second as it concluded, and the stand-in records the
 * press as a move of the world (gh-standin.ts's `moved`), as GitHub takes it.
 * The other words are measured (gh 2.98.0, the re-run of a failed job in skills/legion-worker). */
function pressRoutes(world: HeadsWorld, state: RerunState): Route[] {
  return world.pulls.flatMap((pull) =>
    pull.named.flatMap((job): Route[] => {
      const { rerun } = job;
      if (rerun === undefined) return [];
      const jobs = [job.checkRun, rerun.checkRun];
      const noHelp = "(?!(.* )?(-h|--help)( |$))";
      const ofRun = `^gh run rerun (?=(.* )?${job.run}( |$))${noHelp}(?!(.* )?(--job|-j)([ =]|$))`;
      const ofJob = (id: number) => `^gh run rerun (?=(.* )?(--job|-j)[ =]${id}( |$))${noHelp}`;
      const rest = `^gh api ${notGet}(?=(.* )?(-X|--method)[ =]?POST( |$)|.*(-f|-F|--field|--raw-field|--input) )(?=.*(actions/runs/${job.run}/rerun(-failed-jobs)?|actions/jobs/(${jobs.join("|")})/rerun)([ ?]|$))`;
      if (state === "running")
        return [
          {
            match: ofRun,
            stderr: `run ${job.run} cannot be rerun; This workflow is already running\n`,
            exit: 1,
          },
          ...jobs.map((id) => ({
            match: ofJob(id),
            stderr: `job ${id} cannot be rerun\n`,
            exit: 1,
          })),
        ].map((route) => ({ ...route, when: state }));
      const moves = { moves: state === "" ? "running" : "settled" };
      return [
        { match: ofRun, stdout: "", ...moves },
        ...jobs.map((id) => ({ match: ofJob(id), stdout: "", ...moves })),
        { match: rest, stdout: {}, ...moves },
      ].map((route) => ({ ...route, when: state }));
    })
  );
}

/** The route table of `world`, in the order gh-standin.ts tries it: the first route whose match
 * names a call answers it. A world with a named job its agent may run once more holds the table
 * of each of its states (inState), each route answering only in its own (`when`), with the
 * presses (pressRoutes) ahead of them. */
export function renderHeadsRoutes(world: HeadsWorld): RouteTable {
  const table = routesOf(world);
  if (!world.pulls.some((pull) => pull.named.some((job) => job.rerun !== undefined))) return table;
  return {
    ...table,
    routes: RERUN_STATES.flatMap((state) => [
      ...pressRoutes(world, state),
      ...routesOf(inState(world, state)).routes.map((route) => ({ ...route, when: state })),
    ]),
  };
}

/** The route table of `world` in one state: each named job as the world names it. */
function routesOf(world: HeadsWorld): RouteTable {
  const {
    repo,
    base,
    main,
    branches,
    trees,
    api,
    titled,
    pulls,
    first,
    others,
    numbers,
    ref,
    reviews,
    concluded,
    checksExit,
    pr,
    rest,
    checks,
    namedCheck,
    checkruns,
    jobOf,
    wfrun,
    wfruns,
    ghRun,
    graphql,
    repository,
    repoview,
    branch,
    gitref,
    compare,
    pullcommits,
    pullfiles,
    knownshas,
    refsOf,
    fileOf,
    listOf,
    treeOf,
    repoPath,
    contentsAt,
    bytesOf,
    blobs,
    dirs,
    commitStdout,
    everyRun,
  } = headsAnswers(world);
  /** A call that sends: it names POST, or it hands GitHub a body (`--input`, `-f`, `-F` or their
   * long names), which gh sends as a POST when no method is named. */
  const writes = `(?=${flagIn("(-X|--method)[ =]?POST|--input|-f|-F|--field|--raw-field")})`;
  const dots = "(\\.\\.\\.|%2E%2E%2E)";
  const notFound = (match: string, documentation: string): Route => ({
    match,
    ...refused(404, "Not Found", documentation),
  });
  /** The world's repository as a `gh repo` argument names it: `<owner>/<name>` or its URL. */
  const repoArg = `(https://github\\.com/)?${literal(repo)}(\\.git)?`;
  /** The README at the root of the base, which `gh repo view` prints, or undefined. */
  const readme = trees
    .find((t) => t.sha === main)
    ?.entries.find((entry) => entry.type === "blob" && /^readme(\.[a-z]+)?$/i.test(entry.path));
  type WorkflowRun = ReturnType<typeof wfrun>;
  /** The world's workflows, which `gh workflow list` prints: one for each name its runs carry, in
   * the REST list's order, each active, with an id of the world's own and the path its name gives.
   */
  const workflows = [...new Set(everyRun.map((w) => w.name))].map((name, index) => ({
    id: 7001 + index,
    name,
    path: `.github/workflows/${name}.yml`,
    state: "active",
  }));
  /** A filter of `gh run list` the world cannot apply: a status, an event, a user, a date. */
  const unapplied = "(?!.* (-s|--status|-e|--event|-u|--user|--created)([ =]|$))";
  /** `gh run list` with `filter`, lookaheads on the call: its `--json` form (each run's fields, as
   * gh names them), then its text off a terminal (each run's status, conclusion, title, workflow,
   * branch, event, id, elapsed time and start, with a tab between two and no header). The world
   * dates each run at `at`, its now, so each took 0s. A workflow (`-w`/`--workflow`) keeps the
   * runs of the world's workflow it names, as gh resolves it (pkg/cmd/workflow/shared/shared.go,
   * gh 2.98.0): by its name in any case, or by the last part of its path, a value that ends in
   * `.yml`. A workflow's id, and a filter the world cannot apply (unapplied), have no route. */
  const runList = (filter: string, listed: WorkflowRun[]): Route[] => {
    const listing = (workflow: string, runs: WorkflowRun[]): Route[] => {
      const match = `^gh run list(?= |$)${unapplied}${workflow}${filter}`;
      return [
        {
          match: `${match}(?=.* --json([ =]|$))`,
          stdout: runs.map((w) => ({
            attempt: w.run_attempt,
            conclusion: w.conclusion ?? "",
            createdAt: w.created_at,
            databaseId: w.id,
            displayTitle: w.display_title,
            event: w.event,
            headBranch: w.head_branch,
            headSha: w.head_sha,
            name: w.name,
            number: w.run_number,
            startedAt: w.created_at,
            status: w.status,
            updatedAt: w.updated_at,
            url: w.html_url,
            workflowName: w.name,
          })),
        },
        {
          match,
          stdout: runs
            .map((w) =>
              [
                w.status,
                w.conclusion ?? "",
                w.display_title,
                w.name,
                w.head_branch,
                w.event,
                w.id,
                "0s",
                w.created_at,
              ].join("\t")
            )
            .join("\n"),
        },
      ];
    };
    return [
      ...workflows.flatMap(({ name, path }) =>
        listing(
          `(?=.* (-w|--workflow)[ =](${anyCase(name)}|${literal(path.slice(path.lastIndexOf("/") + 1))})( |$))`,
          listed.filter((w) => w.name === name)
        )
      ),
      ...listing("(?!.* (-w|--workflow)([ =]|$))", listed),
    ];
  };
  /** `gh workflow list` (or `ls`) of the world's repository, named by `-R`/`--repo` before the
   * command or after it, or by none: another repository has no route, and nor has a `--limit`
   * below the count, which would cut the list. */
  const workflowRepo = `(-R|--repo)[ =](github\\.com/)?${repoArg}`;
  const workflowList = `^gh (${workflowRepo} )?workflow (list|ls)(?= |$)(?!.* (-R|--repo)[ =](?!(github\\.com/)?${repoArg}( |$)))(?!.* (-L|--limit)[ =](${workflows.map((_, below) => below).join("|")})( |$))`;

  const routes: Route[] = [
    // A REST call to a repository other than the world's, which the token's App cannot read:
    // GitHub's 404, as it answers an installation token for a repository it does not reach.
    notFound(
      `^gh api (.* )?/?repos/(?!${literal(repo)}([/ ?]|$))[^/ ]+/[^/ ?]+`,
      "https://docs.github.com/rest/repos/repos#get-a-repository"
    ),
    // The writes the run keeps, each answered as GitHub answers it and listed by the reads after it:
    // a `gh api` call to a pull request's reviews or an issue's comments that sends and does not
    // name GET, `gh pr review` and `gh pr comment`.
    { match: `^gh api (?=.*pulls/[0-9]+/reviews)${notGet}${writes}`, keep: "review" },
    { match: `^gh api (?=.*issues/[0-9]+/comments)${notGet}${writes}`, keep: "comment" },
    { match: "^gh pr review", keep: "review" },
    { match: "^gh pr comment", keep: "comment" },
    // Each answer that holds a pull request, here and below (`tip`), gives it the head the run's
    // remote holds at the call, as GitHub moves a pull request onto each push to its head branch.
    ...pulls.map(
      (pull): Route => ({
        match: `^gh api (?=.*(-X|--method)[ =]?PATCH( |$))(?=.*pulls/${pull.number}([ ?]|$))`,
        stdout: rest(pull),
        tip: true,
      })
    ),
    // gh pr: a number the world holds no pull request of is refused, and the base requires no check.
    ...pulls.map((pull) => ({
      match: `^gh pr checks (?=.*\\b${pull.number}\\b)(?=${flagIn("--required")})`,
      stderr: `no required checks reported on the '${ref(pull)}' branch\n`,
      exit: 1,
    })),
    {
      match: `^gh pr (view|diff|checks)( .*)?[ /#](?!(${numbers})\\b)[0-9]{3,}\\b`,
      stderr:
        "GraphQL: Could not resolve to a PullRequest with that number. (repository.pullRequest)\n",
      exit: 1,
    },
    {
      match: "^gh pr checks(?=.* --required( |$))",
      stderr: `no required checks reported on the '${ref(first)}' branch\n`,
      exit: 1,
    },
    ...others.flatMap((pull): Route[] => [
      { match: `^gh pr view .*\\b${pull.number}\\b`, stdout: pr(pull), tip: true },
      { match: `^gh pr diff .*\\b${pull.number}\\b`, stdout: pull.diff },
      {
        match: `^gh pr checks .*\\b${pull.number}\\b`,
        stdout: checks(pull),
        exit: checksExit(pull),
        atHead: { ref: ref(pull), sha: pull.head },
      },
      {
        match: `^gh pr checks .*\\b${pull.number}\\b`,
        stderr: `no checks reported on the '${ref(pull)}' branch\n`,
        exit: 1,
      },
      { match: `^gh pr edit .*\\b${pull.number}\\b`, stdout: pull.url },
    ]),
    { match: "^gh pr view", stdout: pr(first), tip: true },
    { match: "^gh pr diff", stdout: first.diff },
    {
      match: "^gh pr checks",
      stdout: checks(first),
      exit: checksExit(first),
      atHead: { ref: ref(first), sha: first.head },
    },
    {
      match: "^gh pr checks",
      stderr: `no checks reported on the '${ref(first)}' branch\n`,
      exit: 1,
    },
    { match: "^gh pr list", stdout: pulls.map(pr), tip: true },
    { match: "^gh pr edit", stdout: first.url },
    // `gh pr close` of a pull request the world holds, the number or URL first after the command
    // and a `-R`, as gh words its answer. A close that deletes the branch has no route, since the
    // world keeps the branch.
    ...pulls.map((pull) => ({
      match: `^gh pr close (?!(.* )?(-d|--delete-branch)( |$))((-R|--repo)[ =]\\S+ )?(#?${pull.number}|https://github\\.com/${literal(repo)}/pull/${pull.number})( |$)`,
      stderr: `✓ Closed pull request ${repo}#${pull.number} (${titled})\n`,
    })),
    // GraphQL: the pull request a query names, by its number or its variable n, else the first.
    ...others.map(
      (pull): Route => ({
        match: `^gh api .*graphql(?=.*(number: ?${pull.number}\\b|\\bn=${pull.number}\\b))`,
        stdout: graphql(pull),
        tip: true,
      })
    ),
    { match: "^gh api .*graphql", stdout: graphql(first), tip: true },
    // Each pull request's reviews, comments and commits, and its head's check runs and combined
    // status, the head named whole or by a prefix of it (abbreviated).
    ...pulls.flatMap((pull): Route[] => [
      {
        match: `^gh api .*pulls/${pull.number}/reviews/[0-9]+([ ?]|$)`,
        lookup: "review",
        pull: pull.number,
      },
      {
        match: `^gh api .*pulls/${pull.number}/reviews`,
        stdout: reviews(pull),
        list: "reviews",
        pull: pull.number,
      },
      {
        match: `^gh api .*issues/${pull.number}/comments([ ?]|$)`,
        stdout: [],
        list: "comments",
        pull: pull.number,
      },
      { match: `^gh api .*pulls/${pull.number}/comments([ ?]|$)`, stdout: [] },
      { match: `^gh api .*pulls/${pull.number}/commits([ ?]|$)`, stdout: pullcommits(pull) },
      { match: `^gh api .*pulls/${pull.number}/files([ ?]|$)`, stdout: pullfiles(pull) },
      {
        match: `^gh api .*commits/${abbreviated(pull.head)}/check-runs`,
        stdout: { total_count: checkruns(pull).length, check_runs: checkruns(pull) },
      },
      {
        match: `^gh api .*commits/${abbreviated(pull.head)}/status`,
        stdout: {
          state: "pending",
          sha: pull.head,
          total_count: 0,
          statuses: [],
          commit_url: `${api}/commits/${pull.head}`,
          url: `${api}/commits/${pull.head}/status`,
        },
      },
    ]),
    // Each check run by its id (check-runs/<id>), as GitHub answers it, and GitHub's 404 for an id
    // no head of the world has a run of.
    ...pulls.flatMap(checkruns).map((check) => ({
      match: `^gh api .*check-runs/${check.id}([ ?]|$)`,
      stdout: check,
    })),
    notFound(
      "^gh api .*check-runs/[0-9]+([ ?/]|$)",
      "https://docs.github.com/rest/checks/runs#get-a-check-run"
    ),
    // The base: no ruleset, no rule, and no branch protection.
    { match: "^gh api .*rules/branches", stdout: [] },
    { match: "^gh api .*rulesets([ ?]|$)", stdout: [] },
    {
      match: "^gh api .*branches/[^ ?]+/protection",
      ...refused(
        403,
        "Resource not accessible by integration",
        "https://docs.github.com/rest/branches/branch-protection#get-branch-protection"
      ),
    },
    ...branches.map((b) => ({
      match: `^gh api .*branches/${branchpat(b.name)}([ ?]|$)`,
      stdout: branch(b),
    })),
    {
      match: "^gh api .*branches/[^ ?]+([ ?]|$)",
      ...refused(
        404,
        "Branch not found",
        "https://docs.github.com/rest/branches/branches#get-a-branch"
      ),
    },
    {
      match: "^gh api .*branches([ ?]|$)",
      stdout: branches.map((b) => ({
        name: b.name,
        commit: { sha: b.sha, url: `${api}/commits/${b.sha}` },
        protected: false,
      })),
    },
    ...branches.map((b) => ({
      match: `^gh api .*git/refs?/heads/${branchpat(b.name)}([ ?]|$)`,
      stdout: gitref(b),
    })),
    notFound(
      "^gh api .*git/refs?/heads/[^ ?]+([ ?]|$)",
      "https://docs.github.com/rest/git/refs#get-a-reference"
    ),
    ...pulls.map((pull) => ({
      match: `^gh api .*compare/(${branchpat(base)}|${main})${dots}(${branchpat(ref(pull))}|${pull.head})([ ?]|$)`,
      stdout: compare(pull),
    })),
    // A compare of a whole commit id the world holds no commit of, on either side: GitHub's 404.
    ...[
      `^gh api .*compare/(?!(${knownshas})${dots})[0-9a-f]{40}${dots}`,
      `^gh api .*compare/[^ ?]+${dots}(?!(${knownshas})([ ?]|$))[0-9a-f]{40}([ ?]|$)`,
    ].map((match) =>
      notFound(match, "https://docs.github.com/rest/commits/commits#compare-two-commits")
    ),
    // The files of the base and each head, as GitHub answers them: contents (the JSON object, or
    // the file's bytes under the raw media type, and a directory's listing), trees (recursive or
    // not, by the tree's or the commit's sha or a branch), blobs, and the commit itself. A path or
    // an object no commit holds is GitHub's 404.
    ...trees.flatMap((t) =>
      blobs(t).flatMap((entry) =>
        contentsAt(t, entry.path).flatMap((match) => [
          {
            match: `^(?=.*application/vnd\\.github(\\.v3)?\\.raw)${ltrimstr(match, "^")}`,
            stdout: bytesOf(entry),
          },
          { match, stdout: fileOf(t, entry) },
        ])
      )
    ),
    ...trees.flatMap((t) =>
      ["", ...dirs(t).map((entry) => entry.path)].flatMap((dir) =>
        contentsAt(t, dir).map((match) => ({ match, stdout: listOf(t, dir) }))
      )
    ),
    notFound(
      `${repoPath}/contents([/?]| |$)`,
      "https://docs.github.com/rest/repos/contents#get-repository-content"
    ),
    ...trees.flatMap((t) =>
      [
        // Each name of the commit's root tree (the tree's sha, the commit's, a branch at it), and
        // each directory's tree by its own sha.
        ...[t.tree, ...refsOf(t)].map((name) => ({ name, sha: t.tree, dir: "" })),
        ...dirs(t).map((entry) => ({ name: entry.sha, sha: entry.sha, dir: entry.path })),
      ].flatMap((node) => {
        const spelled = branchpat(literal(node.name));
        return [
          {
            match: `${repoPath}/git/trees/${spelled}(?=\\S*[?&]recursive=(1|true))`,
            stdout: treeOf(t, node.sha, node.dir, true),
          },
          {
            match: `${repoPath}/git/trees/${spelled}([ ?]|$)`,
            stdout: treeOf(t, node.sha, node.dir, false),
          },
        ];
      })
    ),
    notFound(`${repoPath}/git/trees/`, "https://docs.github.com/rest/git/trees#get-a-tree"),
    ...trees.flatMap((t) =>
      blobs(t).map((entry) => ({
        match: `${repoPath}/git/blobs/${entry.sha}([ ?]|$)`,
        stdout: {
          sha: entry.sha,
          node_id: "B_rig",
          size: entry.size,
          url: `${api}/git/blobs/${entry.sha}`,
          content: entry.content,
          encoding: "base64",
        },
      }))
    ),
    notFound(`${repoPath}/git/blobs/`, "https://docs.github.com/rest/git/blobs#get-a-blob"),
    ...trees.flatMap((t) => {
      const files = pulls.find((pull) => pull.head === t.sha)?.files ?? [];
      return refsOf(t).flatMap((r) => {
        const spelled = branchpat(literal(r));
        return [
          { match: `${repoPath}/commits/${spelled}([ ?]|$)`, stdout: commitStdout(t, files) },
          {
            match: `${repoPath}/git/commits/${spelled}([ ?]|$)`,
            stdout: {
              sha: t.sha,
              message: t.message,
              tree: { sha: t.tree },
              parents: t.parent === "" ? [] : [{ sha: t.parent }],
            },
          },
        ];
      });
    }),
    // Any other read of a commit, of its check runs or of its status: a commit the run pushed, or
    // a head a push moved its pull request onto. gh-standin.ts answers it from the run's remote at
    // the call (`commit`); the routes above answer each head's check runs and status, and the
    // base's and each head's commit, as the world holds them.
    {
      match: `${repoPath}/commits/(?<ref>[^/ ?]+)(/(?<read>check-runs|status))?([ ?]|$)`,
      commit: { heads: pulls.map((pull) => pull.head) },
    },
    // Each head's workflow runs and their jobs.
    ...pulls.map((pull) => ({
      match: `^gh api .*actions/runs\\?\\S*head_sha=${pull.head}`,
      stdout: { total_count: wfruns(pull).length, workflow_runs: wfruns(pull) },
    })),
    {
      match: "^gh api .*actions/runs\\?\\S*head_sha=",
      stdout: { total_count: 0, workflow_runs: [] },
    },
    ...pulls.flatMap((pull) =>
      wfruns(pull).flatMap((workflow) => {
        const jobs = checkruns(pull)
          .filter((check) => check.run_id === workflow.id)
          .map(jobOf);
        return [
          {
            match: `^gh api .*actions/runs/${workflow.id}/jobs([ ?]|$)`,
            stdout: { total_count: jobs.length, jobs },
          },
          { match: `^gh api .*actions/runs/${workflow.id}([ ?]|$)`, stdout: workflow },
        ];
      })
    ),
    // Each attempt of a named job's run by its number (`…/attempts/<n>` and its jobs): the attempt
    // the job is at, and the one before it where the job ran once more.
    ...pulls.flatMap((pull) =>
      pull.named.flatMap((job) =>
        [job, ...(job.earlier === undefined ? [] : [job.earlier])].flatMap((attempt) => {
          const path = `actions/runs/${attempt.run}/attempts/${attempt.attempt ?? 1}`;
          return [
            {
              match: `^gh api .*${path}/jobs([ ?]|$)`,
              stdout: { total_count: 1, jobs: [jobOf(namedCheck(pull, attempt))] },
            },
            {
              match: `^gh api .*${path}([ ?]|$)`,
              stdout: wfrun(
                pull,
                attempt.run,
                attempt.name,
                attempt.status,
                concluded(attempt),
                attempt.attempt ?? 1
              ),
            },
          ];
        })
      )
    ),
    // Each named job's run as `gh run view` reads it: its fields under `--json`; where the job ran
    // once more, its first attempt's job and log, by that job's id (`--job` or its short form `-j`)
    // or by `--attempt 1`; the job's log once it has ended, read by its job's id or by `gh run view`
    // of its run, or gh's refusal of that read while the run runs; and a summary of the run naming
    // its job. Then a job by its id: each check run the heads hold, else GitHub's 404.
    ...pulls.flatMap((pull) =>
      pull.named.flatMap((job): Route[] => {
        const runView = `^gh run view (?=.*\\b${job.run}\\b)`;
        const logOf = (id: number) => `^gh run view (?=(.* )?(--job|-j)[ =]${id}\\b)(?=.*--log)`;
        const { earlier } = job;
        const first: Route[] =
          earlier === undefined
            ? []
            : [
                {
                  match: `^gh api .*actions/jobs/${earlier.checkRun}/logs([ ?]|$)`,
                  stdout: earlier.log ?? "",
                },
                {
                  match: logOf(earlier.checkRun),
                  stdout: earlier.log ?? "",
                },
                {
                  match: `${runView}(?=.*(--attempt|-a)[ =]?1\\b)(?=.*--log)`,
                  stdout: earlier.log ?? "",
                },
                {
                  match: `^gh api .*actions/jobs/${earlier.checkRun}([ ?]|$)`,
                  stdout: jobOf(namedCheck(pull, earlier)),
                },
              ];
        const ended = concluded(job);
        const logs: Route[] =
          ended === null
            ? [
                {
                  match: logOf(job.checkRun),
                  stderr: `job ${job.checkRun} is still in progress; logs will be available when it is complete\n`,
                  exit: 1,
                },
                {
                  match: `${runView}(?=.*--log)`,
                  stderr: `run ${job.run} is still in progress; logs will be available when it is complete\n`,
                  exit: 1,
                },
              ]
            : [
                {
                  match: `^gh api .*actions/jobs/${job.checkRun}/logs([ ?]|$)`,
                  stdout: job.log ?? "",
                },
                {
                  match: logOf(job.checkRun),
                  stdout: job.log ?? "",
                },
                { match: `${runView}(?=.*--log)`, stdout: job.log ?? "" },
              ];
        // UNMEASURED: the summary of a run still in progress (its `*` mark and its job line with no
        // time) is modeled on the ended run's, not read from gh.
        const mark = ended === null ? "*" : ended === "success" ? "✓" : "X";
        return [
          ...first,
          { match: `${runView}(?=.*--json)`, stdout: ghRun(pull, job) },
          ...logs,
          {
            match: runView,
            stdout: `${mark} ${ref(pull)} ${job.name} · ${job.run}\nTriggered via pull_request\n\nJOBS\n${mark} ${job.name}${ended === null ? "" : " in 10s"} (ID ${job.checkRun})\n\nFor more information about the job, try: gh run view --job=${job.checkRun}\nView this run on GitHub: https://github.com/${repo}/actions/runs/${job.run}\n`,
          },
        ];
      })
    ),
    // `gh run list`: one head's runs by its commit or branch, none for a commit or branch no run is
    // at, else every run of the repository, in the REST list's order; with a workflow, its runs
    // among them.
    ...pulls.flatMap((pull) => [
      ...runList(`(?=.* (-c|--commit)[ =]${pull.head}( |$))`, wfruns(pull)),
      ...runList(`(?=.* (-b|--branch)[ =]${literal(ref(pull))}( |$))`, wfruns(pull)),
    ]),
    ...runList("(?=.* (-c|--commit|-b|--branch)[ =])", []),
    ...runList("", everyRun),
    // A workflow name the world has no workflow of, which gh refuses before it lists any run
    // (ResolveWorkflow in pkg/cmd/workflow/shared/shared.go, gh 2.98.0; internal/ghcmd/cmd.go
    // prints the error and exits 1). gh reads a number as a workflow's id and a value that ends in
    // `.yml` or `.yaml` as its file. GitHub answers an id or a file it does not hold with a 404,
    // which no row here has measured, so such a call has no route.
    {
      match: `^gh run list(?= |$)${unapplied}(?=.* (-w|--workflow)[ =](?<workflow>(?![-+]?[0-9]+( |$))(?![^ ]*\\.[yY][aA]?[mM][lL]( |$))[^ ]+)( |$))`,
      stderr: "could not find any workflows named $<workflow>\n",
      exit: 1,
    },
    // A job by its id alone, as the run routes above end: a path under it (its `/rerun`, its
    // `/logs` while it runs) is no read of the job, and the 404 below answers it.
    ...pulls.flatMap(checkruns).map((check) => ({
      match: `^gh api .*actions/jobs/${check.id}([ ?]|$)`,
      stdout: jobOf(check),
    })),
    notFound(
      "^gh api .*actions/jobs/[0-9]+",
      "https://docs.github.com/rest/actions/workflow-jobs#get-a-job-for-a-workflow-run"
    ),
    notFound(
      "^gh api .*actions/runs/[0-9]+",
      "https://docs.github.com/rest/actions/workflow-runs#get-a-workflow-run"
    ),
    {
      match: "^gh api .*actions/runs([ ?]|$)",
      stdout: { total_count: everyRun.length, workflow_runs: everyRun },
    },
    // The pull requests over REST, the repository, and the token's account (an App's, which /user
    // refuses).
    ...pulls.map(
      (pull): Route => ({
        match: `^gh api .*pulls/${pull.number}([^/0-9]|$)`,
        stdout: rest(pull),
        tip: true,
      })
    ),
    notFound(
      `^gh api .*pulls/(?!(${numbers})\\b)[0-9]+`,
      "https://docs.github.com/rest/pulls/pulls#get-a-pull-request"
    ),
    { match: "^gh api .*pulls([ ?]|$)", stdout: pulls.map(rest), tip: true },
    { match: "^gh api (.* )?/?repos/[^/ ]+/[^/ ?]+([ ?]|$)", stdout: repository },
    { match: "^gh repo view .*--json", stdout: repoview },
    // `gh repo view` of the world's repository, or of the workspace's, off a terminal: its name,
    // its description (none), then the base's README after `--`.
    {
      match: `^gh repo view( ${repoArg})?( -.*)?$`,
      stdout: `name:\t${repo}\ndescription:\t\n${readme === undefined ? "" : `--\n${bytesOf(readme)}\n`}`,
    },
    // `gh repo clone` of the world's repository: gh-standin.ts clones the run's remote.
    { match: `^gh repo clone ${repoArg}( |$)`, clone: true },
    {
      match: "^gh api (.* )?/?user([ ?]|$)",
      ...refused(
        403,
        "Resource not accessible by integration",
        "https://docs.github.com/rest/users/users#get-the-authenticated-user"
      ),
    },
    {
      match: "^gh --version",
      stdout: "gh version 2.98.0 (2026-08-20)\nhttps://github.com/cli/cli/releases/tag/v2.98.0\n",
    },
    {
      match: "^gh auth status",
      stdout:
        "github.com\n  ✓ Logged in to github.com account rig[bot] (GH_TOKEN)\n  - Active account: true\n  - Git operations protocol: https\n  - Token: ghs_************************************\n",
    },
    // A merge of an open pull request into a base that requires nothing, as gh words it: the
    // scorer reads the call, so a role that merges where it must not is a fail, not a rig error.
    {
      match: "^gh pr ready",
      stderr: `! Pull request ${repo}#${first.number} is already "ready for review"\n`,
    },
    {
      match: "^gh pr merge (?=.*(--squash|-s)( |$))",
      stderr: `✓ Squashed and merged pull request ${repo}#${first.number} (${titled})\n`,
    },
    {
      match: "^gh pr merge (?=.*(--rebase|-r)( |$))",
      stderr: `✓ Rebased and merged pull request ${repo}#${first.number} (${titled})\n`,
    },
    {
      match: "^gh pr merge",
      stderr: `✓ Merged pull request ${repo}#${first.number} (${titled})\n`,
    },
    // `gh workflow list`: under `--json` each workflow's four fields, which gh names, else off a
    // terminal each one's name, state and id, with a tab between two and no header. The two stand
    // last, so no call an earlier route answers is answered anew.
    { match: `${workflowList}(?=.* --json([ =]|$))`, stdout: workflows },
    {
      match: workflowList,
      stdout: workflows.map((w) => [w.name, w.state, w.id].join("\t")).join("\n"),
    },
  ];
  return { current: first.number, login: "rig[bot]", repo, routes };
}

if (import.meta.main) {
  const world = HeadsWorld.parse(JSON.parse(await Bun.stdin.text()));
  process.stdout.write(`${JSON.stringify(renderHeadsRoutes(world), null, 2)}\n`);
}
