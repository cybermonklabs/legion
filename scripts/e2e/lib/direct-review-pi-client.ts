import { mkdir, mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { pathToFileURL } from "node:url";
import { type ReviewToolCall, serveReviewer } from "./direct-review-session";

interface Result {
  present: boolean;
  text: string;
  error: boolean;
}

interface LegionTool {
  name: string;
  execute(
    id: string,
    args: unknown,
    signal: undefined,
    onUpdate: undefined,
    context: unknown
  ): Promise<{ content: { type: string; text?: string }[]; isError?: boolean }>;
}

const hostMode = "--run-installed-plugin";
const noop = () => {};

function requiredEnv(name: string): string {
  const value = process.env[name];
  if (!value) throw new Error(`${name} is required in the Pi fixture environment`);
  return value;
}

/** @internal Load the published package selected by the fixture command line. */
async function runTool(packageDirectory: string, args: unknown): Promise<Result> {
  const sessionID = requiredEnv("DIRECT_REVIEW_PI_SESSION_ID");
  const sessionFile = requiredEnv("DIRECT_REVIEW_PI_SESSION_FILE");
  let inTurn = false;
  const context = {
    cwd: process.cwd(),
    hasUI: false,
    isIdle: () => !inTurn,
    setInterval: noop,
    setTimeout: noop,
    sessionManager: {
      getSessionId: () => sessionID,
      getSessionFile: () => sessionFile,
      ensureOnDisk: async () => {},
      getBranch: () => [],
    },
    ui: { notify: noop },
  };
  type Handler = (event: object, ctx: typeof context) => unknown;
  const handlers = new Map<string, Handler[]>();
  const toolSchema = () => schema;
  const schema = {
    describe: toolSchema,
    optional: toolSchema,
    min: toolSchema,
    max: toolSchema,
    int: toolSchema,
  };
  let legionTool: LegionTool | undefined;
  let activeTools: string[] = [];
  const pi = {
    zod: {
      object: toolSchema,
      string: toolSchema,
      number: toolSchema,
      boolean: toolSchema,
      array: toolSchema,
      enum: toolSchema,
      unknown: toolSchema,
    },
    on(event: string, handler: Handler) {
      const existing = handlers.get(event);
      if (existing) existing.push(handler);
      else handlers.set(event, [handler]);
    },
    registerTool(tool: LegionTool) {
      if (tool.name === "legion") legionTool = tool;
    },
    getActiveTools: () => activeTools,
    setActiveTools: (tools: string[]) => {
      activeTools = tools;
    },
    registerCommand: noop,
    appendEntry: noop,
    sendMessage: noop,
    sendUserMessage: noop,
    setSessionName: noop,
  };
  const emit = async (event: string) => {
    for (const handler of handlers.get(event) ?? []) await handler({ type: event }, context);
  };

  const extension = await import(pathToFileURL(join(packageDirectory, "dist/legion.js")).href);
  await extension.default(pi);
  const globals = globalThis as typeof globalThis & Record<symbol, unknown>;
  const loaded = globals[Symbol.for("legion.pi-legion.loaded")] as { envoyInterface: number };
  globals[Symbol.for("legion.pi-shared.envoy-plugin-interface")] = {
    version: loaded.envoyInterface,
    publishers: [import.meta.url],
    roleClaim: {
      instances: [{ sessionID: () => sessionID, claim: noop, subscribe: noop }],
      managedSessions: new Set<string>(),
    },
    injectedUserTurns: new Map(),
    bootstrappedSession: {},
  };

  try {
    await emit("session_start");
    if (!legionTool) return { present: false, text: "", error: false };
    const tool = legionTool;
    const call: ReviewToolCall = async (input) => {
      const answer = await tool.execute("fixture-review", input, undefined, undefined, context);
      return {
        present: true,
        text: answer.content
          .flatMap((block) => (block.type === "text" ? [block.text] : []))
          .join("\n"),
        error: answer.isError === true,
      };
    };
    if (typeof args === "string") {
      await serveReviewer(args, async () => {
        inTurn = true;
        await emit("agent_start");
        return call;
      });
      return { present: true, text: "", error: false };
    }
    await emit("agent_start");
    return await call(args);
  } finally {
    await emit("session_shutdown");
  }
}

async function runInHost(
  packageDirectory: string,
  environmentFile: string,
  args: string
): Promise<Result> {
  const fixture: unknown = await Bun.file(environmentFile).json();
  if (
    !fixture ||
    typeof fixture !== "object" ||
    Array.isArray(fixture) ||
    Object.values(fixture).some((value) => typeof value !== "string")
  ) {
    throw new Error("The Pi fixture environment must be a JSON object containing only strings");
  }
  const environment = fixture as Record<string, string>;
  const serving = args === "--serve";
  const control = environment.DIRECT_REVIEW_CONTROL_DIR;
  const hostDirectory = await mkdtemp(join(tmpdir(), "direct-review-pi-"));
  try {
    const modules = join(hostDirectory, "@oh-my-pi");
    await mkdir(join(modules, "pi-coding-agent"), { recursive: true });
    await mkdir(join(modules, "pi-utils"));
    await Bun.write(join(modules, "pi-coding-agent/index.js"), "export {};\n");
    await Bun.write(
      join(modules, "pi-utils/index.js"),
      `
export const logger = { debug() {}, info() {}, warn: console.warn, error: console.error };
export const postmortem = { register: () => () => {}, quit: (code) => process.exit(code) };
`
    );
    const child = Bun.spawn(
      [
        process.execPath,
        "--no-env-file",
        import.meta.path,
        hostMode,
        resolve(packageDirectory),
        serving ? JSON.stringify(control) : args,
      ],
      {
        cwd: serving ? process.cwd() : environment.LEGION_WORKSPACE,
        env: {
          ...(serving ? process.env : {}),
          PATH: process.env.PATH,
          HOME: hostDirectory,
          ...environment,
          NODE_PATH: hostDirectory,
        },
        stdin: serving ? "inherit" : "ignore",
        stdout: serving ? "inherit" : "pipe",
        stderr: "pipe",
      }
    );
    if (serving) {
      const [status, stderr] = await Promise.all([child.exited, new Response(child.stderr).text()]);
      if (stderr) process.stderr.write(stderr);
      if (status !== 0) throw new Error(`Pi Legion pane exited with status ${status}`);
      return { present: true, text: "", error: false };
    }
    const [status, stdout, stderr] = await Promise.all([
      child.exited,
      new Response(child.stdout).text(),
      new Response(child.stderr).text(),
    ]);
    if (status !== 0)
      throw new Error(stderr.trim() || `Pi Legion setup exited with status ${status}`);
    if (stderr) process.stderr.write(stderr);
    return JSON.parse(stdout) as Result;
  } finally {
    await rm(hostDirectory, { recursive: true, force: true });
  }
}

const args = process.argv.slice(2);
const child = args[0] === hostMode;
try {
  if (args.length !== 3)
    throw new Error(
      "Usage: bun direct-review-pi-client.ts PACKAGE_DIR FIXTURE_ENV_JSON TOOL_ARGS_JSON"
    );
  const result = child
    ? await runTool(args[1], JSON.parse(args[2]))
    : await runInHost(args[0], args[1], args[2]);
  if (args[2] !== "--serve" && !(child && typeof JSON.parse(args[2]) === "string")) {
    process.stdout.write(`${JSON.stringify(result)}\n`);
  }
} catch (error) {
  const text = error instanceof Error ? error.message : String(error);
  if (child) process.stderr.write(`${text}\n`);
  else process.stdout.write(`${JSON.stringify({ present: false, text, error: true })}\n`);
  process.exitCode = 1;
}
