import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import path from "node:path";
import { daemonContract } from "@legion/contracts/daemon-contract";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import type { Subprocess } from "bun";
import pkg from "../../package.json";
import { StandinLogLine } from "./scored-runs-contracts";

export const OWN_CONTRACT = daemonContract(pkg, import.meta.dir);

const STANDIN = path.join(import.meta.dir, "daemon-standin.ts");

export interface StartedStandin {
  readonly url: string;
  readonly bootToken: string;
  readonly logLines: () => StandinLogLine[];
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
      throw new Error(`the daemon stand-in exited ${code} before it listened: ${stderr}`);
    }
    text += decoder.decode(value, { stream: true });
    const match = /^listening on (http:\/\/127\.0\.0\.1:\d+)$/m.exec(text);
    if (match?.[1] !== undefined) {
      reader.releaseLock();
      return match[1];
    }
  }
}

export async function withStandin<T>(
  dir: string,
  claim: readonly string[],
  body: (standin: StartedStandin) => Promise<T>
): Promise<T> {
  const log = path.join(dir, "daemon.log");
  const bootFile = path.join(dir, "boot");
  const bootToken = fixtureSecret("boot");
  writeFileSync(bootFile, `${bootToken}\n`);
  const child = Bun.spawn([process.execPath, STANDIN, "0", log, bootFile, ...claim], {
    stdin: "ignore",
    stdout: "pipe",
    stderr: "pipe",
  });
  try {
    const url = await listening(child);
    const logLines = () =>
      readFileSync(log, "utf8")
        .split("\n")
        .filter((line) => line !== "")
        .map((line) => StandinLogLine.parse(JSON.parse(line)));
    return await body({ url, bootToken, logLines });
  } finally {
    child.kill();
    await child.exited;
  }
}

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
      '    jq -r .prompt "$features" >"$here/prompt.txt"',
      '    if [ -f "$(jq -r .workspace "$2")/.legion/roles/zqprobedrole.md" ] && jq -e .roles "$features" >/dev/null; then',
      "      echo 'The issue'\"'\"'s repository defines: zqprobedrole (testing).' >>\"$here/prompt.txt\"",
      "    fi",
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
