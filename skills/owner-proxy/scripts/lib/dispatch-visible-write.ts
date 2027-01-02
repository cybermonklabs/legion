import { basename } from "node:path";
import { asObject } from "./json.ts";
import { assertReportDestination } from "./report-destination.ts";
import { appendRunReport } from "./run-report-file.ts";

type Environment = Readonly<Record<string, string | undefined>>;

function option(args: readonly string[], name: string): string | undefined {
  for (let index = args.length - 1; index >= 0; index--) {
    const argument = args[index];
    if (argument === name) return args[index + 1];
    if (argument?.startsWith(`${name}=`)) return argument.slice(name.length + 1);
  }
}

const nonInboxCommands = new Set([
  "read",
  "search",
  "whoami",
  "doc-edit",
  "openapi",
  "help",
  "--help",
]);

const directCommands = new Set(["dispatch", "git", "gh", "gh-app-token", "envoy", "omp", "ctx"]);
const brokerWorkers = [
  "./act-send.ts",
  "./dispatch-list-transport.ts",
  "./daily-review-repair-transport.ts",
  "./datadog-monitoring.ts",
  "../kinds/github/transport.ts",
].map((path) => new URL(path, import.meta.url).pathname);
const lockedWorkers = [
  "./act.ts",
  "./learning-command.ts",
  "./learning-daily-command.ts",
  "./learning-file.ts",
].map((path) => new URL(path, import.meta.url).pathname);

function knownWorker(cmd: readonly string[], paths: readonly string[]): boolean {
  return cmd[0] === process.execPath && typeof cmd[1] === "string" && paths.includes(cmd[1]);
}

export function checkProcessCommand(cmd: readonly string[]): void {
  const executable = basename(cmd[0] ?? "");
  if (directCommands.has(executable)) return;
  if (
    executable === "tq" &&
    cmd.length === 15 &&
    cmd[1] === "sql" &&
    cmd[2] === "--format" &&
    cmd[3] === "JSONEachRow" &&
    cmd[14] === "-" &&
    ["owner", "from", "to", "after", "head"].every(
      (name, index) =>
        cmd[4 + index * 2] === "--param" && cmd[5 + index * 2]?.startsWith(`${name}=`)
    )
  )
    return;
  if (executable === "agent-secrets") {
    const separator = cmd.indexOf("--");
    if (separator < 0 && (cmd[1] === "self" || cmd[1] === "request")) return;
    if (separator >= 0) {
      const child = cmd.slice(separator + 1);
      if (cmd[1] === "--grant" && child.length === 1 && child[0] === "/bin/true") return;
      if (basename(child[0] ?? "") === "dispatch" || knownWorker(child, brokerWorkers)) return;
    }
  }
  if (executable === "flock") {
    const flags = cmd.slice(1, 5).join(" ");
    if (flags === "-n -E 73 -F" && knownWorker(cmd.slice(6), lockedWorkers)) return;
    if (
      cmd[1] === "--exclusive" &&
      cmd[2] === "--no-fork" &&
      knownWorker(cmd.slice(4), lockedWorkers)
    )
      return;
  }
  throw new Error(`Unsupported owner proxy subprocess: ${executable}`);
}

export interface DispatchRefusal {
  destination: string;
  reason: string;
}

const ISSUE_KEY = /^[A-Z][A-Z0-9]*-\d+$/;
const ASK_ID = /^[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}$/i;
const keyedProxyWorker = new URL("./dispatch-keyed-post.ts", import.meta.url).pathname;
const COMMENT_TARGETS = ["issue", "artifact", "agent", "reply_to", "ask"] as const;
const LEGACY_COMMENT_PATH = /^\/api\/v[12]\/(issues|artifacts)\/([^/?]+)\/comments$/;
const LEGACY_ARTIFACT_PATH = /^\/api\/v[12]\/(issues|projects)\/([^/?]+)\/artifacts$/;

export function finalCreateDestination(
  path: string | undefined,
  body: string | undefined
): string | undefined {
  const [route, query] = path?.split("?", 2) ?? [];
  if (route === "/api/v2/artifacts") {
    const params = new URLSearchParams(query);
    const issue = params.get("issue");
    if (params.size === 1 && issue && ISSUE_KEY.test(issue)) return `dispatch://${issue}`;
  }
  if (route !== "/api/v2/comments" || query !== undefined || body === undefined) return;
  let target: Record<string, unknown> | null;
  try {
    target = asObject(JSON.parse(body));
  } catch {
    return;
  }
  const named = COMMENT_TARGETS.filter((field) => target?.[field] !== undefined);
  const [field] = named;
  if (!field || named.length !== 1) return;
  const value = target?.[field];
  if (typeof value !== "string") return;
  if (field === "issue") return ISSUE_KEY.test(value) ? `dispatch://${value}` : undefined;
  if (field === "agent" && value.trim()) return `dispatch://agent/${encodeURIComponent(value)}`;
  if (ASK_ID.test(value)) return `dispatch://${field === "reply_to" ? "comment" : field}/${value}`;
}

export function legacyCreateDestination(path: string): string | undefined {
  const comment = LEGACY_COMMENT_PATH.exec(path);
  if (comment?.[1] === "issues" && ISSUE_KEY.test(comment[2])) return `dispatch://${comment[2]}`;
  if (comment && comment[1] !== "issues" && ASK_ID.test(comment[2]))
    return `dispatch://${comment[1].slice(0, -1)}/${comment[2]}`;
  const artifact = LEGACY_ARTIFACT_PATH.exec(path);
  if (artifact?.[1] === "issues" && ISSUE_KEY.test(artifact[2])) return `dispatch://${artifact[2]}`;
  if (artifact?.[1] === "projects" && /^[A-Z][A-Z0-9]*$/.test(artifact[2]))
    return `dispatch://${artifact[2]}`;
}

function keyedProxyDestination(args: readonly string[], stdin?: string): string | undefined {
  const [flag, socket, separator, , , childSocket, path] = args;
  if (
    args.length !== 9 ||
    flag !== "--socket" ||
    !socket ||
    separator !== "--" ||
    childSocket !== socket ||
    !path ||
    !knownWorker(args.slice(3), [keyedProxyWorker])
  )
    return;
  return finalCreateDestination(path, stdin) ?? legacyCreateDestination(path);
}

export function dispatchVisibleDestination(
  cmd: readonly string[],
  stdin?: string
): string | undefined {
  const broker = basename(cmd[0] ?? "") === "agent-secrets";
  const separator = broker ? cmd.indexOf("--") : -1;
  const command = separator >= 0 ? cmd.slice(separator + 1) : cmd;
  if (basename(command[0] ?? "") !== "dispatch") return;
  const [, subcommand, ...args] = command;
  if (subcommand && nonInboxCommands.has(subcommand)) return;
  if (subcommand === "proxy") return keyedProxyDestination(args, stdin) ?? "dispatch proxy";
  if (
    subcommand === "api" &&
    args.some((argument) => argument === "--method-file" || argument.startsWith("--method-file="))
  )
    throw new Error("Owner proxy Dispatch API calls require an explicit command-line method");
  const method = option(args, "--method")?.toUpperCase() ?? "GET";
  if (subcommand === "api" && (method === "GET" || method === "HEAD")) return;
  const path = option(args, "--path");
  if (subcommand === "api" && method === "POST") {
    if (path === "/api/v1/markdown/round-trip" || path === "/api/v2/markdown-round-trips") return;
    const destination = finalCreateDestination(
      path,
      option(args, "--body-file") === "-" ? stdin : undefined
    );
    if (destination) return destination;
  }
  return (
    option(args, "--ref") ??
    option(args, "--issue") ??
    option(args, "--project") ??
    path?.split("?", 1)[0] ??
    `dispatch ${subcommand ?? "command"}`
  );
}

export class DispatchDestinationRefused extends Error {
  constructor(readonly refusal: DispatchRefusal) {
    super(refusal.reason);
  }
}

export async function refuseDispatchDestination(
  destination: string,
  reason: string
): Promise<never> {
  await appendRunReport({
    type: "destination_refused",
    destination,
    at: new Date().toISOString(),
    error: reason,
  });
  throw new DispatchDestinationRefused({ destination, reason });
}

export async function withVisibleDispatchWrite<T>(
  destination: string,
  run: () => Promise<T>,
  env: Environment = process.env
): Promise<T> {
  try {
    assertReportDestination({ report_to: destination }, env);
  } catch (error) {
    return refuseDispatchDestination(
      destination,
      error instanceof Error ? error.message : String(error)
    );
  }
  return run();
}
