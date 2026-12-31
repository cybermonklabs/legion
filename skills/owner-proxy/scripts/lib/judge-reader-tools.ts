import { appendFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { packetArchitecture } from "../kinds/github/architecture.ts";
import { captureCommand } from "./commands.ts";
import {
  decisionReadAnswer,
  decisionReadHistoryKey,
  decisionReadPath,
  requiredDecisionRead,
} from "./decision-read-answer.ts";
import { withoutAskSearchSnippets, withoutCurrentAsk } from "./decision-read-evidence.ts";
import { dispatchGet } from "./dispatch-ask.ts";
import { field, stringField } from "./json.ts";
import { readDecisionDispatch } from "./judge-linked-reads.ts";
import {
  JudgeReadHttpAnswer,
  JudgeReadHttpFailure,
  PersistentJudgeReadFailure,
  UnreadableJudgeFact,
  withJudgeRead,
} from "./judge-read-failures.ts";
import {
  judgeDirectory,
  loadActiveJudgeConfig,
  loadJudgeJob,
  RequiredReadFailed,
} from "./judge-runtime.ts";

export { decisionReadPath } from "./decision-read-answer.ts";
export const DECISION_READ_FAILURE_FILE = "decision-read-failure.json";
export const DECISION_READ_PHASE = "decision support ";

const identityPath = "/api/v1/whoami";

export function recordDecisionReadFailure(directory: string, error: unknown): boolean {
  const unreadable =
    error instanceof PersistentJudgeReadFailure || error instanceof UnreadableJudgeFact;
  if (!unreadable && !(error instanceof RequiredReadFailed)) return false;
  writeFileSync(
    join(directory, DECISION_READ_FAILURE_FILE),
    JSON.stringify({ reason: error.message, unreadable }),
    { mode: 0o600 }
  );
  return true;
}

export interface DecisionEvidence {
  kind: "answer" | "review" | "principle";
  link: string;
  date: string;
  quotes: string[];
  context: string;
  same_question: boolean;
}

interface ReaderHost {
  on(
    event: "tool_call",
    handler: (event: {
      toolName: string;
      input: { path?: string };
    }) => { block: true; reason: string } | undefined
  ): void;
  registerTool(tool: {
    name: string;
    label: string;
    description: string;
    parameters: {
      type: "object";
      properties: Record<string, { type: "string" }>;
      required: string[];
    };
    execute: (
      id: string,
      input: Record<string, string>
    ) => Promise<{ content: { type: "text"; text: string }[] }>;
  }): void;
}

const skillPath =
  /^skill:\/\/((?:dispatch-decision-support|using-dispatch))(?:\/(SKILL\.md|references\/[a-z-]+\.md))?$/;

export function evidenceList(value: unknown): DecisionEvidence[] {
  if (!Array.isArray(value)) throw new Error("The decision support reader did not return a list");
  let previous = Infinity;
  for (const evidence of value) {
    const date = stringField(evidence, "date");
    const time = Date.parse(date);
    const kind = stringField(evidence, "kind");
    const quotes = field(evidence, "quotes");
    const same = field(evidence, "same_question");
    if (
      !["answer", "review", "principle"].includes(kind) ||
      !stringField(evidence, "link") ||
      !stringField(evidence, "context") ||
      typeof same !== "boolean" ||
      (kind === "principle" && same) ||
      !Array.isArray(quotes) ||
      quotes.length === 0 ||
      quotes.some((quote) => typeof quote !== "string" || !quote.trim()) ||
      !/^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d+)?(?:Z|[+-]\d\d:\d\d)$/.test(date) ||
      !Number.isFinite(time) ||
      time > previous
    ) {
      throw new Error("The decision support reader returned invalid or unsorted evidence");
    }
    previous = time;
  }
  return value;
}

export default function readerTools(host: ReaderHost): void {
  const cut = process.env.OWNER_PROXY_READER_CUT ?? "";
  const checkout = process.env.OWNER_PROXY_READER_CHECKOUT;
  const owner = process.env.OWNER_PROXY_READER_OWNER ?? "";
  const askId = process.env.OWNER_PROXY_READER_ASK;
  const packetRepository = process.env.OWNER_PROXY_READER_REPOSITORY;
  const jobSession = process.env.OWNER_PROXY_READER_JOB_SESSION;
  const directory = process.env.OWNER_PROXY_JUDGE_DIRECTORY;
  const required = new Set<string>(JSON.parse(process.env.OWNER_PROXY_READER_REQUIRED ?? "[]"));
  if (!directory) throw new Error("The reader needs its own directory");
  if (Number.isNaN(Date.parse(cut)) || !checkout || !owner)
    throw new Error("The reader needs a dated checkout and owner");
  const allowed = new Set<string>();
  host.on("tool_call", ({ toolName, input }) =>
    allowed.has(toolName) ||
    (toolName === "read" &&
      /^artifact:\/\/\d+(?::(?:raw|[\d,+-]+)){0,2}$/.test(input.path ?? "")) ||
    (toolName === "write" && input.path?.startsWith("xd://") && allowed.has(input.path.slice(5)))
      ? undefined
      : { block: true, reason: "Use one of the decision reader's read-only tools." }
  );

  let savedJob:
    | Promise<{
        job: Awaited<ReturnType<typeof loadJudgeJob>>;
        config: ReturnType<typeof loadActiveJudgeConfig>;
      }>
    | undefined;
  let dispatchFailure: unknown;
  const pendingReads = new Map<string, Promise<unknown>>();
  async function readAnswer(path: string, isRequired: boolean): Promise<unknown> {
    try {
      return await readDecisionDispatch(path, owner, async (requested) =>
        decisionReadAnswer(requested, await dispatchGet(requested))
      );
    } catch (error) {
      if (!isRequired && error instanceof JudgeReadHttpAnswer)
        return { status: error.status, reason: "not found" };
      if (
        !isRequired &&
        error instanceof JudgeReadHttpFailure &&
        [400, 409, 422].includes(error.status)
      )
        return { status: error.status };
      throw error;
    }
  }

  async function trackedRead(path: string, isRequired: boolean): Promise<unknown> {
    if (!jobSession) return readAnswer(path, isRequired);
    savedJob ??= loadJudgeJob(jobSession)
      .then((job) => ({ job, config: loadActiveJudgeConfig(job) }))
      .catch((error: unknown) => {
        throw new RequiredReadFailed("Could not read the saved judgement for decision support", {
          cause: error,
        });
      });
    const { job, config } = await savedJob;
    return withJudgeRead(config, job.work, DECISION_READ_PHASE + decisionReadHistoryKey(path), () =>
      readAnswer(path, isRequired)
    );
  }

  async function readDispatch(path: string): Promise<unknown> {
    if (dispatchFailure) throw dispatchFailure;
    const pending = pendingReads.get(path);
    if (pending) return pending;
    const isRequired = requiredDecisionRead(path, required);
    const reading = trackedRead(path, isRequired)
      .catch((error: unknown) => {
        const failure =
          error instanceof UnreadableJudgeFact ||
          error instanceof PersistentJudgeReadFailure ||
          error instanceof RequiredReadFailed
            ? error
            : new RequiredReadFailed(
                `Could not read ${path} with Dispatch${error instanceof JudgeReadHttpFailure ? ` (HTTP ${error.status})` : ""}`,
                { cause: error }
              );
        if (
          jobSession &&
          (isRequired || !(failure instanceof UnreadableJudgeFact)) &&
          !dispatchFailure &&
          recordDecisionReadFailure(judgeDirectory(jobSession), failure)
        ) {
          dispatchFailure = failure;
        }
        throw failure;
      })
      .finally(() => pendingReads.delete(path));
    pendingReads.set(path, reading);
    return reading;
  }

  function register(
    name: string,
    description: string,
    keys: string[],
    read: (input: Record<string, string>) => Promise<unknown>
  ) {
    allowed.add(name);
    host.registerTool({
      name,
      label: name,
      description,
      parameters: {
        type: "object",
        properties: Object.fromEntries(keys.map((key) => [key, { type: "string" }])),
        required: keys,
      },
      async execute(_id, input) {
        const value = await read(input);
        return {
          content: [
            {
              type: "text",
              text: typeof value === "string" ? value : JSON.stringify(value, null, 2),
            },
          ],
        };
      },
    });
  }
  register(
    "decision_read_skill",
    "Read the installed Decision Support or Using Dispatch skill and their reference files by skill:// link.",
    ["uri"],
    async ({ uri }) => {
      const match = skillPath.exec(uri ?? "");
      if (!match) throw new Error("Use a Decision Support or Using Dispatch skill link");
      const relative = match[2] ?? "SKILL.md";
      const path = join(import.meta.dir, "../../..", match[1] ?? "", relative);
      const text = await Bun.file(path).text();
      appendFileSync(
        join(directory, "skills.jsonl"),
        `${JSON.stringify({ skill: match[1], path: relative })}\n`,
        { mode: 0o600 }
      );
      return text;
    }
  );
  register(
    "decision_identity",
    "Identify the Dispatch caller and configured owner for evidence provenance.",
    [],
    async () => {
      const identity = await readDispatch(identityPath);
      return {
        owner,
        caller: JSON.stringify(identity),
        as_of: cut,
      };
    }
  );
  register(
    "decision_dispatch_read",
    "Read a Dispatch API path at the fixed cutoff. Use /api/v1/issues/<KEY> for dispatch read, /api/v1/search?q=... for search, and the history routes in the skill for pages.",
    ["path"],
    async ({ path }) => {
      if (!path) throw new Error("Name the Dispatch API path");
      const datedPath = decisionReadPath(path, cut);
      const evidence = await readDispatch(datedPath);
      if (!askId) return evidence;
      const visible = datedPath.startsWith("/api/v1/search?")
        ? await withoutAskSearchSnippets(evidence, askId, (id) =>
            readDispatch(decisionReadPath(`/api/v1/comments/${id}`, cut))
          )
        : evidence;
      if (dispatchFailure) throw dispatchFailure;
      return withoutCurrentAsk(visible, askId) ?? { withheld: true };
    }
  );
  register(
    "decision_architecture",
    "Read a root or component ARCHITECTURE.md with git revision and date. Supply the issue's resolved owner/repository and a checkout-relative path.",
    ["repository", "path"],
    async ({ repository, path }) => {
      if (!repository || !path) throw new Error("Name a checkout-relative ARCHITECTURE.md path");
      if (packetRepository) {
        if (packetRepository.toLowerCase() !== repository.toLowerCase()) {
          throw new Error("The requested repository is not bound to this judgement");
        }
        const segments = path.split("/");
        if (
          segments.at(-1) !== "ARCHITECTURE.md" ||
          segments.some((part) => !part || part === "." || part === ".." || part.includes("\0"))
        ) {
          throw new Error("Name a checkout-relative ARCHITECTURE.md path");
        }
        return (await packetArchitecture(directory, repository, path)) ?? { path, missing: true };
      }
      if (!/^(?:[a-zA-Z\d_-][a-zA-Z\d._-]*\/)*ARCHITECTURE\.md$/.test(path)) {
        throw new Error("Name a checkout-relative ARCHITECTURE.md path");
      }
      const git = async (...args: string[]) =>
        captureCommand(["git", "-C", checkout, ...args], { timeoutMs: 10_000 });
      const remote = await git("remote", "get-url", "origin");
      if (
        remote.code !== 0 ||
        !remote.stdout
          .trim()
          .replace(/\.git$/, "")
          .endsWith(`/${repository}`)
      ) {
        throw new Error("The requested repository is unavailable in the checkout");
      }
      const head = await git("log", "-1", "--format=%H %cI", `--before=${cut}`, "HEAD");
      const [revision, date] = head.stdout.trim().split(" ");
      if (head.code !== 0 || !revision || !date)
        throw new Error("No checkout revision at the evidence cutoff");
      const version = await git("show", `${revision}:${path}`);
      return version.code === 0
        ? { path, revision, date, text: version.stdout }
        : { path, revision, missing: true };
    }
  );
}
