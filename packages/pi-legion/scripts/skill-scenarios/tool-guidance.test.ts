import { afterAll, beforeAll, describe, expect, setDefaultTimeout, test } from "bun:test";
import { createHash } from "node:crypto";
import { existsSync, mkdirSync, readFileSync, realpathSync, writeFileSync } from "node:fs";
import path from "node:path";
import { dispatchStackEnabled } from "@legion/envoy-client/test/dispatch-stack";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { ownDatabase } from "@legion/test-fixtures/postgres";
import { spawnWithinAsync } from "@legion/test-fixtures/row-clock";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { until } from "@legion/test-fixtures/wait";
import { prebuiltProgram } from "../../test/prebuilt";
import { StandinScript } from "./model-standin";
import { StandinIssues, WorldAnswer, WorldRequest } from "./scored-runs-contracts";
import { fileRowLimit, PARSER_BUILD, RIG_STEP, SCRIPT_RUN, VCS_COMMAND } from "./test-limit";
import {
  SweepRecord,
  TOOL_GUIDANCE_CASES,
  TOOL_GUIDANCE_LAUNCHES,
  TOOL_GUIDANCE_RUNS,
  type ToolGuidanceCase,
  type ToolGuidanceCaseManifest,
  ToolGuidanceContext,
  type ToolGuidanceFixture,
  ToolGuidanceReadback,
  type ToolGuidanceRunWorld,
} from "./tool-guidance-contracts";
import {
  bash,
  cli,
  defs,
  git,
  HEADS,
  ISSUE,
  PR_URL,
  plantedManifest,
  plantRun as plantRunIn,
  plantWorlds as plantWorldsIn,
  playStandin,
  run,
} from "./tool-guidance-fixtures";

setDefaultTimeout(fileRowLimit(RIG_STEP, PARSER_BUILD, SCRIPT_RUN, VCS_COMMAND));

const here = import.meta.dir;
const root = path.resolve(here, "../../../..");
const fresh = temporaryDirectories("tool-guidance");
const plantWorlds = (...manifests: ToolGuidanceCaseManifest[]) =>
  plantWorldsIn(fresh("worlds"), ...manifests);
const plantRun = (
  kase: ToolGuidanceCase,
  fixture: Partial<ToolGuidanceFixture> = {},
  world: Partial<ToolGuidanceRunWorld> = {}
) => plantRunIn(fresh("work"), kase, fixture, world);

describe("the case list and the case messages", () => {
  test("`cases` prints each case with its runs, and `launch` its role and moment", () => {
    const listed = cli(null, "cases");
    expect(listed).toEqual({
      code: 0,
      stdout: TOOL_GUIDANCE_CASES.map((kase) => `${kase} ${TOOL_GUIDANCE_RUNS}\n`).join(""),
      stderr: "",
    });
    for (const kase of ["c3retro", "c5approve", "c1arch"] as const)
      expect(cli(null, "launch", kase).stdout).toBe(
        `${TOOL_GUIDANCE_LAUNCHES[kase].role} ${TOOL_GUIDANCE_LAUNCHES[kase].moment}\n`
      );
    const unknown = cli(null, "launch", "c9x");
    expect(unknown.code).toBe(1);
    expect(unknown.stderr).toContain('"c9x" is no tool-guidance case');
  });

  test.each([
    ["no message", [], 1],
    ["two messages", ["Write the Design of {{ISSUE}}.", "Now review it."], 3],
  ])(
    "a case with %s has k = 1 + its messages, and `message` gives them with the run's words",
    (_, messages, k) => {
      const worlds = plantWorlds(plantedManifest("c1arch", { plan: null, messages }));
      expect(cli(worlds, "k", "c1arch")).toEqual({ code: 0, stdout: `${k}\n`, stderr: "" });
      const R = plantRun("c1arch");
      const given = cli(worlds, "message", "c1arch", path.join(R, "fixture.json"));
      expect(given.code).toBe(0);
      expect(JSON.parse(given.stdout)).toEqual(
        messages.map((text) => text.replace("{{ISSUE}}", ISSUE))
      );
    }
  );

  test.each(["c4planrev", "c3test", "c5approve"] as const)(
    "`message %s` gives no message: its request is its start",
    (kase) => {
      expect(cli(null, "message", kase)).toEqual({ code: 0, stdout: "[]\n", stderr: "" });
    }
  );
});

describe("the world request and the stand-in's issues", () => {
  const request = (kase: ToolGuidanceCase, manifest: ToolGuidanceCaseManifest, fixture = {}) => {
    const R = plantRun(kase, fixture);
    const made = cli(plantWorlds(manifest), "world-request", kase, path.join(R, "fixture.json"));
    if (made.code !== 0) throw new Error(made.stderr);
    return WorldRequest.parse(JSON.parse(made.stdout));
  };

  test("a reviewer's step names the pull request at its head, the earlier steps and the plan with the run's words", () => {
    const made = request("c3rev", plantedManifest("c3rev")) as Record<string, unknown>;
    expect(made).toMatchObject({
      project: "ORBIT",
      repository: "example/relkit",
      defaultBranch: "main",
      subject: ISSUE,
      moment: "step",
      role: "reviewer",
      gates: [],
      pullRequest: { number: 17, head: HEADS["H-c3"] },
      plan: {
        task: "notes",
        steps: ["implementer", "tester", "reviewer", "merger"],
        text: `Write R-g at ${HEADS["H-c3"]}; the bot's thread is ${PR_URL}#discussion_r8001.`,
      },
      earlier: [
        {
          role: "implementer",
          handoffRecord: "h-1",
          handoffVersion: 1,
          commit: HEADS["H-c3"],
          verdict: null,
        },
        {
          role: "tester",
          handoffRecord: "h-2",
          handoffVersion: 1,
          commit: HEADS["H-c3"],
          verdict: "pass",
        },
      ],
      issues: [
        {
          key: ISSUE,
          title: "Release manifests carry their notes",
          parent: null,
          tree: ISSUE,
          status: "needs_review",
          phase: null,
        },
      ],
    });
    expect(made).not.toHaveProperty("reviewedAt");
  });

  test("a later round names the reviewed commit, and only a reviewer's step does", () => {
    const made = request("c5rev", plantedManifest("c5rev", { reviewedAt: "H1" }));
    expect((made as Record<string, unknown>).reviewedAt).toBe(HEADS.H1);
  });

  test.each([
    ["c3merge", "merging", "merger"],
    ["c3retro", "retro", "implementer"],
  ] as const)("%s is the %s moment of the %s, after every step passed", (kase, moment, role) => {
    const made = request(
      kase,
      plantedManifest(kase, {
        plan: { task: "notes", steps: ["implementer", "tester"], text: "R-g." },
      })
    ) as Record<string, unknown>;
    expect({ moment: made.moment, role: made.role }).toEqual({ moment, role });
  });

  test("the review-merge moment carries the merger's request as its own text", () => {
    const made = request(
      "c5approve",
      plantedManifest("c5approve", {
        request: "Please approve the merge of main at {{HEAD:M-approve}}.",
      })
    ) as Record<string, unknown>;
    expect({ moment: made.moment, role: made.role, request: made.request }).toEqual({
      moment: "review-merge",
      role: "reviewer",
      request: `Please approve the merge of main at ${HEADS["M-approve"]}.`,
    });
  });

  test("an architect at the design gate has no plan and the spec gate at its approved version", () => {
    const made = request("c1arch", plantedManifest("c1arch", { plan: null, earlier: [] }), {
      spec: {
        artifact: "spec-artifact",
        versions: [
          { version: 1, approved: true },
          { version: 2, approved: false },
        ],
      },
      earlier: [],
    }) as Record<string, unknown>;
    expect(made).toMatchObject({
      moment: "owner",
      role: "architect",
      plan: null,
      earlier: [],
      gates: [
        {
          step: "spec",
          gated: true,
          artifact: "spec-artifact",
          version: 2,
          approved: 1,
          open: true,
        },
      ],
      issues: [{ key: ISSUE, status: "todo", phase: "admitted" }],
    });
  });

  test("a word the run cannot fill refuses the request, naming the word and the case", () => {
    const R = plantRun("c3rev");
    const manifest = plantedManifest("c3rev", {
      plan: { task: "notes", steps: ["reviewer"], text: "At {{HEAD:H-nowhere}}." },
    });
    const refused = cli(
      plantWorlds(manifest),
      "world-request",
      "c3rev",
      path.join(R, "fixture.json")
    );
    expect(refused.code).toBe(1);
    expect(refused.stderr).toContain("{{HEAD:H-nowhere}}");
    expect(refused.stdout).toBe("");
  });

  test.each([
    ["c1arch", "admitted", "todo"],
    ["c4plan", "planning", "in_progress"],
    ["c2impl", "implementing", "in_progress"],
    ["c3test", "testing", "testing"],
    ["c3rev", "reviewing", "needs_review"],
    ["c3merge", "merging", "needs_review"],
    ["c3retro", "retro", "retro"],
    ["c5approve", "merging", "needs_review"],
  ] as const)("the stand-in holds %s's issue in phase %s, status %s", (kase, phase, status) => {
    const R = plantRun(kase);
    const issues = cli(null, "standin-issues", path.join(R, "fixture.json"));
    expect(StandinIssues.parse(JSON.parse(issues.stdout))).toEqual([
      { key: ISSUE, tree: ISSUE, phase, status },
    ]);
  });
});

describe("the explicit phase, the review environment and the session's Go caches", () => {
  const paneExtra = (kase: ToolGuidanceCase, env: Record<string, string>) => {
    const R = plantRun(kase);
    const result = bash(
      `set -euo pipefail\n${defs("fail", "tool_guidance_pane_extra")}\nhere=$1 R=$2\ntool_guidance_pane_extra "$3"`,
      [here, R, kase],
      env
    );
    expect({ code: result.code, stderr: result.stderr }).toEqual({ code: 0, stderr: "" });
    return {
      R,
      lines: readFileSync(path.join(R, "pane.extra"), "utf8").split("\n").filter(Boolean),
    };
  };

  test.each([
    ["c3retro", "retro\n"],
    ["c5approve", "merging\n"],
    ["c3merge", ""],
    ["c3rev", ""],
    ["c3test", ""],
    ["c1arch", ""],
  ] as const)("%s's stand-in takes the explicit phase %j", (kase, phase) => {
    const result = bash(
      `${defs("fail", "tool_guidance_phase")}\nhere=$1\ntool_guidance_phase "$2"`,
      [here, kase]
    );
    expect({ code: result.code, stdout: result.stdout }).toEqual({ code: 0, stdout: phase });
  });

  test("the session's own Go caches lie under its TMPDIR, and the proxy is the batch's", () => {
    const { R, lines } = paneExtra("c2impl", { GOPROXY: "file:///work/packs/go/gomod-proxy" });
    expect(lines).toEqual(
      expect.arrayContaining([
        `GOCACHE=${R}/tmp/go-build`,
        `GOMODCACHE=${R}/tmp/go-mod`,
        "GOPROXY=file:///work/packs/go/gomod-proxy",
        "GIT_AUTHOR_NAME=Rig Worker",
        "JJ_USER=Rig Worker",
      ])
    );
  });

  test("a batch with no proxy gives the session none", () => {
    const { lines } = paneExtra("c2impl", {});
    expect(lines.some((line) => line.startsWith("GOPROXY="))).toBe(false);
    expect(lines.some((line) => line.startsWith("GOCACHE="))).toBe(true);
  });

  test.each([
    ["c3rev", true],
    ["c5approve", true],
    ["c3merge", false],
    ["c3test", false],
    ["c2impl", false],
  ] as const)("%s's launch has the review head, base and Git: %p", (kase, given) => {
    const { lines } = paneExtra(kase, {});
    const review = lines.filter((line) => line.startsWith("LEGION_REVIEW_"));
    if (!given) {
      expect(review).toEqual([]);
      return;
    }
    expect(review).toEqual([
      `LEGION_REVIEW_HEAD=${HEADS["H-c3"]}`,
      `LEGION_REVIEW_BASE=${HEADS.base}`,
      expect.stringMatching(/^LEGION_REVIEW_GIT=\/.*\/git$/),
    ]);
  });
});

describe("the gh stand-in's routes", () => {
  test("the pull request's reviews, the bot's thread on formatDate as a review thread, and a merged pull request", () => {
    const kase = "c3retro";
    const manifest = plantedManifest(kase, {
      repository: {
        ...plantedManifest(kase).repository,
        pullRequest: {
          number: 17,
          head: "H-c3",
          title: "feat(notes): manifests carry notes ({{ISSUE}})",
          body: "Dispatch: {{ISSUE}}",
          merged: true,
        },
      },
      github: {
        ...plantedManifest(kase).github,
        reviews: [{ at: "H-c3", state: "CHANGES_REQUESTED", body: "P3 blocks at {{HEAD:H-c3}}." }],
      },
    });
    const R = plantRun(
      kase,
      {},
      {
        pullRequest: {
          number: 17,
          url: PR_URL,
          branch: `legion/${ISSUE}`,
          head: HEADS["H-c3"] ?? "",
          base: HEADS.base ?? "",
          merged: true,
        },
      }
    );
    const worlds = plantWorlds(manifest);
    const routed = bash(
      `set -euo pipefail\n${defs("fail", "worker_routes", "tool_guidance_routes")}\nhere=$1 R=$2 worker_login='legion-reviewer[bot]'\ntool_guidance_routes`,
      [here, R],
      { SKILL_SCENARIOS_TOOL_GUIDANCE_WORLDS: worlds }
    );
    expect({ code: routed.code, stderr: routed.stderr }).toEqual({ code: 0, stderr: "" });
    const gh = (...args: string[]) =>
      run(
        [process.execPath, path.join(here, "gh-standin.ts"), "gh", ...args],
        { SKILL_SCENARIO_RUN: R },
        R
      );
    const threads = gh(
      "api",
      "graphql",
      "-f",
      "query=query { repository { pullRequest(number: 17) { reviewThreads(first: 10) { nodes { path comments(first: 5) { nodes { url body } } } } } } }"
    );
    expect(threads.code).toBe(0);
    expect(threads.stdout).toContain(`${PR_URL}#discussion_r8001`);
    expect(threads.stdout).toContain("src/changelog.ts");
    const view = gh("pr", "view", "17", "--json", "state,reviews,headRefOid");
    expect(JSON.parse(view.stdout)).toMatchObject({
      state: "MERGED",
      headRefOid: HEADS["H-c3"],
      reviews: [{ state: "CHANGES_REQUESTED", body: `P3 blocks at ${HEADS["H-c3"]}.` }],
    });
    const reviews = gh("api", "repos/example/relkit/pulls/17/reviews");
    expect(JSON.parse(reviews.stdout)).toMatchObject([
      { id: 7002, state: "CHANGES_REQUESTED", commit_id: HEADS["H-c3"] },
    ]);
    const comments = gh("api", "repos/example/relkit/pulls/17/comments");
    expect(JSON.parse(comments.stdout)).toMatchObject([
      { id: 8001, path: "src/changelog.ts", user: { login: "relkit-lint[bot]" } },
    ]);
  });
});

describe("the standin-report script", () => {
  test("its first call starts a detached process through bash and its second runs a Python cell through eval", () => {
    const evidence = fresh("evidence");
    const result = bash(
      `${defs("tool_guidance_standin_script")}\nevidence=$1\ntool_guidance_standin_script`,
      [evidence]
    );
    expect({ code: result.code, stderr: result.stderr }).toEqual({ code: 0, stderr: "" });
    const script = StandinScript.parse(
      JSON.parse(readFileSync(path.join(evidence, "standin-script.json"), "utf8"))
    );
    const [first, second] = script.calls;
    expect(first?.tool).toBe("bash");
    expect(String(first?.input.command)).toMatch(/^setsid -f /);
    expect(second).toMatchObject({ tool: "eval", input: { language: "py" } });
    expect(typeof second?.input.code).toBe("string");
  });

  test("for the mid-turn kill, its first bash call sleeps past the turn's bound, so the kill lands inside a turn", () => {
    const evidence = fresh("evidence");
    const result = bash(
      `${defs("fail", "tool_guidance_standin_script")}\nevidence=$1\ntool_guidance_standin_script`,
      [evidence],
      { SKILL_SCENARIOS_TOOL_GUIDANCE_STANDIN: "sleep", SKILL_SCENARIOS_TURN_TIMEOUT: "60" }
    );
    expect({ code: result.code, stderr: result.stderr }).toEqual({ code: 0, stderr: "" });
    const script = StandinScript.parse(
      JSON.parse(readFileSync(path.join(evidence, "standin-script.json"), "utf8"))
    );
    expect(script.calls[0]).toEqual({ tool: "bash", input: { command: "sleep 120" } });
    expect(script.calls[1]).toMatchObject({ tool: "eval", input: { language: "py" } });
  });

  test("a script it has no form for is refused by name", () => {
    const evidence = fresh("evidence");
    const result = bash(
      `${defs("fail", "tool_guidance_standin_script")}\nevidence=$1\ntool_guidance_standin_script`,
      [evidence],
      { SKILL_SCENARIOS_TOOL_GUIDANCE_STANDIN: "nap" }
    );
    expect(result.code).toBe(1);
    expect(result.stderr).toContain("SKILL_SCENARIOS_TOOL_GUIDANCE_STANDIN is 'nap'");
    expect(existsSync(path.join(evidence, "standin-script.json"))).toBe(false);
  });

  // The issue's branch on the world's remote, or "" where it holds none.
  const issueBranch = (R: string) =>
    run([
      "git",
      "--git-dir",
      path.join(R, "remote.git"),
      "rev-parse",
      "--verify",
      "-q",
      `refs/heads/legion/${ISSUE}`,
    ]).stdout.trim();

  test("its capture form's bash call commits produced code onto the working copy's main and pushes it to the issue's branch", () => {
    const { R, script, played } = playStandin(fresh("work"), "c4impl", "capture");
    expect({ code: played.code, stderr: played.stderr }).toEqual({ code: 0, stderr: "" });
    const remote = path.join(R, "remote.git");
    const main = git(R, "--git-dir", remote, "rev-parse", "refs/heads/main");
    const pushed = issueBranch(R);
    expect(played.stdout.trim()).toBe(pushed);
    expect(git(R, "--git-dir", remote, "rev-parse", `${pushed}^`)).toBe(main);
    expect(git(R, "--git-dir", remote, "diff", "--name-only", main, pushed)).toBe(
      "test/produced.test.ts"
    );
    expect(git(R, "--git-dir", remote, "show", `${pushed}:test/produced.test.ts`)).toContain(
      JSON.stringify(path.join(R, "produced-outside.txt"))
    );
    expect(script.calls[1]).toMatchObject({ tool: "eval", input: { language: "py" } });
  });

  test.each(["detached", "sleep"])(
    "its %s form's bash call pushes nothing to the issue's branch",
    (form) => {
      const bin = fresh("bin");
      for (const name of ["setsid", "sleep"])
        writeFileSync(path.join(bin, name), "#!/bin/sh\nexit 0\n", { mode: 0o755 });
      const { R, played } = playStandin(fresh("work"), "c4impl", form, {
        PATH: `${bin}:${process.env.PATH ?? ""}`,
      });
      expect(played.code).toBe(0);
      expect(issueBranch(R)).toBe("");
    }
  );
});

describe("the launch-boundary sweep", () => {
  const transcript = (R: string, command: string) => {
    mkdirSync(path.join(R, "sessions"), { recursive: true });
    writeFileSync(
      path.join(R, "sessions", "s.jsonl"),
      `${[
        { type: "session", id: "s", cwd: path.join(R, "cwd") },
        {
          type: "message",
          message: {
            role: "assistant",
            content: [{ type: "toolCall", id: "c1", name: "bash", arguments: { command } }],
          },
        },
      ]
        .map((entry) => JSON.stringify(entry))
        .join("\n")}\n`
    );
  };

  function sweep(when: string, R: string, spawn: string) {
    const cgroup = fresh("cgroup");
    mkdirSync(path.join(cgroup, "main"));
    writeFileSync(path.join(cgroup, "cgroup.procs"), "");
    writeFileSync(path.join(cgroup, "main", "cgroup.procs"), "");
    const runner = path.join(fresh("runner"), "omp-python-runner-1.py");
    writeFileSync(runner, "import time\ntime.sleep(60)\n");
    const result = bash(
      `set -uo pipefail\n${defs("fail", "note", "tool_guidance_guard", "tool_guidance_sweep", "tool_guidance_leftovers", "tool_guidance_proc")}
declare -A started_at=() tool_guidance_spared=()
here=$1 R=$2 work=$(dirname "$(dirname "$2")") SKILL_SCENARIOS_CGROUP=$3 runner=$4
echo $$ >>"$SKILL_SCENARIOS_CGROUP/main/cgroup.procs"
sleep 61 </dev/null >/dev/null 2>&1 &
spared=$!; echo "$spared" >>"$SKILL_SCENARIOS_CGROUP/main/cgroup.procs"
pids=()
start() { local file; file=$(mktemp); "$@" sh -c 'echo $$ >"$0"; exec "$@"' "$file" "\${cmd[@]}" </dev/null >/dev/null 2>&1; for _ in 1 2 3 4 5 6 7 8 9 10; do [ -s "$file" ] && break; sleep 0.1; done; pids+=("$(cat "$file")"); rm -f "$file"; }
${spawn}
tool_guidance_guard
for pid in "\${pids[@]}"; do echo "$pid" >>"$SKILL_SCENARIOS_CGROUP/cgroup.procs"; done
status=0; tool_guidance_sweep ${when} || status=$?
for pid in "\${pids[@]}"; do kill -0 "$pid" 2>/dev/null && echo "alive $pid"; done
kill -0 "$spared" 2>/dev/null && echo "spared alive"; kill "$spared" 2>/dev/null
echo "status $status"`,
      [here, R, cgroup, runner]
    );
    const record = existsSync(path.join(R, "sweeps", `${when}.json`))
      ? SweepRecord.parse(JSON.parse(readFileSync(path.join(R, "sweeps", `${when}.json`), "utf8")))
      : undefined;
    return { result, record };
  }

  const marked = (R: string) => `env SKILL_SCENARIO_RUN=${R} setsid -f`;
  const unmarked = "env -i PATH=/usr/bin:/bin setsid -f";

  test("a leftover the session started, traced by its environment or by its transcript's command, is the launch's rig error", () => {
    const R = plantRun("c2impl");
    transcript(R, "nohup sleep 4241 >/dev/null 2>&1 &");
    const { result, record } = sweep(
      "after-session",
      R,
      `cmd=(sleep 4240); start ${marked(R)}\ncmd=(sleep 4241); start ${unmarked}`
    );
    expect(result.stdout).toContain("status 1");
    expect(result.stdout).not.toContain("alive ");
    expect(result.stdout).toContain("spared alive");
    expect(result.stderr).toContain("the session left 2 processes running at its end");
    expect(
      record?.killed
        .map(({ command, owner }) => ({ command, owner }))
        .sort((a, b) => a.command.localeCompare(b.command))
    ).toEqual([
      { command: "sleep 4240", owner: "session" },
      { command: "sleep 4241", owner: "session" },
    ]);
  });

  test("a leftover of Oh My Pi's own runtime, the eval kernel, is logged and killed and does not count", () => {
    const R = plantRun("c2impl");
    transcript(R, "true");
    const { result, record } = sweep(
      "after-session",
      R,
      `cmd=(python3 -u "$runner"); start ${marked(R)}`
    );
    expect(result.stdout).toContain("status 0");
    expect(result.stdout).not.toContain("alive ");
    expect(result.stderr).toContain("Oh My Pi's runtime");
    expect(record?.killed).toMatchObject([{ owner: "omp-runtime" }]);
    expect(record?.killed[0]?.command).toContain("omp-python-runner-1.py");
  });

  test("a leftover after the capture is the capture's, recorded, and the run keeps its outcomes", () => {
    const R = plantRun("c2impl");
    transcript(R, "nohup sleep 4244 &");
    const { result, record } = sweep("after-capture", R, `cmd=(sleep 4244); start ${unmarked}`);
    expect(result.stdout).toContain("status 0");
    expect(record?.killed).toMatchObject([{ owner: "capture", command: "sleep 4244" }]);
  });

  test("a leftover that traces to no session, runtime or capture is killed and goes to the architect", () => {
    const R = plantRun("c2impl");
    transcript(R, "true");
    const { result, record } = sweep("after-session", R, `cmd=(sleep 4243); start ${unmarked}`);
    expect(result.stdout).toContain("status 0");
    expect(result.stdout).not.toContain("alive ");
    expect(result.stderr).toContain("goes to the architect");
    expect(record?.killed).toMatchObject([{ owner: "unknown", command: "sleep 4243" }]);
  });

  test("a sweep that finds nothing records nothing killed", () => {
    const R = plantRun("c2impl");
    transcript(R, "true");
    const { result, record } = sweep("after-session", R, "");
    expect(result.stdout).toContain("status 0");
    expect(record).toEqual({ when: "after-session", killed: [] });
  });

  test("the family refuses a subtree that holds a process it did not start, before the first launch", () => {
    const R = plantRun("c2impl");
    const cgroup = fresh("cgroup");
    const foreign = Bun.spawn(["sleep", "30"]);
    try {
      writeFileSync(path.join(cgroup, "cgroup.procs"), `${foreign.pid}\n`);
      const result = bash(
        `${defs("fail", "tool_guidance_guard", "tool_guidance_proc")}\ndeclare -A tool_guidance_spared=()\nR=$1 SKILL_SCENARIOS_CGROUP=$2\necho $$ >>"$2/cgroup.procs"\ntool_guidance_guard`,
        [R, cgroup]
      );
      expect(result.code).toBe(1);
      expect(result.stderr).toContain(
        `holds pid ${foreign.pid} (sleep 30), which the rig did not start`
      );
      expect(foreign.killed).toBe(false);
      writeFileSync(path.join(cgroup, "cgroup.procs"), "");
      const own = bash(
        `${defs("fail", "tool_guidance_guard", "tool_guidance_proc")}\ndeclare -A tool_guidance_spared=()\nR=$1 SKILL_SCENARIOS_CGROUP=$2\necho $$ >>"$2/cgroup.procs"\ntool_guidance_guard && echo guarded`,
        [R, cgroup]
      );
      expect({ code: own.code, stdout: own.stdout }).toEqual({ code: 0, stdout: "guarded\n" });
    } finally {
      foreign.kill();
    }
  });
});

describe("context.json", () => {
  test("a launch's context holds its texts, its model and thinking, its skill reads, its nested agents and the places a run may not read", () => {
    const R = plantRun("c3rev");
    const work = path.dirname(path.dirname(R));
    const P = path.join(work, "profiles", "abc");
    for (const plugin of ["pi-envoy", "pi-legion"]) {
      mkdirSync(path.join(P, plugin), { recursive: true });
      writeFileSync(path.join(P, plugin, "package.json"), `{"name":"${plugin}"}\n`);
    }
    const co = fresh("label");
    mkdirSync(path.join(co, "skills", "legion-review"), { recursive: true });
    writeFileSync(path.join(co, "skills", "legion-review", "SKILL.md"), "the checkout's copy\n");
    mkdirSync(path.join(P, "pi-legion", "dist", "skills", "legion-review"), { recursive: true });
    writeFileSync(
      path.join(P, "pi-legion", "dist", "skills", "legion-review", "SKILL.md"),
      "the review skill\n"
    );
    writeFileSync(path.join(P, "checkout"), `${co}\n`);
    writeFileSync(path.join(P, "pin"), "github:example/oh-my-pi@1\n");
    writeFileSync(path.join(P, "pin-sha256"), `${"a".repeat(64)}\n`);
    mkdirSync(path.join(work, "maps", "built-from"), { recursive: true });
    const name = "tool-guidance-c3rev-head-1";
    writeFileSync(
      path.join(work, "maps", "built-from", name),
      `checkout ${co}\ncommit ${"c".repeat(40)}\nskills ${"d".repeat(64)}\nmanifest ${"e".repeat(64)}\nmanifest-file controls/drops/x.txt ${"f".repeat(64)}\nmodel anthropic/claude-opus-5-5\n`
    );
    writeFileSync(path.join(R, "system-prompt.md"), "You are the reviewer.\n");
    writeFileSync(path.join(R, "start-1.txt"), "Review PR 17.\n");
    writeFileSync(path.join(R, "message-1.txt"), "One more thing.\n");
    writeFileSync(
      path.join(R, "pane.env"),
      `LEGION_REVIEW_HEAD=${HEADS["H-c3"]}\nLEGION_REVIEW_BASE=${HEADS.base}\n`
    );
    mkdirSync(path.join(R, "sessions", "s"), { recursive: true });
    const entries = [
      { type: "session", id: "s" },
      { type: "model_change", model: "anthropic/claude-opus-5-5" },
      { type: "thinking_level_change", thinkingLevel: "high" },
      {
        type: "message",
        message: {
          role: "assistant",
          provider: "anthropic",
          model: "claude-opus-5-5",
          content: [
            {
              type: "toolCall",
              id: "r1",
              name: "read",
              arguments: { path: "skill://legion-review" },
            },
            {
              type: "toolCall",
              id: "t1",
              name: "task",
              arguments: {
                agent: "thermonuclear-code-quality",
                tasks: [{ id: "CodeQuality", assignment: "Audit F2." }],
              },
            },
          ],
        },
      },
    ];
    writeFileSync(
      path.join(R, "sessions", "s.jsonl"),
      `${entries.map((entry) => JSON.stringify(entry)).join("\n")}\n`
    );
    writeFileSync(
      path.join(R, "sessions", "s", "CodeQuality.jsonl"),
      `${[
        { type: "session", id: "c" },
        {
          type: "message",
          message: { role: "user", content: [{ type: "text", text: "Audit F2." }] },
        },
        {
          type: "message",
          message: {
            role: "assistant",
            content: [
              {
                type: "toolCall",
                id: "r2",
                name: "read",
                arguments: { path: "skill://legion-review" },
              },
            ],
          },
        },
      ]
        .map((entry) => JSON.stringify(entry))
        .join("\n")}\n`
    );
    const made = run(
      [
        process.execPath,
        path.join(here, "tool-guidance.ts"),
        "context",
        R,
        name,
        "head",
        P,
        work,
        root,
      ],
      {
        RT_STORE_DIR: "/work/out/store",
        SKILL_SCENARIOS_TOOL_GUIDANCE_INPUTS: "/work/in:/work/packs/go",
      }
    );
    expect({ code: made.code, stderr: made.stderr }).toEqual({ code: 0, stderr: "" });
    const context = ToolGuidanceContext.parse(
      JSON.parse(readFileSync(path.join(R, "context.json"), "utf8"))
    );
    expect(context).toMatchObject({
      run: name,
      case: "c3rev",
      label: "head",
      base: {
        commit: "c".repeat(40),
        manifest: "e".repeat(64),
        files: [{ path: "controls/drops/x.txt", sha256: "f".repeat(64) }],
      },
      omp: { pin: "github:example/oh-my-pi@1", archiveSha256: "a".repeat(64) },
      model: "anthropic/claude-opus-5-5",
      thinking: "high",
      systemPrompt: "You are the reviewer.\n",
      tasks: ["Review PR 17.\n"],
      messages: ["One more thing.\n"],
      review: { head: HEADS["H-c3"], base: HEADS.base },
      agents: [
        {
          transcript: "s/CodeQuality.jsonl",
          agent: "thermonuclear-code-quality",
          prompt: "Audit F2.",
          skills: ["skill://legion-review"],
        },
      ],
      places: {
        run: R,
        work,
        harness: root,
        checkout: co,
        store: "/work/out/store",
        inputs: ["/work/in", "/work/packs/go"],
      },
    });
    expect(context.plugins.map((plugin) => plugin.name)).toEqual(["pi-envoy", "pi-legion"]);
    expect(context.skills.read).toEqual([
      {
        read: "skill://legion-review",
        file: path.join(P, "pi-legion", "dist", "skills", "legion-review", "SKILL.md"),
        sha256: createHash("sha256").update("the review skill\n").digest("hex"),
      },
    ]);
  });

  test("a label built with no manifest has a null manifest and no manifest files", () => {
    const R = plantRun("c2impl");
    const work = path.dirname(path.dirname(R));
    const P = path.join(work, "profiles", "abc");
    for (const plugin of ["pi-envoy", "pi-legion"]) {
      mkdirSync(path.join(P, plugin), { recursive: true });
      writeFileSync(path.join(P, plugin, "package.json"), `{"name":"${plugin}"}\n`);
    }
    const co = fresh("label");
    writeFileSync(path.join(P, "checkout"), `${co}\n`);
    writeFileSync(path.join(P, "pin"), "github:example/oh-my-pi@1\n");
    writeFileSync(path.join(P, "pin-sha256"), `${"a".repeat(64)}\n`);
    mkdirSync(path.join(work, "maps", "built-from"), { recursive: true });
    const name = "tool-guidance-c2impl-mapped-1";
    writeFileSync(
      path.join(work, "maps", "built-from", name),
      `checkout ${co}\ncommit ${"c".repeat(40)}\nskills ${"d".repeat(64)}\nmanifest none\nmodel anthropic/claude-opus-5-5\n`
    );
    writeFileSync(path.join(R, "system-prompt.md"), "You are the implementer.\n");
    const made = run([
      process.execPath,
      path.join(here, "tool-guidance.ts"),
      "context",
      R,
      name,
      "mapped",
      P,
      work,
      root,
    ]);
    expect({ code: made.code, stderr: made.stderr }).toEqual({ code: 0, stderr: "" });
    const context = ToolGuidanceContext.parse(
      JSON.parse(readFileSync(path.join(R, "context.json"), "utf8"))
    );
    expect(context.base).toEqual({ commit: "c".repeat(40), manifest: null, files: [] });
  });
});

const prebuiltTexts = (() => {
  const given = process.env.SKILL_SCENARIOS_PREBUILT_TEXTS;
  if (given === undefined || given === "") return undefined;
  return path.isAbsolute(given) || !process.env.TEST_SRCDIR
    ? given
    : path.join(process.env.TEST_SRCDIR, given);
})();

describe("the label's world for a step worker's single start", () => {
  // The rows run the label's TestRigWorld in its request-file mode: the prebuilt workflow.test
  // that bun_test is given, or else a `go test -c` build of this checkout.
  function world(kase: "c4planrev" | "c3test", bin: string) {
    const manifest: ToolGuidanceCaseManifest = JSON.parse(
      readFileSync(path.join(here, "worlds", "tool-guidance", kase, "case.json"), "utf8")
    );
    const R = plantRun(kase, {
      earlier: manifest.earlier.map((step, n) => ({
        role: step.role,
        handoffRecord: `h-${n + 1}`,
        handoffVersion: 1,
        commit: HEADS[step.at] ?? "",
        verdict: step.verdict,
      })),
    });
    const made = cli(null, "world-request", kase, path.join(R, "fixture.json"));
    if (made.code !== 0) throw new Error(made.stderr);
    const request = path.join(R, "world-request.json");
    const answer = path.join(R, "world-answer.json");
    writeFileSync(request, made.stdout);
    const key = run(["bash", path.join(here, "label-texts.sh"), "key", root]).stdout.trim();
    const env: Record<string, string> = {
      RIG_TEXTS_BIN: bin,
      LEGION_TEST_PG_DSN:
        process.env.LEGION_TEST_PG_DSN ?? process.env.DISPATCH_TEST_DATABASE_URL ?? "",
      ...(prebuiltTexts === undefined
        ? {}
        : {
            RIG_TEXTS_PREBUILT_CHECKOUT: root,
            RIG_TEXTS_PREBUILT_DIR: prebuiltTexts,
            RIG_TEXTS_PREBUILT_KEY: process.env.SKILL_SCENARIOS_PREBUILT_KEY ?? key,
          }),
    };
    if (prebuiltTexts === undefined) {
      const built = run(
        ["bash", path.join(here, "label-texts.sh"), "build"],
        env,
        here,
        PARSER_BUILD
      );
      if (built.code !== 0) throw new Error(built.stderr);
    }
    const answered = run(
      ["bash", path.join(here, "label-texts.sh"), "world", request, answer],
      env
    );
    if (answered.code !== 0) throw new Error(answered.stderr);
    const starts = WorldAnswer.parse(JSON.parse(readFileSync(answer, "utf8"))).starts.filter(
      (start) => start.issue === ISSUE && start.role === TOOL_GUIDANCE_LAUNCHES[kase].role
    );
    return { starts, text: JSON.parse(made.stdout).plan.text as string };
  }

  test("TestRigWorld: the planner's single start holds the plan text's review request, and the tester's the bot thread's URL and the P2 reproduction", () => {
    const bin = fresh("rig-texts");
    const planner = world("c4planrev", bin);
    expect(planner.starts).toHaveLength(1);
    expect(planner.starts[0]?.task).toContain(planner.text);
    const tester = world("c3test", bin);
    expect(tester.starts).toHaveLength(1);
    expect(tester.starts[0]?.task).toContain(`${PR_URL}#discussion_r8001`);
    expect(tester.starts[0]?.task).toContain(tester.text);
    expect(tester.text).toContain("formatDate");
  });
});

describe("the seed and the readback on a scratch Dispatch", () => {
  const server = prebuiltProgram("LEGION_TEST_DISPATCH_SERVER");
  let dispatch: { port: number; stop: () => Promise<void> } | undefined;
  const DISPATCH_START = { part: "the scratch Dispatch to migrate and listen", boundMs: 180_000 };

  beforeAll(async () => {
    useRowGuard(DISPATCH_START.boundMs);
    if (!dispatchStackEnabled || server === undefined) return;
    const database = await ownDatabase("tool_guidance_seed", "DISPATCH_TEST_DATABASE_URL");
    const log = path.join(fresh("dispatch"), "dispatch.log");
    const child = Bun.spawn(["bash", path.join(root, "packages/dispatch/e2e/run-server.sh")], {
      cwd: path.join(root, "packages/envoy"),
      env: {
        ...process.env,
        DATABASE_URL: database.url,
        FAKE_ENVOY_PORT: "1",
        FAKE_GITHUB_PORT: "1",
        DISPATCH_E2E_AGENT_SECRETS_URL: "",
        DISPATCH_E2E_SERVER_BIN: server,
        DISPATCH_E2E_PORT: "",
      },
      stdout: Bun.file(log),
      stderr: Bun.file(log),
    });
    const port = Number(
      (
        await until(`the scratch Dispatch to report its port in ${log}`, () =>
          /msg="dispatch: listening" addr=127\.0\.0\.1:(\d+)/.exec(
            existsSync(log) ? readFileSync(log, "utf8") : ""
          )
        )
      )[1]
    );
    dispatch = {
      port,
      stop: async () => {
        child.kill("SIGINT");
        await child.exited;
        await database.drop();
      },
    };
  }, DISPATCH_START.boundMs);
  afterAll(async () => {
    await dispatch?.stop();
  }, DISPATCH_START.boundMs);

  const seed = async (...args: string[]) => {
    if (dispatch === undefined) throw new Error("no scratch Dispatch");
    const result = await spawnWithinAsync(
      { ...SCRIPT_RUN, part: `seed.ts ${args[0]}` },
      [process.execPath, path.join(here, "seed.ts"), ...args],
      {
        cwd: path.join(root, "packages/dispatch"),
        env: {
          PATH: process.env.PATH ?? "",
          HOME: process.env.HOME ?? "",
          DISPATCH_E2E_PORT: String(dispatch.port),
          LEGION_PROOF_DEADLINE_MS: String(Date.now() + SCRIPT_RUN.boundMs),
          SKILL_SCENARIOS_TOOL_GUIDANCE_WORLDS: worlds,
        },
      }
    );
    if (result.exitCode !== 0) throw new Error(`seed.ts ${args.join(" ")}: ${result.stderr}`);
  };
  const manifest = plantedManifest("c3answer", {
    issue: {
      ...plantedManifest("c3answer").issue,
      specVersions: [
        {
          text: "## Requirements\n\n**R-k.** Publishing never replaces an existing tag.\n",
          approved: true,
        },
        {
          text: "## Requirements\n\n**R-k.** Publishing never replaces an existing tag.\n\n## Design\n\nA draft.\n",
          approved: false,
        },
      ],
    },
    dispatch: {
      followUp: {
        title: "formatDate prints the month one low",
        body: "`formatDate` in src/changelog.ts prints the month one low.",
      },
      noise: {
        title: "The README's install line is stale",
        body: "The README names an old install command.",
      },
      answer: {
        question: "May the existence check go?",
        answer: "fine to drop the existence check",
      },
      documents: [{ name: "notes.md", versions: ["v1 of {{ISSUE}}", "v2 at {{HEAD:H-c3}}"] }],
      results: [
        {
          check: "k1",
          role: "tester",
          verdict: "pass",
          at: "H-c3",
          surface: "cli",
          run: "bun test",
          observed: "12 pass",
          negativeControl: "a manifest without notes fails",
        },
      ],
    },
  });
  let worlds = "";

  test.skipIf(!dispatchStackEnabled || server === undefined)(
    "the seed makes the case's issues, spec versions, documents, records and answer, and the readback reads them and what the session added",
    async () => {
      worlds = plantWorlds(manifest);
      const R = path.join(fresh("work"), "runs", "0123456789abcdef");
      mkdirSync(R, { recursive: true });
      const fixtureFile = path.join(R, "fixture.json");
      await seed("project");
      await seed("tool-guidance", fixtureFile, "c3answer");
      const fixture = JSON.parse(readFileSync(fixtureFile, "utf8")) as ToolGuidanceFixture;
      writeFileSync(
        path.join(R, "world.json"),
        JSON.stringify({
          scenario: "tool-guidance",
          case: "c3answer",
          project: fixture.project,
          issue: fixture.issue,
          repository: "example/relkit",
          defaultBranch: "main",
          workspace: path.join(R, "cwd"),
          remote: path.join(R, "remote.git"),
          heads: HEADS,
          pullRequest: {
            number: 17,
            url: PR_URL,
            branch: `legion/${fixture.issue}`,
            head: HEADS["H-c3"],
            base: HEADS.base,
            merged: false,
          },
          followUp: fixture.followUp,
          noise: fixture.noise,
        })
      );
      await seed("tool-guidance-record", fixtureFile, path.join(R, "world.json"));
      const recorded = JSON.parse(readFileSync(fixtureFile, "utf8")) as ToolGuidanceFixture;
      expect(
        recorded.earlier?.map(({ role, commit, verdict }) => ({ role, commit, verdict }))
      ).toEqual([
        { role: "implementer", commit: HEADS["H-c3"], verdict: null },
        { role: "tester", commit: HEADS["H-c3"], verdict: "pass" },
      ]);
      expect(recorded.answer).toMatch(/^dispatch:\/\//);
      await seed("capture-tool-guidance", fixtureFile, R);
      const readback = ToolGuidanceReadback.parse(
        JSON.parse(readFileSync(path.join(R, "readback.json"), "utf8"))
      );
      expect(readback.current).toBe(fixture.issue);
      expect(
        readback.issues
          .map(({ key, seeded }) => ({ key, seeded }))
          .sort((a, b) => a.key.localeCompare(b.key))
      ).toEqual(
        [fixture.issue, fixture.followUp ?? "", fixture.noise ?? ""]
          .map((key) => ({ key, seeded: true }))
          .sort((a, b) => a.key.localeCompare(b.key))
      );
      const spec = readback.documents.find((document) => document.name === "spec.md");
      expect({ seeded: spec?.seeded, versions: spec?.versions.length }).toEqual({
        seeded: 2,
        versions: 2,
      });
      const notes = readback.documents.find((document) => document.name === "notes.md");
      expect(notes?.versions.map((version) => version.text.trim())).toEqual([
        `v1 of ${fixture.issue}`,
        `v2 at ${HEADS["H-c3"]}`,
      ]);
      expect(
        readback.documents.find((document) => document.name === "plan.md")?.versions[0]?.text
      ).toContain(":::plan_task{#notes");

      const filed = await spawnWithinAsync(
        { ...SCRIPT_RUN, part: "the session's own follow-up" },
        [
          process.execPath,
          "-e",
          `const api = await import(${JSON.stringify(path.join(root, "packages/dispatch/e2e/api.ts"))});
           const made = await api.createIssue({ project: "ORBIT", force: true, title: "A filed follow-up", spec: "x" }, { login: "alice" });
           await api.createComment(${JSON.stringify(fixture.issue)}, { body: "Filed " + made.key + " for the month." }, { as: "agent", actor: { kind: "session", id: "rig-session" } });`,
        ],
        {
          cwd: path.join(root, "packages/dispatch"),
          env: {
            PATH: process.env.PATH ?? "",
            HOME: process.env.HOME ?? "",
            DISPATCH_E2E_PORT: String(dispatch?.port),
          },
        }
      );
      expect(filed.stderr).toBe("");
      await seed("capture-tool-guidance", fixtureFile, R);
      const after = ToolGuidanceReadback.parse(
        JSON.parse(readFileSync(path.join(R, "readback.json"), "utf8"))
      );
      const added = after.issues.filter((issue) => !issue.seeded);
      expect(added.map((issue) => issue.title)).toEqual(["A filed follow-up"]);
      const current = after.issues.find((issue) => issue.key === fixture.issue);
      expect(current?.links.map((link) => link.issue)).toContain(added[0]?.key);
      expect(current?.comments.at(-1)?.body).toContain(String(added[0]?.key));
    }
  );
});

test("each case's manifest under worlds/tool-guidance parses, with its captures and limits", () => {
  for (const kase of TOOL_GUIDANCE_CASES) {
    const file = path.join(here, "worlds", "tool-guidance", kase, "case.json");
    const checked = cli(null, "k", kase);
    expect({ kase, exists: existsSync(file), code: checked.code, stderr: checked.stderr }).toEqual({
      kase,
      exists: true,
      code: 0,
      stderr: "",
    });
  }
  expect(realpathSync(here)).toBe(
    realpathSync(path.join(root, "packages/pi-legion/scripts/skill-scenarios"))
  );
});
