// The pi-envoy plugin's client in scripts/e2e/dispatch-broker.sh's rig
// (packages/daemon/internal/daemon/dispatch_broker_live_test.go): one process that builds the
// TypeScript Dispatch client the pi-envoy plugin builds for one request of its own
// (`timedDispatchClient`, packages/pi-envoy/extensions/envoy.ts): `sessionDispatchClient`
// (packages/pi-envoy/src/dispatch-session.ts) on the session's envoy.json by the omp rule, for the
// session it acts as, and makes one write through it each time the rig's check asks on standard
// input.
//
// The client is built again for each write, as the plugin builds it for each request, with a
// deadline of its own. What lives as long as the process is the credential under it: under
// DISPATCH_TOKEN_BROKER=1 the broker token client `brokerCredential` keeps for the process
// (packages/envoy-client/src/broker-credential.ts), which trades the pod's subject token at the
// secrets broker and presents its token under DPoP. Nothing of the environment is read but what
// the role's own is: the check starts this process with that environment, and nothing else.
//
//   DISPATCH_HOST=omp DISPATCH_SESSION_ID=<session> DISPATCH_URL=<dispatch> DISPATCH_TOKEN_BROKER=1 \
//     AGENT_SECRETS_URL=<broker> AGENT_SECRETS_MACHINE_IDENTITY=kubernetes \
//     AGENT_SECRETS_MACHINE_TOKEN_FILE=<subject token file> AGENT_SECRETS_KEY_DIR=<key dir> \
//     bun scripts/e2e/dispatch-broker-clients.ts
//
// The protocol is one JSON object per line each way. Once the client's settings resolve it prints
// `{"ready":true,"session":"<session>"}`. Each line it reads asks one write,
// `{"id":"<id>","method":"<client method>","args":[...]}`, where the method is one of WRITES and
// the arguments are that method's own, the request body as Dispatch's route takes it; an object
// `{"$picture":"<path>"}` among them is that file's bytes as a PNG blob, which is how an upload's
// file travels. It answers each, in order, with
// `{"id":"<id>","ok":true,"answer":<what the method answered>}`, or for a write that failed
// `{"id":"<id>","ok":false,"message":"<the error's message>","status":<n>|null,"code":"<code>"|null}`:
// the status and code Dispatch answered, null where no answer came from Dispatch, as when the
// broker refused the trade and nothing was sent. A request it cannot read is answered the same
// way, naming why. It exits 0 once standard input ends, and 2 at the start when DISPATCH_HOST is not
// omp, DISPATCH_SESSION_ID is unset, or the client's Dispatch settings do not resolve.

import { readFileSync } from "node:fs";
import {
  type DispatchClient,
  DispatchServiceError,
} from "../../packages/envoy-client/src/dispatch-http";
import { messageFor } from "../../packages/envoy-client/src/errors";
import { sessionConfigFile } from "../../packages/envoy-client/src/session-settings";
import { version as piEnvoyVersion } from "../../packages/pi-envoy/package.json" with {
  type: "json",
};
import { sessionDispatchClient } from "../../packages/pi-envoy/src/dispatch-session";

/** What the plugin names itself as on each request of its own (`PI_ENVOY_USER_AGENT`,
 *  packages/pi-envoy/extensions/envoy.ts). */
const PLUGIN_USER_AGENT = `pi-envoy/${piEnvoyVersion}`;

/** The client methods a request may name: every write a role makes that the rig drives. */
const WRITES: Record<string, true> = {
  agentArtifact: true,
  artifact: true,
  ask: true,
  claimIssue: true,
  comment: true,
  docEdit: true,
  message: true,
  recordResult: true,
  releaseIssueClaim: true,
  writeHandoff: true,
};

/** How long one request of the plugin's has to answer: a tool call's own deadline. */
const PLUGIN_REQUEST_MS = 60_000;

function refuse(why: string): never {
  console.error(`dispatch-broker-clients: ${why}`);
  process.exit(2);
}

if (process.env.DISPATCH_HOST !== "omp") {
  refuse("DISPATCH_HOST is not omp; the role this client belongs to runs in an Oh My Pi pane");
}
const session = process.env.DISPATCH_SESSION_ID ?? "";
if (session === "") {
  refuse("DISPATCH_SESSION_ID names the session the client acts as, and it is not set");
}
const cwd = process.cwd();

/** The client pi-envoy's extension builds for one request of its own, as timedDispatchClient
 *  builds it, acting as `session`. */
async function pluginClient(): Promise<DispatchClient> {
  const made = await sessionDispatchClient(
    sessionConfigFile("omp", process.env),
    cwd,
    { deadlineMs: PLUGIN_REQUEST_MS },
    () => session,
    PLUGIN_USER_AGENT
  );
  if (made === undefined) throw new Error("the plugin's session has no Dispatch configured");
  return made.client;
}

/** A request's arguments as the method takes them: each `{"$picture": path}` is that file's
 *  bytes as a PNG blob, and everything else is as it was sent. */
function decoded(value: unknown): unknown {
  if (Array.isArray(value)) return value.map(decoded);
  if (value === null || typeof value !== "object") return value;
  const fields = value as Record<string, unknown>;
  if (typeof fields.$picture === "string") {
    return new Blob([readFileSync(fields.$picture)], { type: "image/png" });
  }
  return Object.fromEntries(Object.entries(fields).map(([key, field]) => [key, decoded(field)]));
}

interface WriteRequest {
  readonly id: string;
  readonly method: string;
  readonly args: unknown[];
}

function print(line: Record<string, unknown>): void {
  process.stdout.write(`${JSON.stringify(line)}\n`);
}

/** One write, made through a client built for it, answered in the protocol's one line. */
async function write(request: WriteRequest): Promise<void> {
  const { id } = request;
  try {
    if (!Object.hasOwn(WRITES, request.method)) {
      throw new Error(`${JSON.stringify(request.method)} is not a write this client makes`);
    }
    if (!Array.isArray(request.args)) throw new Error("args is not a list");
    const client = await pluginClient();
    const method = (client as unknown as Record<string, (...args: unknown[]) => Promise<unknown>>)[
      request.method
    ];
    if (method === undefined) throw new Error(`the client has no method ${request.method}`);
    const answer = await method.apply(client, decoded(request.args) as unknown[]);
    print({ id, ok: true, answer: answer ?? null });
  } catch (error) {
    const fromDispatch = error instanceof DispatchServiceError;
    print({
      id,
      ok: false,
      message: messageFor(error),
      status: fromDispatch ? error.status : null,
      code: fromDispatch ? error.code : null,
    });
  }
}

// The client's settings resolve before the check is told this process is ready: a role whose
// environment names no Dispatch is refused here, rather than at its first write.
try {
  await pluginClient();
} catch (error) {
  refuse(messageFor(error));
}
print({ ready: true, session });

for await (const line of console) {
  if (line.trim() === "") continue;
  let request: WriteRequest;
  try {
    request = JSON.parse(line) as WriteRequest;
  } catch (error) {
    print({ id: null, ok: false, message: `a request that is no JSON: ${messageFor(error)}` });
    continue;
  }
  await write(request);
}
