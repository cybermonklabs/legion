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
import { hostGate, hostTool } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { versionControlEnvironment } from "@legion/test-fixtures/version-control-environment";
import {
  a4,
  answers,
  controlFailure,
  driverTest,
  failed,
  fullPlan,
  off,
  passed,
  plan,
  retired,
  runsOf,
  script,
} from "./approved-version-news-fixture";
import {
  inOwnGroup,
  type KillPoint,
  liveDaemonStandIns,
  type StopSignal,
  stopped,
} from "./live-daemon-proof-fixture";
import { scriptAssignments, sourcedLibraries } from "./script-functions";

// approved-version-news.sh's runs of part one and of both parts, driven whole over
// lib/live-daemon-proof-fixture.ts's stand-ins, so the script's own end mark is the one under
// test: its run_end, its finish and the real lib/run-verdict.sh print the last line. The same runs
// show the base the script finds for part two's base arm and for part one's negative control, in
// scratch histories of their own whose prompt files this harness owns.
// approved-version-news-verdicts.test.ts runs the script's controls, its plan check and its last
// line by name.

const assignment = scriptAssignments(script);
const scratch = temporaryDirectories("approved-version-news-run-test");
// Read once, at module scope: a host without setsid, or without git and tar, skips the rows that
// need them naming what it lacks, and under GITHUB_ACTIONS fails each by its own name (hostGate).
const setsidHost = hostGate({ programs: ["setsid"] });
const gitHost = hostGate({ programs: ["git", "tar"] });
const gitProgram = hostTool("git");

// Part one's steps and the checks each makes, read from the script's own part_one_checks, so the
// stand-in driver below prints what the script counts.
const partOneChecks = assignment("part_one_checks")
  .slice("part_one_checks=(".length, -")".length)
  .trim()
  .split(/\s+/)
  .map((entry) => {
    const [step, checks] = entry.split(":");
    return { step, checks: Number(checks) };
  });
const expectedChecks = partOneChecks.reduce((sum, { checks }) => sum + checks, 0);
// What part one's driver prints when every step held: each step's checks and its ok line.
const partOneDriver = [
  `=== RUN   ${driverTest}`,
  ...partOneChecks.flatMap(({ step, checks }) => [
    `== ${step}`,
    ...Array.from({ length: checks }, (_, n) => `   assert ${step}: check ${n + 1} held`),
    `ok ${step} (1s)`,
  ]),
  `--- PASS: ${driverTest} (8.00s)`,
  "PASS",
];

/** Runs the script with --part one over lib/live-daemon-proof-fixture.ts's stand-ins, stopped at
 * KILL when given, in a process group of its own. Every line, its stderr's included, is in `out`:
 * the script's transcript sends both there. */
function partOneRun(kill?: { at: KillPoint; signal: StopSignal }) {
  const dir = scratch();
  const env = liveDaemonStandIns(dir, { driverOutput: partOneDriver, kill });
  env.APPROVED_VERSION_NEWS_EVIDENCE_DIR = join(dir, "evidence");
  return inOwnGroup(["bash", script, "--part", "one"], env);
}

// The script's run and its two ends, driven whole: part one's run is lib/live-daemon-proof.sh's
// over stand-ins, and the script's own run_end, its own finish and the real lib print the last
// line. A run a signal ends in part one reads FAIL at part-one; moving the script's run_end above
// part one makes it print PASS. A signal to the group ends part one's subshell too, and the two
// shells print their FAIL lines in either order.
setsidHost.describe("the script's run of part one", () => {
  test("reads each step of part_one_checks and the checks it makes", () => {
    expect(partOneChecks.length).toBeGreaterThan(0);
    for (const { step, checks } of partOneChecks) {
      expect(step).toMatch(/^[a-z0-9-]+$/);
      expect(checks).toBeGreaterThan(0);
    }
  });

  for (const signal of ["TERM", "HUP", "INT"] as const) {
    test(`reads FAIL at part-one for a run a group SIG${signal} ended in part one's driver`, () => {
      const run = partOneRun({ at: "proof", signal });
      expect(run.out).toContain("approved version news part one e2e: FAIL at proof after ");
      expect(run.out).not.toContain("e2e: PASS");
      expect(run.out).not.toContain("control bites");
      expect(run.out).toMatch(
        new RegExp(
          `\\napproved version news e2e: FAIL at (part-one|assertions) after \\d+s \\(assertions: \\d+/${expectedChecks}; part one alone, part two did not run, evidence: .*\\)\\n`
        )
      );
      expect(run.code === 0 && run.signal === null).toBe(false);
    });
  }

  test("reads FAIL at part-one for a run a group SIGTERM ended in part one's setup", () => {
    const run = partOneRun({ at: "build", signal: "TERM" });
    expect(run.out).toContain("approved version news part one e2e: FAIL at driver after ");
    expect(run.out).not.toContain("e2e: PASS");
    expect(run.out).toContain(`${stopped}\n`);
    expect(run.out).toMatch(
      new RegExp(
        `\\napproved version news e2e: FAIL at part-one after \\d+s \\(assertions: 0/${expectedChecks}; part one alone, part two did not run, evidence: .*\\)\\n`
      )
    );
    expect(run.code === 143 || run.signal === "SIGTERM").toBe(true);
  });

  test("reads PASS for a run of part one that reached its end", () => {
    const run = partOneRun();
    expect(run.code).toBe(0);
    expect(run.out).toContain("approved version news part one e2e: PASS in ");
    expect(run.out).not.toContain("FAIL");
    expect(run.out).toMatch(
      new RegExp(
        `\\napproved version news e2e: PASS in \\d+s \\(assertions: ${expectedChecks}/${expectedChecks}; part one alone, part two did not run\\)\\n$`
      )
    );
  });
});

const sessionsTest = "TestRealSessionsTellAndAnswerANewVersionLive";
// The model key the run's key file holds: its first 8 characters are in nothing the run prints.
const modelKey = "Kq81mvXz-a-model-key-of-the-fixture";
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
// The prompts part two's base arm takes from the base, at the path the script reads them at.
const promptsDir = scriptValue("prompts_dir");
// Part one's driver files, which the control copies from the checkout into the base tree.
const partOneDriverFiles = ["driver_file", "steps_file", "seed_file"].map(scriptValue);
// The Go of each seam the control copies into the base tree where the base defines none, or of
// each function it points the copied files' calls at where the base lacks a seam of another
// package (control_compat), at the path the script copies it from.
const controlSeamFiles = [
  "transact",
  "task",
  "contract",
  "seed",
  "plan",
  "approved",
  "approvals",
  "register",
  "verifying",
  "promoted",
  "fact",
  "architect",
  "serve",
].map((seam) => join("scripts", "e2e", "lib", `approved-version-news-control-${seam}.go.txt`));
// The script under the checkout, and the change it names (news_change), #3995's commit, which no
// scratch history holds.
const scriptPath = relative(repoRoot, script);
const realChange = scriptValue("news_change");
// The two prompt files part two's base arm takes in the scratch checkout, inputs owned by this
// harness and not text read from production prompts: each holds basePrompt at the base, and a
// change writes changedPrompt into the second.
const reviewerPrompt = join(promptsDir, "roles", "reviewer.md");
const commonPrompt = join(promptsDir, "roles", "common.md");
const basePrompt = "the base's prompt\n";
const changedPrompt = `${basePrompt}the change's own sentence\n`;
// What the script's refusal of a clone that lacks the base's history says to do.
const fetchRemedy =
  "a shallow clone lacks that history: fetch it (git fetch --unshallow), or, for part one's control alone, name its base with --base-commit <rev>";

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

function git(checkout: string, ...args: string[]): string {
  if (gitProgram === null) throw new Error("This host has no git.");
  const env = {
    PATH: `${dirname(gitProgram)}:${process.env.PATH ?? ""}`,
    ...versionControlEnvironment(join(dirname(checkout), "home")),
  };
  const run = Bun.spawnSync(
    [
      gitProgram,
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

/** Commits the scratch copy of the script with its news_change naming CHANGE in place of
 * realChange, which no scratch history holds, and answers the commit. */
function nameChange({ checkout, commit }: Scratch, change: string): string {
  const text = readFileSync(join(checkout, scriptPath), "utf8");
  const named = text.replace(`\n${assignment("news_change")}\n`, `\nnews_change=${change}\n`);
  if (named === text) throw new Error(`the scratch copy of ${scriptPath} assigns no news_change`);
  return commit(`the script names ${change} as the change`, { [scriptPath]: named });
}

/** The base, the change, which writes changedPrompt, and HEAD, whose script names the change. */
const changed: History = (scratch, base) => {
  const change = scratch.commit("the change", { [commonPrompt]: changedPrompt });
  return { base, change, head: nameChange(scratch, change) };
};

/** The base and the change, with the script as this checkout holds it: it names realChange,
 * which this clone does not hold, as a shallow clone of the repository does not. */
const realChangeAbsent: History = ({ commit }, base) => ({
  base,
  change: commit("the change", { [commonPrompt]: changedPrompt }),
});

/** changed's history, cut where a shallow clone cuts it at the change: git takes each commit
 * .git/shallow names as one whose parents the clone lacks, so the change has no parent here. */
const shallowAtChange: History = (scratch, base) => {
  const commits = changed(scratch, base);
  writeFileSync(join(scratch.checkout, ".git", "shallow"), `${commits.change}\n`);
  return commits;
};

/** A change the clone holds on a side branch: HEAD forks at the base, off the change, and its
 * script names the change. */
const changeOffHead: History = (scratch, base) => {
  scratch.git("checkout", "-q", "-b", "side");
  const change = scratch.commit("the change, on a side branch", { [commonPrompt]: changedPrompt });
  scratch.git("checkout", "-q", "-");
  return { base, change, head: nameChange(scratch, change) };
};

/** A branch merged forward: main brings the change after c0 (c1) and moves on (c2), which
 * origin/main names; the branch forks at c0, names c1 in its script, and merges c2 forward, and
 * HEAD is that merge. */
const mergedForward: History = (scratch, c0) => {
  const { git, commit } = scratch;
  const c1 = commit("main brings the change", { [commonPrompt]: changedPrompt });
  const c2 = commit("main moves on", {
    [reviewerPrompt]: `${basePrompt}a later sentence of main's\n`,
  });
  git("update-ref", "refs/remotes/origin/main", c2);
  git("checkout", "-q", "-b", "branch", c0);
  nameChange(scratch, c1);
  git("merge", "-q", "--no-ff", "--no-edit", "--no-gpg-sign", c2);
  return { c0, c1, c2 };
};

/**
 * Lays out a scratch checkout in DIR/checkout and builds its history. Its first commit holds the
 * script and the libraries it sources, part one's three driver files and the Go of each of the
 * control's seams (controlSeamFiles), each at the path it has here, a placeholder of
 * packages/envoy, which the control's base must hold, and the two prompt files part two's base arm
 * takes, each holding basePrompt. HISTORY builds the rest on that commit, each commit of it a
 * change of the tree.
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
  for (const path of [...partOneDriverFiles, ...controlSeamFiles]) {
    copyFileSync(join(repoRoot, path), place(path));
  }
  write({
    [join("packages", "envoy", "go.mod")]: "module fixture/envoy\n",
    [reviewerPrompt]: basePrompt,
    [commonPrompt]: basePrompt,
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
 * Where a run of both parts takes part two's model key from (bothPartsRun's KEY): the key file
 * that holds `modelKey` unless `keyFile` is false, which names a file that does not exist; the
 * audience in APPROVED_VERSION_NEWS_GATEWAY_AUDIENCE when `audience` names one; with `leak`,
 * a stand-in driver that writes the key it was given into the daemon's log in the evidence
 * directory; with `dropKey`, a stand-in driver that removes the key file once it has read it, so
 * the key-leak check after part two finds none; and, with `xtrace`, the script run under
 * `bash -x`, which traces each command of the script's own shell, its subshells' among them,
 * into the run's output.
 */
type KeyRun = {
  keyFile?: boolean;
  audience?: string;
  leak?: boolean;
  dropKey?: boolean;
  xtrace?: boolean;
};

/**
 * Runs the script, both parts, with the variables PICK sets, over lib/live-daemon-proof-fixture.ts's
 * stand-ins, from a scratch checkout of its own whose history HISTORY builds (scratchCheckout): by
 * default changed's, whose first commit is the base. The stand-in driver prints part one's
 * output for part one's test; under -part-two-plan it prints PLANS.full when the run picks nothing
 * and PLANS.pick when it picks; and for part two's test it prints PART_TWO's run lines, the count
 * of model calls and the test's ENDED, a FAIL for a driver that stopped at a head run, with that
 * run's status. Part two's test also keeps in `seen/` of the run's directory what it was given as
 * its key file: the file's path, its mode and its text as the test starts, and, for a run that
 * mints the pod's identity token, its text once the script's refresher has written another token
 * into it; and what it was given as the base: the commit (`base-commit`) and a copy of the base's
 * prompt files (`base-prompts`). The stand-in `curl` answers the metadata server's identity route
 * with a token whose `exp` claim is `keepSeconds` and 4 seconds on, lists each call's arguments in
 * `curl-calls` and each token it answered in `tokens`, one a line. KEY says where the run takes
 * its model key from (KeyRun). Every line, its stderr's included, is in `out`, the script's own
 * last line is `last`, `dir` is the run's directory, `dsn` is the LEGION_TEST_PG_DSN the run was
 * given, `checkout` is the scratch checkout, and `commits` are the ones HISTORY named.
 */
function bothPartsRun(
  pick: Record<string, string>,
  plans: { full: string; pick?: string },
  partTwo: string[],
  ended: "PASS" | "FAIL" = "PASS",
  key: KeyRun = {},
  history: History = changed
) {
  const dir = scratch();
  const env = liveDaemonStandIns(dir, { driverOutput: partOneDriver });
  for (const name of callerVariables) delete env[name];
  for (const name of Object.keys(env)) {
    if (/^(GIT_|JJ_)/.test(name)) delete env[name];
  }
  Object.assign(env, versionControlEnvironment(join(dir, "home")));
  if (gitProgram !== null)
    env.PATH = `${join(dir, "bin")}:${dirname(gitProgram)}:${process.env.PATH ?? ""}`;
  const { checkout, commits } = scratchCheckout(dir, history);
  writeFileSync(join(dir, "full-plan"), `${plans.full}\n`);
  writeFileSync(join(dir, "pick-plan"), `${plans.pick ?? plans.full}\n`);
  const output = [
    `=== RUN   ${sessionsTest}`,
    ...partTwo,
    `model calls: ${partTwo.length} in all, over ${partTwo.length} runs`,
    `--- ${ended}: ${sessionsTest} (100.00s)`,
    ended,
  ];
  writeFileSync(join(dir, "part-two-output"), output.map((line) => `${line}\n`).join(""));
  writeFileSync(
    join(dir, "driver"),
    `#!/usr/bin/env bash
case " $* " in
  *" -part-two-plan "*)
    if [ -n "\${APPROVED_VERSION_NEWS_STEP:-}\${APPROVED_VERSION_NEWS_ARM:-}\${APPROVED_VERSION_NEWS_RUNS:-}" ]; then
      cat "$LIVE_DAEMON_STAND_IN_DIR/pick-plan"
    else
      cat "$LIVE_DAEMON_STAND_IN_DIR/full-plan"
    fi
    echo PASS
    ;;
  *" ^${sessionsTest}$ "*)
    key=$APPROVED_VERSION_NEWS_MODEL_KEY_FILE
    seen=$LIVE_DAEMON_STAND_IN_DIR/seen
    mkdir -p "$seen"
    printf '%s\\n' "$key" >"$seen/path"
    stat -c %a "$key" >"$seen/mode"
    cp "$key" "$seen/first"
    printf '%s\\n' "$APPROVED_VERSION_NEWS_BASE_COMMIT" >"$seen/base-commit"
    cp -R "$APPROVED_VERSION_NEWS_BASE_PROMPTS" "$seen/base-prompts"
    if [ -n "\${STAND_IN_AWAIT_REFRESH:-}" ]; then
      for _ in $(seq 1 300); do
        [ "$(<"$key")" = "$(<"$seen/first")" ] || break
        sleep 0.1
      done
      cp "$key" "$seen/later"
    fi
    [ -z "\${STAND_IN_LEAK:-}" ] || cat "$key" >>"$LEGION_E2E_DAEMON_LOG"
    [ -z "\${STAND_IN_DROP_KEY:-}" ] || rm -f -- "$key"
    cat "$LIVE_DAEMON_STAND_IN_DIR/part-two-output"
    [ ${ended} = PASS ]
    ;;
  *) cat "$LIVE_DAEMON_STAND_IN_DIR/driver-output" ;;
esac
`
  );
  chmodSync(join(dir, "driver"), 0o755);
  writeFileSync(join(dir, "omp"), "#!/bin/sh\nexit 0\n");
  chmodSync(join(dir, "omp"), 0o755);
  writeFileSync(join(dir, "model-key"), `${modelKey}\n`);
  writeFileSync(
    join(dir, "bin", "curl"),
    `#!/usr/bin/env bash
printf '%s\\n' "$*" >>"$LIVE_DAEMON_STAND_IN_DIR/curl-calls"
n=$(($(cat "$LIVE_DAEMON_STAND_IN_DIR/minted" 2>/dev/null || echo 0) + 1))
echo "$n" >"$LIVE_DAEMON_STAND_IN_DIR/minted"
payload=$(printf '{"aud":"model-gateway.example.com","exp":%d,"n":%d}' "$(($(date +%s) + ${keepSeconds + 4}))" "$n" |
  base64 -w0 | tr '+/' '-_' | tr -d '=')
token=$(printf '%s.%s.%s' '${tokenHeader}' "$payload" "fixtureSignatureOfMint$n")
printf '%s\\n' "$token" >>"$LIVE_DAEMON_STAND_IN_DIR/tokens"
printf '%s' "$token"
`
  );
  chmodSync(join(dir, "bin", "curl"), 0o755);
  Object.assign(env, pick, {
    PATH: `${env.PATH}:${dirname(process.execPath)}`,
    LEGION_OMP_PATH: join(dir, "omp"),
    ANTHROPIC_BASE_URL: "http://127.0.0.1:1",
    APPROVED_VERSION_NEWS_MODEL_KEY_FILE: join(dir, key.keyFile === false ? "no-key" : "model-key"),
    APPROVED_VERSION_NEWS_EVIDENCE_DIR: join(dir, "evidence"),
  });
  if (key.audience !== undefined) env.APPROVED_VERSION_NEWS_GATEWAY_AUDIENCE = key.audience;
  // A run that mints the token waits in part two's test for the refresher's next one.
  if (key.keyFile === false && key.audience !== undefined) env.STAND_IN_AWAIT_REFRESH = "1";
  if (key.leak) env.STAND_IN_LEAK = "1";
  if (key.dropKey) env.STAND_IN_DROP_KEY = "1";
  const xtrace = key.xtrace ? ["-x"] : [];
  const result = Bun.spawnSync(
    ["bash", ...xtrace, join(checkout, "scripts", "e2e", "approved-version-news.sh")],
    {
      env,
    }
  );
  const out = result.stdout.toString() + result.stderr.toString();
  return {
    code: result.exitCode,
    out,
    last: out.trimEnd().split("\n").at(-1) ?? "",
    dir,
    dsn: env.LEGION_TEST_PG_DSN ?? "",
    checkout,
    commits,
  };
}

const a4Head = retired[0].headOnly;
const noControl = "(no control: the base arm passed every run that reached its assertion)";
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
    ["answers", answers, "head base"],
  ],
  1
);

// The script's run of both parts, driven whole over stand-ins: its plan check builds the one
// driver both parts run and reads the stand-in driver's plan, part one's and part two's runs are
// lib/live-daemon-proof.sh's, and the script's own finish and the real lib print the last line. A
// full run reads PASS. A run that sets any of
// APPROVED_VERSION_NEWS_ARM, APPROVED_VERSION_NEWS_STEP and APPROVED_VERSION_NEWS_RUNS is a
// measurement: its last line reads MEASURED, never PASS, names the pick, each step and arm of the
// full run's plan it left out and its count of runs where it is not three, and exits 0; a head run
// of the pick that did not pass still reads FAIL. The counts and the checks follow the driver's
// plan, and a pick the driver refuses is refused in its words.
gitHost.describe("the script's run of both parts", () => {
  test("reads PASS for a full run, which picks nothing", () => {
    const run = bothPartsRun({}, { full: fullPlan }, [
      ...runsOf(a4, "head", passed, passed, passed),
      ...runsOf(off, "head", passed, passed, passed),
      ...runsOf(off, "base", failed, failed, failed),
      ...runsOf(answers, "head", passed, passed, passed),
      ...runsOf(answers, "base", passed, passed, passed),
    ]);
    expect(run.code).toBe(0);
    expect(run.last).toMatch(/^approved version news e2e: PASS in \d+s \(/);
    expect(run.last).toEndWith(
      `(assertions: ${expectedChecks}/${expectedChecks}; part two: a4 head 3/3 ${a4Head}; off head 3/3, base 0/3 (control bites); answers head 3/3, base 3/3 ${noControl}; model calls: 15)`
    );
    // The plan check's build is the run's one: each part's driver check takes it and builds none.
    expect(run.out.match(/^ {3}built .+\.test from /gm)).toHaveLength(1);
    expect(run.out.match(/^ {3}the caller built .+; this check builds nothing$/gm)).toHaveLength(2);
  }, 60_000);

  test("reads MEASURED, not PASS, for APPROVED_VERSION_NEWS_ARM=base, naming each head arm it left out", () => {
    const run = bothPartsRun(
      { APPROVED_VERSION_NEWS_ARM: "base" },
      { full: fullPlan, pick: basePlan },
      [
        ...runsOf(a4, "base", passed, passed, passed),
        ...runsOf(off, "base", failed, failed, failed),
        ...runsOf(answers, "base", passed, passed, passed),
      ]
    );
    expect(run.code).toBe(0);
    expect(run.last).toMatch(/^approved version news e2e: MEASURED in \d+s \(/);
    expect(run.last).toContain(
      `(assertions: ${expectedChecks}/${expectedChecks}; part two: a partial run picked by APPROVED_VERSION_NEWS_ARM=base, leaving out a4 head, off head, answers head: a4 base 3/3 ${noControl}; off base 0/3 (control bites); answers base 3/3 ${noControl}; model calls: 9, evidence: `
    );
  }, 60_000);

  test("reads MEASURED, not PASS, for APPROVED_VERSION_NEWS_STEP=a4, naming each step and arm it left out", () => {
    const run = bothPartsRun(
      { APPROVED_VERSION_NEWS_STEP: "a4" },
      { full: fullPlan, pick: plan([["a4", a4, "head"]], 3) },
      runsOf(a4, "head", passed, passed, passed)
    );
    expect(run.code).toBe(0);
    expect(run.last).toMatch(/^approved version news e2e: MEASURED in \d+s \(/);
    expect(run.last).toContain(
      `(assertions: ${expectedChecks}/${expectedChecks}; part two: a partial run picked by APPROVED_VERSION_NEWS_STEP=a4, leaving out off head, off base, answers head, answers base: a4 head 3/3 ${a4Head}; model calls: 3, evidence: `
    );
  }, 60_000);

  test("reads MEASURED, not PASS, for APPROVED_VERSION_NEWS_RUNS=1, naming its count of runs", () => {
    const run = bothPartsRun(
      { APPROVED_VERSION_NEWS_RUNS: "1" },
      { full: fullPlan, pick: onePlan },
      [
        ...runsOf(a4, "head", passed),
        ...runsOf(off, "head", passed),
        ...runsOf(off, "base", failed),
        ...runsOf(answers, "head", passed),
        ...runsOf(answers, "base", passed),
      ]
    );
    expect(run.code).toBe(0);
    expect(run.last).toMatch(/^approved version news e2e: MEASURED in \d+s \(/);
    expect(run.last).toContain(
      `(assertions: ${expectedChecks}/${expectedChecks}; part two: a partial run picked by APPROVED_VERSION_NEWS_RUNS=1, with 1 run of each arm in place of 3: a4 head 1/1 ${a4Head}; off head 1/1, base 0/1 (control bites); answers head 1/1, base 1/1 ${noControl}; model calls: 5, evidence: `
    );
  }, 60_000);

  test("reads FAIL for a pick whose head run did not pass", () => {
    const run = bothPartsRun(
      { APPROVED_VERSION_NEWS_STEP: "off" },
      { full: fullPlan, pick: plan([["off", off, "head base"]], 3) },
      runsOf(off, "head", passed, failed),
      "FAIL"
    );
    expect(run.code).toBe(1);
    expect(run.out).not.toContain("approved version news e2e: MEASURED");
    expect(run.last).toMatch(/^approved version news e2e: FAIL at part-two after \d+s \(/);
    expect(run.last).toContain(
      "part two: a partial run picked by APPROVED_VERSION_NEWS_STEP=off, leaving out a4 head, answers head, answers base: off head 1/2, base 0/0 (base did not run); model calls: 2, evidence: "
    );
  }, 60_000);

  // The script keeps no table of part two's steps: a step the driver's plan adds is counted in
  // each arm the plan makes it in, and a plan that gives a4 its base arm back, while head_only
  // still holds the measurement that retired it, fails the run at the plan check, naming a4.
  test("counts each arm of a step the driver's plan adds", () => {
    const extra = "extra-a-step-the-driver-added";
    const withExtra = plan(
      [
        ["a4", a4, "head"],
        ["off", off, "head base"],
        ["answers", answers, "head base"],
        ["extra", extra, "head base"],
      ],
      3
    );
    const run = bothPartsRun({}, { full: withExtra }, [
      ...runsOf(a4, "head", passed, passed, passed),
      ...runsOf(off, "head", passed, passed, passed),
      ...runsOf(off, "base", failed, failed, failed),
      ...runsOf(answers, "head", passed, passed, passed),
      ...runsOf(answers, "base", passed, passed, passed),
      ...runsOf(extra, "head", passed, passed, passed),
      ...runsOf(extra, "base", passed, failed, passed),
    ]);
    expect(run.code).toBe(0);
    expect(run.last).toMatch(/^approved version news e2e: PASS in \d+s \(/);
    expect(run.last).toContain(
      `; answers head 3/3, base 3/3 ${noControl}; extra head 3/3, base 2/3 (control bites); model calls: 21)`
    );
  }, 60_000);

  test("fails at the plan check, naming a4, where the driver's plan gives a4 its base arm back", () => {
    const back = plan(
      [
        ["a4", a4, "head base"],
        ["off", off, "head base"],
        ["answers", answers, "head base"],
      ],
      3
    );
    const run = bothPartsRun({}, { full: back }, [
      ...runsOf(a4, "head", passed, passed, passed),
      ...runsOf(a4, "base", failed, failed, failed),
    ]);
    expect(run.code).toBe(1);
    expect(run.out).toContain(
      "FAIL plan: the driver's plan of a full run makes a4 in both arms (head base), and head_only holds a measurement that retired its base arm\n"
    );
    expect(run.last).toMatch(/^approved version news e2e: FAIL at plan after \d+s \(/);
  }, 60_000);

  test("refuses with exit 2, in the driver's words, a pick the driver refuses", () => {
    const refusal =
      'plan refused: APPROVED_VERSION_NEWS_STEP="a5" names no step of part two: it is one of a4, off, answers';
    const run = bothPartsRun(
      { APPROVED_VERSION_NEWS_STEP: "a5" },
      { full: fullPlan, pick: refusal },
      []
    );
    expect(run.code).toBe(2);
    expect(run.out).toContain(
      `FAIL plan: part two's driver refuses the pick: ${refusal.slice("plan refused: ".length)}\n`
    );
    expect(run.last).toMatch(/^approved version news e2e: FAIL at plan after \d+s \(/);
  }, 60_000);
});

// A full run's part two: every head run passes, and off's base runs fail at their assertion.
const fullRun = [
  ...runsOf(a4, "head", passed, passed, passed),
  ...runsOf(off, "head", passed, passed, passed),
  ...runsOf(off, "base", failed, failed, failed),
  ...runsOf(answers, "head", passed, passed, passed),
];
/** What part two's stand-in driver kept as NAME in `seen/` of the run's directory DIR. */
const seen = (dir: string, name: string) => readFileSync(join(dir, "seen", name), "utf8");

// A full run of both parts again, for where part two takes its model key from. Where the key file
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
gitHost.describe("part two's model key", () => {
  const identityRoute =
    "http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/identity?audience=model-gateway.example.com&format=full";

  test("is the key file's key where the file holds one, with an audience beside it, and nothing is minted", () => {
    const run = bothPartsRun({}, { full: fullPlan }, fullRun, "PASS", {
      audience: "model-gateway.example.com",
    });
    expect(run.code).toBe(0);
    expect(run.last).toMatch(/^approved version news e2e: PASS in \d+s \(/);
    expect(seen(run.dir, "path")).toBe(`${join(run.dir, "model-key")}\n`);
    expect(seen(run.dir, "first")).toBe(`${modelKey}\n`);
    expect(existsSync(join(run.dir, "curl-calls"))).toBe(false);
    expect(run.out).toContain(
      `, model key file ${join(run.dir, "model-key")} (read by the driver, never printed)\n`
    );
    expect(run.out).not.toContain("== gateway-token");
    expect(run.out).toContain(
      "   the model key's first 8 characters, or its header where it is a JWT, occur 0 times in "
    );
  }, 60_000);

  test("is the pod's identity token where the key file holds none, minted again while part two runs", () => {
    const run = bothPartsRun({}, { full: fullPlan }, fullRun, "PASS", {
      keyFile: false,
      audience: "model-gateway.example.com",
    });
    expect(run.code).toBe(0);
    expect(run.last).toMatch(/^approved version news e2e: PASS in \d+s \(/);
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
    // The file holds a minted token as part two's driver starts, and a later one while it runs.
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
    const run = bothPartsRun({}, { full: fullPlan }, fullRun, "PASS", {
      keyFile: false,
      audience: "model-gateway.example.com",
      leak: true,
    });
    expect(run.code).toBe(1);
    expect(run.out).toContain(
      "FAIL key-leak: the header of an identity token the run minted is in the evidence directory 1 times\n"
    );
    expect(run.last).toMatch(/^approved version news e2e: FAIL at key-leak after \d+s \(/);
    expect(run.out).not.toContain("fixtureSignatureOfMint");
  }, 60_000);

  // Under `bash -x` the script's shell traces each command it runs, the assignment of a variable
  // and a builtin's arguments among them. mint_gateway_token and jwt_exp hold the token in their
  // variables and arguments, and turn the trace off for themselves, so no part of any token the run
  // minted, at the gateway-token check or in the refresher's subshell, is in the run's output or
  // its stderr: not its header, not its payload and not its signature. The trace is off for those
  // functions alone: the script's own next command after the first mint is traced again.
  test("traces no part of a token the run minted under bash -x", () => {
    const run = bothPartsRun({}, { full: fullPlan }, fullRun, "PASS", {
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
    expect(run.out).toMatch(/^approved version news e2e: PASS in \d+s \(/m);
  }, 60_000);

  // On a key file's key, a run under `bash -x` traces neither the key nor LEGION_TEST_PG_DSN. The
  // key-leak check reads the key into a variable of lib/live-daemon-proof.sh's key_leaks alone,
  // which turns the trace off for itself. The arguments check and the lib's prerequisites read the
  // DSN by its name (lib/loopback-dsn.sh's require_loopback_env) and test it for a value without
  // expanding it.
  test("traces no part of the key file's key and no LEGION_TEST_PG_DSN under bash -x", () => {
    const run = bothPartsRun({}, { full: fullPlan }, fullRun, "PASS", { xtrace: true });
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
    expect(run.out).toMatch(/^approved version news e2e: PASS in \d+s \(/m);
  }, 60_000);

  // The key-leak check counts the key file's key in the evidence directory, so a key file it
  // cannot read leaves it nothing to count: the run fails there, naming the file, rather than
  // counting an empty key's characters and passing.
  test("fails at key-leak where the model key file can no longer be read", () => {
    const run = bothPartsRun({}, { full: fullPlan }, fullRun, "PASS", { dropKey: true });
    expect(run.code).toBe(1);
    expect(run.out).toContain(
      `FAIL key-leak: the key-leak check could not read the model key file ${join(run.dir, "model-key")}\n`
    );
    expect(run.out).not.toContain(
      "the model key's first 8 characters, or its header where it is a JWT, occur"
    );
    expect(run.last).toMatch(/^approved version news e2e: FAIL at key-leak after \d+s \(/);
  }, 60_000);

  test("refuses with exit 2, before anything is built, a run with no key in the key file and no audience", () => {
    const run = bothPartsRun({}, { full: fullPlan }, fullRun, "PASS", { keyFile: false });
    expect(run.code).toBe(2);
    expect(run.out).toContain(
      `FAIL arguments: the model key file ${join(run.dir, "no-key")} is not a readable file with a key in it, and APPROVED_VERSION_NEWS_GATEWAY_AUDIENCE names no audience of the pod's identity token to run on in its place: `
    );
    expect(run.out).not.toContain("== plan");
    expect(existsSync(join(run.dir, "curl-calls"))).toBe(false);
    expect(run.last).toMatch(/^approved version news e2e: FAIL at arguments after \d+s \(/);
  }, 60_000);
});

// Part one's negative control as the driver prints it on a daemon from before the change: the
// control step's setup checks, as many as the script's control_setup_checks, each held, then its
// one-approval check's failure in that check's own words.
const controlStep = scriptValue("control_step");
const controlDriver = [
  `=== RUN   ${driverTest}`,
  `== ${controlStep}`,
  ...Array.from(
    { length: Number(scriptValue("control_setup_checks")) },
    (_, n) => `   assert ${controlStep}: setup check ${n + 1} held`
  ),
  controlFailure(controlStep),
  `--- FAIL: ${driverTest} (191.40s)`,
  "FAIL",
];

/** Runs part one's negative control over lib/live-daemon-proof-fixture.ts's stand-ins, whose
 * driver prints controlDriver, from a scratch checkout whose history HISTORY builds
 * (scratchCheckout): with --control and no --base-commit, or, where EXPLICIT_BASE is true, with
 * --base-commit naming the history's `base`, which bypasses news_base even where the clone holds
 * no news_change. It answers `code`, `out`, `last` and `commits` as bothPartsRun does. */
function controlRun(history: History, { explicitBase = false } = {}) {
  const dir = scratch();
  const env = liveDaemonStandIns(dir, { driverOutput: controlDriver });
  for (const name of callerVariables) delete env[name];
  for (const name of Object.keys(env)) {
    if (/^(GIT_|JJ_)/.test(name)) delete env[name];
  }
  Object.assign(env, versionControlEnvironment(join(dir, "home")));
  if (gitProgram !== null)
    env.PATH = `${join(dir, "bin")}:${dirname(gitProgram)}:${process.env.PATH ?? ""}`;
  const { checkout, commits } = scratchCheckout(dir, history);
  env.APPROVED_VERSION_NEWS_EVIDENCE_DIR = join(dir, "evidence");
  const result = Bun.spawnSync(
    [
      "bash",
      join(checkout, "scripts", "e2e", "approved-version-news.sh"),
      ...(explicitBase ? ["--base-commit", commits.base] : ["--control"]),
    ],
    { env }
  );
  const out = result.stdout.toString() + result.stderr.toString();
  return { code: result.exitCode, out, last: out.trimEnd().split("\n").at(-1) ?? "", commits };
}

// The base part two's base arm and part one's negative control run against where no
// --base-commit names one: the first parent of the change the script names (news_change), which
// HEAD's history must hold. In a branch merged forward past main's commit that brings the change,
// the base is that commit's parent, while the merge base of HEAD and origin/main, the base before
// this rule, holds the change: the first test shows both, so it fails on the old rule. A clone
// that holds no commit the script names, a HEAD whose history does not hold the change, and a
// clone cut at the change, as a shallow clone cuts it, are each refused with exit 2, naming the
// remedies. Part one's --control is refused the same way where the clone holds no commit the
// script names, and an explicit --base-commit runs it there. Base inputs are checked through the
// script's consumers, without reading production prompt words.
gitHost.describe("the base", () => {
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

  test("is the parent of the change the script names, in a branch merged forward past it", () => {
    const run = bothPartsRun({}, { full: fullPlan }, fullRun, "PASS", {}, mergedForward);
    const { c0, c1, c2 } = run.commits;
    // The history is the one the test means: the change's parent is c0, and HEAD merges c2 into
    // the branch's own commit on c0.
    expect(git(run.checkout, "rev-parse", `${c1}^1`)).toBe(c0);
    expect(git(run.checkout, "rev-parse", "HEAD^1^1", "HEAD^2")).toBe(`${c0}\n${c2}`);
    // The test's own control: the old rule's base, the merge base of HEAD and origin/main, is c2,
    // which holds the change, so a run on that rule fails every check below.
    expect(git(run.checkout, "merge-base", "HEAD", "origin/main")).toBe(c2);
    expect(git(run.checkout, "show", `${c2}:${commonPrompt}`)).toBe(changedPrompt.trimEnd());
    expect(run.code).toBe(0);
    expect(run.out).toContain(
      `\n   the base: ${c0}, the parent of ${c1}, the change this proof measures\n`
    );
    expect(seen(run.dir, "base-commit")).toBe(`${c0}\n`);
    expect(basePrompts(run.dir)).toEqual({
      [reviewerPrompt]: basePrompt,
      [commonPrompt]: basePrompt,
    });
    expect(run.last).toMatch(/^approved version news e2e: PASS in \d+s \(/);
  });

  test("is refused with exit 2 where the clone holds no commit the script names as the change, naming the remedies", () => {
    const run = bothPartsRun({}, { full: fullPlan }, fullRun, "PASS", {}, realChangeAbsent);
    // The script names the change by a full commit hash, which names one tree for good; the clone
    // holds a commit that brings a change of the prompts under another hash.
    expect(realChange).toMatch(/^[0-9a-f]{40}$/);
    expect(git(run.checkout, "cat-file", "-t", run.commits.change)).toBe("commit");
    expect(run.code).toBe(2);
    expect(run.out).toContain(
      `FAIL arguments: this clone holds no commit ${realChange}, the change this proof measures, so this run finds no base for part one's control or part two's base arm: ${fetchRemedy}\n`
    );
    expect(run.out).not.toContain("the base: ");
    expect(run.out).not.toContain("== plan");
    expect(run.last).toMatch(/^approved version news e2e: FAIL at arguments after \d+s \(/);
  });

  test("is refused with exit 2 where HEAD's history does not hold the change the script names", () => {
    const run = bothPartsRun({}, { full: fullPlan }, fullRun, "PASS", {}, changeOffHead);
    const { base, change } = run.commits;
    // The test's own control: the clone holds the change, whose parent is the base, so a rule
    // that took the parent without reading HEAD's history would run against it.
    expect(git(run.checkout, "rev-parse", `${change}^1`)).toBe(base);
    expect(run.code).toBe(2);
    expect(run.out).toContain(
      `FAIL arguments: HEAD's history does not hold ${change}, the change this proof measures, so its parent is no base of this checkout: run from a checkout whose HEAD descends from it, or, for part one's control alone, name its base with --base-commit <rev>\n`
    );
    expect(run.out).not.toContain("the base: ");
    expect(run.out).not.toContain("== plan");
    expect(run.last).toMatch(/^approved version news e2e: FAIL at arguments after \d+s \(/);
  });

  test("is refused with exit 2 where the clone lacks the parent of the change", () => {
    const run = bothPartsRun({}, { full: fullPlan }, fullRun, "PASS", {}, shallowAtChange);
    expect(git(run.checkout, "rev-parse", "--is-shallow-repository")).toBe("true");
    expect(git(run.checkout, "rev-parse", "HEAD^1")).toBe(run.commits.change);
    expect(run.code).toBe(2);
    expect(run.out).toContain(
      `FAIL arguments: ${run.commits.change}, the change this proof measures, has no parent in this clone, so this run finds no base for part one's control or part two's base arm: ${fetchRemedy}\n`
    );
    expect(run.out).not.toContain("the base: ");
    expect(run.out).not.toContain("== plan");
    expect(run.last).toMatch(/^approved version news e2e: FAIL at arguments after \d+s \(/);
  });

  test("is the same for part one's negative control, --control with no --base-commit", () => {
    const run = controlRun(mergedForward);
    const { c0, c1 } = run.commits;
    expect(run.out).toContain(
      `\n   the base: ${c0}, the parent of ${c1}, the change this proof measures\n`
    );
    expect(run.out).toContain(`\n   part one's negative control against ${c0}\n`);
    expect(run.code).toBe(0);
    expect(run.last).toMatch(
      new RegExp(
        `^approved version news e2e: control bites at ${controlStep} against ${c0} in \\d+s \\(assertions: \\d+/\\d+; part one alone, part two did not run, evidence: `
      )
    );
  });

  test("is refused with exit 2 for part one's --control too where the clone holds no commit the script names as the change", () => {
    const run = controlRun(realChangeAbsent);
    expect(run.code).toBe(2);
    expect(run.out).toContain(
      `FAIL arguments: this clone holds no commit ${realChange}, the change this proof measures, so this run finds no base for part one's control or part two's base arm: ${fetchRemedy}\n`
    );
    expect(run.out).not.toContain("== base-tree");
    expect(run.last).toMatch(/^approved version news e2e: FAIL at arguments after \d+s \(/);
  });

  test("keeps an explicit --base-commit for part one's control where the clone holds no commit the script names as the change", () => {
    const run = controlRun(realChangeAbsent, { explicitBase: true });
    const { base } = run.commits;
    expect(run.code).toBe(0);
    expect(run.out).toContain(`\n   the base: ${base}\n`);
    expect(run.out).toContain(`\n   part one's negative control against ${base}\n`);
    expect(run.last).toMatch(/^approved version news e2e: control bites at /);
  });
});
