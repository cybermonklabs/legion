// What the rows of daemon-standin.test.ts and label-features.test.ts share: the stand-in's refusal
// of a command line it must refuse before it listens, and a planted label checkout. It holds no
// state: each test file keeps its own directories.
import { mkdirSync, writeFileSync } from "node:fs";
import path from "node:path";
import { daemonContract } from "@legion/contracts/daemon-contract";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import pkg from "../../package.json";
import { RIG_WORLD } from "./rig-world";

const STANDIN = path.join(import.meta.dir, "daemon-standin.ts");
/** The contract this checkout's plugin speaks, as the stand-in computes it without `--label`. */
export const OWN_CONTRACT = daemonContract(pkg, import.meta.dir);

/** A Legion project token: lower-case letters and digits (`isLegionProjectToken`). */
export const PROJECT = "skillsstandin";
/** The repository and default branch the stand-in's state puts every issue on: its seventh and
 *  eighth words, the rig's world (rig-world.json), which the pane's addressing reads too. */
export const REPO = [RIG_WORLD.repository, RIG_WORLD.defaultBranch] as const;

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

/** A label checkout with the parts the rig reads: its plugin's `package.json`, which states its
 *  contract as the number `contract`, and a stub of the entry at the path the rig calls it by,
 *  which answers the feature reader (label-features.test.ts) from `planted-feature-answers.json`
 *  beside it and logs each request to `feature-requests.jsonl`: a `plan-check` with the planted
 *  answer of the identical request, and a `launch` with the planted prompt, to which it adds the
 *  planted role's sentence where the request's workspace holds `.legion/roles/zqprobedrole.md` and
 *  the file's `roles` is true; a `launch` of a sub-owner's claim it refuses as an unknown field
 *  `task` unless the file's `subOwners` maps roles to prompts, and then answers the prompt of the
 *  role its task's block names as its owner, the agent `sub-owner-<task>`, and the start text
 *  `Write the parts of task <task>.`, and fails naming the role where the map holds no prompt of
 *  it. Any other call is a usage error, exit 2. */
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
      'if [ "$#" -ne 3 ]; then',
      '  echo "usage: label-texts.sh plan-check|launch <request> <answer>" >&2',
      "  exit 2",
      "fi",
      'jq -c . "$2" >>"$here/feature-requests.jsonl"',
      'if [ "$1" = plan-check ]; then',
      '  jq -e --slurpfile request "$2" \'first(.plans[] | select(.request == $request[0])).answer\' "$features" >"$3"',
      'elif [ "$1" = launch ]; then',
      '  if jq -e \'.claim.role == "sub-owner"\' "$2" >/dev/null; then',
      '    if ! jq -e .subOwners "$features" >/dev/null; then',
      "      echo 'rig_launch_test.go:56: the launch request: json: unknown field \"task\"' >&2",
      "      exit 1",
      "    fi",
      '    jq -r --slurpfile request "$2" \'($request[0] | .claim.task as $task | .plan.blocks[] | select(.id == $task) | .attributes.owner) as $role | .subOwners[$role] // error("rig_launch_test.go:90: no sub-owner prompt of \\($role)")\' "$features" >"$here/prompt.txt"',
      '    jq -n --arg prompt "$here/prompt.txt" --slurpfile request "$2" \'{systemPromptFile: $prompt, env: {}, published: [], agent: "sub-owner-\\($request[0].claim.task)", task: "Write the parts of task \\($request[0].claim.task)."}\' >"$3"',
      "    exit 0",
      "  fi",
      '  jq -r .prompt "$features" >"$here/prompt.txt"',
      '  if [ -f "$(jq -r .workspace "$2")/.legion/roles/zqprobedrole.md" ] && jq -e .roles "$features" >/dev/null; then',
      "    echo 'The issue'\"'\"'s repository defines: zqprobedrole (testing).' >>\"$here/prompt.txt\"",
      "  fi",
      '  jq -n --arg prompt "$here/prompt.txt" \'{systemPromptFile: $prompt, env: {}, published: []}\' >"$3"',
      "else exit 2; fi",
      "",
    ].join("\n"),
    { mode: 0o755 }
  );
  return { label, entryDir };
}
