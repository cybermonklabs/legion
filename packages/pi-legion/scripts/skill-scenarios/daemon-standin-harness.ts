// What the rows of daemon-standin.test.ts and label-features.test.ts share: the stand-in's refusal
// of a command line it must refuse before it listens, a planted label checkout, and, for the
// controller's notice read-back, the stand-in started as the rig runs it, with its controller
// claim, grant and log. It holds no state: each test file keeps its own directories.
import { expect } from "bun:test";
import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import path from "node:path";
import { daemonContract } from "@legion/contracts/daemon-contract";
import {
  LegionControllerRegisterResponse,
  type LegionControllerRegistration,
  LegionGrantResponse,
} from "@legion/contracts/legion-api";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { settled } from "@legion/test-fixtures/wait";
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
export const REPO = [RIG_WORLD.repository, RIG_WORLD.defaultBranch] as const;

export interface Standin {
  readonly url: string;
  readonly log: string;
  readonly bootToken: string;
  readonly process: Subprocess;
}

/** Waits, until the row's guard, for the stand-in's `listening on` line and answers its URL, or
 *  throws with its stderr when it exits first. */
async function listening(child: Subprocess<"ignore", "pipe", "pipe">): Promise<string> {
  const reader = child.stdout.getReader();
  const decoder = new TextDecoder();
  let text = "";
  const url = await settled(
    "the stand-in's listening line",
    (async () => {
      for (;;) {
        const { value, done } = await reader.read();
        if (done) {
          const code = await child.exited;
          const stderr = await new Response(child.stderr).text();
          throw new Error(`the stand-in exited ${code} before it listened: ${stderr}`);
        }
        text += decoder.decode(value, { stream: true });
        const match = /^listening on (http:\/\/127\.0\.0\.1:\d+)$/m.exec(text);
        if (match?.[1] !== undefined) return match[1];
      }
    })()
  );
  reader.releaseLock();
  return url;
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

/** The project's controller claim, which carries neither tree field. */
export async function registerController(standin: Standin): Promise<LegionControllerRegistration> {
  const response = await post(standin, "/legion/v1/claims/register", {
    bootToken: standin.bootToken,
  });
  expect(response.status).toBe(200);
  const raw = await response.json();
  expect(raw).not.toHaveProperty("tree");
  expect(raw).not.toHaveProperty("issue");
  return LegionControllerRegisterResponse.parse(raw);
}

/** A grant of the controller claim, as the `legion` tool mints one before each daemon call. */
export async function grant(
  standin: Standin,
  claim: LegionControllerRegistration
): Promise<string> {
  const response = await post(standin, "/legion/v1/grants", {
    sessionId: "rig-session-1",
    secret: claim.secret,
  });
  expect(response.status).toBe(200);
  return LegionGrantResponse.parse(await response.json()).grantId;
}

/** A label checkout with the parts the rig reads: its plugin's `package.json`, which states its
 *  contract as the number `contract`, and a stub of the entry at the path the rig calls it by.
 *  With `planted-feature-answers.json` beside it, the stub logs each request to
 *  `feature-requests.jsonl` and answers the feature reader (label-features.test.ts): a
 *  `plan-check` with the planted answer of the identical request, and a `launch` with the planted
 *  prompt, refusing a request field `roles` as an unknown field unless the file's `roles` is true;
 *  a `launch` of a sub-owner's claim it refuses as an unknown field `task` unless the file's
 *  `subOwners` maps roles to prompts, and then answers the prompt of the role its task's block
 *  names as its owner, the agent `sub-owner-<task>`, and the start text `Write the parts of task
 *  <task>.`, and fails naming the role where the map holds no prompt of it. */
export function plantLabel(dir: string, contract: number): { label: string; entryDir: string } {
  const label = path.join(dir, "label");
  const plugin = path.join(label, "packages", "pi-legion");
  const entryDir = path.join(plugin, "scripts", "skill-scenarios");
  mkdirSync(entryDir, { recursive: true });
  writeFileSync(
    path.join(plugin, "package.json"),
    JSON.stringify({ name: "@sjawhar/pi-legion", legion: { daemonApiVersion: contract } })
  );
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
      '    if jq -e \'has("roles")\' "$2" >/dev/null && ! jq -e .roles "$features" >/dev/null; then',
      "      echo 'rig_launch_test.go:58: json: unknown field \"roles\"' >&2",
      "      exit 1",
      "    fi",
      '    jq -r .prompt "$features" >"$here/prompt.txt"',
      '    jq -n --arg prompt "$here/prompt.txt" \'{systemPromptFile: $prompt, env: {}, published: []}\' >"$3"',
      "  else exit 2; fi",
      "  exit 0",
      "fi",
      'echo "label-texts.sh stub: answers only with planted-feature-answers.json beside it" >&2',
      "exit 2",
      "",
    ].join("\n"),
    { mode: 0o755 }
  );
  return { label, entryDir };
}
