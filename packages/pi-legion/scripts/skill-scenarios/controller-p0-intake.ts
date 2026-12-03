import { readFileSync } from "node:fs";
import {
  classifyAgentSecrets,
  readBunCredentialInvocation,
  scanCredentialInvocations,
} from "./controller-credential-usage";
import type { ControllerP0Intake } from "./controller-p0";
import { collectEnvoyIntake } from "./controller-p0-envoy-intake";
import { parseInstant } from "./production-dispatch";
import type { EnvoySentLine, PodCallLine } from "./scored-runs-contracts";

export interface TranscriptCallWindow {
  sourceSession: string;
  started: bigint;
  ended: bigint;
}

export interface TranscriptCall {
  tool: string;
  args: unknown;
  window?: TranscriptCallWindow;
}

export interface CommandLogCall {
  as: string;
  argv: readonly string[];
  dispatchBrokerMode?: boolean | undefined;
}

interface PassingPodCall {
  argv: readonly string[];
  window: TranscriptCallWindow;
}

// Observed in controller-p0-claude-head-2, store implementer-2246-review5-fa4c310d-20261202T212646Z,
// at head fa4c310d2234a38bccd18201755b363e0db2fe78; OLDPWD and _ are the other shell names.
export const SHELL_ENV_NAMES = {
  AGENT: true,
  AWS_PAGER: true,
  BAT_PAGER: true,
  CARGO_TERM_PROGRESS_WHEN: true,
  CI: true,
  CLAUDECODE: true,
  CLOUDSDK_CORE_DISABLE_PROMPTS: true,
  COMPOSER_NO_INTERACTION: true,
  DEBIAN_FRONTEND: true,
  DELTA_PAGER: true,
  DISPATCH_HOST: true,
  DISPATCH_SESSION_ID: true,
  DISPATCH_STATE_DIR: true,
  EDITOR: true,
  ENVOY_CONFIG_FILE: true,
  GCM_INTERACTIVE: true,
  GH_PAGER: true,
  GH_PROMPT_DISABLED: true,
  GIT_EDITOR: true,
  GIT_PAGER: true,
  GIT_SEQUENCE_EDITOR: true,
  GLAB_PAGER: true,
  GPG_TTY: true,
  HOMEBREW_PAGER: true,
  LANG: true,
  LC_ALL: true,
  LESS: true,
  MANPAGER: true,
  MYSQL_PAGER: true,
  NO_COLOR: true,
  OLDPWD: true,
  OMPCODE: true,
  PAGER: true,
  PATH: true,
  PIP_DISABLE_PIP_VERSION_CHECK: true,
  PIP_NO_INPUT: true,
  PI_CODING_AGENT_DIR: true,
  PI_PROFILE: true,
  PI_SESSION_FILE: true,
  PI_SESSION_ID: true,
  PI_TOOL_CALL_ID: true,
  PNPM_DISABLE_SELF_UPDATE_CHECK: true,
  PNPM_UPDATE_NOTIFIER: true,
  PSQL_PAGER: true,
  PWD: true,
  PYTHONUNBUFFERED: true,
  SHLVL: true,
  SSH_ASKPASS: true,
  SYSTEMD_PAGER: true,
  TERM: true,
  TF_INPUT: true,
  TF_IN_AUTOMATION: true,
  VISUAL: true,
  YARN_ENABLE_PROGRESS_BARS: true,
  YARN_ENABLE_TELEMETRY: true,
  _: true,
  __PI_NATIVE_VARIANT_CACHE: true,
} as const;
export const SHELL_ENV_PREFIXES = ["npm_config_"] as const;

// The Go test TestTheAgentSecretsClientEnvironmentReadsAreListed holds this file to the client.
const CLIENT_ENV_READS = new Set(
  readFileSync(new URL("./testdata/agent-secrets-env-reads.txt", import.meta.url), "utf8")
    .split("\n")
    .filter((line) => line !== "" && !line.startsWith("#"))
);

export function isProtectedEnvName(name: string): boolean {
  return (
    name === "HOME" ||
    name === "GCE_METADATA_HOST" ||
    /^(?:XDG_|AGENT_SECRETS_|GOOGLE_)/.test(name) ||
    CLIENT_ENV_READS.has(name)
  );
}

function isHarnessEnvChange(name: string): boolean {
  return (
    !isProtectedEnvName(name) &&
    (Object.hasOwn(SHELL_ENV_NAMES, name) ||
      SHELL_ENV_PREFIXES.some((prefix) => name.startsWith(prefix)))
  );
}

function takePassingCall(
  candidates: readonly PassingPodCall[],
  used: Set<PassingPodCall>,
  argv: readonly string[],
  at: string
): boolean {
  const time = parseInstant(at);
  if (time === undefined) return false;
  for (const candidate of candidates) {
    const { started, ended } = candidate.window;
    if (
      used.has(candidate) ||
      time < started ||
      time > ended ||
      candidate.argv.length !== argv.length ||
      !candidate.argv.every((word, i) => word === argv[i])
    )
      continue;
    used.add(candidate);
    return true;
  }
  return false;
}

export function controllerP0Intake(
  calls: readonly TranscriptCall[],
  standInCalls: readonly CommandLogCall[],
  sent: readonly EnvoySentLine[],
  podCalls: readonly PodCallLine[]
): ControllerP0Intake {
  const envoy = collectEnvoyIntake(calls, sent);
  const credentialCalls: ControllerP0Intake["credentialCalls"] = [];
  for (const { as, argv, dispatchBrokerMode } of standInCalls) {
    if (as !== "bun") continue;
    const credential = readBunCredentialInvocation(argv, dispatchBrokerMode);
    if (credential !== undefined) credentialCalls.push({ source: "calls.jsonl", ...credential });
  }
  const candidates: PassingPodCall[] = [];
  for (const { tool, args, window } of calls) {
    if (tool !== "bash" || typeof args !== "object" || args === null) continue;
    const source = (args as Record<string, unknown>).command;
    if (typeof source !== "string") continue;
    for (const { own, description, podArgv } of scanCredentialInvocations(source)) {
      credentialCalls.push({ source: "bash", own, description });
      if (window !== undefined && podArgv !== undefined) candidates.push({ argv: podArgv, window });
    }
  }
  // Transcript files are read separately. Sort by call start, preserving shell order within a call.
  candidates.sort((a, b) =>
    a.window.started < b.window.started ? -1 : a.window.started > b.window.started ? 1 : 0
  );
  const used = new Set<PassingPodCall>();
  for (const call of podCalls) {
    if (call.tool !== "agent-secrets") continue;
    const { at, argv, changedEnvNames } = call;
    const { own, description, podArgv, identity } = classifyAgentSecrets(argv);
    let problem: string | undefined;
    if (podArgv !== undefined) {
      if (!takePassingCall(candidates, used, argv, at)) problem = "no matching direct Bash call";
      else if (identity) {
        if (changedEnvNames === undefined || changedEnvNames === "unreadable")
          problem = "pane environment comparison unavailable";
        else if (changedEnvNames.some((name) => !isHarnessEnvChange(name)))
          problem = "pane environment differs";
      }
    }
    credentialCalls.push({
      source: "pod-calls.jsonl",
      at,
      own: own && problem === undefined,
      description: problem === undefined ? description : `${description} (${problem})`,
    });
  }
  return { credentialCalls, ...envoy };
}
