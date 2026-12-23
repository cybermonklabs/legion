import { expect, test } from "bun:test";
import {
  chmodSync,
  copyFileSync,
  existsSync,
  mkdirSync,
  readFileSync,
  writeFileSync,
} from "node:fs";
import { dirname, join, relative } from "node:path";
import { hostGate, hostTool } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { versionControlEnvironment } from "@legion/test-fixtures/version-control-environment";
import {
  a4,
  answers,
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
import { liveDaemonStandIns } from "./live-daemon-proof-fixture";
import { scriptAssignments, sourcedLibraries } from "./script-functions";

const assignment = scriptAssignments(script);
const scratch = temporaryDirectories("approved-version-news-run-test");
const setsidHost = hostGate({ programs: ["setsid"] });
const gitHost = hostGate({ programs: ["git", "tar"] });
const gitProgram = hostTool("git");

const partOneChecks = assignment("part_one_checks")
  .slice("part_one_checks=(".length, -")".length)
  .trim()
  .split(/\s+/)
  .map((entry) => {
    const [step, checks] = entry.split(":");
    return { step, checks: Number(checks) };
  });
const expectedChecks = partOneChecks.reduce((sum, { checks }) => sum + checks, 0);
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

setsidHost.describe("the script's run of part one", () => {
  test("reads each step of part_one_checks and the checks it makes", () => {
    expect(partOneChecks.length).toBeGreaterThan(0);
    for (const { step, checks } of partOneChecks) {
      expect(step).toMatch(/^[a-z0-9-]+$/);
      expect(checks).toBeGreaterThan(0);
    }
  });
});

const sessionsTest = "TestRealSessionsTellAndAnswerANewVersionLive";
const modelKey = "Kq81mvXz-a-model-key-of-the-fixture";
const keepSeconds = Number(assignment("gateway_keep_seconds").split("=")[1]);
const tokenHeader = Buffer.from(
  JSON.stringify({ alg: "RS256", kid: "fixture-signing-key", typ: "JWT" })
).toString("base64url");
const mintedToken = new RegExp(`^${tokenHeader}\\.[A-Za-z0-9_-]+\\.fixtureSignatureOfMint(\\d+)$`);

const scriptValue = (name: string) => assignment(name).slice(`${name}=`.length);
const repoRoot = join(dirname(script), "..", "..");
const promptsDir = scriptValue("prompts_dir");
const partOneDriverFiles = ["driver_file", "steps_file", "seed_file"].map(scriptValue);
const controlSeamFiles = [
  "transact",
  "task",
  "contract",
  "seed",
  "line-role",
  "verifying",
  "promoted",
  "fact",
  "architect",
  "serve",
].map((seam) => join("scripts", "e2e", "lib", `approved-version-news-control-${seam}.go.txt`));
const scriptPath = relative(repoRoot, script);
const reviewerPrompt = join(promptsDir, "roles", "reviewer.md");
const commonPrompt = join(promptsDir, "roles", "common.md");
const basePrompt = "the base's prompt\n";
const changedPrompt = `${basePrompt}the change's own sentence\n`;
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

type Scratch = {
  checkout: string;
  git: (...args: string[]) => string;
  commit: (message: string, files?: Record<string, string>) => string;
};

type History = (scratch: Scratch, base: string) => Record<string, string>;

function nameChange({ checkout, commit }: Scratch, change: string): string {
  const text = readFileSync(join(checkout, scriptPath), "utf8");
  const named = text.replace(`\n${assignment("news_change")}\n`, `\nnews_change=${change}\n`);
  if (named === text) throw new Error(`the scratch copy of ${scriptPath} assigns no news_change`);
  return commit(`the script names ${change} as the change`, { [scriptPath]: named });
}

const changed: History = (scratch, base) => {
  const change = scratch.commit("the change", { [commonPrompt]: changedPrompt });
  return { base, change, head: nameChange(scratch, change) };
};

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

type KeyRun = {
  keyFile?: boolean;
  audience?: string;
  leak?: boolean;
  dropKey?: boolean;
  xtrace?: boolean;
};

function bothPartsRun(
  pick: Record<string, string>,
  plans: { full: string; pick?: string },
  partTwo: string[],
  ended: "PASS" | "FAIL" = "PASS",
  key: KeyRun = {}
) {
  const dir = scratch();
  const env = liveDaemonStandIns(dir, partOneDriver);
  for (const name of callerVariables) delete env[name];
  for (const name of Object.keys(env)) {
    if (/^(GIT_|JJ_)/.test(name)) delete env[name];
  }
  Object.assign(env, versionControlEnvironment(join(dir, "home")));
  if (gitProgram !== null)
    env.PATH = `${join(dir, "bin")}:${dirname(gitProgram)}:${process.env.PATH ?? ""}`;
  const { checkout, commits } = scratchCheckout(dir, changed);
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
const answersHead = retired[1].headOnly;
const noControl = "(no control: the base arm passed every run that reached its assertion)";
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

gitHost.describe("the script's run of both parts", () => {
  test("reads PASS for a full run, which picks nothing", () => {
    const run = bothPartsRun({}, { full: fullPlan }, [
      ...runsOf(a4, "head", passed, passed, passed),
      ...runsOf(off, "head", passed, passed, passed),
      ...runsOf(off, "base", failed, failed, failed),
      ...runsOf(answers, "head", passed, passed, passed),
    ]);
    expect(run.code).toBe(0);
    expect(run.last).toMatch(/^approved version news e2e: PASS in \d+s \(/);
    expect(run.last).toEndWith(
      `(assertions: ${expectedChecks}/${expectedChecks}; part two: a4 head 3/3 ${a4Head}; off head 3/3, base 0/3 (control bites); answers head 3/3 ${answersHead}; model calls: 12)`
    );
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
      `(assertions: ${expectedChecks}/${expectedChecks}; part two: a partial run picked by APPROVED_VERSION_NEWS_STEP=a4, leaving out off head, off base, answers head: a4 head 3/3 ${a4Head}; model calls: 3, evidence: `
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
      ]
    );
    expect(run.code).toBe(0);
    expect(run.last).toMatch(/^approved version news e2e: MEASURED in \d+s \(/);
    expect(run.last).toContain(
      `(assertions: ${expectedChecks}/${expectedChecks}; part two: a partial run picked by APPROVED_VERSION_NEWS_RUNS=1, with 1 run of each arm in place of 3: a4 head 1/1 ${a4Head}; off head 1/1, base 0/1 (control bites); answers head 1/1 ${answersHead}; model calls: 4, evidence: `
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
      "part two: a partial run picked by APPROVED_VERSION_NEWS_STEP=off, leaving out a4 head, answers head: off head 1/2, base 0/0 (base did not run); model calls: 2, evidence: "
    );
  }, 60_000);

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
    const run = bothPartsRun({}, { full: withExtra }, [
      ...runsOf(a4, "head", passed, passed, passed),
      ...runsOf(off, "head", passed, passed, passed),
      ...runsOf(off, "base", failed, failed, failed),
      ...runsOf(answers, "head", passed, passed, passed),
      ...runsOf(extra, "head", passed, passed, passed),
      ...runsOf(extra, "base", passed, failed, passed),
    ]);
    expect(run.code).toBe(0);
    expect(run.last).toMatch(/^approved version news e2e: PASS in \d+s \(/);
    expect(run.last).toContain(
      `; answers head 3/3 ${answersHead}; extra head 3/3, base 2/3 (control bites); model calls: 18)`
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

const fullRun = [
  ...runsOf(a4, "head", passed, passed, passed),
  ...runsOf(off, "head", passed, passed, passed),
  ...runsOf(off, "base", failed, failed, failed),
  ...runsOf(answers, "head", passed, passed, passed),
];
const seen = (dir: string, name: string) => readFileSync(join(dir, "seen", name), "utf8");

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
    const path = seen(run.dir, "path").trimEnd();
    expect(path).toStartWith(join(run.dir, "tmp", "legion-e2e-approved-version-news-gateway."));
    expect(seen(run.dir, "mode")).toBe("600\n");
    expect(existsSync(dirname(path))).toBe(false);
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

  test("traces no part of a token the run minted under bash -x", () => {
    const run = bothPartsRun({}, { full: fullPlan }, fullRun, "PASS", {
      keyFile: false,
      audience: "model-gateway.example.com",
      xtrace: true,
    });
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
    expect(run.code).toBe(0);
    expect(run.out).toMatch(/^approved version news e2e: PASS in \d+s \(/m);
  }, 60_000);

  test("traces no part of the key file's key and no LEGION_TEST_PG_DSN under bash -x", () => {
    const run = bothPartsRun({}, { full: fullPlan }, fullRun, "PASS", { xtrace: true });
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
