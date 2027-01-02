import { appendFileSync, existsSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { captureCommand } from "./commands.ts";
import {
  decisionReadAnswer,
  decisionReadHistoryKey,
  decisionReadPath,
  hasArtifactText,
  identityPath,
  issueAskList,
  ownerAnswerHistory,
  requiredDecisionRead,
} from "./decision-read-answer.ts";
import {
  decisionComments,
  withoutAskSearchSnippets,
  withoutCurrentAsk,
} from "./decision-read-evidence.ts";
import { type DecisionQualification, filterDecisionRead } from "./decision-read-qualification.ts";
import { askIdFromPath, dispatchGet, dispatchOmissions, listIssueAsks } from "./dispatch-ask.ts";
import { asObject, field, stringField } from "./json.ts";
import { githubRepositoryFromOrigin } from "./judge-architecture.ts";
import { readGitHubArchitecture } from "./judge-architecture-github.ts";
import { gitObject } from "./judge-architecture-source.ts";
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
export const LINKED_PRINCIPLE_READS_FILE = "linked-principle-reads.jsonl";
export const DECISION_READ_PHASE = "decision support ";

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

type ApprovedSpec = { number: number; markdown: string };

function linkedPrinciples(instructions: unknown) {
  const value = field(instructions, "linked_principles");
  if (value === undefined) return [];
  if (!Array.isArray(value)) throw new Error("The judge's linked principles list is unreadable");
  return value.map((row: unknown) => {
    const source = stringField(row, "source");
    const ref = stringField(row, "ref");
    const artifact = stringField(row, "artifact");
    const version = field(row, "version");
    const markdown = field(row, "markdown");
    const approval = field(row, "approval") ?? "approved";
    const approved_at = field(row, "approved_at");
    const readableApproval =
      (approval === "draft" && approved_at === null) ||
      (approval === "approved" &&
        typeof approved_at === "string" &&
        Number.isFinite(Date.parse(approved_at)));
    if (
      !source ||
      !ref ||
      !artifact ||
      typeof version !== "number" ||
      !Number.isSafeInteger(version) ||
      version < 1 ||
      typeof markdown !== "string" ||
      (approval === "approved" && !markdown.trim()) ||
      !readableApproval
    )
      throw new Error("The judge's linked principle is unreadable");
    return { source, ref, artifact, version, markdown, approval, approved_at };
  });
}

export function linkedPrincipleCatalog(instructions: unknown) {
  return linkedPrinciples(instructions).map(({ source, ref, approval }) => ({
    source,
    ref,
    approval,
  }));
}

export function linkedPrincipleEvidence(instructions: unknown) {
  const artifacts = new Map<string, string>();
  const approved = new Map<string, ApprovedSpec>();
  const linked = linkedPrinciples(instructions);
  for (const { source, ref, artifact, version, markdown, approval } of linked) {
    artifacts.set(source.split("@")[0], artifact);
    artifacts.set(ref.split("@")[0], artifact);
    if (approval === "approved") approved.set(artifact, { number: version, markdown });
  }
  return ({ link, quotes }: DecisionEvidence) => {
    const source = link.split("#")[0];
    const ref = source.split("@")[0];
    const artifact = artifacts.get(ref);
    if (artifact === undefined) return true;
    const spec = approved.get(artifact);
    return (
      spec !== undefined &&
      source === `${ref}@v${spec.number}` &&
      quotes.every((quote) => spec.markdown.includes(quote))
    );
  };
}

function readApprovedSpecContent(
  instructions: unknown,
  linked: ReturnType<typeof linkedPrinciples>
) {
  const reads = new Map<string, ApprovedSpec | null>();
  const artifacts = field(instructions, "spec_artifacts");
  const guidance = field(instructions, "guidance");
  if (artifacts === undefined && guidance === undefined) return reads;
  if (!Array.isArray(artifacts) || !Array.isArray(guidance))
    throw new Error("The judge's approved Spec list is unreadable");
  for (const artifact of artifacts) {
    if (typeof artifact !== "string" || !/^[a-f\d-]{36}$/.test(artifact))
      throw new Error("The judge's configured Spec has no readable artifact ID");
    reads.set(artifact, null);
  }
  for (const spec of [...guidance, ...linked.filter(({ approval }) => approval === "approved")]) {
    const artifact = stringField(spec, "artifact");
    const number = field(spec, "version");
    const markdown = field(spec, "markdown");
    if (
      !reads.has(artifact) ||
      typeof number !== "number" ||
      !Number.isSafeInteger(number) ||
      number < 1 ||
      typeof markdown !== "string" ||
      !markdown.trim()
    )
      throw new Error("The judge's approved Spec version is unreadable");
    reads.set(artifact, { number, markdown });
  }
  return reads;
}

const documentTextFields: Record<string, true> = {
  markdown: true,
  markdown_tree: true,
  blocks: true,
  text: true,
  summary: true,
  snippet: true,
  snippet_tree: true,
  snippet_tree_task_comments: true,
};

function withoutSpecText(
  value: unknown,
  specs: ReadonlyMap<string, ApprovedSpec | null>,
  insideSpec = false
): unknown {
  if (Array.isArray(value)) return value.map((row) => withoutSpecText(row, specs, insideSpec));
  const row = asObject(value);
  if (!row) return value;
  const strip = insideSpec || specs.has(stringField(row, "id"));
  return Object.fromEntries(
    Object.entries(row).flatMap(([key, child]) =>
      strip && Object.hasOwn(documentTextFields, key)
        ? []
        : [[key, withoutSpecText(child, specs, strip)]]
    )
  );
}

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
  const pinnedRevision = process.env.OWNER_PROXY_READER_REVISION || undefined;
  const packetRepository = process.env.OWNER_PROXY_READER_REPOSITORY;
  const architectureRepository = process.env.OWNER_PROXY_READER_ARCHITECTURE_REPO;
  const architectureCutoff = process.env.OWNER_PROXY_READER_ARCHITECTURE_CUT;
  const owner = process.env.OWNER_PROXY_READER_OWNER;
  const askId = process.env.OWNER_PROXY_READER_ASK;
  const jobSession = process.env.OWNER_PROXY_READER_JOB_SESSION;
  const directory = process.env.OWNER_PROXY_JUDGE_DIRECTORY;
  const required = new Set<string>(JSON.parse(process.env.OWNER_PROXY_READER_REQUIRED ?? "[]"));
  const instructionPath = process.env.OWNER_PROXY_READER_INSTRUCTIONS;
  const instructions: unknown = instructionPath
    ? JSON.parse(readFileSync(instructionPath, "utf8"))
    : undefined;
  const linked = linkedPrinciples(instructions);
  const specs = readApprovedSpecContent(instructions, linked);
  if (!directory) throw new Error("The reader needs its own directory");
  if (Number.isNaN(Date.parse(cut)) || !checkout || !owner)
    throw new Error("The reader needs a dated checkout and owner");
  const qualificationPath = join(directory, "qualification.json");
  const qualification: DecisionQualification | undefined = existsSync(qualificationPath)
    ? JSON.parse(readFileSync(qualificationPath, "utf8"))
    : undefined;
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
      const issue = issueAskList(new URL(path, "http://localhost"));
      if (issue) return await listIssueAsks(issue, { at: cut });
      return decisionReadAnswer(path, await dispatchGet(path));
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

  async function tracked<T>(read: string, run: () => Promise<T>): Promise<T> {
    if (!jobSession) return run();
    savedJob ??= loadJudgeJob(jobSession)
      .then((job) => ({ job, config: loadActiveJudgeConfig(job) }))
      .catch((error: unknown) => {
        throw new RequiredReadFailed("Could not read the saved judgement for decision support", {
          cause: error,
        });
      });
    const { job, config } = await savedJob;
    return withJudgeRead(config, job.work, DECISION_READ_PHASE + read, run);
  }

  function trackedRead(path: string, isRequired: boolean) {
    return tracked(decisionReadHistoryKey(path), () => readAnswer(path, isRequired));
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
  if (linked.length) {
    register(
      "decision_linked_principle",
      "Read the versioned text of a linked document. A draft has no approval from the owner.",
      ["source"],
      async ({ source }) => {
        const document = linked.find((entry) => entry.source === source);
        if (!document) throw new Error("Name a versioned source from linked_principles");
        appendFileSync(
          join(directory, LINKED_PRINCIPLE_READS_FILE),
          `${JSON.stringify(source)}\n`,
          {
            mode: 0o600,
          }
        );
        return document;
      }
    );
  }
  register(
    "decision_dispatch_read",
    "Read Dispatch at the fixed cutoff. Use /api/v2/issues/<KEY>, /api/v2/asks/<ID>, /api/v2/asks?issue=<KEY>&state=all, /api/v2/comments?issue=<KEY> or ?artifact=<ID>, /api/v2/comments/<ID>, /api/v2/artifacts?issue=<KEY> or ?project=<PROJECT>&issue=none, /api/v2/artifacts/<ID>?include=text (add version=<N> for one version), and /api/v2/search?q=.... For the caller's own decisions use /api/v2/answers after checking decision_identity. Use /api/v2/comments to find earlier replies. Read each list's items and follow next when present. A status of unknown gives the reason a read failed at the cutoff. When left_out is present, those fields were unavailable at the cutoff.",
    ["path"],
    async ({ path }) => {
      if (!path) throw new Error("Name the Dispatch API path");
      const datedPath = decisionReadPath(path, cut);
      const url = new URL(datedPath, "http://localhost");
      const { pathname, searchParams } = url;
      if (askId && pathname === "/api/v2/answers" && searchParams.get("ask") === askId)
        return { withheld: true };
      if (ownerAnswerHistory(url)) {
        const caller = await readDispatch(identityPath);
        if (stringField(caller, "person").toLowerCase() !== owner.toLowerCase())
          return { withheld: true };
      }
      const [, , , resource, id, subresource, version] = pathname.split("/");
      const spec = resource === "artifacts" && id ? specs.get(id) : undefined;
      const selected = subresource === "versions" ? version : searchParams.get("version");
      const includesText =
        subresource === "versions" ||
        searchParams
          .getAll("include")
          .some((value) => value.split(",").some((part) => part === "text" || part === "blocks"));
      if (spec !== undefined && (selected != null || includesText)) {
        if (!spec || spec.number !== Number(selected))
          return { withheld: true, ...(spec && { approved_version: spec.number }) };
      }
      const answer = await readDispatch(datedPath);
      if (askId && askIdFromPath(pathname) === askId) return { withheld: true };
      let evidence = answer;
      if (spec && (subresource === "versions" || hasArtifactText(searchParams))) evidence = spec;
      else if (specs.size) evidence = withoutSpecText(answer, specs);
      if (qualification || resource === "answers")
        evidence = filterDecisionRead(evidence, qualification, cut);
      if (resource === "comments") {
        evidence = await decisionComments(
          evidence,
          searchParams.get("issue"),
          askId,
          (id) => readDispatch(decisionReadPath(`/api/v2/comments/${id}`, cut)),
          (id) => readDispatch(decisionReadPath(`/api/v2/artifacts/${id}`, cut))
        );
      }
      if (askId) {
        if (resource === "search")
          evidence = await withoutAskSearchSnippets(evidence, askId, (id) =>
            readDispatch(decisionReadPath(`/api/v2/comments/${id}`, cut))
          );
        evidence = withoutCurrentAsk(evidence, askId) ?? { withheld: true };
      }
      if (dispatchFailure) throw dispatchFailure;
      const leftOut = dispatchOmissions(answer);
      return leftOut.length && field(evidence, "withheld") !== true
        ? { evidence, left_out: leftOut }
        : evidence;
    }
  );
  register(
    "decision_architecture",
    "Read a root or component ARCHITECTURE.md as dated precedent. Supply the issue's resolved owner/repository and a checkout-relative path.",
    ["repository", "path"],
    async ({ repository, path }) => {
      if (!repository || !path) throw new Error("Name a checkout-relative ARCHITECTURE.md path");
      const packet = Bun.file(join(directory, "architecture.json"));
      if (packetRepository || (await packet.exists())) {
        const segments = path.split("/");
        if (
          segments.at(-1) !== "ARCHITECTURE.md" ||
          segments.some((part) => !part || part === "." || part === ".." || part.includes("\0"))
        )
          throw new Error("Name a checkout-relative ARCHITECTURE.md path");
        const documents: unknown = await packet.json();
        if (!Array.isArray(documents)) throw new Error("The architecture packet is unreadable");
        const requested = repository.toLowerCase();
        const bound = documents.filter(
          (document) => stringField(document, "repository").toLowerCase() === requested
        );
        if (packetRepository ? packetRepository.toLowerCase() !== requested : !bound.length)
          throw new Error("The requested repository is not bound to this judgement");
        const document = bound.find((value) => field(value, "path") === path);
        if (!document) return { path, missing: true };
        const revision = stringField(document, "revision");
        const date = stringField(document, "date");
        const link = stringField(document, "link");
        const source = stringField(document, "repository");
        const text = field(document, "text");
        const encoded = segments.map(encodeURIComponent).join("/");
        if (
          !gitObject.test(revision) ||
          (pinnedRevision !== undefined && revision !== pinnedRevision) ||
          !Number.isFinite(Date.parse(date)) ||
          link !== `https://github.com/${source}/blob/${revision}/${encoded}` ||
          typeof text !== "string"
        )
          throw new Error("The architecture packet does not bind to the judged revision");
        return { repository: source, path, revision, date, text, link };
      }
      if (!/^(?:[a-zA-Z\d_-][a-zA-Z\d._-]*\/)*ARCHITECTURE\.md$/.test(path))
        throw new Error("Name a checkout-relative ARCHITECTURE.md path");
      if (architectureRepository && repository.toLowerCase() !== architectureRepository)
        throw new Error("The requested repository does not match the item");
      if (!pinnedRevision && architectureRepository && architectureCutoff) {
        try {
          const files = await tracked(`GitHub architecture in ${architectureRepository}`, () =>
            readGitHubArchitecture(architectureRepository, architectureCutoff)
          );
          return files.find((file) => file.path === path) ?? { path, missing: true };
        } catch (error) {
          const failure =
            error instanceof UnreadableJudgeFact ||
            error instanceof PersistentJudgeReadFailure ||
            error instanceof RequiredReadFailed
              ? error
              : new RequiredReadFailed(
                  error instanceof Error ? error.message : "The GitHub architecture read failed",
                  { cause: error }
                );
          if (jobSession) recordDecisionReadFailure(judgeDirectory(jobSession), failure);
          throw failure;
        }
      }
      if (!pinnedRevision || !gitObject.test(pinnedRevision))
        throw new Error("The item's architecture revision is unreadable");
      const git = async (...args: string[]) =>
        captureCommand(["git", "-C", checkout, ...args], {
          timeoutMs: 10_000,
          env: { ...process.env, GIT_NO_LAZY_FETCH: "1", GIT_NO_REPLACE_OBJECTS: "1" },
        });
      const remote = await git("remote", "get-url", "origin");
      const origin = githubRepositoryFromOrigin(remote.stdout);
      if (remote.code !== 0 || origin !== repository.toLowerCase()) {
        throw new Error("The requested repository is unavailable in the checkout");
      }
      const snapshot = await git(
        "log",
        "-1",
        "--no-show-signature",
        "--format=%H %cI",
        pinnedRevision,
        "--"
      );
      const [revision, date] = snapshot.stdout.trim().split(" ");
      if (
        snapshot.code !== 0 ||
        !revision ||
        !date ||
        !Number.isFinite(Date.parse(date)) ||
        Date.parse(date) > Date.parse(cut) ||
        revision !== pinnedRevision
      )
        throw new Error("No checkout revision at the evidence cutoff");
      const version = await git("show", `${revision}:${path}`);
      return version.code === 0
        ? {
            path,
            revision,
            date,
            source: `https://github.com/${origin}/blob/${revision}/${path}`,
            text: version.stdout,
          }
        : { path, revision, missing: true };
    }
  );
}
