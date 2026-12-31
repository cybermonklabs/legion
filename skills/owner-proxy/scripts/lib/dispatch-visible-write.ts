import { basename } from "node:path";
import { type GitHubVisibleWrite, githubVisibleWrite } from "./github-visible-write.ts";
import { assertReportDestination, isolatedReportOrigin } from "./report-destination.ts";
import { claimReportPost } from "./report-post-budget.ts";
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
  "./daily-review-repair-transport.ts",
  "./datadog-monitoring.ts",
  "../kinds/github/transport.ts",
].map((path) => new URL(path, import.meta.url).pathname);
const lockedWorkers = ["./act.ts", "./learning-command.ts", "./learning-file.ts"].map(
  (path) => new URL(path, import.meta.url).pathname
);

function knownWorker(cmd: readonly string[], paths: readonly string[]): boolean {
  return cmd[0] === process.execPath && typeof cmd[1] === "string" && paths.includes(cmd[1]);
}

export function checkProcessCommand(cmd: readonly string[]): void {
  const executable = basename(cmd[0] ?? "");
  if (directCommands.has(executable)) return;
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

export function dispatchVisibleDestination(cmd: readonly string[]): string | undefined {
  const broker = basename(cmd[0] ?? "") === "agent-secrets";
  const separator = broker ? cmd.indexOf("--") : -1;
  const command = separator >= 0 ? cmd.slice(separator + 1) : cmd;
  if (basename(command[0] ?? "") !== "dispatch") return;
  const [, subcommand, ...args] = command;
  if (subcommand && nonInboxCommands.has(subcommand)) return;
  if (
    subcommand === "api" &&
    args.some((argument) => argument === "--method-file" || argument.startsWith("--method-file="))
  )
    throw new Error("Owner proxy Dispatch API calls require an explicit command-line method");
  const method = option(args, "--method")?.toUpperCase() ?? "GET";
  if (subcommand === "api" && (method === "GET" || method === "HEAD")) return;
  return (
    option(args, "--ref") ??
    option(args, "--issue") ??
    option(args, "--project") ??
    option(args, "--path")?.split("?", 1)[0] ??
    `dispatch ${subcommand ?? "command"}`
  );
}

type VisibleWrite = { source: "dispatch"; destination: string } | GitHubVisibleWrite;

export function visibleCommandWrite(
  cmd: readonly string[],
  env: Environment
): VisibleWrite | undefined {
  if (basename(cmd[0] ?? "") === "gh") return githubVisibleWrite(cmd, env.GH_HOST);
  const destination = dispatchVisibleDestination(cmd);
  if (destination) return { source: "dispatch", destination };
}

export class DispatchDestinationRefused extends Error {
  constructor(readonly refusal: DispatchRefusal) {
    super(refusal.reason);
  }
}
export class DispatchPostOmitted extends Error {}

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

async function withVisibleWrite<T>(
  write: VisibleWrite,
  run: () => Promise<T>,
  env: Environment
): Promise<T> {
  const { destination } = write;
  try {
    if (write.source === "github") {
      const isolated = isolatedReportOrigin(env);
      if (!isolated || write.hostname !== new URL(isolated).host)
        throw new Error(`GitHub write to ${destination} requires the attested loopback hostname`);
    } else {
      assertReportDestination({ report_to: destination }, env);
    }
  } catch (error) {
    return refuseDispatchDestination(
      destination,
      error instanceof Error ? error.message : String(error)
    );
  }
  return run();
}

export function withDispatchPostBudget<T>(
  destination: string,
  env: Environment,
  body: string | undefined,
  post: () => Promise<T>,
  summarize: (issue: string, body: string) => Promise<{ code: number | null; stderr: string }>
): Promise<T | undefined> {
  return withVisiblePostBudget({ source: "dispatch", destination }, env, body, post, summarize);
}

export function withVisiblePostBudget<T>(
  write: VisibleWrite,
  env: Environment,
  body: string | undefined,
  post: () => Promise<T>,
  summarize: (issue: string, body: string) => Promise<{ code: number | null; stderr: string }>,
  guard?: { check: () => Promise<boolean>; skipped: T }
): Promise<T | undefined> {
  const { destination } = write;
  return withVisibleWrite(
    write,
    async () => {
      const origin = isolatedReportOrigin(env);
      const issue = /^(?:dispatch:\/\/|\/api\/v[12]\/issues\/)?([A-Z][A-Z0-9]*-\d+)(?:\/|$)/.exec(
        destination
      )?.[1];
      const { sent, settled } = await claimReportPost(
        { destination, body },
        issue && origin ? { issue, origin } : undefined
      );
      if (!sent) return undefined;
      if (guard && !(await guard.check())) return guard.skipped;
      return withVisibleWrite(
        write,
        async () => {
          const result = post();
          if (settled?.target && settled.target.origin === isolatedReportOrigin(env)) {
            const { target, count, window } = settled;
            const record = { destination: `dispatch://${target.issue}`, count, window };
            try {
              const response = await summarize(
                target.issue,
                `${count} additional owner proxy Dispatch posts were omitted in the previous reporting window.`
              );
              if (response.code !== 0)
                throw new Error(response.stderr || `Dispatch exited ${response.code}`);
              await appendRunReport({ type: "report_omission_posted", ...record });
            } catch (error) {
              await appendRunReport({
                type: "report_omission_post_failed",
                ...record,
                error: String(error),
              }).catch((journalError: unknown) => console.error(String(journalError)));
            }
          }
          return result;
        },
        env
      );
    },
    env
  );
}
