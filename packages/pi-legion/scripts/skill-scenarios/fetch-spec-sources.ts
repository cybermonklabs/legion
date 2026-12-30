import { mkdirSync, rmSync, writeFileSync } from "node:fs";
import path from "node:path";
import type { Actor, Ask, Comment, Message } from "@legion/contracts";
import { editedMark, withEditedMark } from "@legion/envoy-client/actor-text";
import { messageFor } from "@legion/envoy-client/errors";
import {
  byCreatedAt,
  type CliIo,
  inWindow,
  mapLimit,
  outRefusal,
  ProductionDispatch,
  parseWindow,
  processIo,
  resolveDispatch,
  type Window,
} from "./production-dispatch";

const USAGE =
  "usage: fetch-spec-sources.ts --out <dir> <issue key | dispatch://<PROJECT>/artifact/<slug>>... | --agent-texts --since <RFC 3339> --until <RFC 3339> --out <dir>";

const ISSUE_KEY = /^[A-Z][A-Z0-9]{1,9}-[1-9][0-9]*$/;
const DOCUMENT_REF = /^dispatch:\/\/([A-Z][A-Z0-9]{1,9})\/artifact\/([a-z0-9]+(?:-[a-z0-9]+)*)$/;

export const ENTRY_HEADER = /^<!-- (message|comment) (\S+)( anchored)? -->$/m;

const CONCURRENCY = 8;

type Reference =
  | { readonly kind: "issue"; readonly key: string }
  | { readonly kind: "document"; readonly project: string; readonly slug: string };

interface Entry {
  readonly kind: "message" | "comment";
  readonly created_at: string;
  readonly text: string;
  readonly anchored?: boolean;
}

export interface SourceAsk {
  readonly id: string;
  readonly kind: Ask["kind"];
  readonly question: string;
  readonly options: { label: string; description?: string }[];
  readonly multiple: boolean;
  readonly state: Ask["state"];
  readonly created_at: string;
  readonly answer: {
    readonly selected: string[];
    readonly text: string | null;
    readonly user: string;
    readonly at: string;
  } | null;
}

export interface AgentText {
  readonly issue: string;
  readonly id: string;
  readonly kind: "message" | "comment" | "ask";
  readonly body: string;
  readonly origin_session_title: string | null;
  readonly created_at: string;
}

function parseReference(text: string): Reference | undefined {
  if (ISSUE_KEY.test(text)) return { kind: "issue", key: text };
  const document = DOCUMENT_REF.exec(text);
  if (document?.[1] !== undefined && document[2] !== undefined) {
    return { kind: "document", project: document[1], slug: document[2] };
  }
  return undefined;
}

function postWords(post: Pick<Comment | Message, "body" | "edited_at">): string | undefined {
  const body: string | undefined = post.body;
  if (body === undefined) return undefined;
  if (post.edited_at == null) return body;
  const trimmed = body.trimEnd();
  return trimmed === "" ? editedMark(post.edited_at) : withEditedMark(trimmed, post.edited_at);
}

function leftOutByDispatch(count: number, what: string): string {
  return count === 0 ? "" : `, ${count} ${what} whose words Dispatch left out`;
}

function standing(post: Pick<Comment | Message, "deleted_at">): boolean {
  return post.deleted_at == null;
}

function commentText(comment: Comment): string | undefined {
  const words = postWords(comment)?.trimEnd();
  if (words === undefined) return undefined;
  const parts: string[] = [];
  if (anchored(comment)) {
    parts.push(
      (comment.anchor?.quote ?? "")
        .trimEnd()
        .split("\n")
        .map((line) => (line === "" ? ">" : `> ${line}`))
        .join("\n")
    );
  }
  if (words !== "") parts.push(words);
  if (comment.suggestion != null) {
    parts.push(`Suggested replacement:\n${comment.suggestion.replace_with.trimEnd()}`);
  }
  return parts.join("\n\n");
}

function anchored(comment: Comment): boolean {
  return (comment.anchor?.quote.trimEnd() ?? "") !== "";
}

function messagesMarkdown(source: string, entries: readonly Entry[]): string {
  const ordered = entries.toSorted(byCreatedAt);
  for (const entry of ordered) {
    if (ENTRY_HEADER.test(entry.text)) {
      throw new Error(
        `${source}: the ${entry.kind} of ${entry.created_at} holds a line that reads as an entry header of messages.md`
      );
    }
  }
  if (ordered.length === 0) return "";
  return `${ordered.map((entry) => `<!-- ${entry.kind} ${entry.created_at}${entry.anchored === true ? " anchored" : ""} -->\n${entry.text}`).join("\n\n")}\n`;
}

type AskWording = Pick<Ask, "question" | "multiple"> & {
  readonly options: NonNullable<Ask["options"]>;
};

function askWording(ask: Ask): AskWording | undefined {
  const { question, options, multiple }: Partial<Pick<Ask, "question" | "options" | "multiple">> =
    ask;
  if (question === undefined || options === undefined || multiple === undefined) return undefined;
  return { question, options: options ?? [], multiple };
}

function sourceAsk(ask: Ask): SourceAsk | undefined {
  const wording = askWording(ask);
  if (wording === undefined) return undefined;
  return {
    id: ask.id,
    kind: ask.kind,
    question: wording.question,
    options: wording.options.map((option) =>
      option.description === undefined || option.description === ""
        ? { label: option.label }
        : { label: option.label, description: option.description }
    ),
    multiple: wording.multiple,
    state: ask.state,
    created_at: ask.created_at,
    answer:
      ask.answer === null
        ? null
        : {
            selected: ask.answer.selected ?? [],
            text: ask.answer.text,
            user: ask.answer.user,
            at: ask.answer.at,
          },
  };
}

async function issueMessages(dispatch: ProductionDispatch, key: string): Promise<Message[]> {
  return (await dispatch.messages(key)).flatMap(({ message, replies }) => [
    message,
    ...(replies ?? []),
  ]);
}

function writeSource(out: string, name: string, files: Record<string, string>): string {
  const target = path.join(out, name);
  rmSync(target, { recursive: true, force: true });
  mkdirSync(target, { recursive: true });
  for (const [file, text] of Object.entries(files)) writeFileSync(path.join(target, file), text);
  return target;
}

async function fetchIssue(dispatch: ProductionDispatch, out: string, key: string): Promise<string> {
  const [issue, messages, comments, asks] = await Promise.all([
    dispatch.issue(key),
    issueMessages(dispatch, key),
    dispatch.comments(key),
    dispatch.asks(key),
  ]);
  const spec = await dispatch.artifactText(issue.primary_artifact_id);
  const byPeople = {
    messages: messages.filter(({ author }) => author.kind === "user"),
    comments: comments.filter(({ author }) => author.kind === "user"),
  };
  const standingPosts = [
    ...byPeople.messages.filter(standing).map((message) => ({
      kind: "message" as const,
      created_at: message.created_at,
      text: postWords(message)?.trimEnd(),
    })),
    ...byPeople.comments.filter(standing).map((comment) => ({
      kind: "comment" as const,
      created_at: comment.created_at,
      text: commentText(comment),
      anchored: anchored(comment),
    })),
  ];
  const entries: Entry[] = standingPosts.flatMap(({ text, ...entry }) =>
    text === undefined ? [] : [{ ...entry, text }]
  );
  const deleted = byPeople.messages.length + byPeople.comments.length - standingPosts.length;
  const sourceAsks = asks.toSorted(byCreatedAt).flatMap((ask) => sourceAsk(ask) ?? []);
  const target = writeSource(out, key.toLowerCase(), {
    "title.txt": `${issue.title}\n`,
    "messages.md": messagesMarkdown(key, entries),
    "asks.json": `${JSON.stringify(sourceAsks, null, 2)}\n`,
    "old-spec.md": spec.markdown,
  });
  const posts = `${entries.length} entries, ${deleted} deleted posts left out${leftOutByDispatch(standingPosts.length - entries.length, "posts")}`;
  const sourced = `${sourceAsks.length} asks${leftOutByDispatch(asks.length - sourceAsks.length, "asks")}`;
  return `${target}: title.txt, messages.md (${posts}), asks.json (${sourced}), old-spec.md`;
}

async function fetchDocument(
  dispatch: ProductionDispatch,
  out: string,
  project: string,
  slug: string
): Promise<string> {
  const artifact = await dispatch.projectDocument(project, slug);
  const text = await dispatch.artifactText(artifact.id);
  const latest = (artifact.versions ?? []).toSorted((a, b) => b.number - a.number)[0];
  const inventoryVersionAt =
    "latest_version_at" in artifact ? artifact.latest_version_at : undefined;
  const at = latest?.created_at ?? inventoryVersionAt ?? artifact.created_at;
  const source = `dispatch://${project}/artifact/${slug}`;
  const target = writeSource(out, `${project.toLowerCase()}-${slug}`, {
    "title.txt": `${artifact.name}\n`,
    "messages.md": messagesMarkdown(source, [
      { kind: "message", created_at: at, text: text.markdown.trimEnd() },
    ]),
    "asks.json": "[]\n",
  });
  return `${target}: title.txt, messages.md (1 entries), asks.json (0 asks)`;
}

function askBody(ask: Ask): string | undefined {
  const wording = askWording(ask);
  if (wording === undefined) return undefined;
  return [
    wording.question,
    ...wording.options.flatMap((option) =>
      option.description === undefined || option.description === ""
        ? [option.label]
        : [option.label, option.description]
    ),
  ].join("\n");
}

function sessionTitle(author: Actor): string | null {
  return author.kind === "session" ? (author.origin?.session_title ?? null) : null;
}

async function agentTexts(
  dispatch: ProductionDispatch,
  window: Window
): Promise<{ texts: AgentText[]; deleted: number; leftOut: number; issues: number }> {
  const issues = await dispatch.issues();
  const perIssue = await mapLimit(issues, CONCURRENCY, async ({ key }) => {
    const [messages, comments, asks] = await Promise.all([
      issueMessages(dispatch, key),
      dispatch.comments(key),
      dispatch.asks(key),
    ]);
    const bySessions = [
      ...messages.map((message) => ({
        kind: "message" as const,
        author: message.author,
        row: message,
        stands: standing(message),
        body: postWords(message),
      })),
      ...comments.map((comment) => ({
        kind: "comment" as const,
        author: comment.author,
        row: comment,
        stands: standing(comment),
        body: postWords(comment),
      })),
      ...asks.map((ask) => ({
        kind: "ask" as const,
        author: ask.author,
        row: ask,
        stands: true,
        body: askBody(ask),
      })),
    ].filter(({ author, row }) => author.kind === "session" && inWindow(window, row.created_at));
    const standingTexts = bySessions.filter(({ stands }) => stands);
    const texts: AgentText[] = standingTexts.flatMap(({ kind, author, row, body }) =>
      body === undefined
        ? []
        : [
            {
              issue: key,
              id: row.id,
              kind,
              body,
              origin_session_title: sessionTitle(author),
              created_at: row.created_at,
            },
          ]
    );
    return {
      texts,
      deleted: bySessions.length - standingTexts.length,
      leftOut: standingTexts.length - texts.length,
    };
  });
  return {
    texts: perIssue.flatMap(({ texts }) => texts).toSorted(byCreatedAt),
    deleted: perIssue.reduce((sum, { deleted }) => sum + deleted, 0),
    leftOut: perIssue.reduce((sum, { leftOut }) => sum + leftOut, 0),
    issues: issues.length,
  };
}

interface SourcesArguments {
  readonly mode: "sources";
  readonly out: string;
  readonly references: Reference[];
}

interface AgentTextsArguments {
  readonly mode: "agent-texts";
  readonly out: string;
  readonly window: Window;
}

function parseArguments(argv: readonly string[]): SourcesArguments | AgentTextsArguments | string {
  let out: string | undefined;
  let since: string | undefined;
  let until: string | undefined;
  let agent = false;
  const references: Reference[] = [];
  for (let index = 0; index < argv.length; index++) {
    const word = argv[index] ?? "";
    if (word === "--agent-texts") {
      agent = true;
      continue;
    }
    if (word === "--out" || word === "--since" || word === "--until") {
      const value = argv[++index];
      if (value === undefined || value === "") return `${word} needs a value. ${USAGE}`;
      if (word === "--out") out = value;
      else if (word === "--since") since = value;
      else until = value;
      continue;
    }
    if (word.startsWith("--")) return `unknown argument ${word}. ${USAGE}`;
    const reference = parseReference(word);
    if (reference === undefined) {
      return `${word} is neither an issue key (ACME-1) nor a project document (dispatch://ACME/artifact/<slug>)`;
    }
    references.push(reference);
  }
  if (out === undefined) return `--out is required. ${USAGE}`;
  if (agent) {
    if (references.length > 0) return `--agent-texts takes no reference. ${USAGE}`;
    if (since === undefined || until === undefined) {
      return `--agent-texts needs --since and --until. ${USAGE}`;
    }
    const window = parseWindow(since, until);
    if (typeof window === "string") return window;
    return { mode: "agent-texts", out, window };
  }
  if (since !== undefined || until !== undefined) {
    return `--since and --until go only with --agent-texts. ${USAGE}`;
  }
  if (references.length === 0) return `name at least one reference. ${USAGE}`;
  return { mode: "sources", out, references };
}

export async function main(argv: readonly string[], io: CliIo): Promise<number> {
  const refuse = (why: string) => {
    io.err(`fetch-spec-sources: ${why}`);
    return 2;
  };
  const args = parseArguments(argv);
  if (typeof args === "string") return refuse(args);
  const outside = outRefusal(args.out);
  if (outside !== undefined) return refuse(outside);
  let dispatch: ProductionDispatch;
  try {
    dispatch = new ProductionDispatch(await resolveDispatch(io.env, io.cwd), io.fetch, io.sleep);
  } catch (error) {
    return refuse(messageFor(error));
  }
  const out = path.resolve(args.out);
  try {
    if (args.mode === "agent-texts") {
      const { texts, deleted, leftOut, issues } = await agentTexts(dispatch, args.window);
      mkdirSync(out, { recursive: true });
      const file = path.join(out, "agent-texts.json");
      writeFileSync(file, `${JSON.stringify(texts, null, 2)}\n`);
      const count = (kind: AgentText["kind"]) => texts.filter((text) => text.kind === kind).length;
      io.out(
        `${file}: ${texts.length} texts by sessions (${count("message")} messages, ${count("comment")} comments, ${count("ask")} asks) read from ${issues} issues, ${deleted} deleted posts left out${leftOutByDispatch(leftOut, "texts")}`
      );
      return 0;
    }
    for (const reference of args.references) {
      io.out(
        reference.kind === "issue"
          ? await fetchIssue(dispatch, out, reference.key)
          : await fetchDocument(dispatch, out, reference.project, reference.slug)
      );
    }
    return 0;
  } catch (error) {
    io.err(`fetch-spec-sources: ${messageFor(error)}`);
    return 1;
  }
}

if (import.meta.main) {
  process.exit(await main(Bun.argv.slice(2), processIo()));
}
