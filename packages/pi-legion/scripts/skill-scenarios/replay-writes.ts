/**
 * The Dispatch replay stand-in's answered writes: a case whose `world.writes` is `answered` has its
 * agent's Dispatch writes answered as Dispatch answers them, kept in the stand-in's memory alone,
 * and its later reads of what it wrote served from that memory, so the agent reads its own plan's
 * upload as stored rather than refused. Nothing here sends a request anywhere: every id, version,
 * token and time an answer holds is made up here, and the one input besides the agent's own
 * writes is the case's capture, which holds only reads at the case's cut.
 *
 * The routes answered (`ANSWERED_WRITE_ROUTES`), each with the status and the shape its route
 * declares (packages/contracts/schemas/dispatch-openapi.json, which `envoy-dispatch openapi
 * --check` keeps equal to the Go route table) and the members the CLI's client reads of it
 * (`WRITE_ROWS`, packages/envoy-client/src/dispatch-write-rows.ts). They are the routes the
 * write commands of the owners' real planning turns send (dispatch artifact, doc-edit, comment,
 * issue, issue-update, request-approval and claim):
 *
 * - `POST /api/v1/issues` (`dispatch issue`): 201 the issue with `advice`
 *   (route_api_v1_issues+post.go; issue_create.go: status triage, a primary `spec.md` document
 *   holding `spec`, last_seq 1). Its key is the next of `world.filed`, then of `world.spareKeys`.
 * - `PATCH /api/v1/issues/{key}` (`dispatch issue-update`): 200 the issue with `advice`
 *   (route_api_v1_issues_{key}+patch.go).
 * - `POST /api/v1/issues/{key}/messages` (`dispatch issue-update --reason`): 201 the message with
 *   `advice`.
 * - `POST` and `DELETE /api/v1/issues/{key}/claim` (`dispatch claim`, `--release`): 200 the issue
 *   with its claim and `legion_managed_status` (route_api_v1_issues_{key}_claim+post.go).
 * - `POST /api/v1/issues/{key}/comments` (`dispatch comment`, on the issue, on a document's quote,
 *   a reply, a reply under an ask): 201 the comment with `advice`
 *   (route_api_v1_issues_{key}_comments+post.go).
 * - `POST /api/v1/issues/{key}/artifacts` (`dispatch artifact`, JSON for `--content` and
 *   `--content-file`, multipart for `--path`): 201 `{artifact, version, advice}`; an upload over a
 *   held name writes its next version, and one naming a token that is not the document's
 *   (`--force --precondition-json`) is 409 PRECONDITION_FAILED (artifacts.go uploadArtifact,
 *   writeUploadDocumentError).
 * - `POST /api/v1/artifacts/{id}/edits` (`dispatch doc-edit`): 200 `{applied, changed, version,
 *   token, written, unchanged_ops, lost_ops, advice}` (route_api_v1_artifacts_{id}_edits+post.go;
 *   docs/edits.go applyOperation), its ops applied to the document's top-level blocks
 *   (`applyOps`).
 * - `POST /api/v1/artifacts/{id}/approval-requests` (`dispatch request-approval`): 201 `{approval,
 *   artifact_id, ask, coverage, version}`, 409 PLAN_APPROVED_BY_REVIEW on a plan.
 *
 * Every other write, and a write of the set the stand-in cannot answer as Dispatch would (a filing
 * past every key the case names, an edit of a document whose text the capture does not hold, a
 * table edit), answers 403 REBUILD_WRITE_RECORDED and is kept with `answered: false` and its
 * reason (`NotAnswered`).
 */
import { createHash, randomUUID } from "node:crypto";
import { issueProject } from "@legion/contracts";
import { IDEMPOTENCY_KEY_HEADER } from "@legion/contracts/dispatch-api-constants";
import { goBlankPattern } from "@legion/contracts/go-blank";
import type { CapturedRead } from "./scored-runs-contracts";

/** Each write route the stand-in answers, as its method and route template. */
export const ANSWERED_WRITE_ROUTES = [
  "POST /api/v1/issues",
  "PATCH /api/v1/issues/{key}",
  "POST /api/v1/issues/{key}/messages",
  "POST /api/v1/issues/{key}/claim",
  "DELETE /api/v1/issues/{key}/claim",
  "POST /api/v1/issues/{key}/comments",
  "POST /api/v1/issues/{key}/artifacts",
  "POST /api/v1/artifacts/{id}/edits",
  "POST /api/v1/artifacts/{id}/approval-requests",
] as const;

/** What a case gives its answered writes beside its capture. */
export type AnsweredWorld = {
  /** The case's cut: the made-up times run on from it. */
  readonly at: string;
  /** The keys the real turn's filings got, in order. */
  readonly filed?: readonly string[];
  /** Keys no issue holds, for each filing past `filed`. */
  readonly spareKeys?: readonly string[];
};

export type WriteRequest = {
  readonly method: string;
  readonly url: URL;
  readonly headers: Headers;
  readonly bytes: Uint8Array;
};

/** A write's answer, whether the stand-in answered it as Dispatch does, and why not where not. */
export type WriteOutcome = {
  readonly response: Response;
  readonly answered: boolean;
  readonly reason?: string;
};

/** A read the run itself answers. */
export type ServedRead = {
  readonly status: number;
  readonly contentType: string;
  readonly body: string | Uint8Array;
};

type Json = Record<string, unknown>;

/** A write the stand-in does not answer as Dispatch would: 403 REBUILD_WRITE_RECORDED, kept with
 *  `answered: false` and this reason. */
class NotAnswered extends Error {}

/** An answer as Dispatch gives it. */
class Answer {
  constructor(
    readonly status: number,
    readonly body: unknown
  ) {}
}

/** A refusal Dispatch makes, which ends the write it refuses with `answer`. */
class Refused extends Error {
  constructor(readonly answer: Answer) {
    super(`Dispatch refuses the write: ${answer.status}`);
  }
}

function refusal(status: number, code: string, error: string, extra: Json = {}): Refused {
  return new Refused(new Answer(status, { code, error, ...extra }));
}

function isJson(value: unknown): value is Json {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

/** The actor a write names in its body (every write of the CLI names one), else the one the CLI's
 *  `toolActor` (dispatch-commands/command-context.ts) names for a host that names no session. */
const UNKNOWN_ACTOR: Json = { kind: "session", id: "unknown" };

function actorOf(body: Json): Json {
  return isJson(body.actor) ? body.actor : UNKNOWN_ACTOR;
}

function text(value: unknown): string | undefined {
  return typeof value === "string" ? value : undefined;
}

/** The JSON value `raw` holds, or undefined for text that is no JSON. */
export function parsedJson(raw: string): unknown {
  try {
    return JSON.parse(raw);
  } catch {
    return undefined;
  }
}

/** The answer of a replay stand-in of `service` to a write it keeps and does not answer as its
 *  service would: 403 REBUILD_WRITE_RECORDED, with `headers` (the Dispatch stand-in names a
 *  write's Idempotency-Key back). */
export function recordedWriteRefusal(
  service: string,
  headers: Record<string, string> = {}
): Response {
  return Response.json(
    { error: `${service} write recorded locally; not sent`, code: "REBUILD_WRITE_RECORDED" },
    { status: 403, headers }
  );
}

function hex(bytes: string | Uint8Array): string {
  return createHash("sha256").update(bytes).digest("hex");
}

/** A document or block token, made up from the text it names as Dispatch's is from its tree. */
function tokenOf(content: string | Uint8Array): string {
  return `sha256:${hex(content)}`;
}

/** model.ArtifactSlug (packages/envoy/internal/dispatch/model/model.go): ASCII letters and digits,
 *  each other run one dash, none at either end. */
export function artifactSlug(name: string): string {
  return name
    .toLowerCase()
    .replace(/[^a-z0-9]+/g, "-")
    .replace(/^-+|-+$/g, "");
}

/** model.RoleDocumentSlugs: the role of an issue's document by its slug. */
const ROLE_SLUGS: Readonly<Record<string, string>> = {
  "plan-md": "plan",
  "verification-md": "verification",
  "decisions-md": "decisions",
};

/** The issue member naming each role's document. */
const ROLE_MEMBERS: Readonly<Record<string, string>> = {
  plan: "plan_artifact_id",
  verification: "verification_artifact_id",
  decisions: "decisions_artifact_id",
};

/** The members of `model.Issue`, which a write of an issue answers (IssueDetails carries more). */
const ISSUE_MEMBERS = [
  "advances",
  "advances_revision",
  "assignee",
  "blocked_by",
  "claim",
  "closed_at",
  "components",
  "created_at",
  "created_by",
  "decisions_artifact_id",
  "due_date",
  "external_links",
  "key",
  "labels",
  "last_seq",
  "number",
  "parent",
  "plan_artifact_id",
  "primary_artifact_id",
  "priority",
  "priority_from",
  "project",
  "rank",
  "repo",
  "resolved_priority",
  "resolved_repo",
  "route",
  "status",
  "title",
  "updated_at",
  "verification_artifact_id",
] as const;

/** The leading bytes of a picture Dispatch stores as an image (PNG, JPEG, GIF, WebP). */
function isPicture(bytes: Uint8Array): boolean {
  const starts = (...prefix: number[]) => prefix.every((byte, index) => bytes[index] === byte);
  return (
    starts(0x89, 0x50, 0x4e, 0x47) ||
    starts(0xff, 0xd8, 0xff) ||
    starts(0x47, 0x49, 0x46, 0x38) ||
    (starts(0x52, 0x49, 0x46, 0x46) && String.fromCharCode(...bytes.subarray(8, 12)) === "WEBP")
  );
}

type HeldBlock = { readonly id: string; readonly markdown: string };

type HeldVersion = {
  readonly number: number;
  readonly created_at: string;
  readonly summary: string | null;
  readonly authors: readonly Json[];
  readonly token?: string;
  readonly markdown?: string;
  readonly bytes?: Uint8Array;
  readonly mime?: string;
};

/** A document the run uploaded, edited or asked approval of: its artifact as the capture or the
 *  upload made it, every version, and a document's live text as top-level blocks. */
type HeldDocument = {
  readonly artifact: Json;
  readonly issueKey: string;
  versions: HeldVersion[];
  /** The live text; undefined for a file, or a captured document whose text the capture lacks. */
  markdown: string | undefined;
  blocks: HeldBlock[];
  /** The live document token; undefined where the capture names none. */
  token: string | undefined;
  approval: Json | undefined;
};

/** What the run wrote of one issue: the issue a filing made, the fields its writes set over the
 *  captured issue, its documents, comments, messages and asks. */
type IssueState = {
  filed: Json | undefined;
  patch: Json;
  readonly documents: string[];
  readonly comments: Json[];
  readonly messages: Json[];
  readonly asks: Json[];
  writes: number;
};

/** The fence that opens or closes a fenced code block, as CommonMark reads one: at most 3 spaces of
 *  indentation, then 3 or more backticks or tildes. */
export const FENCE = /^ {0,3}(`{3,}|~{3,})/;
const CONTAINER = /^ {0,3}(:{3,})[A-Za-z]/;

/** The index past the last line of the top-level block that starts at line `start`: a fenced code
 *  block through its closing fence, a `:::` container through the closer of its own colon count, a
 *  front matter through its closing `---`, any other block to the next blank line. */
function blockEnd(lines: readonly string[], start: number): number {
  const line = lines[start] ?? "";
  const fence = FENCE.exec(line);
  if (fence?.[1] !== undefined) {
    const closer = new RegExp(`^ {0,3}${fence[1][0]}{${fence[1].length},}\\s*$`);
    for (let at = start + 1; at < lines.length; at++) {
      if (closer.test(lines[at] ?? "")) return at + 1;
    }
    return lines.length;
  }
  const container = CONTAINER.exec(line);
  if (container?.[1] !== undefined) {
    const colons = container[1].length;
    const closer = new RegExp(`^ {0,3}:{${colons}}\\s*$`);
    let depth = 1;
    let at = start + 1;
    while (at < lines.length) {
      const inner = lines[at] ?? "";
      if (FENCE.test(inner)) {
        at = blockEnd(lines, at);
        continue;
      }
      if (CONTAINER.exec(inner)?.[1]?.length === colons) depth++;
      else if (closer.test(inner) && --depth === 0) return at + 1;
      at++;
    }
    return lines.length;
  }
  let at = start + 1;
  while (at < lines.length && (lines[at] ?? "").trim() !== "") at++;
  return at;
}

/** A text's top-level blocks, each its markdown as written. */
export function splitBlocks(markdown: string): string[] {
  const lines = markdown.replaceAll("\r\n", "\n").split("\n");
  const blocks: string[] = [];
  let at = 0;
  if (lines[0] === "---") {
    const end = lines.indexOf("---", 1);
    if (end > 0) {
      blocks.push(lines.slice(0, end + 1).join("\n"));
      at = end + 1;
    }
  }
  while (at < lines.length) {
    if ((lines[at] ?? "").trim() === "") {
      at++;
      continue;
    }
    const end = blockEnd(lines, at);
    blocks.push(lines.slice(at, end).join("\n"));
    at = end;
  }
  return blocks;
}

/** The id a typed block's opener names (`:::check{#c-id …}` or `id="…"`), if any. */
function openerId(markdown: string): string | undefined {
  const opener = /^ {0,3}:{3,}[A-Za-z][\w-]*\{([^}\n]*)\}/.exec(markdown)?.[1];
  if (opener === undefined) return undefined;
  return /(?:^|\s)#([^\s}]+)/.exec(opener)?.[1] ?? /(?:^|\s)id="([^"]+)"/.exec(opener)?.[1];
}

function blockType(markdown: string): string {
  const typed = /^ {0,3}:{3,}([A-Za-z][\w-]*)/.exec(markdown)?.[1];
  if (typed !== undefined) return typed;
  if (FENCE.test(markdown)) return "code_block";
  if (/^ {0,3}#{1,6}(\s|$)/.test(markdown)) return "heading";
  if (/^ {0,3}\|/.test(markdown)) return "table";
  if (/^ {0,3}>/.test(markdown)) return "blockquote";
  if (/^ {0,3}\d+[.)]\s/.test(markdown)) return "ordered_list";
  if (/^ {0,3}[-*+]\s/.test(markdown)) return "bullet_list";
  return "paragraph";
}

/** Blocks of `markdown`, each named by its opener's id, else a new id. */
function newBlocks(markdown: string): HeldBlock[] {
  return splitBlocks(markdown).map((block) => ({
    id: openerId(block) ?? randomUUID(),
    markdown: block,
  }));
}

function joinBlocks(blocks: readonly HeldBlock[]): string {
  return blocks.length === 0 ? "" : `${blocks.map((block) => block.markdown).join("\n\n")}\n`;
}

/** A doc-edit op as the route takes it (EditOp, packages/contracts dispatch-api.generated.ts). */
type EditOp = {
  readonly op?: unknown;
  readonly find?: unknown;
  readonly with?: unknown;
  readonly markdown?: unknown;
  readonly block?: unknown;
  readonly after?: unknown;
  readonly before?: unknown;
  readonly occurrence?: unknown;
  readonly type?: unknown;
  readonly attributes?: unknown;
};

function invalidOp(index: number, reason: string): Refused {
  return refusal(400, "INVALID_OP", `operation ${index}: ${reason}`);
}

/** Where `quote` stands among `blocks` (pmdoc's QuoteFinder.Find, read on each block's markdown):
 *  the one match, the `occurrence`-th from 0, else Dispatch's refusal of a quote it cannot place. */
function locate(
  blocks: readonly HeldBlock[],
  quote: string,
  occurrence: number | undefined
): { readonly index: number; readonly at: number; readonly block: HeldBlock } {
  const matches: { index: number; at: number; block: HeldBlock }[] = [];
  blocks.forEach((block, index) => {
    for (
      let at = block.markdown.indexOf(quote);
      at !== -1;
      at = block.markdown.indexOf(quote, at + 1)
    ) {
      matches.push({ index, at, block });
    }
  });
  if (occurrence === undefined && matches.length > 1) {
    throw refusal(
      409,
      "TARGET_AMBIGUOUS",
      `${JSON.stringify(quote)} matches ${matches.length} places; pass a zero-based occurrence, or quote more of the surrounding text`,
      {
        candidates: matches.map(({ at, block }) => ({
          from: at,
          to: at + quote.length,
          context: block.markdown.slice(Math.max(0, at - 20), at + quote.length + 20),
        })),
      }
    );
  }
  const match = matches[occurrence ?? 0];
  if (match === undefined) {
    throw refusal(404, "TARGET_NOT_FOUND", "target not found; nearest blocks: none");
  }
  return match;
}

/** The position among `blocks` an insert's or a move's anchor names: before or after the block
 *  that `block:<id>` or a quote of its text names, or the document's `start` or `end`. */
function anchorAt(blocks: readonly HeldBlock[], op: EditOp, index: number): number {
  const after = text(op.after);
  const before = text(op.before);
  const anchor = after ?? before;
  if (!anchor || (after !== undefined && before !== undefined)) {
    throw invalidOp(index, "after or before is required, not both");
  }
  if (anchor === "start") return 0;
  if (anchor === "end") return blocks.length;
  const id = anchor.startsWith("block:") ? anchor.slice("block:".length) : undefined;
  const target =
    id === undefined
      ? locate(blocks, anchor, typeof op.occurrence === "number" ? op.occurrence : undefined).index
      : blocks.findIndex((block) => block.id === id);
  if (target === -1) throw refusal(404, "TARGET_NOT_FOUND", `block ${id} not found`);
  return after === undefined ? target : target + 1;
}

/** The opener of a typed block of `type` with `attributes`, `#id` first. */
function typedOpener(type: string, id: string, attributes: Json): string {
  const written = Object.entries(attributes)
    .filter(([name]) => name !== "id")
    .map(
      ([name, value]) =>
        `${name}=${JSON.stringify(typeof value === "string" ? value : JSON.stringify(value))}`
    );
  return `:::${type}{${[`#${id}`, ...written].join(" ")}}`;
}

/**
 * `ops` applied in order to `blocks` (docs/edits.go applyOperation, on the document's top-level
 * blocks): `replace` (find, with), `insert` (markdown before or after start, end, `block:<id>` or
 * a quote), `delete` (block or find), `move` (block before or after an anchor) and `retype` (block
 * to type with attributes). A refusal refuses the batch, which writes nothing; a table edit
 * (`delete_row`, `delete_column`) is not answered.
 */
export function applyOps(
  start: readonly HeldBlock[],
  ops: readonly EditOp[]
): { readonly blocks: HeldBlock[]; readonly unchanged: number[]; readonly written: string[] } {
  let blocks = [...start];
  const unchanged: number[] = [];
  const written: string[] = [];
  ops.forEach((op, index) => {
    const before = joinBlocks(blocks);
    const occurrence = typeof op.occurrence === "number" ? op.occurrence : undefined;
    switch (op.op) {
      case "replace": {
        const find = text(op.find);
        if (!find) throw invalidOp(index, "replace takes find");
        const replacement = text(op.with);
        if (replacement === undefined) throw invalidOp(index, "replace takes with");
        const { index: at, at: offset, block } = locate(blocks, find, occurrence);
        const changed = `${block.markdown.slice(0, offset)}${replacement}${block.markdown.slice(offset + find.length)}`;
        const [first, ...rest] = splitBlocks(changed);
        const replaced =
          first === undefined
            ? []
            : [
                { id: block.id, markdown: first },
                ...rest.map((markdown) => ({ id: openerId(markdown) ?? randomUUID(), markdown })),
              ];
        blocks = [...blocks.slice(0, at), ...replaced, ...blocks.slice(at + 1)];
        written.push(...replaced.map((entry) => entry.markdown));
        break;
      }
      case "insert": {
        const markdown = text(op.markdown);
        if (!markdown) throw invalidOp(index, "insert takes markdown");
        const position = anchorAt(blocks, op, index);
        const inserted = newBlocks(markdown);
        blocks = [...blocks.slice(0, position), ...inserted, ...blocks.slice(position)];
        written.push(...inserted.map((entry) => entry.markdown));
        break;
      }
      case "delete": {
        const id = text(op.block);
        const find = text(op.find);
        if ((id === undefined) === (find === undefined)) {
          throw invalidOp(index, "delete takes find or block, not both");
        }
        if (find !== undefined) {
          const { index: at, at: offset, block } = locate(blocks, find, occurrence);
          const left = `${block.markdown.slice(0, offset)}${block.markdown.slice(offset + find.length)}`;
          const emptied = left.trim() === "";
          blocks = emptied
            ? blocks.filter((_, position) => position !== at)
            : blocks.map((entry, position) =>
                position === at ? { id: entry.id, markdown: left } : entry
              );
          written.push(emptied ? `removed block ${block.id}` : left);
          break;
        }
        const at = blocks.findIndex((block) => block.id === id);
        if (at === -1) throw refusal(404, "TARGET_NOT_FOUND", `block ${id} not found`);
        blocks = blocks.filter((_, position) => position !== at);
        written.push(`removed block ${id}`);
        break;
      }
      case "move": {
        const id = text(op.block);
        if (!id) throw invalidOp(index, "move takes block");
        const moved = blocks.find((block) => block.id === id);
        if (moved === undefined) throw refusal(404, "TARGET_NOT_FOUND", `block ${id} not found`);
        const rest = blocks.filter((block) => block.id !== id);
        const position = anchorAt(rest, op, index);
        blocks = [...rest.slice(0, position), moved, ...rest.slice(position)];
        written.push(moved.markdown);
        break;
      }
      case "retype": {
        const id = text(op.block);
        const type = text(op.type);
        if (!id) throw invalidOp(index, "retype takes block");
        if (!type) throw invalidOp(index, "retype takes type");
        const block = blocks.find((entry) => entry.id === id);
        if (block === undefined) throw refusal(404, "TARGET_NOT_FOUND", `block ${id} not found`);
        const attributes = isJson(op.attributes) ? op.attributes : {};
        const lines = block.markdown.split("\n");
        const container = CONTAINER.exec(lines[0] ?? "");
        const markdown =
          container?.[1] === undefined
            ? `${typedOpener(type, id, attributes)}\n${block.markdown}\n:::`
            : [
                `${container[1]}${typedOpener(type, id, attributes).slice(3)}`,
                ...lines.slice(1),
              ].join("\n");
        blocks = blocks.map((entry) => (entry.id === id ? { id, markdown } : entry));
        written.push(markdown);
        break;
      }
      case "delete_row":
      case "delete_column":
        throw new NotAnswered(
          `doc-edit's ${op.op} is a table edit, which the stand-in does not apply`
        );
      default:
        throw invalidOp(index, "op");
    }
    if (joinBlocks(blocks) === before) unchanged.push(index);
  });
  return { blocks, unchanged, written };
}

/** Dispatch's writes and the reads of what they wrote, for one run of a staged case. */
export class ReplayWrites {
  readonly #byPath: ReadonlyMap<string, CapturedRead>;
  readonly #at: number;
  readonly #started = performance.now();
  readonly #filed: string[];
  readonly #spares: string[];
  readonly #issues = new Map<string, IssueState>();
  readonly #documents = new Map<string, HeldDocument>();

  constructor(reads: readonly CapturedRead[], world: AnsweredWorld) {
    this.#byPath = new Map(reads.map((read) => [read.path, read]));
    this.#at = Date.parse(world.at);
    this.#filed = [...(world.filed ?? [])];
    this.#spares = [...(world.spareKeys ?? [])];
  }

  /** A made-up time: the case's cut plus the time the run has taken. */
  #now(): string {
    return new Date(this.#at + (performance.now() - this.#started)).toISOString();
  }

  #captured(path: string): unknown {
    const read = this.#byPath.get(path);
    if (read === undefined || read.status !== 200 || !("body" in read)) return undefined;
    return parsedJson(read.body);
  }

  #state(key: string): IssueState {
    let state = this.#issues.get(key);
    if (state === undefined) {
      state = {
        filed: undefined,
        patch: {},
        documents: [],
        comments: [],
        messages: [],
        asks: [],
        writes: 0,
      };
      this.#issues.set(key, state);
    }
    return state;
  }

  /** The issue as the capture and the run's writes leave it (IssueDetails), or undefined where
   *  neither holds it. */
  #issue(key: string): Json | undefined {
    const state = this.#issues.get(key);
    const base = state?.filed ?? this.#captured(`/api/v1/issues/${key}`);
    if (!isJson(base)) return undefined;
    const filedChildren = this.#children(key);
    if (state === undefined && filedChildren.length === 0) return base;
    const listed = Array.isArray(base.artifacts) ? base.artifacts.filter(isJson) : [];
    const children = Array.isArray(base.children) ? base.children : [];
    const openAsks = Array.isArray(base.open_asks) ? base.open_asks : [];
    const progress = isJson(base.progress) ? base.progress : { children: null, tasks: null };
    const counted = isJson(progress.children) ? progress.children : { done: 0, total: 0 };
    return {
      ...base,
      ...state?.patch,
      artifacts: this.#withHeld(key, listed),
      children: [...children, ...filedChildren],
      open_asks: [
        ...openAsks,
        ...(state?.asks
          .filter((ask) => ask.state === "open")
          .map((ask) => ({ ...ask, last_reply: null })) ?? []),
      ],
      ...(filedChildren.length === 0
        ? {}
        : {
            progress: {
              ...progress,
              children: {
                done:
                  Number(counted.done) +
                  filedChildren.filter((child) => child.status === "done").length,
                total: Number(counted.total) + filedChildren.length,
              },
            },
          }),
      ...(typeof base.comment_count === "number"
        ? { comment_count: base.comment_count + (state?.comments.length ?? 0) }
        : {}),
    };
  }

  /** `listed`, an issue's documents as a read lists them, with each document the run holds of
   *  issue `key` as it holds it, those it made last. */
  #withHeld(key: string, listed: readonly Json[]): Json[] {
    const held = (this.#issues.get(key)?.documents ?? [])
      .map((id) => this.#documents.get(id))
      .filter((doc) => doc !== undefined);
    return [
      ...listed.map((artifact) => {
        const doc = held.find((entry) => entry.artifact.id === artifact.id);
        return doc === undefined ? artifact : this.#artifact(doc);
      }),
      ...held
        .filter((doc) => !listed.some((artifact) => artifact.id === doc.artifact.id))
        .map((doc) => this.#artifact(doc)),
    ];
  }

  /** Each issue the run filed under `key`, as an issue read lists its children. */
  #children(key: string): Json[] {
    return [...this.#issues.values()]
      .filter((state) => state.filed !== undefined)
      .map((state) => ({ ...state.filed, ...state.patch }))
      .filter((issue) => issue.parent === key)
      .map((issue) => ({
        active_at: issue.updated_at,
        external_links: issue.external_links,
        key: issue.key,
        status: issue.status,
        subtree_done: issue.status === "done" ? 1 : 0,
        subtree_total: 1,
        title: issue.title,
      }));
  }

  /** Whether Legion runs `key`: it, or an issue above it of its own project, carries the label
   *  `legion` in any case (the rule `legion_managed_status` answers by). */
  #legionManaged(key: string): boolean {
    const seen = new Set<string>();
    let issue = this.#issue(key);
    const project = issue?.project;
    while (issue !== undefined && !seen.has(String(issue.key)) && issue.project === project) {
      if (
        Array.isArray(issue.labels) &&
        issue.labels.some((label) => /^legion$/i.test(String(label)))
      )
        return true;
      seen.add(String(issue.key));
      issue = typeof issue.parent === "string" ? this.#issue(issue.parent) : undefined;
    }
    return false;
  }

  /** A write's `advice` on an issue (WriteAdvice), or nothing for an issue no read holds. */
  #advice(key: string, decisionBlocks = 0): Json {
    const issue = this.#issue(key);
    if (issue === undefined) return {};
    return {
      advice: {
        decision_blocks: decisionBlocks,
        decision_blocks_added: 0,
        issue_status: issue.status,
        legion_managed_status: this.#legionManaged(key),
        session_writes_since_human: this.#state(key).writes,
        your_open_asks: this.#state(key)
          .asks.filter((ask) => ask.state === "open")
          .map((ask) => ({ id: ask.id, question: ask.question })),
      },
    };
  }

  /** The issue a write of it answers (model.Issue). */
  #issueAnswer(key: string): Json {
    const issue = this.#issue(key) ?? {};
    return Object.fromEntries(ISSUE_MEMBERS.map((member) => [member, issue[member] ?? null]));
  }

  #artifact(doc: HeldDocument): Json {
    const latest = doc.versions.at(-1);
    return {
      ...doc.artifact,
      versions: doc.versions.map((version) => this.#version(version)),
      ...(doc.approval === undefined
        ? doc.artifact.kind === "doc" && latest !== undefined
          ? { approval: { state: "draft", latest_version: latest.number } }
          : {}
        : { approval: { ...doc.approval, latest_version: latest?.number ?? 0 } }),
    };
  }

  #version(version: HeldVersion): Json {
    return {
      authors: version.authors,
      created_at: version.created_at,
      named: false,
      number: version.number,
      summary: version.summary,
      ...(version.token === undefined ? {} : { token: version.token }),
      ...(version.bytes === undefined
        ? {}
        : { mime: version.mime, sha256: hex(version.bytes), size: version.bytes.byteLength }),
    };
  }

  /** The captured artifact `id` and the issue whose read lists it. */
  #capturedArtifact(
    match: (artifact: Json) => boolean,
    key?: string
  ): { artifact: Json; issueKey: string } | undefined {
    for (const [path, read] of this.#byPath) {
      const owner = /^\/api\/v1\/issues\/([^/?]+)(?:\/artifacts)?$/.exec(path)?.[1];
      if (owner === undefined || (key !== undefined && owner !== key) || read.status !== 200)
        continue;
      const body = this.#captured(path);
      const listed = Array.isArray(body)
        ? body
        : isJson(body) && Array.isArray(body.artifacts)
          ? body.artifacts
          : [];
      const artifact = listed.find((entry): entry is Json => isJson(entry) && match(entry));
      if (artifact !== undefined) return { artifact, issueKey: owner };
    }
    return undefined;
  }

  /**
   * The held document `id`, taking a captured one into the run's memory at its first write
   * (`#adopt`).
   */
  #document(id: string): HeldDocument | undefined {
    const held = this.#documents.get(id);
    if (held !== undefined) return held;
    const captured = this.#capturedArtifact((artifact) => artifact.id === id);
    return captured === undefined ? undefined : this.#adopt(captured.artifact, captured.issueKey);
  }

  /** The captured document `artifact` of issue `issueKey`, held from here on: its artifact as the
   *  capture lists it, its versions, and its live text and token as the capture's read of its text
   *  holds them (with the block ids of a captured `?blocks=true` read). */
  #adopt(artifact: Json, issueKey: string): HeldDocument {
    const id = String(artifact.id);
    const withBlocks = this.#captured(`/api/v1/artifacts/${id}/text?blocks=true`);
    const live = this.#captured(`/api/v1/artifacts/${id}/text`) ?? withBlocks;
    const markdown = isJson(live) ? text(live.markdown) : undefined;
    const versions = (Array.isArray(artifact.versions) ? artifact.versions : []).filter(isJson).map(
      (version): HeldVersion => ({
        number: Number(version.number),
        created_at: String(version.created_at ?? ""),
        summary: text(version.summary) ?? null,
        authors: Array.isArray(version.authors) ? version.authors.filter(isJson) : [],
        ...(typeof version.token === "string" ? { token: version.token } : {}),
        ...(typeof version.mime === "string" ? { mime: version.mime } : {}),
      })
    );
    const { versions: _versions, approval, ...rest } = artifact;
    const doc: HeldDocument = {
      artifact: rest,
      issueKey,
      versions,
      markdown,
      blocks: markdown === undefined ? [] : this.#capturedBlocks(markdown, withBlocks),
      token: (isJson(live) ? text(live.token) : undefined) ?? versions.at(-1)?.token,
      approval: isJson(approval) ? approval : undefined,
    };
    this.#documents.set(id, doc);
    const state = this.#state(issueKey);
    if (!state.documents.includes(id)) state.documents.push(id);
    return doc;
  }

  /** The captured text's blocks, each named by the id the capture's block read gives the block
   *  that starts where it starts, else by its opener's id or a new one. */
  #capturedBlocks(markdown: string, withBlocks: unknown): HeldBlock[] {
    const listed =
      isJson(withBlocks) &&
      text(withBlocks.markdown) === markdown &&
      Array.isArray(withBlocks.blocks)
        ? withBlocks.blocks.filter(isJson)
        : [];
    const encoder = new TextEncoder();
    let cursor = 0;
    return splitBlocks(markdown).map((block) => {
      const at = markdown.indexOf(block, cursor);
      cursor = at + block.length;
      const from = encoder.encode(markdown.slice(0, at)).byteLength;
      const named = listed
        .filter((entry) => entry.from === from && typeof entry.id === "string")
        .sort((a, b) => Number(b.to) - Number(a.to))[0];
      return { id: text(named?.id) ?? openerId(block) ?? randomUUID(), markdown: block };
    });
  }

  /** The document `name` or its slug names on issue `key`, held or captured. */
  #documentNamed(key: string, name: string): HeldDocument | undefined {
    const slug = artifactSlug(name);
    const named = (artifact: Json) => artifact.name === name || artifact.slug === slug;
    for (const id of this.#issues.get(key)?.documents ?? []) {
      const doc = this.#documents.get(id);
      if (doc !== undefined && named(doc.artifact)) return doc;
    }
    const captured = this.#capturedArtifact(named, key);
    return captured === undefined ? undefined : this.#adopt(captured.artifact, key);
  }

  /** A new document on issue `key`, with no version yet (`#writeVersion` writes its first). */
  #create(
    key: string,
    project: string,
    name: string,
    slug: string,
    kind: string,
    actor: Json,
    primary = false
  ): HeldDocument {
    const id = randomUUID();
    const role = primary ? undefined : ROLE_SLUGS[slug];
    const created = this.#now();
    const doc: HeldDocument = {
      artifact: {
        created_at: created,
        created_by: actor,
        id,
        issue_key: key,
        kind,
        name,
        primary,
        project,
        ref_key: `${key}/${slug}`,
        ...(role === undefined ? {} : { role }),
        session_id: null,
        slug,
      },
      issueKey: key,
      versions: [],
      markdown: undefined,
      blocks: [],
      token: undefined,
      approval: undefined,
    };
    this.#documents.set(id, doc);
    const state = this.#state(key);
    state.documents.push(id);
    const member = role === undefined ? undefined : ROLE_MEMBERS[role];
    if (member !== undefined) state.patch[member] = id;
    return doc;
  }

  /** The document's next version, of `content`: a text's live blocks are `blocks` where an edit
   *  wrote them, else its own blocks under new ids. */
  #writeVersion(
    doc: HeldDocument,
    actor: Json,
    content: { markdown?: string; bytes?: Uint8Array; mime?: string },
    summary: string | null,
    blocks?: HeldBlock[]
  ): HeldVersion {
    const number = (doc.versions.at(-1)?.number ?? 0) + 1;
    const token =
      content.bytes === undefined ? tokenOf(content.markdown ?? "") : tokenOf(content.bytes);
    const version: HeldVersion = {
      number,
      created_at: this.#now(),
      summary,
      authors: [actor],
      token,
      ...(content.markdown === undefined ? {} : { markdown: content.markdown }),
      ...(content.bytes === undefined
        ? {}
        : { bytes: content.bytes, mime: content.mime ?? "application/octet-stream" }),
    };
    doc.versions.push(version);
    doc.token = token;
    if (content.markdown !== undefined) {
      doc.markdown = content.markdown;
      doc.blocks = blocks ?? newBlocks(content.markdown);
    }
    if (doc.approval?.state === "approved") doc.approval = { ...doc.approval, state: "stale" };
    else if (doc.approval?.state === "awaiting")
      doc.approval = { ...doc.approval, waiting_on: "agent" };
    return version;
  }

  /** The next key of `project` the case names: of `world.filed` in order, then of
   *  `world.spareKeys`. */
  #nextKey(project: string): string | undefined {
    for (const keys of [this.#filed, this.#spares]) {
      const at = keys.findIndex((key) => issueProject(key) === project);
      if (at !== -1) return keys.splice(at, 1)[0];
    }
    return undefined;
  }

  /** A write's answer (`ANSWERED_WRITE_ROUTES`), or 403 REBUILD_WRITE_RECORDED for one the
   *  stand-in does not answer, with `Idempotency-Key` named back as Dispatch's keyed layer does. */
  async write(request: WriteRequest): Promise<WriteOutcome> {
    const key = request.headers.get(IDEMPOTENCY_KEY_HEADER);
    const headers: Record<string, string> = key === null ? {} : { [IDEMPOTENCY_KEY_HEADER]: key };
    let answer: Answer;
    try {
      answer = await this.#route(request);
    } catch (error) {
      if (error instanceof Refused) answer = error.answer;
      else if (error instanceof NotAnswered) {
        return {
          response: recordedWriteRefusal("dispatch", headers),
          answered: false,
          reason: error.message,
        };
      } else throw error;
    }
    return {
      response: Response.json(answer.body, { status: answer.status, headers }),
      answered: true,
    };
  }

  async #route(request: WriteRequest): Promise<Answer> {
    const { method, url } = request;
    const segments = url.pathname
      .split("/")
      .slice(1)
      .map((segment) => decodeURIComponent(segment));
    const [api, v1, kind, id, sub, ...rest] = segments;
    const route = `${method} ${url.pathname}`;
    if (api !== "api" || v1 !== "v1" || rest.length > 0)
      throw new NotAnswered(`${route} is not a write the stand-in answers`);
    const json = () => {
      const body = parsedJson(new TextDecoder().decode(request.bytes));
      if (!isJson(body))
        throw refusal(400, "INVALID_JSON", "the request body is not a JSON object");
      return body;
    };
    if (kind === "issues" && id === undefined && method === "POST") return this.#fileIssue(json());
    if (kind === "issues" && id !== undefined) {
      if (sub === undefined && method === "PATCH") return this.#updateIssue(id, json());
      if (sub === "claim" && (method === "POST" || method === "DELETE")) {
        const body = request.bytes.byteLength === 0 ? {} : json();
        return this.#claim(id, actorOf(body), method === "DELETE");
      }
      if (sub === "comments" && method === "POST") return this.#comment(id, json());
      if (sub === "messages" && method === "POST") return this.#message(id, json());
      if (sub === "artifacts" && method === "POST") return this.#upload(id, request);
    }
    if (kind === "artifacts" && id !== undefined && method === "POST") {
      if (sub === "edits") return this.#edit(id, json());
      if (sub === "approval-requests") return this.#requestApproval(id, json());
    }
    throw new NotAnswered(`${route} is not a write the stand-in answers`);
  }

  /** The issue `key` as a write of it reads it, or not answered where no read holds it. */
  #known(key: string, what: string): Json {
    const issue = this.#issue(key);
    if (issue === undefined)
      throw new NotAnswered(
        `the capture holds no read of ${key}, so the stand-in cannot answer its ${what}`
      );
    return issue;
  }

  #fileIssue(input: Json): Answer {
    const project = text(input.project);
    if (!project) throw refusal(400, "INVALID_ISSUE", "every create names its project");
    if (input.external !== undefined)
      throw new NotAnswered("a filing from an external reference is not answered");
    const title = text(input.title) ?? "";
    if (!title.trim()) throw refusal(400, "INVALID_ISSUE", "title is required");
    const key = this.#nextKey(project);
    if (key === undefined) {
      throw new NotAnswered(
        `no key left for a filing in ${project}: the case's world.filed and world.spareKeys are used up`
      );
    }
    const actor = actorOf(input);
    const parent = text(input.parent) ?? null;
    const above = parent === null ? undefined : this.#issue(parent);
    const priority = typeof input.priority === "number" ? input.priority : null;
    const repo = text(input.repo) ?? null;
    const given = isJson(input.components) ? input.components : undefined;
    // componentsScan.resolve (issue_components.go): the nearest issue up the chain that chose a
    // mode, else inherit with none.
    const aboveComponents = isJson(above?.components) ? above.components : undefined;
    const chosenAbove =
      aboveComponents !== undefined && aboveComponents.mode !== "inherit"
        ? aboveComponents
        : undefined;
    const created = this.#now();
    const state = this.#state(key);
    state.filed = {
      advances: (Array.isArray(input.advances) ? input.advances : []).map((advance) => ({
        id: advance,
        inherited: false,
      })),
      advances_revision: 0,
      artifacts: [],
      assignee:
        text(input.assignee) ??
        (above?.project === project ? (text(above?.assignee) ?? null) : null),
      blocked_by: Array.isArray(input.blocked_by) ? input.blocked_by : [],
      children: [],
      claim: null,
      closed_at: null,
      comment_count: 0,
      components:
        given !== undefined
          ? chosenComponents(given)
          : chosenAbove === undefined
            ? { ids: [], inherited_from: null, mode: "inherit", reason: null, unknown: [] }
            : { ...chosenAbove, inherited_from: chosenAbove.inherited_from ?? parent },
      created_at: created,
      created_by: actor,
      decisions_artifact_id: "",
      design_gates: [],
      due_date: text(input.due_date) ?? null,
      external_links: [],
      holder_state: null,
      key,
      labels: Array.isArray(input.labels) ? input.labels : [],
      last_seen: null,
      last_seq: 1,
      number: Number(key.split("-").at(-1)),
      open_asks: [],
      parent,
      plan_artifact_id: "",
      primary_artifact_id: "",
      priority,
      priority_from:
        priority === null && above !== undefined
          ? typeof above.priority === "number"
            ? parent
            : (above.priority_from ?? null)
          : null,
      progress: { children: null, tasks: null },
      project,
      rank: `0|${key}`,
      referenced_by_count: 0,
      repo,
      resolved_priority:
        priority ?? (typeof above?.resolved_priority === "number" ? above.resolved_priority : null),
      resolved_repo: repo ?? text(above?.resolved_repo) ?? null,
      route: null,
      route_holder: null,
      route_status: null,
      route_status_reason: null,
      status: "triage",
      takeable_at: null,
      title,
      updated_at: created,
      verification_artifact_id: "",
    };
    const spec = text(input.spec);
    const markdown = spec !== undefined && spec.trim() !== "" ? spec : "";
    const doc = this.#create(key, project, "spec.md", "spec", "doc", actor, true);
    this.#writeVersion(doc, actor, { markdown }, null);
    state.filed.primary_artifact_id = doc.artifact.id;
    state.writes++;
    return new Answer(201, {
      ...this.#issueAnswer(key),
      ...this.#advice(key, askBlocks(markdown)),
    });
  }

  #updateIssue(key: string, input: Json): Answer {
    const issue = this.#known(key, "update");
    const state = this.#state(key);
    const now = this.#now();
    const fields: Json = {};
    for (const member of [
      "title",
      "priority",
      "assignee",
      "route",
      "parent",
      "blocked_by",
      "repo",
      "due_date",
      "external_links",
      "labels",
    ] as const) {
      if (member in input) fields[member] = input[member];
    }
    if (Array.isArray(input.labels_add)) {
      const held = Array.isArray(issue.labels) ? issue.labels : [];
      fields.labels = [...held, ...input.labels_add.filter((label) => !held.includes(label))];
    }
    if (Array.isArray(input.advances))
      fields.advances = input.advances.map((advance) => ({ id: advance, inherited: false }));
    if (isJson(input.components)) {
      fields.components = chosenComponents(input.components);
    }
    if (typeof input.status === "string") {
      fields.status = input.status;
      fields.closed_at = input.status === "done" ? (issue.closed_at ?? now) : null;
    }
    if ("repo" in fields && fields.repo === null) fields.resolved_repo = null;
    if (typeof fields.repo === "string") fields.resolved_repo = fields.repo;
    Object.assign(state.patch, fields, { updated_at: now });
    state.writes++;
    return new Answer(200, { ...this.#issueAnswer(key), ...this.#advice(key) });
  }

  #claim(key: string, actor: Json, release: boolean): Answer {
    this.#known(key, release ? "claim's release" : "claim");
    const state = this.#state(key);
    state.patch.claim = release ? null : { actor, at: this.#now() };
    return new Answer(200, {
      ...this.#issueAnswer(key),
      legion_managed_status: this.#legionManaged(key),
    });
  }

  #comment(key: string, input: Json): Answer {
    const body = text(input.body);
    if (body === undefined || body.trim() === "")
      throw refusal(400, "INVALID_COMMENT", "body is required");
    const actor = actorOf(input);
    let anchor: Json | null = null;
    if (isJson(input.anchor)) {
      const artifactId = String(input.anchor.artifact ?? "");
      const quote = String(input.anchor.quote ?? "");
      const doc = this.#documents.get(artifactId) ?? this.#capturedDocument(artifactId);
      if (doc?.markdown !== undefined && !doc.markdown.includes(quote)) {
        throw refusal(404, "TARGET_NOT_FOUND", "target not found; nearest blocks: none");
      }
      anchor = {
        artifact_id: artifactId,
        block_id: null,
        mark_id: randomUUID(),
        orphaned: false,
        quote,
        version: doc?.versions.at(-1)?.number ?? 0,
      };
    }
    const askId = text(input.ask_id) ?? null;
    const turn = text(input.turn) ?? (askId === null ? null : "human");
    const comment: Json = {
      anchor,
      answers: null,
      artifact_id: anchor === null ? null : anchor.artifact_id,
      ask_id: askId,
      author: actor,
      body,
      created_at: this.#now(),
      deleted_at: null,
      deleted_by: null,
      deliveries: null,
      edited_at: null,
      id: randomUUID(),
      issue_key: key,
      mentions: Array.isArray(input.mentions)
        ? input.mentions.filter(isJson).map((mention) => ({
            delivery: "pending",
            session_id: null,
            target: String(mention.target),
          }))
        : null,
      reply_block: null,
      reply_to: text(input.reply_to) ?? null,
      resolved: false,
      resolved_at: null,
      resolved_by: null,
      suggestion: null,
      turn,
    };
    const state = this.#state(key);
    state.comments.push(comment);
    state.writes++;
    return new Answer(201, {
      ...comment,
      ...(askId === null ? {} : { ask_waiting_on: turn }),
      ...this.#advice(key),
    });
  }

  /** A captured document as the capture holds it, read but not taken into the run's memory. */
  #capturedDocument(id: string): { markdown?: string; versions: { number: number }[] } | undefined {
    const live = this.#captured(`/api/v1/artifacts/${id}/text`);
    const captured = this.#capturedArtifact((artifact) => artifact.id === id);
    if (captured === undefined && !isJson(live)) return undefined;
    const versions = (Array.isArray(captured?.artifact.versions) ? captured.artifact.versions : [])
      .filter(isJson)
      .map((version) => ({ number: Number(version.number) }));
    const markdown = isJson(live) ? text(live.markdown) : undefined;
    return { versions, ...(markdown === undefined ? {} : { markdown }) };
  }

  #message(key: string, input: Json): Answer {
    const body = text(input.body);
    if (body === undefined || body.trim() === "")
      throw refusal(400, "INVALID_MESSAGE", "body is required");
    const message: Json = {
      author: actorOf(input),
      body,
      broadcast_id: null,
      created_at: this.#now(),
      deleted_at: null,
      deleted_by: null,
      deliveries: null,
      edited_at: null,
      id: randomUUID(),
      in_reply_to: null,
      issue_key: key,
      reply_block: null,
      target: null,
    };
    const state = this.#state(key);
    state.messages.push(message);
    state.writes++;
    return new Answer(201, { ...message, ...this.#advice(key) });
  }

  /** An upload's fields, from its JSON body or its multipart form (`#upload` of dispatch-http.ts). */
  async #uploadInput(request: WriteRequest): Promise<{
    name: string | undefined;
    summary: string | null;
    precondition: unknown;
    actor: Json;
    content: { markdown?: string; bytes?: Uint8Array; mime?: string };
    kind: string;
    blank: boolean;
  }> {
    const type = request.headers.get("content-type") ?? "";
    if (type.startsWith("multipart/form-data")) {
      const form = await new Response(request.bytes, {
        headers: { "content-type": type },
      }).formData();
      const file = form.get("file");
      const field = (name: string) => {
        const value = form.get(name);
        return typeof value === "string" ? value : undefined;
      };
      const actor = parsedJson(field("actor") ?? "");
      const precondition = field("precondition");
      if (!(file instanceof Blob))
        throw refusal(
          400,
          "ARTIFACT_INPUT",
          "a multipart upload carries its file in the part file"
        );
      const bytes = new Uint8Array(await file.arrayBuffer());
      const mime = file.type || "application/octet-stream";
      const markdown = mime.startsWith("text/markdown");
      const decoded = markdown ? new TextDecoder().decode(bytes) : undefined;
      return {
        name: field("name"),
        summary: field("summary") ?? null,
        precondition: precondition === undefined ? undefined : parsedJson(precondition),
        actor: isJson(actor) ? actor : UNKNOWN_ACTOR,
        content: decoded === undefined ? { bytes, mime } : { markdown: decoded },
        kind: markdown ? "doc" : isPicture(bytes) ? "image" : "file",
        blank: false,
      };
    }
    const body = parsedJson(new TextDecoder().decode(request.bytes));
    if (!isJson(body)) throw refusal(400, "INVALID_JSON", "the request body is not a JSON object");
    const content = text(body.content);
    return {
      name: text(body.name),
      summary: text(body.summary) ?? null,
      precondition: body.precondition ?? undefined,
      actor: actorOf(body),
      content: { markdown: content ?? "" },
      kind: "doc",
      blank: content === undefined || goBlankPattern.test(content),
    };
  }

  async #upload(key: string, request: WriteRequest): Promise<Answer> {
    const input = await this.#uploadInput(request);
    const name = input.name;
    if (!name) throw refusal(400, "ARTIFACT_INPUT", "name is required");
    let precondition: string | undefined;
    if (input.precondition !== undefined && input.precondition !== null) {
      if (!isJson(input.precondition) || Array.isArray(input.precondition.blocks)) {
        throw refusal(
          400,
          "INVALID_PRECONDITION",
          "an upload's precondition names the document token and nothing else"
        );
      }
      precondition = text(input.precondition.document);
      if (!precondition) {
        throw refusal(
          400,
          "INVALID_PRECONDITION",
          "an upload's precondition names the token of the version it replaces as document"
        );
      }
    }
    const project = text(this.#issue(key)?.project) ?? issueProject(key);
    if (project === undefined) throw new NotAnswered(`${key} names no project`);
    const holder = this.#documentNamed(key, name);
    const state = this.#state(key);
    if (holder === undefined) {
      if (precondition !== undefined) {
        throw refusal(
          409,
          "PRECONDITION_FAILED",
          `${JSON.stringify(name)} has no token for an upload to name: send it again naming no token`
        );
      }
      const base = artifactSlug(name);
      const taken = new Set(
        [
          ...state.documents.map((id) => this.#documents.get(id)?.artifact.slug),
          ...(this.#capturedIssueSlugs(key) ?? []),
        ].filter((slug) => slug !== undefined)
      );
      let slug = base;
      for (let suffix = 2; taken.has(slug); suffix++) slug = `${base}-${suffix}`;
      const role = ROLE_SLUGS[slug];
      if (input.blank && role !== undefined) {
        throw refusal(
          400,
          "ARTIFACT_ROLE_NAME",
          `${JSON.stringify(name)} gives the slug ${slug}, the slug of the issue's ${role} document, which Dispatch makes itself; give this document another name`
        );
      }
      const doc = this.#create(key, project, name, slug, input.kind, input.actor);
      const version = this.#writeVersion(doc, input.actor, input.content, input.summary);
      state.writes++;
      return new Answer(201, {
        artifact: this.#artifact(doc),
        version: this.#version(version),
        ...this.#advice(key, askBlocks(input.content.markdown ?? "")),
      });
    }
    const artifact = holder.artifact;
    if (artifact.kind !== input.kind) {
      throw refusal(
        400,
        "ARTIFACT_KIND_MISMATCH",
        `${JSON.stringify(name)} names artifact ${artifact.slug} (${artifact.name}), whose kind is ${artifact.kind}; this upload's kind is ${input.kind}, so it cannot be its next version: give it another name`
      );
    }
    if (input.blank) {
      throw refusal(
        400,
        "ARTIFACT_INPUT",
        `${JSON.stringify(name)} names artifact ${artifact.slug} (${artifact.name}), which exists; a write with no content makes no document and writes no version: edit it with dispatch doc-edit, or give the new document another name`
      );
    }
    if (precondition !== undefined) {
      if (holder.token === undefined)
        throw new NotAnswered(`the capture holds no token of ${artifact.name} on ${key}`);
      if (precondition !== holder.token) {
        const version = holder.versions.at(-1)?.number ?? 0;
        const what =
          artifact.kind === "doc" ? "document" : artifact.kind === "image" ? "picture" : "file";
        const advice = `read the ${what} with \`dispatch doc-read\`, which prints \`Document token: sha256:…\`, and upload again naming that token as the upload's precondition, \`{"document":"sha256:…"}\``;
        throw refusal(
          409,
          "PRECONDITION_FAILED",
          artifact.kind === "doc"
            ? `document edit precondition failed: document changed; ${advice}`
            : `${what} upload precondition failed: ${JSON.stringify(name)} stands at version ${version}, whose token is not the one this upload names; ${advice}`,
          {
            current: { blocks: [], document: holder.token, version },
            mismatches: [{ current: holder.token, expected: precondition, scope: "document" }],
          }
        );
      }
    }
    const version = this.#writeVersion(holder, input.actor, input.content, input.summary);
    state.writes++;
    return new Answer(201, {
      artifact: this.#artifact(holder),
      version: this.#version(version),
      ...this.#advice(key, askBlocks(input.content.markdown ?? "")),
    });
  }

  /** The slugs the captured read of issue `key` lists. */
  #capturedIssueSlugs(key: string): string[] | undefined {
    const issue = this.#captured(`/api/v1/issues/${key}`);
    if (!isJson(issue) || !Array.isArray(issue.artifacts)) return undefined;
    return issue.artifacts.filter(isJson).map((artifact) => String(artifact.slug));
  }

  #edit(id: string, input: Json): Answer {
    const doc = this.#document(id);
    if (doc === undefined) throw new NotAnswered(`the capture holds no document ${id}`);
    if (doc.artifact.kind !== "doc")
      throw new NotAnswered(
        `${doc.artifact.name} is a ${doc.artifact.kind}, which no edit reaches`
      );
    if (doc.markdown === undefined || doc.token === undefined) {
      throw new NotAnswered(`the capture holds no text of ${doc.artifact.name} on ${doc.issueKey}`);
    }
    const ops = Array.isArray(input.ops) ? input.ops.filter(isJson) : [];
    if (ops.length === 0) throw refusal(400, "INVALID_OP", "ops is required");
    if (isJson(input.precondition)) {
      const named = text(input.precondition.document);
      const blocks = Array.isArray(input.precondition.blocks)
        ? input.precondition.blocks.filter(isJson)
        : [];
      const mismatches: Json[] = [];
      if (named !== undefined && named !== doc.token)
        mismatches.push({ current: doc.token, expected: named, scope: "document" });
      for (const expected of blocks) {
        const block = doc.blocks.find((entry) => entry.id === expected.id);
        const current = block === undefined ? null : tokenOf(block.markdown);
        if (current !== expected.token)
          mismatches.push({
            block_id: expected.id,
            current,
            expected: expected.token,
            scope: "block",
          });
      }
      if (mismatches.length > 0) {
        const reasons = mismatches.map((mismatch) =>
          mismatch.scope === "document"
            ? "document changed"
            : mismatch.current === null
              ? `block ${JSON.stringify(mismatch.block_id)} was removed`
              : `block ${JSON.stringify(mismatch.block_id)} changed`
        );
        throw refusal(
          409,
          "PRECONDITION_FAILED",
          `document edit precondition failed: ${reasons.join(", ")}`,
          {
            current: {
              blocks: mismatches
                .filter((mismatch) => mismatch.scope === "block" && mismatch.current !== null)
                .map((mismatch) => ({ id: mismatch.block_id, token: mismatch.current })),
              document: doc.token,
            },
            mismatches,
          }
        );
      }
    }
    const { blocks, unchanged, written } = applyOps(doc.blocks, ops);
    const markdown = joinBlocks(blocks);
    const changed = markdown !== joinBlocks(doc.blocks);
    const version = changed
      ? this.#writeVersion(doc, actorOf(input), { markdown }, text(input.summary) ?? null, blocks)
      : undefined;
    this.#state(doc.issueKey).writes++;
    return new Answer(200, {
      applied: ops.length,
      changed,
      // No concurrent change reaches a run's document: none of the edit's text was lost.
      lost_ops: [],
      token: doc.token,
      unchanged_ops: unchanged,
      version: version === undefined ? null : this.#version(version),
      written: changed ? written.join("\n\n") : "",
      ...this.#advice(doc.issueKey, askBlocks(doc.markdown ?? "")),
    });
  }

  #requestApproval(id: string, input: Json): Answer {
    const doc = this.#document(id);
    if (doc === undefined) throw new NotAnswered(`the capture holds no document ${id}`);
    const issue = this.#issue(doc.issueKey);
    if (typeof issue?.closed_at === "string") {
      throw refusal(409, "ISSUE_CLOSED", "issue is closed");
    }
    const role = text(doc.artifact.role) ?? "";
    if (role === "plan" || (role === "" && doc.artifact.slug === "plan-md")) {
      throw refusal(
        409,
        "PLAN_APPROVED_BY_REVIEW",
        "a plan is approved by its plan review (dispatch plan-approve), never by a person"
      );
    }
    const latest = doc.versions.at(-1)?.number;
    if (latest === undefined)
      throw refusal(409, "NO_VERSION", `${doc.artifact.name} has no version to approve`);
    const actor = actorOf(input);
    const standing = doc.approval;
    const answer = (status: number, ask: Json | null) =>
      new Answer(status, {
        approval: { ...doc.approval, latest_version: latest },
        artifact_id: id,
        ask,
        coverage: null,
        coverage_unread: true,
        version: latest,
      });
    if (standing?.state === "approved" && standing.version === latest) return answer(200, null);
    const open = this.#state(doc.issueKey).asks.find(
      (ask) => ask.artifact_id === id && ask.state === "open"
    );
    if (
      open !== undefined &&
      standing?.state === "awaiting" &&
      standing.version === latest &&
      standing.waiting_on === "human"
    ) {
      return answer(200, open);
    }
    const summary = text(input.summary) ?? "";
    const created = this.#now();
    const ask: Json = open ?? {
      anchor: null,
      answer: null,
      artifact_id: id,
      asked_of: null,
      asked_of_at: null,
      asked_of_by: null,
      author: actor,
      block_id: null,
      created_at: created,
      edited_at: null,
      id: randomUUID(),
      issue_key: doc.issueKey,
      kind: "approval",
      multiple: false,
      options: [],
      question: "",
      state: "open",
      urgency: "med",
    };
    Object.assign(ask, {
      question: `Approve ${doc.artifact.name} at version ${latest}? ${summary}`.trim(),
      waiting_on: "human",
      ...(typeof issue?.assignee === "string" ? { waiting_on_person: issue.assignee } : {}),
    });
    if (open === undefined) this.#state(doc.issueKey).asks.push(ask);
    doc.approval = {
      ask_id: ask.id,
      kind: "person",
      latest_version: latest,
      requested_by: actor,
      state: "awaiting",
      version: latest,
      waiting_on: "human",
      ...(input.include_verification === true ? { documents: [] } : {}),
    };
    this.#state(doc.issueKey).writes++;
    return answer(201, ask);
  }

  /**
   * The answer the run's writes give a read of `pathname` with `query` (no `as_of`), or undefined
   * where they hold nothing of it: an issue the run filed (its read, its comments, its documents
   * list, and each list of it the writes hold nothing in, empty), the read of an issue whose
   * documents, comments, fields, claim or children the run wrote, laid over its capture, and each
   * read of a document the run uploaded or edited (its artifact, text, blocks and versions) or of
   * a comment it wrote.
   */
  read(pathname: string, query: URLSearchParams): ServedRead | undefined {
    const segments = pathname
      .split("/")
      .slice(1)
      .map((segment) => decodeURIComponent(segment));
    const [api, v1, kind, id, sub, name, part, ...rest] = segments;
    if (api !== "api" || v1 !== "v1" || id === undefined || rest.length > 0) return undefined;
    const json = (body: unknown, status = 200): ServedRead => ({
      status,
      contentType: "application/json",
      body: JSON.stringify(body),
    });
    if (kind === "issues") {
      const state = this.#issues.get(id);
      const filed = state?.filed !== undefined;
      if (sub === undefined) {
        if (query.size > 0 || (state === undefined && this.#children(id).length === 0)) {
          return undefined;
        }
        const issue = this.#issue(id);
        return issue === undefined ? undefined : json(issue);
      }
      if (sub === "artifacts" && name !== undefined) {
        const doc = state?.documents
          .map((docId) => this.#documents.get(docId))
          .find(
            (entry) =>
              entry?.artifact.slug === name || (name === "spec" && entry?.artifact.primary === true)
          );
        if (doc === undefined) {
          return filed && (part === undefined || part === "text")
            ? json(
                { code: "ARTIFACT_NOT_FOUND", error: `issue ${id} has no document ${name}` },
                404
              )
            : undefined;
        }
        if (part === undefined) return json(this.#artifact(doc));
        if (part === "text") return this.#text(doc, query);
        return undefined;
      }
      if (part !== undefined || name !== undefined) return undefined;
      if (sub === "comments") {
        if (filed) return json(state.comments);
        const captured = this.#captured(`/api/v1/issues/${id}/comments`);
        return state !== undefined && state.comments.length > 0 && Array.isArray(captured)
          ? json([...captured, ...state.comments])
          : undefined;
      }
      if (sub === "artifacts") {
        if (filed) return json(this.#withHeld(id, []));
        const captured = this.#captured(`/api/v1/issues/${id}/artifacts`);
        return state !== undefined && state.documents.length > 0 && Array.isArray(captured)
          ? json(this.#withHeld(id, captured.filter(isJson)))
          : undefined;
      }
      if (!filed) return undefined;
      if (sub === "handoffs") return json([]);
      if (sub === "messages") {
        return json(state.messages.map((message) => ({ message, replies: [] })));
      }
      if (sub === "asks") return json(state.asks);
      if (sub === "events") return json([]);
      return undefined;
    }
    if (kind === "artifacts") {
      const doc = this.#documents.get(id);
      if (doc === undefined) return undefined;
      if (sub === undefined && query.size === 0) return json(this.#artifact(doc));
      if (sub === "text" && name === undefined) return this.#text(doc, query);
      if (sub === "blocks" && name === undefined && query.size === 0) {
        return doc.markdown === undefined ? undefined : json(this.#blocks(doc));
      }
      if (sub === "versions" && name !== undefined && part === undefined) {
        const version = doc.versions.find((entry) => String(entry.number) === name);
        if (version?.bytes !== undefined) {
          return {
            status: 200,
            contentType: version.mime ?? "application/octet-stream",
            body: version.bytes,
          };
        }
        if (version?.markdown === undefined) return undefined;
        return json({ ...this.#version(version), markdown: version.markdown });
      }
      return undefined;
    }
    if (kind === "comments" && sub === undefined && query.size === 0) {
      const comments = [...this.#issues.values()].flatMap((state) => state.comments);
      const comment = comments.find((entry) => entry.id === id);
      if (comment === undefined) return undefined;
      return json({ comment, replies: comments.filter((entry) => entry.reply_to === id) });
    }
    return undefined;
  }

  /** A document's live text (ArtifactText), with its blocks for `?blocks=true`. */
  #text(doc: HeldDocument, query: URLSearchParams): ServedRead | undefined {
    if (doc.markdown === undefined || doc.token === undefined) return undefined;
    const blocks = query.get("blocks") === "true";
    if ([...query.keys()].some((key) => key !== "blocks")) return undefined;
    return {
      status: 200,
      contentType: "application/json",
      body: JSON.stringify({
        asks: [],
        markdown: doc.markdown,
        token: doc.token,
        unsettled: false,
        version: doc.versions.at(-1)?.number ?? null,
        ...(blocks ? { blocks: this.#blocks(doc) } : {}),
      }),
    };
  }

  /** A document's blocks (ArtifactBlock), each with its UTF-8 range in the live text. */
  #blocks(doc: HeldDocument): Json[] {
    const markdown = doc.markdown ?? "";
    const encoder = new TextEncoder();
    let cursor = 0;
    return doc.blocks.map((block) => {
      const at = Math.max(0, markdown.indexOf(block.markdown, cursor));
      cursor = at + block.markdown.length;
      const from = encoder.encode(markdown.slice(0, at)).byteLength;
      return {
        from,
        id: block.id,
        references: { asks: 0, comments: 0 },
        to: from + encoder.encode(block.markdown).byteLength,
        token: tokenOf(block.markdown),
        type: blockType(block.markdown),
      };
    });
  }
}

/** The ask blocks a text opens (`:::ask{` openers), which a document write's advice counts. */
function askBlocks(markdown: string): number {
  return markdown.split("\n").filter((line) => /^ {0,3}:{3,}ask\{/.test(line)).length;
}

/** The components an issue's own write chose (IssueComponentsInput), as an issue read gives them. */
function chosenComponents(input: Json): Json {
  return {
    ids: Array.isArray(input.ids) ? input.ids : [],
    inherited_from: null,
    mode: String(input.mode),
    reason: text(input.reason) ?? null,
    unknown: [],
  };
}
