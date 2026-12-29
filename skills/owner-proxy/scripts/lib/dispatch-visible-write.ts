import { basename } from "node:path";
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

export function dispatchVisibleDestination(cmd: readonly string[]): string | undefined {
  const broker = basename(cmd[0] ?? "") === "agent-secrets";
  const separator = broker ? cmd.indexOf("--") : -1;
  const command = separator >= 0 ? cmd.slice(separator + 1) : cmd;
  if (basename(command[0] ?? "") !== "dispatch") return;
  const [, subcommand, ...args] = command;
  if (subcommand && nonInboxCommands.has(subcommand)) return;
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

export class DispatchDestinationRefused extends Error {}
export class DispatchPostOmitted extends Error {}

export async function withVisibleDispatchWrite<T>(
  destination: string,
  run: () => Promise<T>,
  env: Environment = process.env
): Promise<T> {
  try {
    assertReportDestination({ report_to: destination }, env);
  } catch (error) {
    await appendRunReport({
      type: "destination_refused",
      destination,
      at: new Date().toISOString(),
      error: String(error),
    });
    throw new DispatchDestinationRefused(String(error));
  }
  return run();
}
