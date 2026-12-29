import { parseArgs } from "node:util";

type Dispatch = (args: string[]) => string;

const usage = [
  "plant-dispatch.ts question --issue KEY --recipient EMAIL --marker ID --text QUESTION [--option LABEL] [--dry-run]",
  "plant-dispatch.ts approval --issue KEY --recipient EMAIL --marker ID --artifact SLUG --text SUMMARY [--dry-run]",
].join("\n");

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

export function plantDispatch(args: string[], dispatch: Dispatch): string {
  const {
    positionals,
    values: { issue, recipient, marker, text, artifact, option: options = [], "dry-run": dryRun },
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
  const flags = dryRun ? ["--dry-run"] : [];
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
  if (!dryRun) requireRecipient(dispatch, issue, recipient.toLowerCase());
  return dispatch([...command, ...flags]);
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
