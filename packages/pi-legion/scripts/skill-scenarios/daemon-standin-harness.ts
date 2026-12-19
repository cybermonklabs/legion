// What daemon-standin.test.ts and daemon-standin-plan.test.ts share: starting daemon-standin.ts as
// the rig runs it, on a port of its own, and reading what it answered and logged; its claim and
// grant; and a planted label checkout. It holds no state: each test file keeps its own directories.
import { expect } from "bun:test";
import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import path from "node:path";
import { daemonContract } from "@legion/contracts/daemon-contract";
import {
  LegionControllerRegisterResponse,
  type LegionControllerRegistration,
  LegionGrantResponse,
  LegionRegisterResponse,
  type LegionRegistration,
} from "@legion/contracts/legion-api";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import type { Subprocess } from "bun";
import pkg from "../../package.json";
import { RIG_WORLD } from "./rig-world";
import { StandinLogLine } from "./scored-runs-contracts";

const STANDIN = path.join(import.meta.dir, "daemon-standin.ts");
/** The contract this checkout's plugin speaks, as the stand-in computes it without `--label`. */
export const OWN_CONTRACT = daemonContract(pkg, import.meta.dir);

/** A Legion project token: lower-case letters and digits (`isLegionProjectToken`). */
export const PROJECT = "skillsstandin";
/** The repository and default branch the stand-in's state puts every issue on: its seventh and
 *  eighth words, the rig's world (rig-world.json), which the pane's addressing reads too. */
export const REPOSITORY = RIG_WORLD.repository;
export const DEFAULT_BRANCH = RIG_WORLD.defaultBranch;
export const REPO = [REPOSITORY, DEFAULT_BRANCH] as const;

export interface Standin {
  readonly url: string;
  readonly log: string;
  readonly bootToken: string;
  readonly process: Subprocess;
}

/** Waits for the stand-in's `listening on` line and answers its URL, or throws with its stderr
 *  when it exits first. */
async function listening(child: Subprocess<"ignore", "pipe", "pipe">): Promise<string> {
  const reader = child.stdout.getReader();
  const decoder = new TextDecoder();
  let text = "";
  for (;;) {
    const { value, done } = await reader.read();
    if (done) {
      const code = await child.exited;
      const stderr = await new Response(child.stderr).text();
      throw new Error(`the stand-in exited ${code} before it listened: ${stderr}`);
    }
    text += decoder.decode(value, { stream: true });
    const match = /^listening on (http:\/\/127\.0\.0\.1:\d+)$/m.exec(text);
    if (match?.[1] !== undefined) {
      reader.releaseLock();
      return match[1];
    }
  }
}

/** Starts daemon-standin.ts on a port the kernel picks, with a boot token file of its own, and
 *  runs `body` with it; the process is stopped when `body` ends. */
export async function withStandin(
  dir: string,
  args: readonly string[],
  body: (standin: Standin) => Promise<void>
): Promise<void> {
  const log = path.join(dir, "daemon.log");
  const bootFile = path.join(dir, "boot");
  const bootToken = fixtureSecret("boot");
  writeFileSync(bootFile, `${bootToken}\n`, { mode: 0o600 });
  const child = Bun.spawn([process.execPath, STANDIN, "0", log, bootFile, ...args], {
    stdin: "ignore",
    stdout: "pipe",
    stderr: "pipe",
  });
  try {
    const url = await listening(child);
    await body({ url, log, bootToken, process: child });
  } finally {
    child.kill();
    await child.exited;
  }
}

/** The stand-in's exit and stderr for a command line it must refuse before it listens, with `boot`
 *  as its boot token file, else a fresh one that holds a token. */
export function refused(
  dir: string,
  args: readonly string[],
  boot?: string
): { code: number; stderr: string } {
  const bootFile = boot ?? path.join(dir, "boot");
  if (boot === undefined) writeFileSync(bootFile, `${fixtureSecret("boot")}\n`, { mode: 0o600 });
  const result = Bun.spawnSync(
    [process.execPath, STANDIN, "0", path.join(dir, "daemon.log"), bootFile, ...args],
    { stdin: "ignore", stdout: "pipe", stderr: "pipe", timeout: 50_000 }
  );
  return { code: result.exitCode ?? -1, stderr: result.stderr.toString() };
}

export function post(standin: Standin, route: string, body: unknown): Promise<Response> {
  return fetch(`${standin.url}${route}`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(body),
  });
}

/** Every line of the stand-in's log, each held to C3's shape. */
export function logLines(standin: Standin): StandinLogLine[] {
  return readFileSync(standin.log, "utf8")
    .trim()
    .split("\n")
    .map((line) => StandinLogLine.parse(JSON.parse(line)));
}

/** The one log line of `route`, which the row made one request to. */
export function lineOf(standin: Standin, route: string): StandinLogLine {
  const [line, ...others] = logLines(standin).filter((each) => each.path === route);
  expect(others).toHaveLength(0);
  if (line === undefined) throw new Error(`the stand-in's log holds no line of ${route}`);
  return line;
}

async function registrationBody(standin: Standin): Promise<unknown> {
  const response = await post(standin, "/legion/v1/claims/register", {
    bootToken: standin.bootToken,
  });
  expect(response.status).toBe(200);
  return response.json();
}

/** The tree claim the stand-in registers for the boot token. */
export async function register(standin: Standin): Promise<LegionRegistration> {
  return LegionRegisterResponse.parse(await registrationBody(standin));
}

/** The project's controller claim, which carries neither tree field. */
export async function registerController(standin: Standin): Promise<LegionControllerRegistration> {
  const raw = await registrationBody(standin);
  expect(raw).not.toHaveProperty("tree");
  expect(raw).not.toHaveProperty("issue");
  return LegionControllerRegisterResponse.parse(raw);
}

export const SESSION = "rig-session-1";

/** A grant of the claim, as the `legion` tool mints one before each daemon call. */
export async function grant(
  standin: Standin,
  claim: LegionRegistration | LegionControllerRegistration
): Promise<string> {
  const response = await post(standin, "/legion/v1/grants", {
    sessionId: SESSION,
    secret: claim.secret,
    ...("tree" in claim ? { tree: claim.tree, issue: claim.issue } : {}),
  });
  expect(response.status).toBe(200);
  return LegionGrantResponse.parse(await response.json()).grantId;
}

/** A label checkout with the parts the stand-in reads: its plugin's `package.json`, which states
 *  its contract as a number, or, given `released` and `entries`, states none and leaves it to the
 *  checkout's frozen list and its count of entry fixtures (one file beside them is no entry); and a
 *  stub of the entry at the path the rig calls it by. The stub takes exactly
 *  the entry's interface for `plan-check` (exit 2 for a usage error), keeps the request it was
 *  given as `request-seen.json` beside itself, then: with `planted-no-answer` beside it, prints
 *  its PASS line and exits 0 with no answer file; with `planted-answer.json`, answers that; and
 *  otherwise fails as a run whose test did not pass: lines on stderr, the last of them
 *  `planted-failure.txt`'s, and exit 1. With `planted-feature-answers.json` beside it, the stub
 *  logs each request to `feature-requests.jsonl` and answers the feature reader instead
 *  (label-features.test.ts): a `plan-check` with the planted answer of the identical request, and
 *  a `launch` with the planted prompt, to which it adds the planted role's sentence where the
 *  request's workspace holds `.legion/roles/zqprobedrole.md` and the file's `roles` is true; a
 *  `launch` of a sub-owner's claim it refuses as an unknown field
 *  `task` unless the file's `subOwners` maps roles to prompts, and then answers the prompt of the
 *  role its task's block names as its owner, the agent `sub-owner-<task>`, and the start text
 *  `Write the parts of task <task>.`, and fails naming the role where the map holds no prompt of
 *  it. */
export function plantLabel(
  dir: string,
  contract: number | { readonly released: readonly number[]; readonly entries: number }
): { label: string; entryDir: string } {
  const label = path.join(dir, "label");
  const plugin = path.join(label, "packages", "pi-legion");
  const entryDir = path.join(plugin, "scripts", "skill-scenarios");
  mkdirSync(entryDir, { recursive: true });
  if (typeof contract === "number") {
    writeFileSync(
      path.join(plugin, "package.json"),
      JSON.stringify({ name: "@sjawhar/pi-legion", legion: { daemonApiVersion: contract } })
    );
  } else {
    writeFileSync(
      path.join(plugin, "package.json"),
      JSON.stringify({ name: "@sjawhar/pi-legion" })
    );
    const fixtures = path.join(label, "packages", "contracts", "fixtures", "daemon-api");
    mkdirSync(path.join(fixtures, "contracts"), { recursive: true });
    writeFileSync(
      path.join(fixtures, "released-contracts.json"),
      JSON.stringify(contract.released)
    );
    for (let entry = 0; entry < contract.entries; entry++) {
      writeFileSync(
        path.join(fixtures, "contracts", `2026112500000${entry}_entry-${entry}.json`),
        "{}"
      );
    }
    writeFileSync(path.join(fixtures, "contracts", "README.md"), "no entry\n");
  }
  writeFileSync(
    path.join(entryDir, "label-texts.sh"),
    [
      "#!/usr/bin/env bash",
      "set -euo pipefail",
      'here=$(cd "$(dirname "$0")" && pwd)',
      'features="$here/planted-feature-answers.json"',
      'if [ "$#" -eq 3 ] && [ -f "$features" ]; then',
      '  jq -c . "$2" >>"$here/feature-requests.jsonl"',
      '  if [ "$1" = plan-check ]; then',
      '    jq -e --slurpfile request "$2" \'first(.plans[] | select(.request == $request[0])).answer\' "$features" >"$3"',
      '  elif [ "$1" = launch ]; then',
      '    if jq -e \'.claim.role == "sub-owner"\' "$2" >/dev/null; then',
      '      if ! jq -e .subOwners "$features" >/dev/null; then',
      "        echo 'rig_launch_test.go:56: the launch request: json: unknown field \"task\"' >&2",
      "        exit 1",
      "      fi",
      '      jq -r --slurpfile request "$2" \'($request[0] | .claim.task as $task | .plan.blocks[] | select(.id == $task) | .attributes.owner) as $role | .subOwners[$role] // error("rig_launch_test.go:90: no sub-owner prompt of \\($role)")\' "$features" >"$here/prompt.txt"',
      '      jq -n --arg prompt "$here/prompt.txt" --slurpfile request "$2" \'{systemPromptFile: $prompt, env: {}, published: [], agent: "sub-owner-\\($request[0].claim.task)", task: "Write the parts of task \\($request[0].claim.task)."}\' >"$3"',
      "      exit 0",
      "    fi",
      '    jq -r .prompt "$features" >"$here/prompt.txt"',
      '    if [ -f "$(jq -r .workspace "$2")/.legion/roles/zqprobedrole.md" ] && jq -e .roles "$features" >/dev/null; then',
      "      echo 'The issue'\"'\"'s repository defines: zqprobedrole (testing).' >>\"$here/prompt.txt\"",
      "    fi",
      '    jq -n --arg prompt "$here/prompt.txt" \'{systemPromptFile: $prompt, env: {}, published: []}\' >"$3"',
      "  else exit 2; fi",
      "  exit 0",
      "fi",
      'if [ "$#" -ne 3 ] || [ "$1" != plan-check ]; then',
      '  echo "usage: label-texts.sh plan-check <request> <answer>" >&2',
      "  exit 2",
      "fi",
      'cp "$2" "$here/request-seen.json"',
      'if [ -f "$here/planted-no-answer" ]; then',
      '  echo "--- PASS: TestRigPlanCheck"',
      "  exit 0",
      "fi",
      'if [ -f "$here/planted-answer.json" ]; then',
      '  cp "$here/planted-answer.json" "$3"',
      '  echo "--- PASS: TestRigPlanCheck"',
      "  exit 0",
      "fi",
      'echo "=== RUN   TestRigPlanCheck" >&2',
      'echo "--- FAIL: TestRigPlanCheck" >&2',
      'cat "$here/planted-failure.txt" >&2',
      "exit 1",
      "",
    ].join("\n"),
    { mode: 0o755 }
  );
  return { label, entryDir };
}
