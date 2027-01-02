import { createHash, randomUUID } from "node:crypto";
import {
  chmodSync,
  existsSync,
  linkSync,
  lstatSync,
  mkdirSync,
  mkdtempSync,
  readFileSync,
  renameSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import os from "node:os";
import path from "node:path";
import { type GoRun, goSpawnSync } from "@legion/test-fixtures/go-command";
import { z } from "zod";
import type { BlockSchemaFile } from "./block-schema";
import {
  BUILD_ENVIRONMENT,
  environmentOf,
  PROGRAM_ENVIRONMENT,
} from "./dispatch-blocks-environment";
import {
  DOCS_GLUE_SOURCES,
  type ParserBuildSelection,
  parserOverlay,
  SOURCE_FILES,
  selectParserBuild,
} from "./dispatch-blocks-glue";
import { type GoOverlayBuild, withGoOverlay } from "./go-overlay";
import { parsedJson } from "./json-text";
import { commitId } from "./record-values";
import {
  ParserDeclarations,
  type ParserDocsGlue,
  type ParserGlue,
  parserDocsGlue,
  parserGlue,
} from "./scored-runs-contracts";

export const ENVOY_MODULE = path.resolve(import.meta.dir, "../../../envoy");

export const KEPT_PARSERS = path.join(os.tmpdir(), "skill-scenarios-parsers");

const KEPT_BUILD_WAIT_MS = 900_000;
const KEPT_BUILD_POLL_MS = 250;

const BlockAttribute = z.strictObject({
  name: z.string(),
  value: z.union([z.string(), z.number().int()]),
  kind: z.string(),
});

const BlockTable = z.strictObject({
  rows: z.array(
    z.strictObject({
      id: z.string(),
      index: z.number().int(),
      cells: z.array(
        z.strictObject({
          id: z.string(),
          row: z.number().int(),
          column: z.number().int(),
          header: z.string(),
          text: z.string(),
        })
      ),
    })
  ),
});

const ParsedBlock = z.strictObject({
  id: z.string(),
  type: z.string(),
  from: z.number().int(),
  to: z.number().int(),
  markdown: z.string(),
  attributes: z.array(BlockAttribute).optional(),
  table: BlockTable.optional(),
  descendants: z.array(z.string()).optional(),
});
export type ParsedBlock = z.infer<typeof ParsedBlock>;

const ParsedPointer = z.strictObject({
  block: z.string(),
  type: z.string(),
  attribute: z.string(),
  ref: z.string(),
  targets: z.array(z.string()).min(1),
  scope: z.literal("document").optional(),
  issue: z.string().optional(),
  project: z.string().optional(),
  item: z.string().optional(),
  document: z.string(),
  target: z.string(),
});
export type ParsedPointer = z.infer<typeof ParsedPointer>;

export const CapturedAsk = z.looseObject({
  block_id: z.string(),
  state: z.string().optional(),
  answered_by: z.string().optional(),
  answered_at: z.string().optional(),
  selected: z.array(z.string()).optional(),
  answer: z.string().optional(),
  copied_from: z.string().optional(),
  copied_from_document: z.string().optional(),
});
export type CapturedAsk = z.infer<typeof CapturedAsk>;

const ParsedText = z.strictObject({
  markdown: z.string(),
  ids: z.array(z.string()),
  blocks: z.array(ParsedBlock),
  pointers: z.array(ParsedPointer),
  asks: z.array(CapturedAsk).optional(),
  textAsks: z.array(CapturedAsk).optional(),
  read: z.strictObject({ markdown: z.string(), blocks: z.array(ParsedBlock) }).optional(),
});
export type ParsedText = z.infer<typeof ParsedText>;

const ParserRefusal = z.strictObject({
  status: z.number().int(),
  body: z.looseObject({ code: z.string(), error: z.string() }),
});
export type ParserRefusal = z.infer<typeof ParserRefusal>;

const Refused = z.strictObject({ refusal: ParserRefusal });
const Stored = z.strictObject({ text: ParsedText });
const ParsedAnchor = z.strictObject({ quote: z.string(), block_id: z.string().nullable() });
export type ParsedAnchor = z.infer<typeof ParsedAnchor>;
const BlockPath = z.strictObject({
  id: z.string(),
  type: z.string(),
  path: z.array(z.strictObject({ type: z.string(), id: z.string(), index: z.number().int() })),
  table: z
    .strictObject({
      id: z.string(),
      row: z.number().int().nullable(),
      column: z.number().int().nullable(),
      header: z.string().nullable(),
      cells: z.array(z.string()).nullable(),
    })
    .optional(),
});
const AnchorPosition = z.strictObject({
  anchor_block: BlockPath.optional(),
  anchor_block_error: z.string().optional(),
});
export type AnchorPosition = z.infer<typeof AnchorPosition>;
const Positioned = z.strictObject({ position: AnchorPosition });
const BodyRead = z.strictObject({
  refusal: ParserRefusal.optional(),
  ops: z.array(z.string()).default([]),
  untyped: z.literal(true).optional(),
});
const UploadFields = z.strictObject({
  name: z.string(),
  content: z.string().nullable(),
  summary: z.string(),
  actor: z.record(z.string(), z.unknown()).nullable(),
  precondition: z.record(z.string(), z.unknown()).nullable(),
  blank: z.boolean(),
  sizeRefusal: ParserRefusal.nullable(),
  stored: z.strictObject({ kind: z.string(), type: z.string() }).nullable(),
  textRefusal: ParserRefusal.nullable(),
});
export type UploadFields = z.infer<typeof UploadFields>;
const multipartRead = { multipart: z.literal(true).optional() };
const UploadRead = z.union([
  z.strictObject({ upload: UploadFields, ...multipartRead }),
  z.strictObject({ refusal: ParserRefusal, ...multipartRead }),
]);
const Read = z.strictObject({});
const CheckRule = z.strictObject({ checkRule: z.literal(true).optional() });
const RemovalRule = z.strictObject({ removalRule: z.literal(true).optional() });
const DocumentRole = z.strictObject({ role: z.string().optional() });
const AskState = z.strictObject({ state: z.string() });
const Edited = z.strictObject({
  text: ParsedText,
  applied: z.number().int(),
  changed: z.boolean(),
  unchanged: z.array(z.number().int()).default([]),
  written: z.string().optional(),
  unguarded_blocks: z.array(z.strictObject({ id: z.string(), token: z.string() })).optional(),
});
export type ParsedEdit = z.infer<typeof Edited>;
const RoundTripAnswer = z.strictObject({
  status: z.number().int(),
  headers: z.record(z.string(), z.string()),
  body: z.string(),
});
export type RoundTripAnswer = z.infer<typeof RoundTripAnswer>;
const RoundTripped = z.strictObject({ response: RoundTripAnswer });

const VersionRead = z.strictObject({
  version: z.strictObject({
    markdown: z.string(),
    blocks: z.array(
      z.looseObject({
        id: z.string(),
        type: z.string(),
        from: z.number().int(),
        to: z.number().int(),
      })
    ),
  }),
});
export type VersionBlocksRead = z.infer<typeof VersionRead>["version"];

export const ListedTable = z.object({
  rows: z.array(
    z.object({
      id: z.string(),
      index: z.number().int(),
      cells: z.array(z.object({ id: z.string(), row: z.number().int(), column: z.number().int() })),
    })
  ),
});
export type ListedTable = z.infer<typeof ListedTable>;

export type ListedBlock = {
  readonly id: string;
  readonly type: string;
  readonly from: number;
  readonly to: number;
  readonly table?: ListedTable;
};

export type HeldTokens = {
  readonly document: string;
  readonly blocks: Readonly<Record<string, string>>;
};

export class ParserFailed extends Error {}

export type BuildEnd =
  | { readonly exitCode: number; readonly signal: null }
  | { readonly exitCode: null; readonly signal: string };

export class ParserBuildFailed extends Error {
  constructor(
    module: string,
    commit: string,
    glue: ParserGlue,
    docsGlue: ParserDocsGlue,
    readonly ended: BuildEnd,
    readonly stderr: string
  ) {
    super(
      `dispatch-blocks.go does not build against ${module} at ${commit} with the glue's form ${glue} and the docs glue's form ${docsGlue}: ${ended.signal === null ? `go build exited ${ended.exitCode}` : `go build was killed by ${ended.signal}`}${stderr === "" ? "" : `: ${stderr}`}`
    );
  }
}

/** The parser's build; where the module's import path is not the templates', directory holds their rewritten copies, which replace names, until the build has read them. */
export function dispatchBlocksBuild(
  module: string,
  commit: string,
  directory: string,
  { forms, declares }: ParserBuildSelection = selectParserBuild(module, commit)
): GoOverlayBuild {
  return {
    replace: parserOverlay(module, forms, directory),
    args: [
      "-trimpath",
      "-buildvcs=false",
      "-ldflags",
      [
        `-X main.builtFrom=${commit}`,
        ...Object.entries(declares).map(([name, declared]) => `-X main.${name}=${declared}`),
      ].join(" "),
      "./cmd/dispatch-blocks",
    ],
  };
}

export function buildDispatchBlocks(
  module: string,
  commit: string,
  binary: string,
  selection: ParserBuildSelection = selectParserBuild(module, commit)
): DispatchBlocks {
  const { forms, declares } = selection;
  const scratch = mkdtempSync(path.join(os.tmpdir(), "dispatch-blocks-overlay-"));
  let result: GoRun;
  try {
    const { replace, args } = dispatchBlocksBuild(module, commit, scratch, selection);
    result = withGoOverlay(
      replace,
      (overlay) =>
        goSpawnSync(["build", "-overlay", overlay, "-o", binary, ...args], {
          cwd: module,
          env: environmentOf(BUILD_ENVIRONMENT),
        }),
      path.dirname(binary)
    );
  } finally {
    rmSync(scratch, { recursive: true, force: true });
  }
  if (result.exitCode !== 0) {
    throw new ParserBuildFailed(
      module,
      commit,
      forms.glue,
      forms.docsGlue,
      result.signalCode !== null
        ? { exitCode: null, signal: result.signalCode }
        : { exitCode: result.exitCode, signal: null },
      result.stderr.trim()
    );
  }
  return new DispatchBlocks(binary, commit, forms.glue, forms.docsGlue, declares);
}

const Built = z.strictObject({
  commit: commitId,
  glue: parserGlue,
  docsGlue: parserDocsGlue,
  declares: ParserDeclarations,
});

export function openDispatchBlocks(binary: string): DispatchBlocks {
  const result = Bun.spawnSync([binary, "built"], {
    env: environmentOf(PROGRAM_ENVIRONMENT),
    stdin: "ignore",
    stdout: "pipe",
    stderr: "pipe",
  });
  const printed = result.stdout.toString().trim();
  const built = Built.safeParse(parsedJson(printed));
  if (result.exitCode !== 0 || !built.success) {
    throw new Error(
      `${binary} names no commit it was built from, no form of its glue and its docs glue, and no declarations: ${result.stderr.toString().trim() || printed}`
    );
  }
  return new DispatchBlocks(
    binary,
    built.data.commit,
    built.data.glue,
    built.data.docsGlue,
    built.data.declares
  );
}

let sourcesDigest: string | undefined;

function keptBuild(directory: string, commit: string): string {
  sourcesDigest ??= createHash("sha256")
    .update(SOURCE_FILES.map((source) => readFileSync(source)).join("\0"))
    .digest("hex")
    .slice(0, 16);
  return path.join(directory, `${commit}-${sourcesDigest}`, "dispatch-blocks");
}

export function keptDispatchBlocks(
  directory: string,
  commit: string,
  build: (binary: string) => unknown,
  waitMs = KEPT_BUILD_WAIT_MS
): DispatchBlocks {
  mkdirSync(directory, { recursive: true, mode: 0o700 });
  const own = lstatSync(directory);
  if (own.isDirectory() && own.uid === process.getuid?.() && (own.mode & 0o077) !== 0)
    chmodSync(directory, 0o700);
  refuseForeign(directory, "the kept builds' directory");
  const kept = keptBuild(directory, commit);
  const lock = `${path.dirname(kept)}.lock`;
  mkdirSync(path.dirname(kept), { recursive: true, mode: 0o700 });
  const until = performance.now() + waitMs;
  while (!existsSync(kept)) {
    const holder = takeLock(lock);
    if (holder !== undefined) {
      try {
        if (!existsSync(kept)) {
          const building = `${kept}.new`;
          build(building);
          chmodSync(building, 0o755);
          renameSync(building, kept);
        }
      } finally {
        const standing = readHolder(lock);
        if (typeof standing === "object" && standing.token === holder.token) rmSync(lock);
      }
      break;
    }
    if (clearGoneHolder(lock)) continue;
    if (performance.now() > until) {
      const standing = readHolder(lock);
      throw new Error(
        `waited ${waitMs / 1000} s for the build of ${kept}, which ${lock} holds (${typeof standing === "object" ? `pid ${standing.pid} on ${standing.host}, which ${standing.host === os.hostname() ? "still runs" : "is another host, whose processes this one cannot see"}` : standing === "unread" ? "a holder it names in no way this reads" : "no holder by now"})`
      );
    }
    Bun.sleepSync(KEPT_BUILD_POLL_MS);
  }
  refuseForeign(path.dirname(kept), "the directory of the kept build");
  refuseForeign(kept, "the kept build");
  return openDispatchBlocks(kept);
}

const LockHolder = z.strictObject({
  host: z.string(),
  pid: z.number().int().positive(),
  token: z.string(),
});
type LockHolder = z.infer<typeof LockHolder>;

function takeLock(lock: string): LockHolder | undefined {
  const holder: LockHolder = { host: os.hostname(), pid: process.pid, token: randomUUID() };
  const staged = `${lock}.${holder.token}`;
  writeFileSync(staged, JSON.stringify(holder), { mode: 0o600, flag: "wx" });
  try {
    linkSync(staged, lock);
    return holder;
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code === "EEXIST") return undefined;
    throw error;
  } finally {
    rmSync(staged, { force: true });
  }
}

function readHolder(lock: string): LockHolder | "none" | "unread" {
  let text: string;
  try {
    text = readFileSync(lock, "utf8");
  } catch (error) {
    const code = (error as NodeJS.ErrnoException).code;
    if (code === "ENOENT") return "none";
    if (code === "EISDIR") return "unread";
    throw error;
  }
  const holder = LockHolder.safeParse(parsedJson(text));
  return holder.success ? holder.data : "unread";
}

function clearGoneHolder(lock: string): boolean {
  const standing = readHolder(lock);
  if (typeof standing !== "object" || standing.host !== os.hostname()) return false;
  try {
    process.kill(standing.pid, 0);
    return false;
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code !== "ESRCH") return false;
  }
  const moved = `${lock}.gone-${randomUUID()}`;
  try {
    renameSync(lock, moved);
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code === "ENOENT") return true;
    throw error;
  }
  const was = readHolder(moved);
  if (typeof was !== "object" || was.token !== standing.token) {
    try {
      linkSync(moved, lock);
    } catch (error) {
      if ((error as NodeJS.ErrnoException).code !== "EEXIST") throw error;
    }
  }
  rmSync(moved, { force: true });
  return true;
}

function refuseForeign(entry: string, what: string): void {
  const stat = lstatSync(entry);
  const user = process.getuid?.();
  if (stat.isSymbolicLink())
    throw new Error(`${what} ${entry} is a symbolic link: no kept build is run through one`);
  if (user !== undefined && stat.uid !== user)
    throw new Error(
      `${what} ${entry} is uid ${stat.uid}'s, not this process's user's (uid ${user}): no kept build another user made is run`
    );
  if ((stat.mode & 0o022) !== 0)
    throw new Error(
      `${what} ${entry} can be written by other users (mode ${(stat.mode & 0o777).toString(8)}): no kept build another user could have put there is run`
    );
}

export class DispatchBlocks {
  constructor(
    readonly binary: string,
    readonly commit: string,
    readonly glue: ParserGlue,
    readonly docsGlue: ParserDocsGlue,
    readonly declares: ParserDeclarations
  ) {}

  under(schema: BlockSchemaFile): DispatchParser {
    return new DispatchParser(this, schema);
  }

  get checksCheckBlocks(): boolean {
    return DOCS_GLUE_SOURCES[this.docsGlue].declares;
  }

  embeddedSchema(): string {
    return run(this, "schema");
  }
}

export class DispatchParser {
  readonly #roles = new Map<string, string | undefined>();
  readonly #eventQueries = new Map<string, ParserRefusal | undefined>();
  readonly #askStates = new Map<string, string | ParserRefusal>();
  #refusesBlankUploads: boolean | undefined;
  #holdsCheckBlockRule: boolean | undefined;
  #holdsRemovalRule: boolean | undefined;

  constructor(
    readonly build: DispatchBlocks,
    readonly schema: BlockSchemaFile
  ) {}

  blocks(
    markdown: string,
    held: {
      readonly ids?: readonly string[];
      readonly listed?: readonly ListedBlock[];
      readonly asks?: readonly CapturedAsk[];
    } = {}
  ): ParsedText | ParserRefusal {
    return this.#text(this.#call("blocks", { markdown, ...held }));
  }

  seed(markdown: string): ParsedText | ParserRefusal {
    return this.#text(this.#call("seed", { markdown }));
  }

  replace(document: ParsedText | undefined, markdown: string): ParsedText | ParserRefusal {
    return this.#text(this.#call("replace", { document: held(document), markdown }));
  }

  readBody(route: string, body: string): { refusal: ParserRefusal | undefined; untyped: boolean } {
    const { refusal, untyped } = BodyRead.parse(this.#call("body", { route, body }));
    return { refusal, untyped: untyped === true };
  }

  readUpload(
    contentType: string,
    bytes: Uint8Array,
    query: string
  ): { upload: UploadFields | ParserRefusal; multipart: boolean } {
    const read = UploadRead.parse(
      this.#call("upload", {
        contentType,
        query,
        bodyBytes: Buffer.from(bytes.buffer, bytes.byteOffset, bytes.byteLength).toString("base64"),
      })
    );
    return {
      upload: "upload" in read ? read.upload : read.refusal,
      multipart: read.multipart === true,
    };
  }
  editOps(body: string): { ops: string[] | ParserRefusal; untyped: boolean } {
    const { refusal, ops, untyped } = BodyRead.parse(this.#call("ops", { body }));
    return { ops: refusal ?? ops, untyped: untyped === true };
  }

  edit(
    document: ParsedText,
    body: string,
    tokens: HeldTokens,
    removalNeedsToken: boolean
  ): ParsedEdit | ParserRefusal {
    const answer = this.#call("edit", {
      document: held(document),
      body,
      tokens,
      removalNeedsToken,
    });
    const refused = Refused.safeParse(answer);
    return refused.success ? refused.data.refusal : Edited.parse(answer);
  }

  kindMismatch(name: string, artifact: Record<string, unknown>, kind: string): ParserRefusal {
    return Refused.parse(
      this.#call("kind-mismatch", {
        name,
        artifact: { slug: artifact.slug, name: artifact.name, kind: artifact.kind },
        kind,
      })
    ).refusal;
  }

  filePrecondition(): ParserRefusal {
    return Refused.parse(this.#call("file-precondition", {})).refusal;
  }

  createRoleName(name: string, slug: string, role: string): ParserRefusal {
    return Refused.parse(this.#call("create-role-name", { name, slug, role })).refusal;
  }

  blankWrite(name: string, artifact: Record<string, unknown>): ParserRefusal {
    return Refused.parse(
      this.#call("blank-write", { name, artifact: { slug: artifact.slug, name: artifact.name } })
    ).refusal;
  }

  refusesBlankUploads(): boolean {
    this.#refusesBlankUploads ??=
      this.#refusalOrRead(
        this.#call("blank-write", { name: "", artifact: { slug: "", name: "" } })
      ) !== undefined;
    return this.#refusesBlankUploads;
  }

  holdsCheckBlockRule(): boolean {
    this.#holdsCheckBlockRule ??= CheckRule.parse(this.#call("check-rule", {})).checkRule === true;
    return this.#holdsCheckBlockRule;
  }

  holdsRemovalRule(): boolean {
    this.#holdsRemovalRule ??=
      RemovalRule.parse(this.#call("removal-rule", {})).removalRule === true;
    return this.#holdsRemovalRule;
  }

  documentRole(key: string, kind: string, slug: string): string | undefined {
    const asked = JSON.stringify([key, kind, slug]);
    if (!this.#roles.has(asked))
      this.#roles.set(
        asked,
        DocumentRole.parse(this.#call("document-role", { issue: key, kind, slug })).role
      );
    return this.#roles.get(asked);
  }

  roleName(
    key: string,
    kind: string,
    name: string,
    found: Record<string, unknown> | undefined,
    minted: string
  ): ParserRefusal | undefined {
    return this.#refusalOrRead(
      this.#call("role-name", {
        issue: key,
        kind,
        name,
        found:
          found === undefined
            ? null
            : { slug: found.slug, role: found.role, issue_key: found.issue_key },
        minted,
      })
    );
  }

  anchor(
    document: ParsedText,
    quote: string,
    occurrence: number | undefined,
    id: string,
    actor: Record<string, unknown>
  ): ParsedAnchor | ParserRefusal {
    const answer = this.#call("anchor", { document: held(document), quote, occurrence, id, actor });
    const refused = Refused.safeParse(answer);
    return refused.success ? refused.data.refusal : ParsedAnchor.parse(answer);
  }

  position(document: ParsedText, anchor: Record<string, unknown>): AnchorPosition {
    return Positioned.parse(this.#call("position", { document: held(document), anchor })).position;
  }

  roundTrip(route: string, body: string): RoundTripAnswer {
    return RoundTripped.parse(this.#call("round-trip", { route, body })).response;
  }

  versionBlocks(
    artifactId: string,
    markdown: string
  ): VersionBlocksRead | ParserRefusal | undefined {
    const answer = this.#call("version-blocks", { id: artifactId, markdown });
    const refused = Refused.safeParse(answer);
    if (refused.success) return refused.data.refusal;
    const read = VersionRead.safeParse(answer);
    if (read.success) return read.data.version;
    Read.parse(answer);
    return undefined;
  }

  eventQuery(query: string): ParserRefusal | undefined {
    if (!this.#eventQueries.has(query))
      this.#eventQueries.set(query, this.#refusalOrRead(this.#call("event-query", { query })));
    return this.#eventQueries.get(query);
  }

  askState(query: string): string | ParserRefusal {
    let state = this.#askStates.get(query);
    if (state === undefined) {
      const answer = this.#call("ask-state", { query });
      const refused = Refused.safeParse(answer);
      state = refused.success ? refused.data.refusal : AskState.parse(answer).state;
      this.#askStates.set(query, state);
    }
    return state;
  }

  #refusalOrRead(answer: unknown): ParserRefusal | undefined {
    const refused = Refused.safeParse(answer);
    if (refused.success) return refused.data.refusal;
    Read.parse(answer);
    return undefined;
  }

  #text(answer: unknown): ParsedText | ParserRefusal {
    const refused = Refused.safeParse(answer);
    return refused.success ? refused.data.refusal : Stored.parse(answer).text;
  }

  #call(command: string, request: Record<string, unknown>): unknown {
    return JSON.parse(
      run(this.build, command, JSON.stringify({ ...request, schema: this.schema }))
    );
  }
}

function run(build: DispatchBlocks, command: string, input?: string): string {
  const result = Bun.spawnSync([build.binary, command], {
    env: environmentOf(PROGRAM_ENVIRONMENT),
    stdin: input === undefined ? "ignore" : new TextEncoder().encode(input),
    stdout: "pipe",
    stderr: "pipe",
  });
  if (result.exitCode !== 0) {
    const ended = result.signalCode
      ? `was killed by ${result.signalCode}`
      : `exited ${result.exitCode}`;
    const said = result.stderr.toString().trim();
    throw new ParserFailed(
      `dispatch-blocks ${command} (built from ${build.commit}) ${ended}${said === "" ? "" : `: ${said}`}`
    );
  }
  return result.stdout.toString();
}

export function isRefusal<T extends object>(answer: T | ParserRefusal): answer is ParserRefusal {
  return "status" in answer && "body" in answer;
}

function held(document: ParsedText | undefined) {
  return document === undefined
    ? undefined
    : { markdown: document.markdown, ids: document.ids, asks: document.asks };
}
