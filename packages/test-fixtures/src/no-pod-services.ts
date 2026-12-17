/**
 * A test preload, named in the `bunfig.toml` of each package whose code can reach the secrets
 * broker, Dispatch or Envoy: it deletes from this process's environment every variable that names
 * one of those services, a credential for one, or the session a pod runs as. A Legion pod sets them
 * for its own agent, and a test run in that pod inherits them, so code under test that reads them
 * reaches production: a row that points `DISPATCH_URL` at its stand-in still trades its Dispatch
 * credential at the real broker while `DISPATCH_TOKEN_BROKER` and `AGENT_SECRETS_URL` stay set.
 * CI sets none of them, so a run in a pod starts from the environment CI's does. A test that needs
 * one sets it itself, to a stand-in, after this has run.
 *
 * Every `AGENT_SECRETS_` variable configures the broker, so the prefix is deleted whole. The other
 * names are listed: their prefixes also hold test settings, such as `DISPATCH_TEST_DATABASE_URL`.
 */
const POD_SERVICE_VARIABLES = new Set([
  "AGENTBOX_HOST",
  "DISPATCH_BROKER_DPOP_KEY_FILE",
  "DISPATCH_BROKER_TOKEN_FILE",
  "DISPATCH_HOST",
  "DISPATCH_PUBLIC_URL",
  "DISPATCH_SESSION_ID",
  "DISPATCH_STATE_DIR",
  "DISPATCH_TOKEN",
  "DISPATCH_TOKEN_BROKER",
  "DISPATCH_TOKEN_BROKER_AS_OF",
  "DISPATCH_TOKEN_BROKER_READ",
  "DISPATCH_TOKEN_FILE",
  "DISPATCH_URL",
  "ENVOY_CONFIG_FILE",
  "ENVOY_MACHINE_ID",
  "ENVOY_NATS_URL",
  "ENVOY_ROLE_TOPICS",
  "ENVOY_SESSION_ID",
  "ENVOY_TOKEN",
  "ENVOY_TOKEN_FILE",
  "ENVOY_URL",
  "NATS_NKEY_SEED",
  "NATS_NKEY_SEED_FILE",
]);

for (const name of Object.keys(process.env)) {
  if (name.startsWith("AGENT_SECRETS_") || POD_SERVICE_VARIABLES.has(name))
    delete process.env[name];
}
