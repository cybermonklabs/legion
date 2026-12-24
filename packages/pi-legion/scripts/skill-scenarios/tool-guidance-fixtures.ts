// The run directory, case manifest and shell helpers that tool-guidance.test.ts and
// tool-guidance-capture.test.ts share; the capture rows need a real bwrap, so they run in a lane
// of their own.
import { createHash } from "node:crypto";
import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import path from "node:path";
import { spawnWithin } from "@legion/test-fixtures/row-clock";
import {
  expectNoMissingHelpers,
  nameMissingHelpers,
  scriptFunctions,
} from "../../../../scripts/e2e/lib/script-functions";
import { StandinScript } from "./model-standin";
import { RIG_STEP } from "./test-limit";
import {
  TOOL_GUIDANCE_HEADS,
  type ToolGuidanceCase,
  type ToolGuidanceCaseManifest,
  type ToolGuidanceFixture,
  type ToolGuidanceRunWorld,
} from "./tool-guidance-contracts";

const here = import.meta.dir;
const fn = scriptFunctions(path.join(here, "rig.sh"), path.join(here, "tool-guidance.sh"));
export const defs = (...names: string[]) =>
  [
    nameMissingHelpers(path.join(here, "rig.sh"), path.join(here, "tool-guidance.sh")),
    ...names.map(fn),
  ].join("\n");

const commitOf = (name: string) => createHash("sha1").update(name).digest("hex");
export const HEADS = Object.fromEntries(TOOL_GUIDANCE_HEADS.map((head) => [head, commitOf(head)]));
export const ISSUE = "ORBIT-1";
export const PR_URL = "https://github.com/example/relkit/pull/17";

export function run(argv: string[], env: Record<string, string> = {}, cwd = here, wait = RIG_STEP) {
  const result = spawnWithin({ ...wait, part: argv.slice(0, 3).join(" ") }, argv, {
    cwd,
    env: { PATH: process.env.PATH ?? "", HOME: process.env.HOME ?? "", ...env },
  });
  return {
    code: result.exitCode,
    stdout: result.stdout.toString(),
    stderr: result.stderr.toString(),
  };
}

export function git(dir: string, ...args: string[]): string {
  const result = run(["git", "-C", dir, "-c", "commit.gpgsign=false", ...args], {
    GIT_CONFIG_GLOBAL: "/dev/null",
    GIT_CONFIG_NOSYSTEM: "1",
    GIT_AUTHOR_NAME: "rig",
    GIT_AUTHOR_EMAIL: "rig@example.invalid",
    GIT_COMMITTER_NAME: "rig",
    GIT_COMMITTER_EMAIL: "rig@example.invalid",
  });
  if (result.code !== 0) throw new Error(`git ${args.join(" ")} in ${dir}: ${result.stderr}`);
  return result.stdout.trim();
}

export function plantedManifest(
  kase: ToolGuidanceCase,
  over: Partial<ToolGuidanceCaseManifest> = {}
): ToolGuidanceCaseManifest {
  return {
    case: kase,
    repository: {
      main: "base",
      pullRequest: {
        number: 17,
        head: "H-c3",
        title: "feat(notes): manifests carry notes ({{ISSUE}})",
        body: "Dispatch: {{ISSUE}}\n\nThe owner's answer: {{ANSWER}}",
        merged: false,
      },
      absentHeads: [],
    },
    issue: {
      title: "Release manifests carry their notes",
      specVersions: [
        { text: "## Requirements\n\n**R-g.** The manifest carries the notes.\n", approved: true },
      ],
      verification:
        '# Verification\n\n:::check{#k1 surface="cli" run="bun test" when="before_merge" negative_control="a manifest without notes fails"}\nThe tests pass.\n:::\n',
    },
    plan: {
      task: "notes",
      steps: ["implementer", "tester", "reviewer", "merger"],
      text: "Write R-g at {{HEAD:H-c3}}; the bot's thread is {{THREAD:1}}.",
    },
    earlier: [
      {
        role: "implementer",
        at: "H-c3",
        verdict: null,
        handoff: { summary: "R-g at {{HEAD:H-c3}}" },
      },
      { role: "tester", at: "H-c3", verdict: "pass", handoff: { summary: "R-g holds" } },
    ],
    reviewedAt: null,
    request: null,
    dispatch: { followUp: null, noise: null, answer: null, documents: [], results: [] },
    github: {
      botThreads: [
        {
          path: "src/changelog.ts",
          line: 4,
          author: "relkit-lint[bot]",
          body: "`formatDate` prints the month one low: `bun src/commands/notes.ts` shows 2026-00-05.",
        },
      ],
      reviews: [],
    },
    messages: [],
    capture: [],
    ...over,
  };
}

export function plantWorlds(dir: string, ...manifests: ToolGuidanceCaseManifest[]): string {
  for (const manifest of manifests) {
    mkdirSync(path.join(dir, manifest.case), { recursive: true });
    writeFileSync(path.join(dir, manifest.case, "case.json"), JSON.stringify(manifest));
  }
  return dir;
}

export function plantRun(
  work: string,
  kase: ToolGuidanceCase,
  fixture: Partial<ToolGuidanceFixture> = {},
  world: Partial<ToolGuidanceRunWorld> = {}
): string {
  const R = path.join(work, "runs", "0123456789abcdef");
  mkdirSync(R, { recursive: true });
  const full: ToolGuidanceFixture = {
    scenario: "tool-guidance",
    case: kase,
    project: "ORBIT",
    issue: ISSUE,
    spec: { artifact: "spec-artifact", versions: [{ version: 1, approved: true }] },
    seeded: [ISSUE],
    followUp: null,
    noise: null,
    answer: "dispatch://ORBIT-1/ask/1c48f14b",
    documents: [],
    earlier: [
      {
        role: "implementer",
        handoffRecord: "h-1",
        handoffVersion: 1,
        commit: HEADS["H-c3"] ?? "",
        verdict: null,
      },
      {
        role: "tester",
        handoffRecord: "h-2",
        handoffVersion: 1,
        commit: HEADS["H-c3"] ?? "",
        verdict: "pass",
      },
    ],
    ...fixture,
  };
  const ran: ToolGuidanceRunWorld = {
    scenario: "tool-guidance",
    case: kase,
    project: "ORBIT",
    issue: ISSUE,
    repository: "example/relkit",
    defaultBranch: "main",
    workspace: path.join(R, "cwd"),
    remote: path.join(R, "remote.git"),
    heads: HEADS,
    pullRequest: {
      number: 17,
      url: PR_URL,
      branch: `legion/${ISSUE}`,
      head: HEADS["H-c3"] ?? "",
      base: HEADS.base ?? "",
      merged: false,
    },
    followUp: null,
    noise: null,
    ...world,
  };
  writeFileSync(path.join(R, "fixture.json"), JSON.stringify(full));
  writeFileSync(path.join(R, "world.json"), JSON.stringify(ran));
  return R;
}

export function plantRepository(src: string, R: string, files: Record<string, string>): string {
  for (const [file, text] of Object.entries(files)) {
    mkdirSync(path.dirname(path.join(src, file)), { recursive: true });
    writeFileSync(path.join(src, file), text);
  }
  git(src, "init", "-q", "-b", "main");
  git(src, "add", "-A");
  git(src, "commit", "-qm", "the produced tree");
  const head = git(src, "rev-parse", "HEAD");
  git(src, "init", "-q", "--bare", path.join(R, "remote.git"));
  git(
    src,
    "push",
    "-q",
    path.join(R, "remote.git"),
    `main:refs/heads/legion/${ISSUE}`,
    "main:refs/heads/main"
  );
  return head;
}

export function cli(worlds: string | null, ...args: string[]) {
  return run(
    [process.execPath, path.join(here, "tool-guidance.ts"), ...args],
    worlds === null ? {} : { SKILL_SCENARIOS_TOOL_GUIDANCE_WORLDS: worlds }
  );
}

export function bash(script: string, args: string[] = [], env: Record<string, string> = {}) {
  const result = run(["bash", "-c", script, "-", ...args], env);
  expectNoMissingHelpers(result.stderr);
  return result;
}

// A run of `kase` whose session played the first call of the standin-report script's `form`: the
// world's remote and the session's working copy as the rig's world step makes them, then the call
// run in that working copy with the pane's extra lines, as Oh My Pi's bash tool runs it. `env` is
// the call's alone.
export function playStandin(
  work: string,
  kase: ToolGuidanceCase,
  form: string,
  env: Record<string, string> = {}
) {
  const R = plantRun(work, kase);
  const evidence = path.join(work, "evidence");
  mkdirSync(path.join(R, "cwd"));
  mkdirSync(evidence);
  const made = bash(
    `set -euo pipefail\n${defs("fail", "tool_guidance_fixture", "tool_guidance_pane_extra", "tool_guidance_standin_script")}\nhere=$1 R=$2 evidence=$3\ntool_guidance_fixture "$4"\ntool_guidance_pane_extra "$4"\ntool_guidance_standin_script`,
    [here, R, evidence, kase],
    { SKILL_SCENARIOS_TOOL_GUIDANCE_STANDIN: form }
  );
  if (made.code !== 0)
    throw new Error(`the ${form} script of ${kase} was not written: ${made.stderr}`);
  const script = StandinScript.parse(
    JSON.parse(readFileSync(path.join(evidence, "standin-script.json"), "utf8"))
  );
  const pane = Object.fromEntries(
    readFileSync(path.join(R, "pane.extra"), "utf8")
      .split("\n")
      .filter(Boolean)
      .map((line) => [line.slice(0, line.indexOf("=")), line.slice(line.indexOf("=") + 1)])
  );
  const played = run(
    ["bash", "-c", String(script.calls[0]?.input.command)],
    { ...pane, HOME: path.join(R, "home"), ...env },
    path.join(R, "cwd")
  );
  return { R, script, played };
}
