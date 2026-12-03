import { expect, test } from "bun:test";
import {
  chmodSync,
  copyFileSync,
  existsSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  statSync,
  writeFileSync,
} from "node:fs";
import { dirname, join, relative } from "node:path";
import { hostGate } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import {
  a4,
  answers,
  bench,
  failed,
  fullPlan,
  modelKey,
  type NewsRun,
  newsStandIns,
  off,
  passed,
  plan,
  retired,
  runLine,
  runsOf,
  script,
} from "./approved-version-news-fixture";
import { inOwnGroup } from "./run-verdict-fixture";
import { scriptAssignments, sourcedLibraries } from "./script-functions";

// approved-version-news.sh's run, driven whole over lib/approved-version-news-fixture.ts's
// stand-ins from a scratch checkout of its own, whose history holds the base and then the commit
// that adds the news marks, so the script finds that first commit as the base: its plan check
// reads the stand-in benchmark's plan, its sessions' run is the stand-in's, and the script's own
// finish and the real lib/run-verdict.sh print the last line. A full run reads PASS. A run that
// sets any of APPROVED_VERSION_NEWS_ARM, APPROVED_VERSION_NEWS_STEP and APPROVED_VERSION_NEWS_RUNS
// is a measurement: its last line reads MEASURED, never PASS, names the pick, each step and arm of
// the full run's plan it left out and its count of runs where it is not three, and exits 0; a head
// run of the pick that did not pass still reads FAIL. The counts and the checks follow the
// driver's plan, a pick the driver refuses is refused in its words, and a run a signal ends reads
// FAIL. The same runs show where the run takes its model key from, and the base it finds, in
// scratch histories of their own. approved-version-news-verdicts.test.ts runs the script's plan
// check, its counts and its last line by name.

const scratch = temporaryDirectories("approved-version-news-run-test");
// Read once, at module scope: a host without git, tar or setsid skips the script's runs naming
// what it lacks, and under GITHUB_ACTIONS fails each by its own name (hostGate).
const host = hostGate({ programs: ["git", "tar", "setsid"] });
const assignment = scriptAssignments(script);

// The seconds a token has left when the script's refresher mints the next one, read from the
// script, so the stand-in `curl` below mints tokens the refresher replaces a few seconds on.
const keepSeconds = Number(assignment("gateway_keep_seconds").split("=")[1]);
// The header of every identity token the stand-in `curl` mints, base64url as a JWT's is.
const tokenHeader = Buffer.from(
  JSON.stringify({ alg: "RS256", kid: "fixture-signing-key", typ: "JWT" })
).toString("base64url");
// An identity token the stand-in `curl` minted: its header, a payload and a signature naming the
// mint's number in the run.
const mintedToken = new RegExp(`^${tokenHeader}\\.[A-Za-z0-9_-]+\\.fixtureSignatureOfMint(\\d+)$`);

// The value the script assigns to NAME, to the end of its line.
const scriptValue = (name: string) => assignment(name).slice(`${name}=`.length);
const repoRoot = join(dirname(script), "..", "..");
// Part two's driver, which the script reads the news marks from, and the prompts it finds the base
// by, each at the path the script reads it at.
const sessionsFile = scriptValue("sessions_file");
const promptsDir = scriptValue("prompts_dir");
// This checkout's sessions_file, line by line.
const sessionsLines = readFileSync(join(repoRoot, sessionsFile), "utf8").split("\n");
// The news marks: the text of every sessions…Mark constant of this checkout's part two driver,
// which the scratch checkout holds as it is here, so a scratch prompt written with them is one the
// script's own read of that file finds.
const newsMarks = sessionsLines.flatMap((line) => {
  const mark = /^\s*sessions\w*Mark\s*=\s*"(.*)"\s*$/.exec(line);
  return mark === null ? [] : [mark[1]];
});
// The two prompt files part two's base arm takes in the scratch checkout, a prompt with no news
// mark, and the same prompt with every news mark after it.
const reviewerPrompt = join(promptsDir, "roles", "reviewer.md");
const workerPrompt = join(promptsDir, "go", "worker-common.md");
const unmarked = "a base prompt\n";
const marked = `${unmarked}${newsMarks.map((mark) => `${mark}\n`).join("")}`;
// What the script's refusal of a history with no base says to do.
const remedy = "a shallow clone lacks that history: fetch it (git fetch --unshallow)";

// The caller's variables a scratch run drops: a pick of part two's runs or an audience would
// change the run under test, and git's own would point git away from the scratch checkout.
const callerVariables = [
  "APPROVED_VERSION_NEWS_STEP",
  "APPROVED_VERSION_NEWS_ARM",
  "APPROVED_VERSION_NEWS_RUNS",
  "APPROVED_VERSION_NEWS_GATEWAY_AUDIENCE",
  "GIT_DIR",
  "GIT_WORK_TREE",
  "GIT_INDEX_FILE",
];

/** Runs git ARGS in CHECKOUT as the fixture's committer, with none of callerVariables, and
 * answers what it printed, trimmed. */
function git(checkout: string, ...args: string[]): string {
  const env = { ...process.env } as Record<string, string>;
  for (const name of callerVariables) delete env[name];
  const run = Bun.spawnSync(
    [
      "git",
      "-C",
      checkout,
      "-c",
      "user.name=fixture",
      "-c",
      "user.email=fixture@example.invalid",
      ...args,
    ],
    { env }
  );
  if (run.exitCode !== 0) throw new Error(`git ${args.join(" ")}: ${run.stderr.toString()}`);
  return run.stdout.toString().trim();
}

/**
 * What a History builds with: the scratch checkout's path, git in it, and `commit`, which writes
 * FILES (each a path under the checkout and its text) and commits every change as MESSAGE, and
 * answers the commit.
 */
type Scratch = {
  checkout: string;
  git: (...args: string[]) => string;
  commit: (message: string, files?: Record<string, string>) => string;
};

/** Builds the history of a scratch checkout on its first commit, BASE, leaves HEAD where the run
 * starts, and answers each commit a test names, by name. */
type History = (scratch: Scratch, base: string) => Record<string, string>;

/** The base, then the commit that adds the news marks to a prompt file, which is HEAD. */
const markAdded: History = ({ commit }, base) => ({
  base,
  mark: commit("the change", { [workerPrompt]: marked }),
});

/** The base alone: no commit adds a news mark. */
const noMark: History = (_, base) => ({ base });

/** markAdded's history, cut where a shallow clone of depth 1 cuts it: git takes each commit
 * .git/shallow names as one whose parents the clone lacks, so HEAD, the commit that adds the
 * marks, has no parent here. */
const shallowAtMark: History = (scratch, base) => {
  const commits = markAdded(scratch, base);
  writeFileSync(join(scratch.checkout, ".git", "shallow"), `${commits.mark}\n`);
  return commits;
};

/** A history whose first commit that adds a news mark adds the second mark sessions_file names
 * alone (c1), and whose next commit adds the rest (c2), which is HEAD. The real history adds them
 * the other way round (b537812fb5 the architect's, then 843864d305 the worker's), so this one shows
 * that the base follows the first adder of any mark, not the first mark's adder, whose parent here
 * is c1. */
const secondMarkFirst: History = ({ commit }, c0) => {
  const c1 = commit("the change adds the second news mark", {
    [workerPrompt]: `${unmarked}${newsMarks[1]}\n`,
  });
  const c2 = commit("the change adds the other news marks", { [workerPrompt]: marked });
  return { c0, c1, c2 };
};

/** The first line of sessionsLines that assigns a news mark in the form the script reads
 * (unreadLine), numbered from 1, with the name of the constant it assigns. */
const firstMarkIndex = sessionsLines.findIndex((line) =>
  /^\s*sessions\w*Mark\s*=\s*".*"$/.test(line)
);
const unreadLine = {
  number: firstMarkIndex + 1,
  name: sessionsLines[firstMarkIndex]?.match(/sessions\w*Mark/)?.[0] ?? "",
};

/** markAdded's history, whose HEAD also writes sessions_file with a comment after the news mark of
 * unreadLine, a form the script's read of that file does not take. A read that skipped the line
 * would still find the base, by the other marks, and pass. */
const unreadMark: History = (scratch, base) => {
  const commits = markAdded(scratch, base);
  const driver = sessionsLines
    .map((line, index) => (index === firstMarkIndex ? `${line} // a comment` : line))
    .join("\n");
  return {
    ...commits,
    driver: scratch.commit("a comment after a news mark", { [sessionsFile]: driver }),
  };
};

/** A branch merged forward: main adds the news marks after c0 (c1) and moves on (c2), which
 * origin/main names; the branch forks at c0, makes a commit of its own, and merges c2 forward,
 * and HEAD is that merge. */
const mergedForward: History = ({ git, commit }, c0) => {
  const c1 = commit("main adds the news marks", { [workerPrompt]: marked });
  const c2 = commit("main moves on", {
    [reviewerPrompt]: `${unmarked}a later sentence of main's\n`,
  });
  git("update-ref", "refs/remotes/origin/main", c2);
  git("checkout", "-q", "-b", "branch", c0);
  commit("the branch's own change", { "branch-change": "the branch's own change\n" });
  git("merge", "-q", "--no-ff", "--no-edit", "--no-gpg-sign", c2);
  return { c0, c1, c2 };
};

/**
 * Lays out a scratch checkout in DIR/checkout and builds its history. Its first commit holds the
 * script and the libraries it sources and this checkout's sessions_file, each at the path it has
 * here, and the two prompt files the base arm takes, with no news mark. HISTORY builds the rest
 * on that commit.
 */
function scratchCheckout(dir: string, history: History) {
  const checkout = join(dir, "checkout");
  const place = (path: string) => {
    const to = join(checkout, path);
    mkdirSync(dirname(to), { recursive: true });
    return to;
  };
  const write = (files: Record<string, string>) => {
    for (const [path, text] of Object.entries(files)) writeFileSync(place(path), text);
  };
  for (const path of sourcedLibraries(script)) {
    copyFileSync(path, place(join("scripts", "e2e", relative(dirname(script), path))));
  }
  copyFileSync(join(repoRoot, sessionsFile), place(sessionsFile));
  write({
    [reviewerPrompt]: unmarked,
    [workerPrompt]: unmarked,
  });
  const scratch: Scratch = {
    checkout,
    git: (...args) => git(checkout, ...args),
    commit: (message, files = {}) => {
      write(files);
      git(checkout, "add", "-A");
      git(checkout, "commit", "-q", "--no-gpg-sign", "-m", message);
      return git(checkout, "rev-parse", "HEAD");
    },
  };
  git(checkout, "init", "-q");
  const base = scratch.commit("the base");
  return { checkout, commits: history(scratch, base) };
}

/**
 * Where a run takes its model key from (newsRun's KEY): the key file that holds `modelKey` unless
 * `keyFile` is false, which names a file that does not exist; the audience in
 * APPROVED_VERSION_NEWS_GATEWAY_AUDIENCE when `audience` names one; with `leak`, a stand-in
 * benchmark that writes the key it was given into the daemon's log in the evidence directory; with
 * `dropKey`, a stand-in benchmark that removes the key file once it has read it, so the key-leak
 * check after the run finds none; and, with `xtrace`, the script run under `bash -x`, which traces
 * each command of the script's own shell into the run's output.
 */
type KeyRun = {
  keyFile?: boolean;
  audience?: string;
  leak?: boolean;
  dropKey?: boolean;
  xtrace?: boolean;
};

/**
 * Runs the script with the variables PICK sets, and ARGS, over the stand-ins RUN asks for
 * (newsStandIns), from a scratch checkout of its own whose history HISTORY builds
 * (scratchCheckout): by default markAdded's, whose first commit is the base. The stand-in `curl`
 * answers the metadata server's identity route with a token whose `exp` claim is `keepSeconds` and
 * 4 seconds on, lists each call's arguments in `curl-calls` and each token it answered in
 * `tokens`, one a line. KEY says where the run takes its model key from (KeyRun). The run is in a
 * process group of its own, so a stand-in's signal reaches the whole run. Every line, its
 * stderr's included, is in `out` (the script's transcript sends both there), its last line is
 * `last`, `calls` holds the stand-in go's record of each call, `dir` is the run's directory,
 * `dsn` is the LEGION_TEST_PG_DSN the run was given, `checkout` is the scratch checkout, and
 * `commits` are the ones HISTORY named.
 */
function newsRun(
  pick: Record<string, string>,
  run: NewsRun,
  args: string[] = [],
  key: KeyRun = {},
  history: History = markAdded
) {
  const dir = scratch();
  const env = newsStandIns(dir, run);
  delete env.APPROVED_VERSION_NEWS_GATEWAY_AUDIENCE;
  Object.assign(env, pick);
  const { checkout, commits } = scratchCheckout(dir, history);
  writeFileSync(
    join(dir, "bin", "curl"),
    `#!/usr/bin/env bash
printf '%s\\n' "$*" >>"$STAND_IN_DIR/curl-calls"
n=$(($(cat "$STAND_IN_DIR/minted" 2>/dev/null || echo 0) + 1))
echo "$n" >"$STAND_IN_DIR/minted"
payload=$(printf '{"aud":"model-gateway.example.com","exp":%d,"n":%d}' "$(($(date +%s) + ${keepSeconds + 4}))" "$n" |
  base64 -w0 | tr '+/' '-_' | tr -d '=')
token=$(printf '%s.%s.%s' '${tokenHeader}' "$payload" "fixtureSignatureOfMint$n")
printf '%s\\n' "$token" >>"$STAND_IN_DIR/tokens"
printf '%s' "$token"
`
  );
  chmodSync(join(dir, "bin", "curl"), 0o755);
  if (key.keyFile === false) env.APPROVED_VERSION_NEWS_MODEL_KEY_FILE = join(dir, "no-key");
  if (key.audience !== undefined) env.APPROVED_VERSION_NEWS_GATEWAY_AUDIENCE = key.audience;
  // A run that mints the token waits in the sessions' run for the refresher's next one.
  if (key.keyFile === false && key.audience !== undefined) env.STAND_IN_AWAIT_REFRESH = "1";
  if (key.leak) env.STAND_IN_LEAK = "1";
  if (key.dropKey) env.STAND_IN_DROP_KEY = "1";
  const xtrace = key.xtrace ? ["-x"] : [];
  const ended = inOwnGroup(
    ["bash", ...xtrace, join(checkout, "scripts", "e2e", "approved-version-news.sh"), ...args],
    env
  );
  const out = ended.out + ended.err;
  let calls: string[] = [];
  try {
    calls = readFileSync(join(dir, "go-calls"), "utf8").trimEnd().split("\n");
  } catch {
    // The run ended before the plan check ran the benchmark.
  }
  return {
    ...ended,
    out,
    last: out.trimEnd().split("\n").at(-1) ?? "",
    calls,
    dir,
    dsn: env.LEGION_TEST_PG_DSN ?? "",
    checkout,
    commits,
  };
}

const a4Head = retired[0].headOnly;
const answersHead = retired[1].headOnly;
const noControl = "(no control: the base arm passed every run that reached its assertion)";
// A full run's runs, each passing in the head arm, and off's base arm failing at its assertion.
const fullRuns = [
  ...runsOf(a4, "head", passed, passed, passed),
  ...runsOf(off, "head", passed, passed, passed),
  ...runsOf(off, "base", failed, failed, failed),
  ...runsOf(answers, "head", passed, passed, passed),
  "model calls: 12 in all, over 12 runs",
];
// The driver's plan of each pick below, as pickSessions makes it from the plan of a full run.
const basePlan = plan(
  [
    ["a4", a4, "base"],
    ["off", off, "base"],
    ["answers", answers, "base"],
  ],
  3
);
const onePlan = plan(
  [
    ["a4", a4, "head"],
    ["off", off, "head base"],
    ["answers", answers, "head"],
  ],
  1
);

host.describe("the script's run", () => {
  // A full run reads PASS. Its plan check reads the benchmark's plan with no database, and the run
  // hands the benchmark the base commit's prompt files, that commit, a log directory in the
  // evidence directory and the key file, once, under the deadline the plan makes: nine minutes for
  // each of its 12 runs and twenty more.
  test("reads PASS for a full run, which picks nothing, and runs the benchmark once, with the base's prompts and the plan's deadline", () => {
    const run = newsRun({}, { plans: { full: fullPlan }, sessions: fullRuns });
    expect(run.code).toBe(0);
    expect(run.last).toMatch(/^approved version news: PASS in \d+s \(/);
    expect(run.last).toContain(
      `(a4 head 3/3 ${a4Head}; off head 3/3, base 0/3 (control bites); answers head 3/3 ${answersHead}; model calls: 12, evidence: `
    );
    const [planCall, sessionsCall, ...more] = run.calls;
    expect(more).toEqual([]);
    expect(planCall).toContain(
      `-run ^$ -bench ^${bench}$ -benchtime=1x ./internal/daemon -args -part-two-plan | dsn=unset`
    );
    expect(sessionsCall).toContain(
      `-timeout ${12 * 9 + 20}m -run ^$ -bench ^${bench}$ -benchtime=1x ./internal/daemon | prompt=a base prompt | commit=`
    );
    expect(sessionsCall).toMatch(/ \| logs=.*\/evidence\/part-two\.[^/ ]+ \| key=.*\/model-key$/);
  }, 60_000);

  test("reads MEASURED, not PASS, for APPROVED_VERSION_NEWS_ARM=base, naming each head arm it left out", () => {
    const run = newsRun(
      { APPROVED_VERSION_NEWS_ARM: "base" },
      {
        plans: { full: fullPlan, pick: basePlan },
        sessions: [
          ...runsOf(a4, "base", passed, passed, passed),
          ...runsOf(off, "base", failed, failed, failed),
          ...runsOf(answers, "base", passed, passed, passed),
          "model calls: 9 in all, over 9 runs",
        ],
      }
    );
    expect(run.code).toBe(0);
    expect(run.last).toMatch(/^approved version news: MEASURED in \d+s \(/);
    expect(run.last).toContain(
      `(a partial run picked by APPROVED_VERSION_NEWS_ARM=base, leaving out a4 head, off head, answers head: a4 base 3/3 ${noControl}; off base 0/3 (control bites); answers base 3/3 ${noControl}; model calls: 9, evidence: `
    );
  }, 60_000);

  test("reads MEASURED, not PASS, for APPROVED_VERSION_NEWS_STEP=a4, naming each step and arm it left out", () => {
    const run = newsRun(
      { APPROVED_VERSION_NEWS_STEP: "a4" },
      {
        plans: { full: fullPlan, pick: plan([["a4", a4, "head"]], 3) },
        sessions: [
          ...runsOf(a4, "head", passed, passed, passed),
          "model calls: 3 in all, over 3 runs",
        ],
      }
    );
    expect(run.code).toBe(0);
    expect(run.last).toMatch(/^approved version news: MEASURED in \d+s \(/);
    expect(run.last).toContain(
      `(a partial run picked by APPROVED_VERSION_NEWS_STEP=a4, leaving out off head, off base, answers head: a4 head 3/3 ${a4Head}; model calls: 3, evidence: `
    );
  }, 60_000);

  test("reads MEASURED, not PASS, for APPROVED_VERSION_NEWS_RUNS=1, naming its count of runs", () => {
    const run = newsRun(
      { APPROVED_VERSION_NEWS_RUNS: "1" },
      {
        plans: { full: fullPlan, pick: onePlan },
        sessions: [
          ...runsOf(a4, "head", passed),
          ...runsOf(off, "head", passed),
          ...runsOf(off, "base", failed),
          ...runsOf(answers, "head", passed),
          "model calls: 4 in all, over 4 runs",
        ],
      }
    );
    expect(run.code).toBe(0);
    expect(run.last).toMatch(/^approved version news: MEASURED in \d+s \(/);
    expect(run.last).toContain(
      `(a partial run picked by APPROVED_VERSION_NEWS_RUNS=1, with 1 run of each arm in place of 3: a4 head 1/1 ${a4Head}; off head 1/1, base 0/1 (control bites); answers head 1/1 ${answersHead}; model calls: 4, evidence: `
    );
    expect(run.calls.at(-1)).toContain(` -timeout ${4 * 9 + 20}m `);
  }, 60_000);

  test("reads FAIL for a pick whose head run did not pass", () => {
    const run = newsRun(
      { APPROVED_VERSION_NEWS_STEP: "off" },
      {
        plans: { full: fullPlan, pick: plan([["off", off, "head base"]], 3) },
        sessions: [...runsOf(off, "head", passed, failed), "model calls: 2 in all, over 2 runs"],
        ended: "FAIL",
      }
    );
    expect(run.code).toBe(1);
    expect(run.out).not.toContain("approved version news: MEASURED");
    expect(run.out).toContain(
      `FAIL counts: the head arm did not reach its assertion and pass in every run: off: 2 of 3 head runs ran; ${runLine(off, "head", 2, failed)}\n`
    );
    expect(run.last).toMatch(/^approved version news: FAIL at counts after \d+s \(/);
    expect(run.last).toContain(
      "(a partial run picked by APPROVED_VERSION_NEWS_STEP=off, leaving out a4 head, answers head: off head 1/2, base 0/0 (base did not run); model calls: 2, evidence: "
    );
  }, 60_000);

  // A benchmark whose body skipped, as it does for a prerequisite the driver reads, passes as a
  // benchmark: the run reads FAIL, naming each head run that did not run.
  test("reads FAIL for a benchmark whose body skipped", () => {
    const run = newsRun({}, { plans: { full: fullPlan }, sessions: [], ended: "SKIP" });
    expect(run.code).toBe(1);
    expect(run.out).toContain(
      "FAIL counts: the head arm did not reach its assertion and pass in every run: a4: 0 of 3 head runs ran; off: 0 of 3 head runs ran; answers: 0 of 3 head runs ran\n"
    );
    expect(run.last).toMatch(/^approved version news: FAIL at counts after \d+s \(/);
  }, 60_000);

  // The sessions ran before the key-leak check, so its last line says they ran and were not
  // counted, never that they did not run.
  test("fails at the key-leak check where the evidence holds the key's first 8 characters", () => {
    const run = newsRun(
      {},
      { plans: { full: fullPlan }, sessions: [...fullRuns, `   evidence: ${modelKey}`] }
    );
    expect(run.code).toBe(1);
    expect(run.out).toContain("FAIL key-leak: the model key is in the evidence directory ");
    expect(run.last).not.toContain(modelKey.slice(0, 8));
    expect(run.last).toMatch(
      /^approved version news: FAIL at key-leak after \d+s \(the sessions ran, and the run stopped before it counted them, evidence: /
    );
  }, 60_000);

  // The script keeps no table of the steps: a step the driver's plan adds is counted in each arm
  // the plan makes it in, and a plan that gives a4 its base arm back, while head_only still holds
  // the measurement that retired it, fails the run at the plan check, naming a4.
  test("counts each arm of a step the driver's plan adds", () => {
    const extra = "extra-a-step-the-driver-added";
    const withExtra = plan(
      [
        ["a4", a4, "head"],
        ["off", off, "head base"],
        ["answers", answers, "head"],
        ["extra", extra, "head base"],
      ],
      3
    );
    const run = newsRun(
      {},
      {
        plans: { full: withExtra },
        sessions: [
          ...fullRuns.slice(0, -1),
          ...runsOf(extra, "head", passed, passed, passed),
          ...runsOf(extra, "base", passed, failed, passed),
          "model calls: 18 in all, over 18 runs",
        ],
      }
    );
    expect(run.code).toBe(0);
    expect(run.last).toMatch(/^approved version news: PASS in \d+s \(/);
    expect(run.last).toContain(
      `; answers head 3/3 ${answersHead}; extra head 3/3, base 2/3 (control bites); model calls: 18, evidence: `
    );
  }, 60_000);

  test("fails at the plan check, naming a4, where the driver's plan gives a4 its base arm back", () => {
    const back = plan(
      [
        ["a4", a4, "head base"],
        ["off", off, "head base"],
        ["answers", answers, "head"],
      ],
      3
    );
    const run = newsRun({}, { plans: { full: back }, sessions: [] });
    expect(run.code).toBe(1);
    expect(run.out).toContain(
      "FAIL plan: the driver's plan of a full run makes a4 in both arms (head base), and head_only holds a measurement that retired its base arm\n"
    );
    expect(run.last).toMatch(/^approved version news: FAIL at plan after \d+s \(/);
    expect(run.calls).toHaveLength(1);
  }, 60_000);

  test("refuses with exit 2, in the driver's words, a pick the driver refuses", () => {
    const refusal =
      'plan refused: APPROVED_VERSION_NEWS_STEP="a5" names no step of part two: it is one of a4, off, answers';
    const run = newsRun(
      { APPROVED_VERSION_NEWS_STEP: "a5" },
      { plans: { full: fullPlan, pick: refusal }, sessions: [] }
    );
    expect(run.code).toBe(2);
    expect(run.out).toContain(
      `FAIL plan: the driver refuses the pick: ${refusal.slice("plan refused: ".length)}\n`
    );
    expect(run.last).toMatch(/^approved version news: FAIL at plan after \d+s \(/);
  }, 60_000);

  test("refuses an argument with exit 2, before it runs the benchmark", () => {
    const run = newsRun({}, { plans: { full: fullPlan }, sessions: fullRuns }, ["--part", "one"]);
    expect(run.code).toBe(2);
    expect(run.out).toContain(
      "FAIL arguments: this script takes no argument, and was given '--part one': "
    );
    expect(run.calls).toEqual([]);
  }, 60_000);

  for (const signal of ["TERM", "HUP", "INT"] as const) {
    test(`reads FAIL at sessions for a run a group SIG${signal} ended in the sessions' run`, () => {
      const run = newsRun(
        {},
        { plans: { full: fullPlan }, sessions: fullRuns, kill: { at: "sessions", signal } }
      );
      expect(run.out).not.toContain("approved version news: PASS");
      expect(run.out).toMatch(
        /\napproved version news: FAIL at sessions after \d+s \(the sessions did not run, evidence: .*\)\n/
      );
      expect(run.code === 0 && run.signal === null).toBe(false);
    }, 60_000);
  }

  test("reads FAIL at plan for a run a group SIGTERM ended in the plan check", () => {
    const run = newsRun(
      {},
      { plans: { full: fullPlan }, sessions: fullRuns, kill: { at: "plan", signal: "TERM" } }
    );
    expect(run.out).not.toContain("approved version news: PASS");
    expect(run.out).toMatch(/\napproved version news: FAIL at plan after \d+s \(/);
    expect(run.code === 143 || run.signal === "SIGTERM").toBe(true);
  }, 60_000);
});

// A full run, which is part two alone: every head run passes, and off's base runs fail at their
// assertion.
const fullRun = [
  ...runsOf(a4, "head", passed, passed, passed),
  ...runsOf(off, "head", passed, passed, passed),
  ...runsOf(off, "base", failed, failed, failed),
  ...runsOf(answers, "head", passed, passed, passed),
];
/** What part two's stand-in driver kept as NAME in `seen/` of the run's directory DIR. */
const seen = (dir: string, name: string) => readFileSync(join(dir, "seen", name), "utf8");

// A full run again, for where part two takes its model key from. Where the key file
// holds a key, the run takes it, an audience named beside it or not, and mints nothing. Where it
// holds none and APPROVED_VERSION_NEWS_GATEWAY_AUDIENCE names an audience, the run mints the
// pod's identity token from the stand-in `curl` as from the metadata server, into a key file of
// its own scratch, mode 600, which the driver is pointed at, which the refresher writes a later
// token into while part two runs, and which the run removes; no token is printed, and the
// key-leak check reads each token's header. A key file the key-leak check can no longer read fails
// the run there. A run under `bash -x` traces no part of the key file's key or of a token the run
// minted, since each function that holds one turns xtrace off for itself, and no part of
// LEGION_TEST_PG_DSN, which the run reads by its name. With neither, the run is refused before
// anything is built.
host.describe("the model key", () => {
  const identityRoute =
    "http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/identity?audience=model-gateway.example.com&format=full";

  test("is the key file's key where the file holds one, with an audience beside it, and nothing is minted", () => {
    const run = newsRun({}, { plans: { full: fullPlan }, sessions: fullRun }, [], {
      audience: "model-gateway.example.com",
    });
    expect(run.code).toBe(0);
    expect(run.last).toMatch(/^approved version news: PASS in \d+s \(/);
    expect(seen(run.dir, "path")).toBe(`${join(run.dir, "model-key")}\n`);
    expect(seen(run.dir, "first")).toBe(`${modelKey}\n`);
    expect(existsSync(join(run.dir, "curl-calls"))).toBe(false);
    expect(run.out).toContain(
      `, model key file ${join(run.dir, "model-key")} (read by the benchmark, never printed)\n`
    );
    expect(run.out).not.toContain("== gateway-token");
    expect(run.out).toContain(
      "   the model key's first 8 characters, or its header where it is a JWT, occur 0 times in "
    );
  }, 60_000);

  test("is the pod's identity token where the key file holds none, minted again while part two runs", () => {
    const run = newsRun({}, { plans: { full: fullPlan }, sessions: fullRun }, [], {
      keyFile: false,
      audience: "model-gateway.example.com",
    });
    expect(run.code).toBe(0);
    expect(run.last).toMatch(/^approved version news: PASS in \d+s \(/);
    const calls = readFileSync(join(run.dir, "curl-calls"), "utf8").trimEnd().split("\n");
    expect(calls.length).toBeGreaterThanOrEqual(2);
    for (const call of calls) {
      expect(call).toBe(`-sSf --retry 3 -H Metadata-Flavor: Google ${identityRoute}`);
    }
    // The driver is pointed at a key file of the run's own scratch, mode 600, which the run removes.
    const path = seen(run.dir, "path").trimEnd();
    expect(path).toStartWith(join(run.dir, "tmp", "legion-e2e-approved-version-news-gateway."));
    expect(seen(run.dir, "mode")).toBe("600\n");
    expect(existsSync(dirname(path))).toBe(false);
    // The file holds a minted token as the benchmark starts, and a later one while it runs.
    const first = seen(run.dir, "first").match(mintedToken);
    const later = seen(run.dir, "later").match(mintedToken);
    expect(first).not.toBeNull();
    expect(later).not.toBeNull();
    expect(Number(later?.[1])).toBeGreaterThan(Number(first?.[1]));
    expect(run.out).toContain("\n== gateway-token\n");
    expect(run.out).toMatch(
      /^ {3}the identity token for the audience model-gateway\.example\.com was minted again at \S+ into \S+ \(not printed\), with \d+ seconds left$/m
    );
    expect(run.out).toContain(
      "   the headers of the identity tokens the run minted occur 0 times in "
    );
    expect(run.out).not.toContain(tokenHeader);
    expect(run.out).not.toContain("fixtureSignatureOfMint");
  }, 60_000);

  test("fails at key-leak where a token the run minted is in the evidence directory", () => {
    const run = newsRun({}, { plans: { full: fullPlan }, sessions: fullRun }, [], {
      keyFile: false,
      audience: "model-gateway.example.com",
      leak: true,
    });
    expect(run.code).toBe(1);
    expect(run.out).toContain(
      "FAIL key-leak: the header of an identity token the run minted is in the evidence directory 1 times\n"
    );
    expect(run.last).toMatch(/^approved version news: FAIL at key-leak after \d+s \(/);
    expect(run.out).not.toContain("fixtureSignatureOfMint");
  }, 60_000);

  // Under `bash -x` the script's shell traces each command it runs, the assignment of a variable
  // and a builtin's arguments among them. mint_gateway_token and jwt_exp hold the token in their
  // variables and arguments, and turn the trace off for themselves, so no part of any token the run
  // minted, at the gateway-token check or in the refresher's subshell, is in the run's output or
  // its stderr: not its header, not its payload and not its signature. The trace is off for those
  // functions alone: the script's own next command after the first mint is traced again.
  test("traces no part of a token the run minted under bash -x", () => {
    const run = newsRun({}, { plans: { full: fullPlan }, sessions: fullRun }, [], {
      keyFile: false,
      audience: "model-gateway.example.com",
      xtrace: true,
    });
    // The run is traced, the trace comes back on after the mint, and the driver read a minted
    // token and a later one. The assignment of the refresher's pid after the mint
    // (`gateway_refresher=$!`) traces with digits, while the empty one at the script's top traces
    // as `+ gateway_refresher=` long before the mint.
    expect(run.out).toMatch(/^\+ mint_gateway_token$/m);
    expect(run.out).toMatch(/^\+ gateway_refresher=\d+$/m);
    expect(seen(run.dir, "first")).toMatch(mintedToken);
    expect(seen(run.dir, "later")).toMatch(mintedToken);
    const tokens = readFileSync(join(run.dir, "tokens"), "utf8").trimEnd().split("\n");
    expect(tokens.length).toBeGreaterThanOrEqual(2);
    for (const token of tokens) {
      const parts = token.split(".");
      expect(parts.length).toBe(3);
      for (const part of parts) {
        expect(run.out).not.toContain(part);
      }
    }
    // Trace lines follow the run's last line, so the PASS line is matched where it stands.
    expect(run.code).toBe(0);
    expect(run.out).toMatch(/^approved version news: PASS in \d+s \(/m);
  }, 60_000);

  // On a key file's key, a run under `bash -x` traces neither the key nor LEGION_TEST_PG_DSN. The
  // key-leak check reads the key into a variable of key_leaks alone, which turns the trace off for
  // itself. The arguments check and the lib's prerequisites read the DSN by its name
  // (lib/loopback-dsn.sh's require_loopback_env) and test it for a value without expanding it.
  test("traces no part of the key file's key and no LEGION_TEST_PG_DSN under bash -x", () => {
    const run = newsRun({}, { plans: { full: fullPlan }, sessions: fullRun }, [], { xtrace: true });
    // The run is traced from its arguments check through its key-leak check.
    expect(run.out).toMatch(/^\+ begin arguments$/m);
    expect(run.out).toMatch(/^\+ require_loopback_env db_host LEGION_TEST_PG_DSN /m);
    expect(run.out).toMatch(/^\+ begin key-leak$/m);
    expect(run.out).not.toContain(modelKey.slice(0, 8));
    expect(run.dsn).not.toBe("");
    expect(run.out).not.toContain(run.dsn);
    expect(run.out).toContain(
      "   the model key's first 8 characters, or its header where it is a JWT, occur 0 times in "
    );
    expect(run.code).toBe(0);
    expect(run.out).toMatch(/^approved version news: PASS in \d+s \(/m);
  }, 60_000);

  // The key-leak check counts the key file's key in the evidence directory, so a key file it
  // cannot read leaves it nothing to count: the run fails there, naming the file, rather than
  // counting an empty key's characters and passing.
  test("fails at key-leak where the model key file can no longer be read", () => {
    const run = newsRun({}, { plans: { full: fullPlan }, sessions: fullRun }, [], {
      dropKey: true,
    });
    expect(run.code).toBe(1);
    expect(run.out).toContain(
      `FAIL key-leak: the key-leak check could not read the model key file ${join(run.dir, "model-key")}\n`
    );
    expect(run.out).not.toContain(
      "the model key's first 8 characters, or its header where it is a JWT, occur"
    );
    expect(run.last).toMatch(/^approved version news: FAIL at key-leak after \d+s \(/);
  }, 60_000);

  test("refuses with exit 2, before anything is built, a run with no key in the key file and no audience", () => {
    const run = newsRun({}, { plans: { full: fullPlan }, sessions: fullRun }, [], {
      keyFile: false,
    });
    expect(run.code).toBe(2);
    expect(run.out).toContain(
      `FAIL arguments: the model key file ${join(run.dir, "no-key")} is not a readable file with a key in it, and APPROVED_VERSION_NEWS_GATEWAY_AUDIENCE names no audience of the pod's identity token to run on in its place: `
    );
    expect(run.out).not.toContain("== plan");
    expect(existsSync(join(run.dir, "curl-calls"))).toBe(false);
    expect(run.last).toMatch(/^approved version news: FAIL at arguments after \d+s \(/);
  }, 60_000);
});

// The base the base arm runs against: the first parent of the first commit in HEAD's history that
// adds a news mark. In a branch merged forward past main's commit that adds the marks, the base is that
// commit's parent, which carries none, while the merge base of HEAD and origin/main, the base
// before this rule, carries them: the first test shows both, so it fails on the old rule. Where
// the first commit that adds a mark adds the second mark sessions_file names, and a later one the
// first, the base is the first one's parent, and not the parent of the first mark's adder. A
// history in which no commit adds a mark, and one cut where a shallow clone cuts it, are refused
// with exit 2, naming the remedies. A driver line that assigns a news mark in a form the script
// does not read fails the run with exit 1, naming the line, where a read that skipped it passed.
host.describe("the base", () => {
  /** Each prompt file part two's stand-in driver was given as the base's, by its path in the copy
   * it kept, with its text. */
  const basePrompts = (dir: string) => {
    const copy = join(dir, "seen", "base-prompts");
    return Object.fromEntries(
      readdirSync(copy, { recursive: true, encoding: "utf8" })
        .filter((path) => statSync(join(copy, path)).isFile())
        .map((path) => [path, readFileSync(join(copy, path), "utf8")])
    );
  };

  test("is the parent of the first commit that adds a news mark, in a branch merged forward past it", () => {
    const run = newsRun(
      {},
      { plans: { full: fullPlan }, sessions: fullRun },
      [],
      {},
      mergedForward
    );
    const { c0, c1, c2 } = run.commits;
    // The test's own control: the old rule's base, the merge base of HEAD and origin/main, is c2,
    // whose prompts carry the news marks, so a run on that rule fails every check below.
    expect(git(run.checkout, "merge-base", "HEAD", "origin/main")).toBe(c2);
    const mainPrompt = git(run.checkout, "show", `${c2}:${workerPrompt}`);
    expect(newsMarks.length).toBeGreaterThan(0);
    for (const mark of newsMarks) expect(mainPrompt).toContain(mark);
    expect(run.code).toBe(0);
    expect(run.out).toContain(
      `\n   the base: ${c0}, the parent of ${c1}, the first commit that adds a news mark\n`
    );
    expect(seen(run.dir, "base-commit")).toBe(`${c0}\n`);
    const prompts = basePrompts(run.dir);
    expect(Object.keys(prompts).sort()).toEqual([reviewerPrompt, workerPrompt].sort());
    for (const text of Object.values(prompts)) {
      for (const mark of newsMarks) expect(text).not.toContain(mark);
    }
    expect(run.last).toMatch(/^approved version news: PASS in \d+s \(/);
  }, 60_000);

  test("is the parent of the first commit that adds any news mark, where that commit adds the second mark", () => {
    expect(newsMarks.length).toBeGreaterThanOrEqual(2);
    const run = newsRun(
      {},
      { plans: { full: fullPlan }, sessions: fullRun },
      [],
      {},
      secondMarkFirst
    );
    const { c0, c1, c2 } = run.commits;
    // The test's own control: the first mark's own adder is c2, whose parent, c1, carries the
    // second mark, so a base read from the first mark alone fails every check below.
    expect(
      git(run.checkout, "log", "--format=%H", `-S${newsMarks[0]}`, "HEAD", "--", promptsDir)
    ).toBe(c2);
    expect(git(run.checkout, "show", `${c1}:${workerPrompt}`)).toContain(newsMarks[1]);
    expect(run.code).toBe(0);
    expect(run.out).toContain(
      `\n   the base: ${c0}, the parent of ${c1}, the first commit that adds a news mark\n`
    );
    expect(seen(run.dir, "base-commit")).toBe(`${c0}\n`);
    for (const text of Object.values(basePrompts(run.dir))) {
      for (const mark of newsMarks) expect(text).not.toContain(mark);
    }
    expect(run.last).toMatch(/^approved version news: PASS in \d+s \(/);
  }, 60_000);

  test("fails the run with exit 1, naming the line, where the driver assigns a news mark in a form the script does not read", () => {
    expect(unreadLine.name).not.toBe("");
    const run = newsRun({}, { plans: { full: fullPlan }, sessions: fullRun }, [], {}, unreadMark);
    const line = `${sessionsLines[firstMarkIndex]?.trimStart()} // a comment`;
    expect(run.code).toBe(1);
    expect(run.out).toContain(
      `FAIL arguments: ${sessionsFile} line ${unreadLine.number} assigns the news mark ${unreadLine.name} in a form this script does not read, so the run would find the base without that mark: write it as ${unreadLine.name} = "<text>", alone on its line; the line reads: ${line}\n`
    );
    expect(run.out).not.toContain("the base: ");
    expect(run.out).not.toContain("== plan");
    expect(run.last).toMatch(/^approved version news: FAIL at arguments after \d+s \(/);
  }, 60_000);

  test("is refused with exit 2 where no commit in HEAD's history adds a news mark, naming the remedies", () => {
    const run = newsRun({}, { plans: { full: fullPlan }, sessions: fullRun }, [], {}, noMark);
    expect(run.code).toBe(2);
    expect(run.out).toContain(
      `FAIL arguments: no commit in HEAD's history adds a news mark to ${promptsDir}, so this run finds no base for its base arm: ${remedy}\n`
    );
    expect(run.out).not.toContain("== plan");
    expect(run.last).toMatch(/^approved version news: FAIL at arguments after \d+s \(/);
  }, 60_000);

  test("is refused with exit 2 where the clone lacks the parent of the first commit that adds a news mark", () => {
    const run = newsRun(
      {},
      { plans: { full: fullPlan }, sessions: fullRun },
      [],
      {},
      shallowAtMark
    );
    expect(git(run.checkout, "rev-parse", "--is-shallow-repository")).toBe("true");
    expect(run.code).toBe(2);
    expect(run.out).toContain(
      `FAIL arguments: ${run.commits.mark}, the first commit in HEAD's history that adds a news mark to ${promptsDir}, has no parent in this clone, so this run finds no base for its base arm: ${remedy}\n`
    );
    expect(run.out).not.toContain("== plan");
    expect(run.last).toMatch(/^approved version news: FAIL at arguments after \d+s \(/);
  }, 60_000);
});
