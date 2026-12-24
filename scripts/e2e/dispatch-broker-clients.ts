import { sessionContext } from "../../packages/envoy-client/src/dispatch-commands/context";
import {
  type DispatchClient,
  DispatchServiceError,
} from "../../packages/envoy-client/src/dispatch-http";
import { messageFor } from "../../packages/envoy-client/src/errors";
import {
  handedConfigFile,
  sessionConfigFile,
  sessionDispatchSettings,
} from "../../packages/envoy-client/src/session-settings";
import { version as piEnvoyVersion } from "../../packages/pi-envoy/package.json" with {
  type: "json",
};
import { sessionDispatchClient } from "../../packages/pi-envoy/src/dispatch-session";

const PLUGIN_USER_AGENT = `pi-envoy/${piEnvoyVersion}`;

const PLUGIN_REQUEST_MS = 60_000;

function refuse(why: string): never {
  console.error(`dispatch-broker-clients: ${why}`);
  process.exit(2);
}

if (process.env.DISPATCH_HOST !== "omp") {
  refuse("DISPATCH_HOST is not omp; the role these clients belong to runs in an Oh My Pi pane");
}
const session = process.env.DISPATCH_SESSION_ID ?? "";
if (session === "") {
  refuse("DISPATCH_SESSION_ID names the session both clients act as, and it is not set");
}
const cwd = process.cwd();

async function cliClient(): Promise<DispatchClient> {
  const env = process.env;
  const file = handedConfigFile(env) ?? sessionConfigFile("omp", env);
  if (file.path === null) throw new Error(`dispatch: ${file.error}`);
  const { dispatch: resolution } = await sessionDispatchSettings(file, env, { cwd, session });
  if (!resolution.enabled) {
    throw new Error(
      resolution.error === null
        ? `dispatch: ${resolution.notice}`
        : `dispatch: dispatch config: ${resolution.error}`
    );
  }
  return sessionContext(
    {
      tool: "dispatch_comment",
      args: {},
      cwd,
      host: "omp",
      sessionId: session,
      config: resolution,
      env,
    },
    { problems: [], owner: { args: {}, ref: null, owner: null }, args: {}, pictures: [] }
  ).newClient();
}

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

interface WriteRequest {
  readonly id: string;
  readonly client: "cli" | "plugin";
  readonly method: string;
  readonly args: unknown[];
}

function print(line: Record<string, unknown>): void {
  process.stdout.write(`${JSON.stringify(line)}\n`);
}

async function write(request: WriteRequest): Promise<void> {
  const { id } = request;
  try {
    if (request.client !== "cli" && request.client !== "plugin") {
      throw new Error(`client ${JSON.stringify(request.client)} is neither cli nor plugin`);
    }
    if (request.method !== "comment") {
      throw new Error(`${JSON.stringify(request.method)} is not a write these clients make`);
    }
    if (!Array.isArray(request.args)) throw new Error("args is not a list");
    const client = request.client === "cli" ? await cliClient() : await pluginClient();
    await client.comment(...(request.args as Parameters<DispatchClient["comment"]>));
    print({ id, ok: true });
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

try {
  await cliClient();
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
