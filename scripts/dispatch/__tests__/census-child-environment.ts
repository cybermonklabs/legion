import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { hostTool } from "@legion/test-fixtures/host-tools";

/** The `bun` program itself, resolved once before any test changes PATH, so a mise shim never runs under a child's own HOME while a stand-in first on PATH still runs. */
export const censusBun = hostTool("bun") ?? process.execPath;

// The caller's Dispatch, Envoy and secrets-broker credentials and config selectors, which would
// outrank or replace the stub's settings.
const callerSettings: readonly string[] = [
  "ACTIONS_ID_TOKEN_REQUEST_TOKEN",
  "ACTIONS_ID_TOKEN_REQUEST_URL",
  "AGENTBOX_HOST",
  "CLAUDE_CONFIG_DIR",
  "DISPATCH_BROKER_DPOP_KEY_FILE",
  "DISPATCH_BROKER_TOKEN_FILE",
  "DISPATCH_PUBLIC_URL",
  "DISPATCH_RESULTS_TOKEN",
  "DISPATCH_STATE_DIR",
  "DISPATCH_TOKEN",
  "DISPATCH_TOKEN_BROKER",
  "DISPATCH_TOKEN_BROKER_AS_OF",
  "DISPATCH_TOKEN_BROKER_READ",
  "DISPATCH_TOKEN_FILE",
  "DISPATCH_URL",
  "ENVOY_CONFIG_FILE",
  "ENVOY_INBOUND",
  "ENVOY_MACHINE_ID",
  "ENVOY_NATS_URL",
  "ENVOY_TOKEN",
  "ENVOY_TOKEN_FILE",
  "ENVOY_URL",
  "GCE_METADATA_HOST",
  "NATS_AUTH",
  "NATS_NKEY_SEED",
  "NATS_NKEY_SEED_FILE",
  "OMP_PROFILE",
  "PERSON_SIGNIN_TRADE",
  "PI_CODING_AGENT_DIR",
  "XDG_CONFIG_HOME",
];

/** Gives a census child its test's settings without the caller's credentials or config selectors. */
export function censusChildEnvironment(
  home: string,
  overrides: Record<string, string> = {}
): Record<string, string | undefined> {
  const inherited = Object.fromEntries(
    Object.entries(process.env).filter(
      ([name]) => !callerSettings.includes(name) && !name.startsWith("AGENT_SECRETS_")
    )
  );
  return { ...inherited, ...overrides, HOME: home, ...bunCacheOff };
}
