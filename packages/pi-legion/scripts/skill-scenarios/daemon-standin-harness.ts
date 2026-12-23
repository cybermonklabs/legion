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
export const OWN_CONTRACT = daemonContract(pkg, import.meta.dir);

export const PROJECT = "skillsstandin";
const REPOSITORY = RIG_WORLD.repository;
const DEFAULT_BRANCH = RIG_WORLD.defaultBranch;
export const REPO = [REPOSITORY, DEFAULT_BRANCH] as const;

export interface Standin {
  readonly url: string;
  readonly log: string;
  readonly bootToken: string;
  readonly process: Subprocess;
}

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

export function logLines(standin: Standin): StandinLogLine[] {
  return readFileSync(standin.log, "utf8")
    .trim()
    .split("\n")
    .map((line) => StandinLogLine.parse(JSON.parse(line)));
}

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

export async function register(standin: Standin): Promise<LegionRegistration> {
  return LegionRegisterResponse.parse(await registrationBody(standin));
}

export async function registerController(standin: Standin): Promise<LegionControllerRegistration> {
  const raw = await registrationBody(standin);
  expect(raw).not.toHaveProperty("tree");
  expect(raw).not.toHaveProperty("issue");
  return LegionControllerRegisterResponse.parse(raw);
}

export const SESSION = "rig-session-1";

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
