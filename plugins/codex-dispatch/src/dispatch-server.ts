import { homedir } from "node:os";
import { basename, dirname, join } from "node:path";
import { ownDispatchCommand } from "@legion/envoy-client/codex-command-env";
import {
  dispatchToolDefinition,
  dispatchToolRefusal,
  runDispatchCommand,
} from "@legion/envoy-client/codex-dispatch-tool";
import { activeDispatchSettings } from "@legion/envoy-client/dispatch-config";
import { DispatchClient } from "@legion/envoy-client/dispatch-http";
import { RetainedAcceptRequest } from "@legion/envoy-client/host/records";
import {
  type SessionConfigFile,
  sessionConfigFile,
  sessionDispatchSettings,
} from "@legion/envoy-client/session-settings";
import { isCommandBody } from "@legion/envoy-client/shell-host";
import {
  discoverSocketPath,
  followHostSessions,
  type HostAbiConnection,
  HostAbiError,
  type HostAbiEvent,
  type HostSession,
} from "@legion/host-abi";
import { acceptUserTurn } from "@legion/pi-shared/accept-user-turn";
import { renderFromEvent } from "@legion/pi-shared/person-turn-event";
import { Server } from "@modelcontextprotocol/sdk/server/index.js";
import { StdioServerTransport } from "@modelcontextprotocol/sdk/server/stdio.js";
import { CallToolRequestSchema, ListToolsRequestSchema } from "@modelcontextprotocol/sdk/types.js";
import { z } from "zod";
import { version as DISPATCH_SERVER_VERSION } from "../package.json" with { type: "json" };
import { publishQuestionSettings } from "./dispatch-question";

const DISPATCH_SERVER_NAME = "codex-dispatch";

const DISPATCH_INSTRUCTIONS =
  "For Dispatch work, including asks, use the `dispatch` tool. " +
  "Load the `using-dispatch` skill for the workflow.";

const DispatchToolArguments = z.object({
  args: z.array(z.string()),
  stdin: z.string().optional(),
});

function codexPluginDataDirectory(pluginRoot: string): string | undefined {
  const version = pluginRoot;
  const plugin = dirname(version);
  const marketplace = dirname(plugin);
  const cache = dirname(marketplace);
  const plugins = dirname(cache);
  if (basename(cache) !== "cache" || basename(plugins) !== "plugins") return undefined;
  return join(plugins, "data", `${basename(plugin)}-${basename(marketplace)}`);
}

function configuredValue(value: string | undefined): string | undefined {
  return value !== undefined && value.trim() !== "" ? value : undefined;
}
function stateDirectoryFor(pluginRoot: string): string {
  // biome-ignore-start lint/complexity/useLiteralKeys: noPropertyAccessFromIndexSignature.
  const fromEnv =
    configuredValue(process.env["PLUGIN_DATA"]) ??
    configuredValue(process.env["CLAUDE_PLUGIN_DATA"]);
  // biome-ignore-end lint/complexity/useLiteralKeys: see above.
  if (fromEnv !== undefined) return fromEnv;
  const fromInstall = codexPluginDataDirectory(pluginRoot);
  if (fromInstall !== undefined) return fromInstall;
  return join(
    configuredValue(process.env["XDG_STATE_HOME"]) ?? join(homedir(), ".local", "state"),
    "claude-envoy",
    "codex"
  );
}

const DISPATCH_USER_AGENT = `codex-dispatch/${DISPATCH_SERVER_VERSION}`;

async function createDispatchClient(
  sessionId: string,
  timeoutMs: number
): Promise<DispatchClient | undefined> {
  const configFile = sessionConfigFile("codex", process.env);
  const { dispatch } = await sessionDispatchSettings(configFile, process.env, {
    cwd: process.cwd(),
    session: sessionId,
  });
  const active = activeDispatchSettings(dispatch);
  if (active === null) return undefined;
  return new DispatchClient(active.url, active.credential, fetch, {
    deadlineMs: timeoutMs,
    userAgent: DISPATCH_USER_AGENT,
  });
}

const TurnEvent = z.strictObject({
  type: z.literal("person-turn"),
  session: z.string().min(1),
  conversation: z.string().min(1),
  content: z.string(),
  actor: z.strictObject({ kind: z.literal("user"), id: z.string().regex(/\S/) }),
  envelopeSource: z.literal("dispatch"),
  request: RetainedAcceptRequest.refine(
    ({ proof, timing }) =>
      (proof === undefined || /\S/.test(proof)) &&
      (timing === undefined ||
        z.iso.datetime({ offset: true }).safeParse(timing.envoy_stored_at).success)
  ),
  delivery: z.strictObject({
    id: z.string().min(1),
    resource: z.enum(["message", "comment"]),
    body: z.string(),
    bodyTruncated: z.boolean().optional(),
    mode: z.enum(["aside", "steer"]),
    attempt: z.number().int().positive(),
    issueKey: z.null(),
    direct: z.literal(true).optional(),
    replyFields: z.record(z.string(), z.string()),
  }),
});

interface ThreadInfo {
  readonly codexHome: string;
  readonly cwd: string;
}
async function lookupThread(
  client: HostAbiConnection,
  threadId: string
): Promise<ThreadInfo | undefined> {
  try {
    const raw: unknown = await client.call("lookup-thread");
    if (raw === null || raw === undefined) return undefined;
    if (typeof raw !== "object") return undefined;
    if (!("session_id" in raw) || !("codex_home" in raw) || !("cwd" in raw)) {
      return undefined;
    }
    const sid = raw.session_id;
    const ch = raw.codex_home;
    const cd = raw.cwd;
    if (sid !== threadId || typeof ch !== "string" || typeof cd !== "string") {
      return undefined;
    }
    return {
      codexHome: ch,
      cwd: cd,
    };
  } catch (error) {
    if (error instanceof HostAbiError) return undefined;
    throw error;
  }
}
async function runDispatchTool(
  lease: HostSession | undefined,
  configFile: SessionConfigFile,
  raw: unknown,
  thread: string | undefined,
  signal: AbortSignal
): Promise<{ readonly text: string; readonly isError?: boolean }> {
  const parsed = DispatchToolArguments.safeParse(raw);
  if (!parsed.success)
    return {
      isError: true,
      text: "dispatch: the tool takes args (a list of strings) and an optional stdin\n[exit 2]",
    };
  const refusal = dispatchToolRefusal(parsed.data.args);
  if (refusal !== undefined) return { isError: true, text: `${refusal}\n[exit 2]` };
  if (thread === undefined) {
    return {
      isError: true,
      text: "dispatch: this call names no Codex thread in _meta.threadId, so the dispatch tool ran nothing: it acts only as the thread Codex names there, never as a session a record or an argument names\n[exit 2]",
    };
  }
  if (!lease || lease.session !== thread || lease.signal.aborted) {
    return {
      isError: true,
      text: "dispatch: the Codex thread is not registered with @sjawhar/codex-envoy\n[exit 2]",
    };
  }
  const info = await lookupThread(lease.connection, thread);
  if (info === undefined || lease.signal.aborted) {
    return {
      isError: true,
      text: "dispatch: Envoy could not identify the requested Codex thread\n[exit 2]",
    };
  }

  if (signal.aborted) {
    return {
      isError: true,
      text: "dispatch: the call was cancelled before its command ran\n[exit 2]",
    };
  }

  const ownDirectory = process.cwd();
  const { env, isPinned } = await ownDispatchCommand(configFile, {
    baseEnv: process.env,
    home: info.codexHome,
    sessionId: thread,
    pluginDirectory: ownDirectory,
  });
  const cwd = isPinned ? info.cwd : ownDirectory;
  const dispatchScript = join(ownDirectory, "dist", "dispatch.js");
  if (signal.aborted || lease.signal.aborted) {
    return {
      isError: true,
      text: "dispatch: the thread changed or the call was cancelled before its command ran\n[exit 2]",
    };
  }
  const { code, output } = await runDispatchCommand(
    dispatchScript,
    parsed.data.args,
    parsed.data.stdin ?? "",
    { cwd, env }
  );
  return { text: `${output}${output.endsWith("\n") || output === "" ? "" : "\n"}[exit ${code}]` };
}

function subscriber(lease: HostSession) {
  const threadId = lease.session;
  return async ({ id, data }: HostAbiEvent) => {
    lease.signal.throwIfAborted();
    const refuse = (reason: string, attempt?: number) => ({
      id,
      accepted: false,
      result: { kind: "refused", messageId: id, reason, attempt },
    });
    if (
      typeof data === "object" &&
      data !== null &&
      "session" in data &&
      data.session !== threadId
    ) {
      return refuse("wrong session");
    }
    const parsed = TurnEvent.safeParse(data);
    if (!parsed.success) return refuse("invalid person-turn");
    const { delivery, request, conversation, session } = parsed.data;
    const { attempt, replyFields } = delivery;
    if (
      session !== threadId ||
      conversation !== threadId ||
      delivery.id !== id ||
      isCommandBody(delivery.body)
    )
      return refuse("wrong delivery", attempt);
    if (
      delivery.resource === "comment"
        ? delivery.direct !== true ||
          replyFields["target"] !== `session:${threadId}` ||
          Object.keys(replyFields).length !== 1
        : delivery.direct !== undefined || Object.keys(replyFields).length !== 0
    ) {
      return refuse("wrong recipient", attempt);
    }
    const { bodyTruncated, direct, ...fields } = delivery;
    const check = () => lease.signal.throwIfAborted();
    let reason = "not a candidate";
    const result = await acceptUserTurn({
      rendered: renderFromEvent({
        ...parsed.data,
        delivery: {
          ...fields,
          ...(bodyTruncated === undefined ? {} : { bodyTruncated }),
          ...(direct === undefined ? {} : { direct }),
        },
      }),
      handled: () => true,
      handle: () => {
        throw new Error("the owner must record the attempt before sending it");
      },
      retained: { request: async () => request, forget: async () => {} },
      dispatch: (ms) => createDispatchClient(threadId, ms),
      actorId: threadId,
      checkRecipient: check,
      warn: (refusal) => {
        reason = refusal.reason;
      },
    });
    check();
    if (result === undefined) return refuse(reason, attempt);
    if (result === "withdrawn") {
      return { id, accepted: false, result: { kind: "withdrawn", messageId: id, attempt } };
    }
    if (!("turn" in result)) return refuse("unexpected command", attempt);
    if (result.turn.mode !== delivery.mode)
      throw new Error("Dispatch changed the accepted delivery mode");
    return {
      id,
      accepted: true,
      result: { ...result.turn, kind: "accepted", attempt, conversation },
    };
  };
}

async function serve(): Promise<void> {
  const data = stateDirectoryFor(process.cwd());
  const service = await followHostSessions({
    resolve: () => discoverSocketPath(data),
    dependency: "@sjawhar/codex-envoy",
    handler: subscriber,
    ready: (lease) => publishQuestionSettings(data, lease.session, lease.signal),
  });
  const configFile = sessionConfigFile("codex", process.env);
  const server = new Server(
    { name: DISPATCH_SERVER_NAME, version: DISPATCH_SERVER_VERSION },
    {
      capabilities: { tools: {} },
      instructions: DISPATCH_INSTRUCTIONS,
    }
  );
  const tools = [dispatchToolDefinition()];
  server.setRequestHandler(ListToolsRequestSchema, async () => ({ tools }));
  server.setRequestHandler(CallToolRequestSchema, async (request, { signal }) => {
    if (request.params.name !== "dispatch") {
      return {
        content: [
          {
            text: `codex-dispatch: unknown tool ${JSON.stringify(request.params.name)}; this server provides only the dispatch tool`,
            type: "text" as const,
          },
        ],
        isError: true,
      };
    }

    const meta = request.params._meta;
    let thread: string | undefined;
    if (typeof meta === "object" && meta !== null && "threadId" in meta) {
      // biome-ignore lint/complexity/useLiteralKeys: noPropertyAccessFromIndexSignature.
      const tid = meta["threadId"];
      if (typeof tid === "string" && /^[0-9A-Za-z-]+$/.test(tid)) thread = tid;
    }

    const answer = await runDispatchTool(
      thread === undefined ? undefined : service.sessions.get(thread),
      configFile,
      request.params.arguments,
      thread,
      signal
    );
    return {
      content: [{ text: answer.text, type: "text" as const }],
      ...(answer.isError ? { isError: true } : {}),
    };
  });

  const stopped = Promise.withResolvers<void>();
  const finish = () => stopped.resolve();
  server.onclose = finish;
  process.stdin.once("end", finish);
  process.once("SIGTERM", finish);
  process.once("SIGINT", finish);
  try {
    await server.connect(new StdioServerTransport());
    await stopped.promise;
  } finally {
    service.close();
    process.stdin.off("end", finish);
    process.off("SIGTERM", finish);
    process.off("SIGINT", finish);
    await server.close();
  }
}

try {
  await serve();
} catch (error) {
  const message = error instanceof Error ? error.message : "unknown dispatch server failure";
  process.stderr.write(`Codex dispatch server failed: ${message}\n`);
  process.exit(1);
}
