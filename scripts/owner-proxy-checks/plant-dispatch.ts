import { lstatSync, readFileSync } from "node:fs";
import { parseArgs } from "node:util";

type Dispatch = (args: string[]) => string;

const usage = [
  "plant-dispatch.ts question --issue KEY --recipient EMAIL --marker ID --text QUESTION [--option LABEL] [--dry-run] [--allow-live]",
  "plant-dispatch.ts approval --issue KEY --recipient EMAIL --marker ID --artifact SLUG --text SUMMARY [--dry-run] [--allow-live]",
  "For isolated loopback writes, set OWNER_PROXY_ISOLATED_PRIMARY_ARTIFACT_ID from a freshly created issue on the isolated stack.",
  "For live writes, OWNER_PROXY_LIVE_RUN_HOLD must name a file containing released.",
].join("\n");

function isLoopbackDestination(url: string | undefined): boolean {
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
  return ["127.0.0.1", "[::1]", "localhost"].includes(destination.hostname);
}

function requireReleasedHold(path: string | undefined): void {
  if (!path) {
    throw new Error("Set OWNER_PROXY_LIVE_RUN_HOLD to the live Dispatch hold file before planting");
  }
  if (!lstatSync(path, { throwIfNoEntry: false })?.isFile()) {
    throw new Error(`The live Dispatch hold file ${path} must be present`);
  }
  if (readFileSync(path, "utf8").trim() !== "released") {
    throw new Error(`Live Dispatch fixture writes are held by ${path}`);
  }
}

function requireRecipient(
  dispatch: Dispatch,
  issue: string,
  recipient: string,
  scratchArtifact: string | undefined
) {
  const actual = JSON.parse(dispatch(["api", "--path", `/api/v1/issues/${issue}`])) as {
    key?: unknown;
    assignee?: unknown;
    primary_artifact_id?: unknown;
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
  if (scratchArtifact !== undefined && actual.primary_artifact_id !== scratchArtifact) {
    throw new Error(`The Dispatch issue ${issue} does not match the isolated primary artifact`);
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
  const loopback = isLoopbackDestination(env.DISPATCH_URL);
  const scratchArtifact =
    loopback && !allowLive ? env.OWNER_PROXY_ISOLATED_PRIMARY_ARTIFACT_ID?.trim() : undefined;
  if (!scratchArtifact) {
    if (!allowLive) {
      throw new Error(
        "Dispatch fixture writes require an isolated primary artifact or --allow-live"
      );
    }
    requireReleasedHold(env.OWNER_PROXY_LIVE_RUN_HOLD);
  }
  requireRecipient(dispatch, issue, recipient.toLowerCase(), scratchArtifact);
  if (!scratchArtifact) requireReleasedHold(env.OWNER_PROXY_LIVE_RUN_HOLD);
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
