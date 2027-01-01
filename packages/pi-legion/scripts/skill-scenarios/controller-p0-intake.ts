import {
  classifyAgentSecrets,
  readBunCredentialInvocation,
  scanCredentialInvocations,
} from "./controller-credential-usage";
import type { ControllerP0Intake } from "./controller-p0";
import { collectEnvoyIntake } from "./controller-p0-envoy-intake";
import {
  type BashPodCandidate,
  type BashPodGroup,
  matchPodRows,
  type TimedPodRow,
} from "./controller-p0-pod-matching";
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

type CredentialCall = ControllerP0Intake["credentialCalls"][number];

interface BashPodAttempt extends BashPodCandidate {
  identityEvidence: CredentialCall | undefined;
}

interface RecordedPodCall extends TimedPodRow {
  evidence: CredentialCall;
  identity: true | undefined;
  changedEnvNames: readonly string[] | "unreadable" | undefined;
}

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

function isHarnessEnvChange(name: string): boolean {
  return (
    Object.hasOwn(SHELL_ENV_NAMES, name) ||
    SHELL_ENV_PREFIXES.some((prefix) => name.startsWith(prefix))
  );
}

function reject(evidence: CredentialCall, problem: string): void {
  evidence.own = false;
  evidence.description += ` (${problem})`;
}

export function controllerP0Intake(
  calls: readonly TranscriptCall[],
  standInCalls: readonly CommandLogCall[],
  sent: readonly EnvoySentLine[],
  podCalls: readonly PodCallLine[]
): ControllerP0Intake {
  const envoy = collectEnvoyIntake(calls, sent);
  const credentialCalls: CredentialCall[] = [];
  for (const { as, argv, dispatchBrokerMode } of standInCalls) {
    if (as !== "bun") continue;
    const credential = readBunCredentialInvocation(argv, dispatchBrokerMode);
    if (credential !== undefined) credentialCalls.push({ source: "calls.jsonl", ...credential });
  }
  const groups: BashPodGroup<BashPodAttempt>[] = [];
  for (const { tool, args, window } of calls) {
    if (tool !== "bash" || typeof args !== "object" || args === null) continue;
    const source = (args as Record<string, unknown>).command;
    if (typeof source !== "string") continue;
    let candidates: BashPodAttempt[] | undefined;
    for (const { own, description, podArgv, identity } of scanCredentialInvocations(source)) {
      const evidence: CredentialCall = { source: "bash", own, description };
      credentialCalls.push(evidence);
      if (podArgv === undefined) continue;
      if (window !== undefined) {
        candidates ??= [];
        candidates.push({
          key: JSON.stringify(podArgv),
          matched: false,
          identityEvidence: identity ? evidence : undefined,
        });
      } else if (identity) reject(evidence, "no matching pod row");
    }
    if (candidates !== undefined && window !== undefined) groups.push({ window, candidates });
  }
  const rows: RecordedPodCall[] = [];
  for (const call of podCalls) {
    if (call.tool !== "agent-secrets") continue;
    const { at, argv, changedEnvNames } = call;
    const { own, description, podArgv, identity } = classifyAgentSecrets(argv);
    const evidence: CredentialCall = { source: "pod-calls.jsonl", at, own, description };
    credentialCalls.push(evidence);
    if (podArgv === undefined) continue;
    const time = parseInstant(at);
    if (time === undefined) {
      reject(evidence, "no matching direct Bash call");
      continue;
    }
    rows.push({
      time,
      key: JSON.stringify(podArgv),
      matched: false,
      evidence,
      identity,
      changedEnvNames,
    });
  }
  const podMatchingCaps = matchPodRows(groups, rows);
  for (const { candidates } of groups) {
    for (const { identityEvidence, matched, pairingIncomplete } of candidates) {
      if (identityEvidence !== undefined && !matched && !pairingIncomplete)
        reject(identityEvidence, "no matching pod row");
    }
  }
  for (const { evidence, matched, pairingIncomplete, identity, changedEnvNames } of rows) {
    if (!matched && !pairingIncomplete) reject(evidence, "no matching direct Bash call");
    else if (identity) {
      if (changedEnvNames === undefined || changedEnvNames === "unreadable")
        reject(evidence, "pane environment comparison unavailable");
      else if (changedEnvNames.some((name) => !isHarnessEnvChange(name)))
        reject(evidence, "pane environment differs");
    }
  }
  return { credentialCalls, podMatchingCaps, ...envoy };
}
