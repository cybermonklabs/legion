import type { Kube } from "./api";

/** legion.yaml's settings of a daemon whose agents run in panes of tmux beside it. */
export const machineSettings: Kube = {
  runtime: "tmux",
  port: 13370,
  dispatch_token_broker: true,
  dispatch_token_file: "/etc/legion/dispatch-token",
  envoy_token_file: "/etc/legion/envoy-token",
  acp_roles: ["architect", "planner", "implementer", "tester", "reviewer", "merger"],
};

const claudeCode = "/legion/state/claude-code";
const claudeAdapter =
  "/opt/legion/claude-code-acp/node_modules/@agentclientprotocol/claude-agent-acp/dist/index.js";
const claudeSetup = [
  `mkdir -p ${claudeCode} && cp /opt/legion/claude-code/package.json /opt/legion/claude-code/package-lock.json ${claudeCode}/ && (cd ${claudeCode} && /usr/local/bin/npm ci --ignore-scripts --omit=dev --no-audit --no-fund) || exit 1`,
  `case $(uname -m) in x86_64) platform=linux-x64 ;; aarch64) platform=linux-arm64 ;; *) exit 1 ;; esac`,
  `printf '#!/bin/sh\\nexec /usr/local/bin/node ${claudeAdapter} "$@"\\n' > ${claudeCode}/claude-agent-acp && chmod 755 ${claudeCode}/claude-agent-acp || exit 1`,
  `export LEGION_CLAUDE_PATH=${claudeCode}/node_modules/@anthropic-ai/claude-code-$platform/claude LEGION_CLAUDE_AGENT_ACP_PATH=${claudeCode}/claude-agent-acp LEGION_CLAUDE_PLUGIN_DIR=/opt/legion/claude-envoy; `,
].join("; ");
const codexSetup = [
  "export LEGION_CODEX_PATH=/opt/legion/codex/bin/codex",
  "LEGION_CODEX_ACP_PATH=/opt/legion/codex-acp/node_modules/.bin/codex-acp",
  "LEGION_ACTIVATE_ROLE_PATH=/opt/legion/bin/activate-role; ",
].join(" ");
const setupOf: Record<string, string> = { claude: claudeSetup, codex: codexSetup };

/**
 * Makes the daemon's pod the machine of a person: one container with the daemon, tmux and every agent,
 * which has the files that a pod of an agent has. The daemon is no first process there, so the machine
 * outlives it, and whoever ends the daemon starts it again.
 */
export function machine(pod: Kube, model: Kube, shared: string[], backend: string) {
  const [container] = pod.containers;
  const { env, volumes, volume_mounts } = model.runtime.kubernetes.pod;
  const words = ["legion", ...container.args].join(" ");
  container.command = [
    "sh",
    "-c",
    `trap 'exit 0' TERM; export PATH=/legion/state/bin:$PATH LEGION_GH_PATH=/usr/local/bin/gh; for plugin in pi-envoy pi-legion; do OMP_PROFILE=legion /opt/omp/bin/omp plugin install /opt/legion/$plugin || exit 1; done; cp /etc/legion-operator/overlay.yml /home/legion/.omp/profiles/legion/agent/config.yml || exit 1; ${setupOf[backend] ?? ""}${words} & while :; do wait; sleep 1; done`,
  ];
  container.args = [];
  container.readinessProbe.httpGet.host = "127.0.0.1";
  container.env.push(...Object.entries(env).map(([name, value]) => ({ name, value })));
  for (const { name, config_map, secret } of volumes)
    pod.volumes.push(
      config_map ? { name, configMap: config_map } : { name, secret: { secretName: secret.name } }
    );
  for (const { volume, mount_path, sub_path } of volume_mounts)
    container.volumeMounts.push({
      name: volume,
      mountPath: mount_path,
      subPath: sub_path,
      readOnly: true,
    });
  for (const [at, path] of shared.entries()) {
    pod.volumes.push({ name: `shared-${at}`, hostPath: { path } });
    container.volumeMounts.push({ name: `shared-${at}`, mountPath: path });
  }
}
