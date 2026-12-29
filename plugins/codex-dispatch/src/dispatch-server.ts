/**
 * codex-dispatch MCP server.
 *
 * Serves the dispatch tool for Codex sessions.
 * Uses host-abi's Unix socket client to look up thread info from codex-envoy.
 * Refuses without codex-envoy, naming it.
 */
import { spawn } from "node:child_process";
import { accessSync, existsSync, readdirSync, readFileSync, unwatchFile, watchFile } from "node:fs";
import { readdir } from "node:fs/promises";
import { homedir } from "node:os";
import { delimiter, dirname, isAbsolute, join, resolve } from "node:path";
import type { DispatchDelivery } from "@legion/envoy-client/delivery";
import { commandAt, MULTI_WORD_COMMANDS } from "@legion/envoy-client/dispatch-command";
import { activeDispatchSettings } from "@legion/envoy-client/dispatch-config";
import {
  DISPATCH_TOOL_DEADLINE_MS,
  DISPATCH_WRITE_RETRY,
  DispatchClient,
} from "@legion/envoy-client/dispatch-http";
import { SESSION_VARIABLES } from "@legion/envoy-client/dispatch-session-directory";
import {
  type SessionConfigFile,
  sessionConfigFile,
  sessionDispatchSettings,
  sessionDispatchUrl,
} from "@legion/envoy-client/session-settings";
import {
  HOST_ABI_POINTER_FILENAME,
  HostAbiClient,
  type HostAbiConnection,
  HostAbiError,
} from "@legion/host-abi";
import { acceptUserTurn, type UserTurnRefusal } from "@legion/pi-shared/accept-user-turn";
import {
  type PersonTurnAccepted,
  type PersonTurnDisposition,
  type PersonTurnEvent,
  renderFromEvent,
  type SubscriberPhase,
} from "@legion/pi-shared/person-turn-event";
import { Server } from "@modelcontextprotocol/sdk/server/index.js";
import { StdioServerTransport } from "@modelcontextprotocol/sdk/server/stdio.js";
import { CallToolRequestSchema, ListToolsRequestSchema } from "@modelcontextprotocol/sdk/types.js";
import { z } from "zod";

const DISPATCH_SERVER_NAME = "codex-dispatch";
const DISPATCH_SERVER_VERSION = "1.0.0";

const DISPATCH_INSTRUCTIONS =
  "For Dispatch work, including asks, use the `dispatch` tool. " +
  "Load the `using-dispatch` skill for the workflow.";

const DispatchToolArguments = z.object({
  args: z.array(z.string()),
  stdin: z.string().optional(),
});

const DISPATCH_TOOL_TIMEOUT_MS =
  2 * DISPATCH_TOOL_DEADLINE_MS + DISPATCH_WRITE_RETRY.runWithinMs + DISPATCH_WRITE_RETRY.silenceMs;

/** Resolve the host-abi socket from env, pointer file, or PLUGIN_DATA convention. */
function hostAbiClient(): HostAbiClient {
  // biome-ignore lint/complexity/useLiteralKeys: noPropertyAccessFromIndexSignature in claude-envoy's tsconfig.
  const socket = process.env["HOST_ABI_SOCKET"]?.trim();
  // biome-ignore lint/complexity/useLiteralKeys: noPropertyAccessFromIndexSignature in claude-envoy's tsconfig.
  const pointer = process.env["HOST_ABI_POINTER_FILE"]?.trim();
  return new HostAbiClient({
    socketPath: socket || undefined,
    pointerFile: pointer || discoverPointerFile() || undefined,
  });
}

function discoverPointerFile(): string | undefined {
  // biome-ignore lint/complexity/useLiteralKeys: noPropertyAccessFromIndexSignature in claude-envoy's tsconfig.
  const pluginData = process.env["PLUGIN_DATA"]?.trim();
  if (!pluginData) return undefined;
  const dataRoot = dirname(pluginData);
  try {
    for (const entry of readdirSync(dataRoot)) {
      if (!entry.startsWith("codex-envoy")) continue;
      const candidate = join(dataRoot, entry, HOST_ABI_POINTER_FILENAME);
      if (existsSync(candidate)) return candidate;
    }
  } catch {
    // data root not readable — no convention available
  }
  return undefined;
}

/** Check whether codex-envoy is reachable via host-abi. */
async function envoyReachable(client: HostAbiClient, session: string): Promise<boolean> {
  return client.ping(session);
}

const DISPATCH_USER_AGENT = `codex-dispatch/${DISPATCH_SERVER_VERSION}`;

/**
 * Create a DispatchClient from the session's dispatch settings.
 * Returns undefined when Dispatch is off or unconfigured.
 */
async function createDispatchClient(
  session: string,
  timeoutMs: number
): Promise<DispatchClient | undefined> {
  const configFile = sessionConfigFile("codex", process.env);
  const { dispatch } = await sessionDispatchSettings(configFile, process.env, {
    cwd: process.cwd(),
    session,
  });
  const active = activeDispatchSettings(dispatch);
  if (active === null) return undefined;
  return new DispatchClient(active.url, active.credential, fetch, {
    deadlineMs: timeoutMs,
    userAgent: DISPATCH_USER_AGENT,
  });
}

/**
 * Validate that event data is a well-formed PersonTurnEvent.
 * Returns a reason string on failure, undefined on success.
 */
function validateEvent(
  data: Readonly<Record<string, unknown>>,
  session: string
): string | undefined {
  if (data.type !== "person-turn") return "not a person-turn";
  if (data.session !== session) return "wrong session";
  if (data.delivery === undefined) return "missing delivery";
  const delivery = data.delivery as DispatchDelivery;
  if (delivery.id === undefined || delivery.id === "") return "missing delivery.id";
  if (delivery.mode !== "aside" && delivery.mode !== "steer") return "invalid delivery mode";
  return undefined;
}

// --- Dispatch tool command allowlist ---

interface DispatchToolCommand {
  readonly process: string | null;
  readonly signIn: string | null;
  readonly hostFile: string | null;
  readonly secret: string | null;
  readonly refusedOptions?: Readonly<Record<string, string>>;
}

const SESSION_COMMAND: DispatchToolCommand = {
  hostFile: null,
  process: null,
  secret: null,
  signIn: null,
};

const API_WRITE_REASON =
  "it can send a write whose body names another session as actor; use the named dispatch command for writes, or omit --method to send a GET";
const JOB_RESULT_REASON =
  "it records a CI job result outside the calling session; omit --project to record an issue check result as this session";

const DISPATCH_TOOL_COMMANDS: Readonly<Record<string, DispatchToolCommand>> = {
  "accept-suggestion": SESSION_COMMAND,
  answer: SESSION_COMMAND,
  answers: SESSION_COMMAND,
  api: {
    ...SESSION_COMMAND,
    refusedOptions: {
      "--method": API_WRITE_REASON,
      "--method-file": API_WRITE_REASON,
    },
  },
  "architecture-source": SESSION_COMMAND,
  "architecture-sync": SESSION_COMMAND,
  artifact: SESSION_COMMAND,
  "artifact-delete": SESSION_COMMAND,
  "artifact-rename": SESSION_COMMAND,
  "artifact-restore": SESSION_COMMAND,
  ask: SESSION_COMMAND,
  claim: SESSION_COMMAND,
  comment: SESSION_COMMAND,
  config: SESSION_COMMAND,
  constraint: SESSION_COMMAND,
  constraints: SESSION_COMMAND,
  "delete-comment": SESSION_COMMAND,
  "delete-message": SESSION_COMMAND,
  "delivery-rank": SESSION_COMMAND,
  deploy: SESSION_COMMAND,
  deploys: SESSION_COMMAND,
  "doc-edit": SESSION_COMMAND,
  "doc-read": SESSION_COMMAND,
  "edit-ask": SESSION_COMMAND,
  "edit-comment": SESSION_COMMAND,
  "edit-message": SESSION_COMMAND,
  "envoy-credential": {
    hostFile: null,
    process: null,
    secret:
      "prints this machine's live Envoy credential, which the tool's answer would carry into the model's context",
    signIn: null,
  },
  finding: SESSION_COMMAND,
  follow: SESSION_COMMAND,
  followers: SESSION_COMMAND,
  "handoff-read": SESSION_COMMAND,
  "handoff-write": SESSION_COMMAND,
  inbox: SESSION_COMMAND,
  issue: SESSION_COMMAND,
  "issue blocker add": SESSION_COMMAND,
  "issue blocker remove": SESSION_COMMAND,
  "issue-update": SESSION_COMMAND,
  issues: SESSION_COMMAND,
  lens: SESSION_COMMAND,
  lenses: SESSION_COMMAND,
  limits: SESSION_COMMAND,
  login: {
    hostFile:
      "replaces the shared device-login file (AGENT_SECRETS_DEVICE_LOGIN_FILE or ~/.config/legion/device-login.json) with a new sign-in",
    process: null,
    secret: null,
    signIn:
      "replaces the machine's shared device sign-in at the secrets broker for every session on this host",
  },
  "merge-bot-shadow": SESSION_COMMAND,
  "merge-bot-staging": SESSION_COMMAND,
  message: SESSION_COMMAND,
  "next-issue": SESSION_COMMAND,
  "open-asks": SESSION_COMMAND,
  "parent-approve": SESSION_COMMAND,
  "plan-approve": SESSION_COMMAND,
  plans: SESSION_COMMAND,
  pointer: SESSION_COMMAND,
  "premortem-convert": SESSION_COMMAND,
  priorities: SESSION_COMMAND,
  project: SESSION_COMMAND,
  projects: SESSION_COMMAND,
  proposed: SESSION_COMMAND,
  proxy: {
    hostFile: "creates a unix socket on the host at the caller-named --socket path",
    process: "starts the caller-named command as a host process outside Codex's sandbox",
    secret: null,
    signIn: null,
  },
  read: SESSION_COMMAND,
  "reject-suggestion": SESSION_COMMAND,
  related: SESSION_COMMAND,
  "reopen-comment": SESSION_COMMAND,
  "request-approval": SESSION_COMMAND,
  "resolve-ask": SESSION_COMMAND,
  "resolve-comment": SESSION_COMMAND,
  result: {
    ...SESSION_COMMAND,
    refusedOptions: {
      "--project": JOB_RESULT_REASON,
      "--project-file": JOB_RESULT_REASON,
    },
  },
  results: SESSION_COMMAND,
  review: SESSION_COMMAND,
  risk: SESSION_COMMAND,
  search: SESSION_COMMAND,
  "send-to-agent": SESSION_COMMAND,
  settle: SESSION_COMMAND,
  "spec-form": SESSION_COMMAND,
  "spec-source": SESSION_COMMAND,
  state: SESSION_COMMAND,
  steps: SESSION_COMMAND,
  suggest: SESSION_COMMAND,
  unfollow: SESSION_COMMAND,
  whoami: SESSION_COMMAND,
};

function toolSubcommand(args: readonly string[]): {
  readonly subcommand: string;
  readonly rest: readonly string[];
} {
  const named = commandAt(args);
  if (named !== undefined && named.words > 1) {
    return { subcommand: named.command, rest: args.slice(named.words) };
  }
  const names = Object.values(MULTI_WORD_COMMANDS).map((name) => name.split(" "));
  const group = names.find(
    (words) => words.length > 2 && words.slice(0, -1).every((word, index) => args[index] === word)
  );
  const length = group === undefined ? 1 : Math.min(group.length, args.length);
  return { subcommand: args.slice(0, length).join(" "), rest: args.slice(length) };
}

function dispatchToolRefusal(args: readonly string[]): string | undefined {
  const [first] = args;
  if (first === undefined || first === "--help") return undefined;
  const { subcommand, rest } = toolSubcommand(args);
  const entry = Object.hasOwn(DISPATCH_TOOL_COMMANDS, subcommand)
    ? DISPATCH_TOOL_COMMANDS[subcommand]
    : undefined;
  if (entry === undefined) {
    return `dispatch: subcommand ${JSON.stringify(subcommand)} is not supported by Codex's dispatch tool. dispatch --help lists CLI commands, not this tool's allowed list; proxy and login require a terminal`;
  }
  const reasons = [entry.process, entry.signIn, entry.hostFile, entry.secret].filter(
    (reason): reason is string => reason !== null
  );
  if (reasons.length > 0) {
    return `dispatch: subcommand ${JSON.stringify(subcommand)} is not allowed through Codex's dispatch tool because it ${reasons.join("; and it ")}`;
  }
  if (entry.refusedOptions !== undefined) {
    for (const token of rest) {
      if (!token.startsWith("--")) continue;
      const eq = token.indexOf("=");
      const flag = eq === -1 ? token : token.slice(0, eq);
      const reason = Object.hasOwn(entry.refusedOptions, flag)
        ? entry.refusedOptions[flag]
        : undefined;
      if (reason !== undefined) {
        return `dispatch: ${subcommand} ${flag} is not allowed through Codex's dispatch tool because ${reason}`;
      }
    }
  }
  return undefined;
}

// --- Dispatch command environment ---

const DISPATCH_TOOL_PATHS: Readonly<Record<string, boolean>> = {
  AGENT_SECRETS_DEVICE_LOGIN_FILE: true,
  AGENT_SECRETS_KEY_DIR: true,
  AGENT_SECRETS_MACHINE_TOKEN_FILE: true,
  AGENT_SECRETS_SIGNIN_CLIENT_SECRET_FILE: true,
  AGENT_SECRETS_SIGNIN_DIR: false,
  CIPHER_TOKEN_FILE: true,
  DISPATCH_BROKER_DPOP_KEY_FILE: false,
  DISPATCH_BROKER_TOKEN_FILE: false,
  DISPATCH_STATE_DIR: false,
  DISPATCH_TOKEN_FILE: false,
  ENVOY_TOKEN_FILE: false,
  HOME: false,
  NODE_EXTRA_CA_CERTS: false,
  SSL_CERT_DIR: false,
  SSL_CERT_FILE: false,
  XDG_STATE_HOME: false,
};

const DISPATCH_TOOL_DEFAULT_PATH = "/usr/local/bin:/usr/bin:/bin";

function dispatchCommandEnv(
  baseEnv: Readonly<Record<string, string | undefined>>,
  options: {
    readonly home: string;
    readonly sessionId: string;
    readonly configFilePath: string | null;
  }
): Record<string, string> {
  const env: Record<string, string> = {};
  for (const [name, value] of Object.entries(baseEnv)) {
    if (value === undefined) continue;
    if (!Object.hasOwn(DISPATCH_TOOL_PATHS, name)) {
      env[name] = value;
      continue;
    }
    const path = DISPATCH_TOOL_PATHS[name] ? value.trim() : value;
    env[name] = path === "" ? value : resolve(path);
  }
  for (const variable of SESSION_VARIABLES) delete env[variable];
  // biome-ignore-start lint/complexity/useLiteralKeys: noPropertyAccessFromIndexSignature in claude-envoy's tsconfig.
  const pathEntries = (baseEnv["PATH"] ?? "").split(delimiter).filter((e) => isAbsolute(e));
  env["PATH"] = pathEntries.length > 0 ? pathEntries.join(delimiter) : DISPATCH_TOOL_DEFAULT_PATH;
  env["CODEX_HOME"] = options.home;
  env["CODEX_THREAD_ID"] = options.sessionId;
  env["DISPATCH_HOST"] = "codex";
  if (options.configFilePath !== null) env["ENVOY_CONFIG_FILE"] = options.configFilePath;
  // biome-ignore-end lint/complexity/useLiteralKeys: see above.
  return env;
}

async function pinOwnDispatchServer(
  env: Record<string, string>,
  configFile: SessionConfigFile,
  ownDirectory: string
): Promise<boolean> {
  // biome-ignore-start lint/complexity/useLiteralKeys: noPropertyAccessFromIndexSignature in claude-envoy's tsconfig.
  if ((env["DISPATCH_URL"] ?? "") !== "") return true;
  delete env["DISPATCH_URL"];
  const url = await sessionDispatchUrl(configFile, env, { cwd: ownDirectory });
  if (url === undefined) return false;
  env["DISPATCH_URL"] = url;
  // biome-ignore-end lint/complexity/useLiteralKeys: see above.
  return true;
}

function runDispatchCommand(
  script: string,
  args: readonly string[],
  stdin: string,
  options: { readonly cwd: string; readonly env: Record<string, string> }
): Promise<{ readonly code: number; readonly output: string }> {
  const { promise, resolve: done } = Promise.withResolvers<{
    readonly code: number;
    readonly output: string;
  }>();
  const child = spawn(process.execPath, ["--no-env-file", "--config=/dev/null", script, ...args], {
    cwd: options.cwd,
    env: options.env,
    stdio: ["pipe", "pipe", "pipe"],
  });
  let output = "";
  const take = (chunk: Buffer): void => {
    output += chunk.toString();
  };
  child.stdout.on("data", take);
  child.stderr.on("data", take);
  const timer = setTimeout(() => child.kill("SIGKILL"), DISPATCH_TOOL_TIMEOUT_MS);
  child.on("error", (error) => {
    clearTimeout(timer);
    done({ code: 2, output: `dispatch: could not run ${script}: ${error.message}\n` });
  });
  child.on("close", (code, signal) => {
    clearTimeout(timer);
    done({
      code: code ?? 2,
      output: signal === null ? output : `${output}dispatch: stopped by ${signal}\n`,
    });
  });
  child.stdin.on("error", () => undefined);
  child.stdin.end(stdin);
  return promise;
}

// --- Transcript lookup for dispatch tool cwd ---

const foundTranscripts = new Map<string, string | null>();

async function findTranscript(home: string, threadId: string): Promise<string | null> {
  if (!/^[0-9A-Za-z-]+$/.test(threadId)) return null;
  const key = `${home}\0${threadId}`;
  const known = foundTranscripts.get(key);
  if (known !== undefined) return known;
  const sessionsDir = join(home, "sessions");
  try {
    const entries = await readdir(sessionsDir, { withFileTypes: true });
    for (const entry of entries) {
      if (!entry.isDirectory()) continue;
      const transcriptPath = join(sessionsDir, entry.name, "transcript.jsonl");
      try {
        accessSync(transcriptPath);
        const recordPath = join(sessionsDir, entry.name, "session.json");
        try {
          const record = JSON.parse(readFileSync(recordPath, "utf8"));
          if (
            typeof record === "object" &&
            record !== null &&
            "session_id" in record &&
            record.session_id === threadId
          ) {
            foundTranscripts.set(key, transcriptPath);
            return transcriptPath;
          }
        } catch {}
      } catch {}
    }
  } catch {
    // fall through
  }
  foundTranscripts.set(key, null);
  return null;
}

function latestTurnCwd(transcriptPath: string | null): string | undefined {
  if (transcriptPath === null) return undefined;
  try {
    const text = readFileSync(transcriptPath, "utf8");
    const lines = text.trim().split("\n");
    for (let i = lines.length - 1; i >= 0; i--) {
      try {
        const entry = JSON.parse(lines[i] as string);
        if (
          typeof entry === "object" &&
          entry !== null &&
          "type" in entry &&
          entry.type === "turn_start" &&
          "cwd" in entry &&
          typeof entry.cwd === "string"
        ) {
          return entry.cwd;
        }
      } catch {}
    }
  } catch {
    return undefined;
  }
  return undefined;
}

// --- Read the ps start time for a process ---

function _processStarted(pid: number): string | undefined {
  try {
    const stat = readFileSync(`/proc/${pid}/stat`, "utf8");
    const fields = stat.split(" ");
    // Field 22 (0-indexed) is starttime in jiffies
    return fields[21];
  } catch {
    return undefined;
  }
}

// --- Host-abi session lookup ---

interface ThreadInfo {
  readonly sessionId: string;
  readonly codexHome: string;
  readonly cwd: string;
  readonly transcriptPath: string | null;
}

async function lookupThread(
  client: HostAbiClient,
  threadId: string
): Promise<ThreadInfo | undefined> {
  try {
    const result = (await client.call("lookup-thread", threadId)) as {
      readonly session_id: string;
      readonly codex_home: string;
      readonly cwd: string;
      readonly transcript_path: string | null;
    } | null;
    if (result === null) return undefined;
    return {
      sessionId: result.session_id,
      codexHome: result.codex_home,
      cwd: result.cwd,
      transcriptPath: result.transcript_path,
    };
  } catch (error) {
    if (error instanceof HostAbiError) return undefined;
    throw error;
  }
}

// --- Server entry point ---

function dispatchToolDefinition() {
  return {
    description:
      "Run allowed Dispatch commands as this session, outside Codex's sandbox. Read the command output and exit code. " +
      'Use `args: ["--help"]` to list CLI commands, including some this tool refuses. ' +
      "Use `dispatch proxy` and `dispatch login` only in a terminal outside this tool. " +
      "This tool refuses commands that start a process you name, change shared sign-in, write to a host path you name or print a credential. " +
      "`dispatch api` accepts only GET here. Omit `--method` and `--method-file`. " +
      "`dispatch result` records this session's issue check, not a project job. Omit `--project` and `--project-file`. " +
      "Dispatch exits 0 on success, 1 on refusal or failure, and 2 for invalid usage, session or configuration. " +
      "The wrapper also reports 2 if it rejects the call, cannot start Dispatch, or the process stops by signal. " +
      "Read the diagnostic. If it says `stopped by`, check whether any write took effect before retrying. " +
      "Retry a read that returns `ANSWER_NOT_KEPT`. " +
      "If `dispatch issue blocker add` or `dispatch issue blocker remove` exits 1, check the issue before retrying. The write may have succeeded.",
    inputSchema: {
      properties: {
        args: {
          description:
            'Pass each argument after `dispatch` as one item. For example, use `["search", "--query", "merge queue"]`.',
          items: { type: "string" },
          type: "array",
        },
        stdin: {
          description:
            "Pass text on standard input when a flag reads `-`, for example `--body-file -`.",
          type: "string",
        },
      },
      required: ["args"],
      type: "object",
    },
    name: "dispatch",
  };
}

async function runDispatchTool(
  abiClient: HostAbiClient,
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

  // Look up the thread's session via host-abi
  const info = await lookupThread(abiClient, thread);

  if (signal.aborted) {
    return {
      isError: true,
      text: "dispatch: the call was cancelled before its command ran\n[exit 2]",
    };
  }

  const sessionId = thread;
  const codexHomeValue =
    // biome-ignore lint/complexity/useLiteralKeys: noPropertyAccessFromIndexSignature in claude-envoy's tsconfig.
    info?.codexHome ?? (process.env["CODEX_HOME"]?.trim() || join(homedir(), ".codex"));
  const env = dispatchCommandEnv(process.env, {
    configFilePath: configFile.path,
    home: codexHomeValue,
    sessionId,
  });
  const ownDirectory = process.cwd();
  const pinned = await pinOwnDispatchServer(env, configFile, ownDirectory);
  const transcript = info?.transcriptPath ?? (await findTranscript(codexHomeValue, sessionId));
  const turnCwd = pinned ? (latestTurnCwd(transcript) ?? info?.cwd ?? homedir()) : ownDirectory;
  const dispatchScript = join(ownDirectory, "dist", "dispatch.js");
  const { code, output } = await runDispatchCommand(
    dispatchScript,
    parsed.data.args,
    parsed.data.stdin ?? "",
    { cwd: turnCwd, env }
  );
  return { text: `${output}${output.endsWith("\n") || output === "" ? "" : "\n"}[exit ${code}]` };
}

// --- Main server ---

async function serve(): Promise<void> {
  const abiClient = hostAbiClient();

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
      const tid = meta.threadId;
      if (typeof tid === "string" && /^[0-9A-Za-z-]+$/.test(tid)) thread = tid;
    }

    // Verify codex-envoy is reachable via host-abi
    const reachable = await envoyReachable(abiClient, thread ?? "unknown");
    if (!reachable) {
      return {
        content: [
          {
            text: "dispatch: the codex-envoy plugin is not installed. Install @sjawhar/codex-envoy for Dispatch to work.\n[exit 2]",
            type: "text" as const,
          },
        ],
        isError: true,
      };
    }

    const answer = await runDispatchTool(
      abiClient,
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

  process.stdin.once("end", () => process.exit(0));
  await server.connect(new StdioServerTransport());

  // Subscribe to host-abi person-turn events.  Dispatch owns the person-
  // turn policy: it runs acceptUserTurn from pi-shared/accept-user-turn
  // against each PersonTurnEvent from the Envoy plugin.
  //
  // The subscriber receives PersonTurnEvent data, reconstructs a
  // RenderInboundResult via renderFromEvent, calls acceptUserTurn (which
  // calls Dispatch's HTTP API), and returns a PersonTurnDisposition.
  //
  // The thread identity comes from the marker file (LEGION_CODEX_THREAD_FILE)
  // for managed agents, or from CODEX_THREAD_ID for ordinary sessions.
  //
  // On session teardown, the connection closes and the host-abi server
  // sees SUBSCRIBER_DISCONNECTED.
  let _eventConn: HostAbiConnection | undefined;
  let _subscriberPhase: SubscriberPhase = "not-started";
  const handled = new Set<string>();
  let _acceptedCount = 0;
  let _lastAccepted: { messageId: string; mode: "aside" | "steer"; at: number } | undefined;
  let _lastRefused: { messageId: string; reason: string; at: number } | undefined;

  const connectAndSubscribe = async (threadId: string): Promise<void> => {
    _subscriberPhase = "connecting";
    try {
      const conn = await abiClient.connect(threadId);
      conn.onEvent(async (event) => {
        const data = event.data as Record<string, unknown>;

        // Validate the event structure.
        const validationError = validateEvent(data, threadId);
        if (validationError !== undefined) {
          _lastRefused = {
            messageId: (data.messageId as string) ?? event.id,
            reason: validationError,
            at: Date.now(),
          };
          return { id: event.id, accepted: false, result: validationError };
        }

        // Reconstruct a RenderInboundResult from the PersonTurnEvent
        // and run the full acceptance policy.
        const personEvent = data as unknown as PersonTurnEvent;
        const rendered = renderFromEvent(personEvent);

        const result = await acceptUserTurn({
          rendered,
          frame:
            personEvent.frame !== undefined
              ? {
                  storedAt: personEvent.frame.storedAt,
                  receivedAtMonotonicMs: personEvent.frame.receivedAtMonotonicMs,
                  // claimFirstHandling cannot cross process boundaries.
                  // The subscriber creates its own proof key inside
                  // acceptUserTurn when no claim function is provided.
                  claimFirstHandling: undefined,
                }
              : undefined,
          handled: (key) => handled.has(key),
          handle: (key, _delivery) => {
            handled.add(key);
          },
          dispatch: (ms) => createDispatchClient(threadId, ms),
          actorId: threadId,
          checkRecipient: () => {
            // Session identity does not change inside the MCP server
            // process.  In the envoy channel-server, this checks that
            // the channel recipient has not moved to another conversation.
          },
          warn: (refusal: UserTurnRefusal) => {
            const { delivery, reason } = refusal;
            process.stderr.write(
              `codex-dispatch: person-turn refused for ${delivery.id}#${delivery.attempt}: ${reason}\n`
            );
            _lastRefused = {
              messageId: delivery.id,
              reason,
              at: Date.now(),
            };
          },
        });

        if (result === undefined) {
          // isUserTurnCandidate returned false, or the HTTP accept was
          // refused.  The warn callback already recorded the refusal.
          return {
            id: event.id,
            accepted: false,
            result: {
              kind: "refused",
              messageId: personEvent.delivery.id,
              reason: "not a candidate",
            } satisfies PersonTurnDisposition,
          };
        }

        if (result === "withdrawn") {
          // Dispatch refused the take because a Stop withdrew the
          // attempt first (409 ACCEPT_WITHDRAWN).
          _lastRefused = {
            messageId: personEvent.delivery.id,
            reason: "withdrawn",
            at: Date.now(),
          };
          return {
            id: event.id,
            accepted: false,
            result: {
              kind: "withdrawn",
              messageId: personEvent.delivery.id,
            } satisfies PersonTurnDisposition,
          };
        }

        // Accepted: Dispatch's HTTP API confirmed the take.
        _acceptedCount++;
        _lastAccepted = {
          messageId: result.turn.messageId,
          mode: result.turn.mode,
          at: Date.now(),
        };
        const disposition: PersonTurnAccepted = {
          kind: "accepted",
          messageId: result.turn.messageId,
          body: result.turn.body,
          mode: result.turn.mode,
          conversation: personEvent.conversation,
        };
        return { id: event.id, accepted: true, result: disposition };
      });
      await conn.subscribe();
      _subscriberPhase = "connected";
      _eventConn = conn;
      conn.onClose(() => {
        _subscriberPhase = "disconnected";
      });
    } catch (err: unknown) {
      _subscriberPhase = "failed";
      const msg = err instanceof Error ? err.message : String(err);
      process.stderr.write(`codex-dispatch: host-abi event subscription failed: ${msg}\n`);
    }
  };

  // biome-ignore-start lint/complexity/useLiteralKeys: noPropertyAccessFromIndexSignature in claude-envoy's tsconfig.
  const markerFile = process.env["LEGION_CODEX_THREAD_FILE"];
  const threadEnv = process.env["CODEX_THREAD_ID"];
  // biome-ignore-end lint/complexity/useLiteralKeys: see above.

  if (markerFile !== undefined) {
    // Managed agent: try reading the marker now; if absent, watch for it.
    const tryReadMarker = (): string | undefined => {
      try {
        const raw = readFileSync(markerFile, "utf8");
        const parsed = JSON.parse(raw) as { threadId?: string };
        if (typeof parsed.threadId === "string") return parsed.threadId;
      } catch {
        // Not yet written or unreadable.
      }
      return undefined;
    };
    const threadId = tryReadMarker();
    if (threadId !== undefined) {
      await connectAndSubscribe(threadId);
    } else {
      // Watch the marker file.  When the Go daemon writes it, connect
      // and stop watching.  This replaces the bounded 5x200ms retry.
      watchFile(markerFile, { interval: 100 }, () => {
        const id = tryReadMarker();
        if (id !== undefined) {
          unwatchFile(markerFile);
          void connectAndSubscribe(id);
        }
      });
    }
  } else if (threadEnv !== undefined) {
    // Ordinary session: the thread identity is in the environment.
    await connectAndSubscribe(threadEnv);
  }
  // If neither marker nor CODEX_THREAD_ID is set, no subscription.
  // The dispatch plugin still serves the dispatch tool but does not
  // receive person-turn events through host-abi.

  // Keep alive until stdin closes
  const { promise } = Promise.withResolvers<void>();
  await promise;
}

try {
  await serve();
} catch (error) {
  const message = error instanceof Error ? error.message : "unknown dispatch server failure";
  process.stderr.write(`Codex dispatch server failed: ${message}\n`);
  process.exit(1);
}
