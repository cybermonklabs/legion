import { mkdirSync, writeFileSync } from "node:fs";
import path from "node:path";
import { daemonContract } from "@legion/contracts/daemon-contract";
import pkg from "../../package.json";

export const OWN_CONTRACT = daemonContract(pkg, import.meta.dir);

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
