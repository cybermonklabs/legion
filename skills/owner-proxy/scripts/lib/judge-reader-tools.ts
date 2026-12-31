import { appendFileSync } from "node:fs";
import { join } from "node:path";
import { packetArchitecture } from "../kinds/github/architecture.ts";
import { captureCommand } from "./commands.ts";
import { withoutAskSearchSnippets, withoutCurrentAsk } from "./decision-read-evidence.ts";
import { field, stringField } from "./json.ts";
import { type RepositoryPrinciples, readRepositoryPrinciples } from "./judge-architecture.ts";
import { readDecisionDispatch } from "./judge-linked-reads.ts";
import { dispatchGet } from "./judge-packet.ts";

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
const resource =
  /^(?:\/me\/(?:answers|reviews)|\/search|\/issues(?:\/[A-Z][A-Z\d]*-\d+(?:\/(?:asks|comments|artifacts)(?:\/[a-zA-Z\d._-]+)?)?)?|\/(?:asks|comments|artifacts)\/[a-f\d-]{36}(?:\/(?:comments|versions)(?:\/\d+)?)?)$/;

export function decisionReadPath(path: string, cut: string): string {
  const url = new URL(path, "http://localhost");
  if (
    !path.startsWith("/api/v1/") ||
    url.origin !== "http://localhost" ||
    !resource.test(url.pathname.slice("/api/v1".length))
  ) {
    throw new Error(
      "Use a Dispatch issue, ask, artifact, comment, search or decision history read"
    );
  }
  url.searchParams.delete("as_of");
  const history = url.pathname === "/api/v1/me/answers" || url.pathname === "/api/v1/me/reviews";
  url.searchParams.set(history ? "until" : "as_of", cut);
  return `${url.pathname}${url.search}`;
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
  const owner = process.env.OWNER_PROXY_READER_OWNER;
  const askId = process.env.OWNER_PROXY_READER_ASK;
  const instructions = process.env.OWNER_PROXY_READER_INSTRUCTIONS;
  const directory = process.env.OWNER_PROXY_JUDGE_DIRECTORY;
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
      const identity = await captureCommand(["dispatch", "whoami"], { timeoutMs: 30_000 });
      return {
        owner,
        caller: identity.code === 0 ? identity.stdout.trim() : "Identity unavailable",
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
      const evidence = await readDecisionDispatch(datedPath, owner);
      if (!askId) return evidence;
      const visible = datedPath.startsWith("/api/v1/search?")
        ? await withoutAskSearchSnippets(evidence, askId, (id) =>
            dispatchGet(`/api/v1/comments/${id}`, cut)
          )
        : evidence;
      return withoutCurrentAsk(visible, askId) ?? { withheld: true };
    }
  );
  register(
    "decision_architecture",
    "Read a root or component ARCHITECTURE.md at the Git revision bound to this judgement. Supply the resolved owner/repository and a checkout-relative path.",
    ["repository", "path"],
    async ({ repository, path }) => {
      const segments = path?.split("/");
      if (
        !repository ||
        !segments ||
        segments.at(-1) !== "ARCHITECTURE.md" ||
        segments.some(
          (segment) => !segment || segment === "." || segment === ".." || segment.includes("\0")
        )
      ) {
        throw new Error("Name a checkout-relative ARCHITECTURE.md path");
      }
      const supplied = await packetArchitecture(directory, repository, path);
      if (supplied) return supplied;
      let snapshot: RepositoryPrinciples;
      if (instructions) {
        const recorded: { repository_principles?: RepositoryPrinciples } =
          await Bun.file(instructions).json();
        if (recorded.repository_principles?.repository !== repository.toLowerCase()) {
          throw new Error("The requested repository is not bound to this judgement");
        }
        snapshot = recorded.repository_principles;
      } else {
        snapshot = await readRepositoryPrinciples({ checkout, repository }, cut);
      }
      const file = snapshot.files.find((candidate) => candidate.path === path);
      return file ?? { path, missing: true };
    }
  );
}
