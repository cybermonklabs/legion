import { lstatSync } from "node:fs";
import { parseArgs } from "node:util";

type Dispatch = (args: string[]) => string;

const liveRunHold = "/work/.tmp/sdd/c2-observation.Xm29fqPl/live-run-hold";

const usage = [
  "plant-dispatch.ts question --issue KEY --recipient EMAIL --marker ID --text QUESTION [--option LABEL] [--dry-run] [--allow-live]",
  "plant-dispatch.ts approval --issue KEY --recipient EMAIL --marker ID --artifact SLUG --text SUMMARY [--dry-run] [--allow-live]",
].join("\n");

function liveDestination(url: string | undefined): boolean {
  const problem = "Set DISPATCH_URL to the Dispatch server's HTTP or HTTPS URL before planting";
  let destination: URL;
  try {
    destination = new URL(url ?? "");
  } catch {
    throw new Error(problem);
  }
  if (destination.protocol !== "http:" && destination.protocol !== "https:") {
    throw new Error(problem);
  }
  return !["127.0.0.1", "[::1]", "localhost"].includes(destination.hostname);
}

function requireReleasedHold(extraHold: string | undefined): void {
  const holds = [liveRunHold, extraHold].filter(
    (path) => path && lstatSync(path, { throwIfNoEntry: false }) !== undefined
  );
  if (holds.length > 0) {
    throw new Error(`Live Dispatch fixture writes are held by ${holds.join(", ")}`);
  }
}

function requireRecipient(dispatch: Dispatch, issue: string, recipient: string) {
  const actual = JSON.parse(dispatch(["api", "--path", `/api/v1/issues/${issue}`])) as {
    key?: unknown;
    assignee?: unknown;
  } | null;
  if (
    actual?.key !== issue ||
    typeof actual.assignee !== "string" ||
    actual.assignee.toLowerCase() !== recipient
  ) {
    throw new Error(
      `The assignee of ${issue} must be the scratch test recipient before opening a card`
    );
  }
}

export function plantDispatch(
  args: string[],
  dispatch: Dispatch,
  env: Readonly<NodeJS.ProcessEnv> = process.env
): string {
  const {
    positionals,
    values: {
      issue,
      recipient,
      marker,
      text,
      artifact,
      option: options = [],
      "dry-run": dryRun,
      "allow-live": allowLive,
    },
  } = parseArgs({
    args,
    allowPositionals: true,
    options: {
      issue: { type: "string" },
      recipient: { type: "string" },
      marker: { type: "string" },
      text: { type: "string" },
      artifact: { type: "string" },
      option: { type: "string", multiple: true },
      "dry-run": { type: "boolean" },
      "allow-live": { type: "boolean" },
    },
  });
  const [kind] = positionals;
  if (positionals.length !== 1 || (kind !== "question" && kind !== "approval")) {
    throw new Error(usage);
  }
  if (
    !issue ||
    !/^[A-Z][A-Z0-9]*-[1-9][0-9]*$/.test(issue) ||
    !recipient ||
    !/^[^\s@]+@[^\s@]+$/.test(recipient) ||
    !marker ||
    !/^[a-zA-Z0-9_-]{1,80}$/.test(marker) ||
    !text?.trim()
  ) {
    throw new Error(
      "Provide a native issue key, the scratch recipient's email, a marker, and fixture text"
    );
  }
  const markedText = `[${marker}] ${text}`;
  let command: string[];
  if (kind === "question") {
    if (artifact !== undefined) throw new Error("--artifact applies to approval fixtures");
    command = ["ask", "--issue", issue, "--question", markedText];
    if (options.length > 0) {
      command.push("--options-json", JSON.stringify(options.map((label) => ({ label }))));
    }
  } else {
    if (!artifact?.trim() || options.length > 0) {
      throw new Error("Provide the approval artifact with --artifact and omit --option");
    }
    command = [
      "request-approval",
      "--issue",
      issue,
      "--artifact",
      artifact,
      "--summary",
      markedText,
    ];
  }
  if (dryRun) return dispatch([...command, "--dry-run"]);
  const live = liveDestination(env.DISPATCH_URL);
  if (live) {
    if (!allowLive) {
      throw new Error("Dispatch fixture writes outside loopback require --allow-live");
    }
    requireReleasedHold(env.OWNER_PROXY_LIVE_RUN_HOLD);
  }
  requireRecipient(dispatch, issue, recipient.toLowerCase());
  if (live) requireReleasedHold(env.OWNER_PROXY_LIVE_RUN_HOLD);
  return dispatch(command);
}

function dispatchCommand(args: string[]): string {
  const reply = Bun.spawnSync(["dispatch", ...args], {
    stdin: "ignore",
    stdout: "pipe",
    stderr: "pipe",
  });
  if (!reply.success) {
    throw new Error(reply.stderr.toString().trim() || `dispatch exited ${reply.exitCode}`);
  }
  if (reply.stderr.length > 0) process.stderr.write(reply.stderr);
  return reply.stdout.toString();
}

if (import.meta.main) {
  try {
    if (process.argv.length === 3 && process.argv[2] === "--help") console.log(usage);
    else process.stdout.write(plantDispatch(process.argv.slice(2), dispatchCommand));
  } catch (error) {
    console.error(
      error instanceof Error ? error.message : "Could not prepare the Dispatch fixture"
    );
    process.exitCode = 1;
  }
}
