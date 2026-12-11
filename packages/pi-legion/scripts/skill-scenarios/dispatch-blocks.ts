/**
 * The rig's reading of Dispatch's parser: `dispatch-blocks.go`, built with `go build -overlay` as a
 * main inside a checkout's envoy module, beside its files in Dispatch's docs, api, pmdoc and routes
 * packages (dispatch-blocks-docs.go, dispatch-blocks-docs-anchor.go, dispatch-blocks-api.go,
 * dispatch-blocks-routes.go, SOURCES) and the form of each of its glues the checkout's
 * declarations choose (dispatch-blocks-glue.ts selectParserBuild, parserOverlay): the glue that
 * calls Dispatch's mapping of an error to its answer as the checkout declares it,
 * HANDLER_ERROR_GLUE; the docs glue whose names the checkout's docs package declares,
 * DOCS_GLUE_SOURCES; the version-blocks glue the checkout's declaration of VersionBlocks chooses,
 * VERSION_BLOCKS_GLUE; the role-name glue the checkout's declaration of Dispatch's refusal of a
 * file under a role document's name chooses, ROLE_NAME_GLUE_SOURCES; the upload-precondition glue
 * the checkout's declaration of artifactUploadInput's precondition chooses,
 * UPLOAD_PRECONDITION_GLUE_SOURCES; the document-text glue the checkout's declaration of
 * documentTextRefusal chooses, DOCUMENT_TEXT_GLUE; the ask-state glue the checkout's declarations
 * of where it keeps an ask's state choose, ASK_GLUE; and the other declared glues listed in
 * CHOSEN_GLUES in dispatch-blocks-glue.ts. That is how it reaches the steps Dispatch keeps
 * internal.
 * The Dispatch replay stand-in (replay-writes.ts) asks it for every read and write of a
 * document's blocks, and for the upload's refusals and choices Dispatch makes by pure functions of
 * its own, rather than restating Dispatch's code, so the stand-in answers as the build it is
 * compiled from answers. A run builds it at the commit the case's block
 * schema is staged from, the one production Dispatch served at the case's time where the case's
 * world names it (`world.served`), else the case's own, so the case's schema and its parser come
 * from one commit (rebuild.ts runStagedCase); the tests build it from this repository's
 * packages/envoy, at this repository's commit, or open the build SKILL_SCENARIOS_DISPATCH_BLOCKS
 * names (dispatch-fixtures.ts repositoryParser). A build is
 * kept, one per commit and per digest of the program's sources (keptDispatchBlocks), so the runs of
 * one commit and the test processes of one commit share one build. Its build environment is the
 * explicit configuration allowlist BUILD_ENVIRONMENT (dispatch-blocks-environment.ts), not the
 * launcher's whole environment.
 * Glue sources and declaration choices live in dispatch-blocks-glue.ts.
 *
 * Each call runs the built program once, with `PATH` alone in its environment
 * (PROGRAM_ENVIRONMENT), its request as JSON on stdin and its answer as JSON on stdout: a call
 * carries all the program reads (the held document's text and block ids), so the program holds
 * nothing between calls and no child outlives a run. A call that fails, one that
 * exits nonzero or that a signal kills (ParserFailed), is answered nothing: the stand-in keeps a
 * line naming the call and the error and stops the run, a rig error, which no score takes
 * (dispatch-replay.ts, rebuild.ts runStagedCase, owner-cases-score.ts ownerCases). The program
 * starts in about 30 ms: a write that leaves a text pays it once for that text, an edit once more
 * for its body (`ops`), and a captured document once more, at its first read by a write over it,
 * by a read of its blocks, by a text read of it that holds asks or by the pointer check
 * (replay-document-reads.ts `capturedParsed`); a read of a run-written version's blocks pays it
 * once, a read of a filed issue's events that names a query once per distinct query, and a read
 * of the asks of an issue the run wrote to once per distinct query (replay-memory.ts `read`,
 * DispatchParser `eventQuery` and `askState`).
 */

import { createHash, randomUUID } from "node:crypto";
import {
  chmodSync,
  existsSync,
  linkSync,
  lstatSync,
  mkdirSync,
  readFileSync,
  renameSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import os from "node:os";
import path from "node:path";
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
import { withGoOverlay } from "./go-overlay";
import { parsedJson } from "./json-text";
import { commitId } from "./record-values";
import {
  ParserDeclarations,
  type ParserDocsGlue,
  type ParserGlue,
  parserDocsGlue,
  parserGlue,
} from "./scored-runs-contracts";

/** This repository's envoy module, the one the tests build the program in. */
export const ENVOY_MODULE = path.resolve(import.meta.dir, "../../../envoy");

/** Where a build is kept where its caller names no place (keptDispatchBlocks): the tests' builds
 *  and a run's that names none, which every process of this user shares; keptDispatchBlocks makes
 *  it 0700 and refuses it where another user owns it. */
export const KEPT_PARSERS = path.join(os.tmpdir(), "skill-scenarios-parsers");

/** How long a call waits for the build of a kept parser whose lock a live call holds, or a call
 *  on another host (keptDispatchBlocks): past a build from an empty Go cache, which takes minutes
 *  (one of daemon-pane.go took 592 s, daemon-pane.test.ts). */
const KEPT_BUILD_WAIT_MS = 900_000;
/** How often a call that waits for another's build looks for it. */
const KEPT_BUILD_POLL_MS = 250;

/** A typed block's attribute as Dispatch's blocks read lists it (model.BlockAttributeValue): its
 *  name, its value unescaped and unquoted, and the kind the block schema declares it. */
const BlockAttribute = z.strictObject({ name: z.string(), value: z.string(), kind: z.string() });

/** A table block's rows as Dispatch's blocks read lists them under the table (model.BlockTable):
 *  each row's id, its index and its cells, each cell's id, row, column, the opening words of the
 *  header cell above it and its own. */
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

/** One block of a text, at any depth, as GET /api/v1/artifacts/{id}/blocks lists it before it
 *  writes onto it what the document's rows say of it (its id, its type, its range of the text's
 *  UTF-8 bytes, a typed block's attributes, a table's rows), the markdown in that range, and the
 *  ids of the blocks a table holds (`descendants`), whose anchored comments and asks that read
 *  counts as the table's (dispatch-blocks.go block, docs.SkillScenariosBlocks). A table's rows,
 *  its cells and the paragraphs they hold are no blocks of that list: the route names a row and a
 *  cell only under the table (`table`), and a cell's paragraph nowhere, since it answers no
 *  `descendants` (model.ArtifactBlock DescendantIDs). */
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

/** One block pointer of a text that `pmdoc.CheckBlockPointers` checks (dispatch-blocks.go
 *  pointer, pmdoc.BlockPointers): the id and the type of the typed block holding it, its
 *  attribute, the reference as written, the attribute's targets and scope, and the block the
 *  reference names: its issue's key or its project's, its document's slug ("spec" for an issue's
 *  primary document) and the block's id; or, for a block of an ask, a comment or a message, that
 *  item's kind (`item`) and id (`document`). */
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

/** The captured text read's ask entry. It is carried beside the tree even in builds that store
 *  the answer only on an ask node, so uploads and later text reads keep that answer. */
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

/** A document's text as Dispatch stores it: its markdown, the id of each of its blocks in
 *  document order, which the program rebuilds the document's tree from, its blocks and its block
 *  pointers, the ask entries the next write over it carries (`asks`, dispatch-blocks.go
 *  textAnswer: every captured entry, by its block id, whether or not the text still holds the
 *  block, so a block a later write brings back gets its state back as Dispatch gives it), the
 *  text route's asks member where the build's text route answers one (`textAsks`: one entry per
 *  ask block, in document order) and the text route's rendering where it differs. */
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

/** Dispatch's refusal: the status and the body its route answers. */
const ParserRefusal = z.strictObject({
  status: z.number().int(),
  body: z.looseObject({ code: z.string(), error: z.string() }),
});
export type ParserRefusal = z.infer<typeof ParserRefusal>;

const Refused = z.strictObject({ refusal: ParserRefusal });
const Stored = z.strictObject({ text: ParsedText });
/** A quote marked on the held tree: the covered text and its containing block, null across
 *  top-level blocks, as MarkQuote reads them back from the fork. */
const ParsedAnchor = z.strictObject({ quote: z.string(), block_id: z.string().nullable() });
export type ParsedAnchor = z.infer<typeof ParsedAnchor>;
/** Where a block stands in its document (model.BlockPath): its id and type, each node on its path
 *  from the top-level block down, and its place in the table holding it, if one does. */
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
/** The position a single comment read gives its anchor's block (model.AnchorPosition): the
 *  block's path, or the code of an error of the document's read, or neither. */
const AnchorPosition = z.strictObject({
  anchor_block: BlockPath.optional(),
  anchor_block_error: z.string().optional(),
});
export type AnchorPosition = z.infer<typeof AnchorPosition>;
const Positioned = z.strictObject({ position: AnchorPosition });
/** A read of a write's body: its refusal, or for an edit's body its operations, by name, and
 *  `untyped` where the input glue's form read it without the route's own input type
 *  (INPUT_GLUE), which leaves out that type's refusals. */
const BodyRead = z.strictObject({
  refusal: ParserRefusal.optional(),
  ops: z.array(z.string()).default([]),
  untyped: z.literal(true).optional(),
});
/** The fields an upload's reader leaves (SkillScenariosUpload): its content in base64, null where
 *  it read none or where one of the refusals below refuses the upload after its reader;
 *  `sizeRefusal`, the route's refusal of content past its blob bound, null for none; `stored`,
 *  what Dispatch's own artifactKind stores the upload as, null where Go does not parse its content
 *  type; and what the route refuses of its text once artifactKind has read it: `textRefusal`,
 *  Dispatch's own refusal, null for none (DOCUMENT_TEXT_GLUE). */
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
/** An upload's read: its fields or its refusal, with `multipart` where the multipart reader read
 *  it. */
const UploadRead = z.union([
  z.strictObject({ upload: UploadFields, ...multipartRead }),
  z.strictObject({ refusal: ParserRefusal, ...multipartRead }),
]);
/** An answer that refuses nothing: an upload no role name refuses, or a read that refuses
 *  nothing. */
const Read = z.strictObject({});
/** Whether a build's writes hold a check block's own attributes to a rule (LAYOUT_GLUE). */
const CheckRule = z.strictObject({ checkRule: z.literal(true).optional() });
/** The role a document takes at a slug, absent where it takes none. */
const DocumentRole = z.strictObject({ role: z.string().optional() });
/** The state an issue's asks list reads from its query: `all`, `open` or `answered`. */
const AskState = z.strictObject({ state: z.string() });
/** An edit's answer: the text it leaves and what the edit route reports of it. */
const Edited = z.strictObject({
  text: ParsedText,
  applied: z.number().int(),
  changed: z.boolean(),
  unchanged: z.array(z.number().int()).default([]),
  /** Absent where the build's edit route answers no `written` (READ_BACK_GLUE). */
  written: z.string().optional(),
  /** Absent where the route answers none, or the guard left no rewritten block unnamed. */
  unguarded_blocks: z.array(z.strictObject({ id: z.string(), token: z.string() })).optional(),
});
export type ParsedEdit = z.infer<typeof Edited>;
/** A round trip's answer as its own handler writes it: its status, each header it sets, and its
 *  body. */
const RoundTripAnswer = z.strictObject({
  status: z.number().int(),
  headers: z.record(z.string(), z.string()),
  body: z.string(),
});
export type RoundTripAnswer = z.infer<typeof RoundTripAnswer>;
const RoundTripped = z.strictObject({ response: RoundTripAnswer });

/** What GET /api/v1/artifacts/{id}/versions/{number}?blocks=true answers of a version beside its
 *  row (dispatch-blocks.go `version-blocks`): the rendering of the version's text the answer
 *  carries, whose bytes the blocks' ranges index, and the version's typed blocks as Dispatch's
 *  encoding of model.ArtifactBlock lists them, each with its id, its type and its range, and every
 *  other member it gives (its token, its references, its attributes) kept as given. */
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

/** A captured table block's rows as Dispatch's blocks read lists them under the table
 *  (model.BlockTable): each row's id and index, and each of its cells' id, row and column, which
 *  `blocks` names the table's rows and cells by where they agree with the table
 *  (dispatch-blocks.go nameAs). */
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

/** A block of a captured read of a document's blocks, which `blocks` names the block that stands
 *  where it stands by, and, for a table, its rows as that read lists them (`ListedTable`). */
export type ListedBlock = {
  readonly id: string;
  readonly type: string;
  readonly from: number;
  readonly to: number;
  readonly table?: ListedTable;
};

/** The tokens of a document the stand-in holds, which an edit's precondition is checked against:
 *  the document's and each block's by its id, as the stand-in's reads give them. */
export type HeldTokens = {
  readonly document: string;
  readonly blocks: Readonly<Record<string, string>>;
};

/** A call of the program that failed: it exited nonzero, or a signal killed it. The Dispatch
 *  stand-in answers the request that made it nothing, keeps a line naming the call and this error
 *  (owner-cases-contracts.ts StandInFault) and stops the run, a rig error (dispatch-replay.ts,
 *  rebuild.ts runStagedCase); it is never Dispatch's answer. */
export class ParserFailed extends Error {}

/** How a build of dispatch-blocks.go ended where it failed: the code `go build` exited with, or
 *  the signal that killed it, the other null. */
export type BuildEnd =
  | { readonly exitCode: number; readonly signal: null }
  | { readonly exitCode: null; readonly signal: string };

/** A build of dispatch-blocks.go that failed (buildDispatchBlocks): its message names the module,
 *  the commit and the forms of the glue and the docs glue it was built with, how the build ended
 *  (`ended`), then what the build printed, which `stderr` holds, trimmed. Whether Go's compiler
 *  refused the program or the build ended for another cause is read from `ended` and `stderr`
 *  (parser-build.ts compilerRefusal). */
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

/**
 * Builds dispatch-blocks.go in `module`, a checkout's envoy module at `commit`, into `binary`,
 * with the forms and declarations the one selector of its glues chose in that module
 * (ParserBuildSelection, dispatch-blocks-glue.ts selectParserBuild, which reads the api, docs,
 * pmdoc and model packages' code once each): stamped with that commit and what its api and model
 * packages declare, and with the form of each glue added to its overlay where the glue places it
 * (parserOverlay). A caller that chose the forms already, as the stage's check does
 * (parser-build.ts checkParserBuild), hands them in, so the forms it records are the ones this
 * build uses; any other call chooses them here. The program names the commit, the forms of the
 * glue and the docs glue and the declarations
 * (`dispatch-blocks built`), the role-name glue's form follows from the declarations, and the
 * other glues' forms show in the program's answers. Its overlay file stands beside it until the
 * build ends, and it answers the parser it is. `-trimpath` keeps the checkout's path out of the
 * build, so Go's cache serves a build of the same sources in another checkout. A module that
 * matches no one form of a glue throws as the selector does (NoGlueForm), and a build that fails
 * with the forms it takes throws ParserBuildFailed, naming the forms, how the build ended and its
 * output: a rig error, never a fall back to another parser or another form.
 */
export function buildDispatchBlocks(
  module: string,
  commit: string,
  binary: string,
  { forms, declares }: ParserBuildSelection = selectParserBuild(module, commit)
): DispatchBlocks {
  const result = withGoOverlay(
    parserOverlay(module, forms),
    (overlay) => {
      const flags = [
        "-overlay",
        overlay,
        "-trimpath",
        "-buildvcs=false",
        "-ldflags",
        [
          `-X main.builtFrom=${commit}`,
          ...Object.entries(declares).map(([name, declared]) => `-X main.${name}=${declared}`),
        ].join(" "),
      ];
      return Bun.spawnSync(
        ["go", "-C", module, "build", ...flags, "-o", binary, "./cmd/dispatch-blocks"],
        {
          env: environmentOf(BUILD_ENVIRONMENT),
          stdin: "ignore",
          stdout: "pipe",
          stderr: "pipe",
        }
      );
    },
    path.dirname(binary)
  );
  if (result.exitCode !== 0) {
    throw new ParserBuildFailed(
      module,
      commit,
      forms.glue,
      forms.docsGlue,
      result.signalCode
        ? { exitCode: null, signal: result.signalCode }
        : { exitCode: result.exitCode, signal: null },
      result.stderr.toString().trim()
    );
  }
  return new DispatchBlocks(binary, commit, forms.glue, forms.docsGlue, declares);
}

/** What `dispatch-blocks built` prints: the commit the program was built from, the form of its
 *  glue, the form of its docs glue and what the module's api and model packages declare. */
const Built = z.strictObject({
  commit: commitId,
  glue: parserGlue,
  docsGlue: parserDocsGlue,
  declares: ParserDeclarations,
});

/** The build `binary` is, a dispatch-blocks.go built before, with the commit it was built from,
 *  the form of its glue, the form of its docs glue and the declarations, as it names them. */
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

/** Where the parser of `commit` is kept in `directory` (keptDispatchBlocks):
 *  `<commit>-<digest>/dispatch-blocks`, the digest that of the program's sources (SOURCE_FILES). */
function keptBuild(directory: string, commit: string): string {
  sourcesDigest ??= createHash("sha256")
    .update(SOURCE_FILES.map((source) => readFileSync(source)).join("\0"))
    .digest("hex")
    .slice(0, 16);
  return path.join(directory, `${commit}-${sourcesDigest}`, "dispatch-blocks");
}

/**
 * The parser of `commit` kept in `directory`: one build per commit and per digest of the
 * program's sources (keptBuild), which each call of that commit and digest opens
 * (openDispatchBlocks). The first call builds it with `build`, given the path to build it at,
 * under a lock, the file `<commit>-<digest>.lock`, which names the call that holds it (LockHolder,
 * `takeLock`): it builds at a name of its own and renames the build into place, so no call opens
 * half a build, then gives the lock back, whether or not the build succeeded. Any other call
 * waits for the build meanwhile, at most `waitMs`, then throws naming the lock and its holder; a
 * lock whose holder is gone, a call on this host whose process no longer runs (the run's bound
 * reached during a build, an OOM kill), it takes over at once (`clearGoneHolder`). The lock names
 * its holder rather than being bounded by an age because a build has no bound of its own (a Go
 * build from an empty cache took 592 s, KEPT_BUILD_WAIT_MS) and a live build's lock must never be
 * taken: a dead holder's lock goes at once, a live one's never. A holder on another host, where
 * `directory` is shared with another machine, is one this host cannot see the process of, so a
 * call waits for it as long as for a live one. A build that failed is no build, and the next call
 * builds again.
 *
 * A kept build is a program every later call runs, so `directory` is this process's user's and no
 * other user's: it is made 0700, and one another user owns is refused, as is a kept build, or the
 * directory it stands in, that another user owns or can write
 * (`refuseForeign`), naming why. A run's processes share `directory`, as they run as one user.
 */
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
          // Whatever the umask, no other user can write the build it keeps.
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

/** The call a kept build's lock names as its holder: its host's name and its pid, which tell
 *  whether it still runs (`clearGoneHolder`), and a token of its own, which tells its lock from a
 *  later call's. */
const LockHolder = z.strictObject({
  host: z.string(),
  pid: z.number().int().positive(),
  token: z.string(),
});
type LockHolder = z.infer<typeof LockHolder>;

/** Takes `lock` for this call, a file it links into place whole, naming this call as its holder:
 *  the holder it names, or undefined where `lock` stands already. */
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

/** The holder `lock` names: "none" where no lock stands, and "unread" for a lock that names none
 *  this reads, an older call's directory among them. */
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

/** Takes `lock` away where its holder is gone, a call on this host whose process no longer runs:
 *  whether it took it. It moves the lock to a name of its own, then removes it where it names that
 *  holder still, and puts it back where another call took the lock over meanwhile. */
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

/** Refuses `entry`, named `what`, unless this process's user owns it, it is no symbolic link and
 *  no other user can write it: another user's kept build, or one in a directory another user can
 *  write, may be any program. */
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

/**
 * One build of dispatch-blocks.go: its program, the commit it was built from, the form of its
 * glue, the form of its docs glue and what its api and model packages declare. It answers no
 * read or write of blocks itself: Dispatch's parser is the build under a block schema (`under`,
 * DispatchParser), the one a case's bundle holds, so no call of the program runs under a schema
 * nobody chose.
 */
export class DispatchBlocks {
  constructor(
    readonly binary: string,
    readonly commit: string,
    /** The form of the glue the program was built with (HANDLER_ERROR_GLUE). */
    readonly glue: ParserGlue,
    /** The form of the docs glue the program was built with (DOCS_GLUE_SOURCES). */
    readonly docsGlue: ParserDocsGlue,
    /** What the module's api and model packages declare (parserDeclarations). */
    readonly declares: ParserDeclarations
  ) {}

  /** This build's parser under `schema`. */
  under(schema: BlockSchemaFile): DispatchParser {
    return new DispatchParser(this, schema);
  }

  /** Whether the program holds a write to the rule of a check block's own attributes: only the
   *  form of its docs glue that calls refuseCICheckText does, since in a docs package that declares
   *  none of DOCS_NAMES that rule sits inside refuseCICheckBlocks, which reads the database
   *  (DOCS_GLUE_SOURCES). */
  get checksCheckBlocks(): boolean {
    return DOCS_GLUE_SOURCES[this.docsGlue].declares;
  }

  /** The block schema the build embeds, as GET /api/v1/schema/blocks answers it. */
  embeddedSchema(): string {
    return run(this, "schema");
  }
}

/**
 * Dispatch's parser as one build answers it (dispatch-blocks.go) under `schema`, the block schema
 * a case's bundle holds (block-schema.ts stagedBlockSchema), which every call installs: the blocks
 * of a text, a write of a document's text and an edit, each Dispatch's answer or its refusal
 * (ParserRefusal).
 */
export class DispatchParser {
  /** Each role `documentRole` answered, by its issue, kind and slug: Dispatch's documentRole is a
   *  pure function of those for one build, and the role repair asks it of every upload over a held
   *  document that carries no role. A call that fails throws, and keeps nothing. */
  readonly #roles = new Map<string, string | undefined>();
  /** Each refusal `eventQuery` answered, by its raw query, undefined where the route reads it:
   *  Dispatch's parseEventListOptions reads the raw query alone. A call that fails throws, and
   *  keeps nothing. */
  readonly #eventQueries = new Map<string, ParserRefusal | undefined>();
  /** Each state, or refusal, `askState` answered, by its raw query: Dispatch's parseAskListState
   *  reads the raw query alone. A call that fails throws, and keeps nothing. */
  readonly #askStates = new Map<string, string | ParserRefusal>();
  /** Each mounted route's repeated-key refusal, by method and concrete path with raw query.
   *  Undefined means the served policy refused nothing. Failed calls are never cached. */
  readonly #repeatedQueries = new Map<string, ParserRefusal | undefined>();
  /** What `refusesBlankUploads` answered, once asked. */
  #refusesBlankUploads: boolean | undefined;
  /** What `holdsCheckBlockRule` answered, once asked. */
  #holdsCheckBlockRule: boolean | undefined;

  constructor(
    readonly build: DispatchBlocks,
    readonly schema: BlockSchemaFile
  ) {}

  /** The blocks of `markdown`, a stored text: each named by `held.ids` where given, else by the
   *  block of `held.listed` that stands where it stands, a table's rows and cells by that block's
   *  `table`, else by its typed block's id, else by a new id; then `held.asks` restored by the
   *  checkout's own writer before rendering, or Dispatch's refusal of the text. */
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

  /** A new document's text, a filing's spec or an upload naming a new document, as Dispatch stores
   *  it, or its refusal. */
  seed(markdown: string): ParsedText | ParserRefusal {
    return this.#text(this.#call("seed", { markdown }));
  }

  /** An upload of `markdown` over `document`, the text the stand-in holds, or over a document
   *  whose text it does not hold (undefined), as Dispatch stores it, or its refusal. */
  replace(document: ParsedText | undefined, markdown: string): ParsedText | ParserRefusal {
    return this.#text(this.#call("replace", { document: held(document), markdown }));
  }

  /** Dispatch's refusal of `body` as `route` reads it, a write route that takes a JSON body named
   *  by its method and pattern, each route into its own input with its own reader, undefined where
   *  the route reads it, and whether the build read it without the route's own input type, which
   *  leaves out that type's refusals (`untyped`, INPUT_GLUE). */
  readBody(route: string, body: string): { refusal: ParserRefusal | undefined; untyped: boolean } {
    const { refusal, untyped } = BodyRead.parse(this.#call("body", { route, body }));
    return { refusal, untyped: untyped === true };
  }

  /** An upload sent under `contentType` with the URL query `query`, as the upload route reads it
   *  before it stores it (SkillScenariosReadUpload): the fields its JSON or multipart reader
   *  leaves, with what the route then refuses of their text (UploadFields), or the refusal that
   *  reader makes of `bytes`, or the route of an input type neither reader reads, and whether the
   *  multipart reader read it. Base64 carries the bytes unchanged. */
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
  /** The name of each operation of `body`, an edit's, as the edit route reads its body before it
   *  reads the document, or that read's refusal, and whether the build read it without the
   *  route's own input type (`untyped`, as readBody). */
  editOps(body: string): { ops: string[] | ParserRefusal; untyped: boolean } {
    const { refusal, ops, untyped } = BodyRead.parse(this.#call("ops", { body }));
    return { ops: refusal ?? ops, untyped: untyped === true };
  }

  /** The edit route's answer to `body` over `document`, its precondition checked against `tokens`:
   *  the text it leaves and what it reports, or its refusal. */
  edit(document: ParsedText, body: string, tokens: HeldTokens): ParsedEdit | ParserRefusal {
    const answer = this.#call("edit", { document: held(document), body, tokens });
    const refused = Refused.safeParse(answer);
    return refused.success ? refused.data.refusal : Edited.parse(answer);
  }

  /** The upload's kind-mismatch refusal, through Dispatch's own artifactKindMismatch. */
  kindMismatch(name: string, artifact: Record<string, unknown>, kind: string): ParserRefusal {
    return Refused.parse(
      this.#call("kind-mismatch", {
        name,
        artifact: { slug: artifact.slug, name: artifact.name, kind: artifact.kind },
        kind,
      })
    ).refusal;
  }

  /** uploadArtifactFor's INVALID_PRECONDITION for a file or image naming a precondition, through
   *  Dispatch's ErrInvalidPrecondition and writeHandlerError in the parser program. */
  filePrecondition(): ParserRefusal {
    return Refused.parse(this.#call("file-precondition", {})).refusal;
  }

  /** The upload's refusal of a create with no content under `name`, whose minted `slug` is the
   *  slug of the issue's `role` document: Dispatch's own createRoleNameRefusal. */
  createRoleName(name: string, slug: string, role: string): ParserRefusal {
    return Refused.parse(this.#call("create-role-name", { name, slug, role })).refusal;
  }

  /** The upload's refusal of a write with no content under `name`, which names `artifact`, a
   *  document that exists: Dispatch's own blankWriteToADocumentThatExists. */
  blankWrite(name: string, artifact: Record<string, unknown>): ParserRefusal {
    return Refused.parse(
      this.#call("blank-write", { name, artifact: { slug: artifact.slug, name: artifact.name } })
    ).refusal;
  }

  /** Whether the build's upload route refuses an upload with no content by Dispatch's own
   *  createRoleNameRefusal and blankWriteToADocumentThatExists (BLANK_UPLOAD_GLUE): its
   *  `blank-write` refuses a write with no content under a held name only where it does. The
   *  program is asked once. */
  refusesBlankUploads(): boolean {
    this.#refusesBlankUploads ??=
      this.#refusalOrRead(
        this.#call("blank-write", { name: "", artifact: { slug: "", name: "" } })
      ) !== undefined;
    return this.#refusesBlankUploads;
  }

  /** Whether the build's writes hold a check block's own attributes to a rule at all, as its
   *  commit's refuseCICheckBlocks does (LAYOUT_GLUE): a build at a commit that declares none
   *  stores a check block under no such rule, so the stand-in, which leaves that rule out only
   *  where the docs glue's form does, names no write stored without it. The program is asked
   *  once. */
  holdsCheckBlockRule(): boolean {
    this.#holdsCheckBlockRule ??= CheckRule.parse(this.#call("check-rule", {})).checkRule === true;
    return this.#holdsCheckBlockRule;
  }

  /** The role a document of `kind` at `slug` on issue `key` takes, as the upload route reads it
   *  (Dispatch's own documentRole), or undefined where it takes none. */
  documentRole(key: string, kind: string, slug: string): string | undefined {
    const asked = JSON.stringify([key, kind, slug]);
    if (!this.#roles.has(asked))
      this.#roles.set(
        asked,
        DocumentRole.parse(this.#call("document-role", { issue: key, kind, slug })).role
      );
    return this.#roles.get(asked);
  }

  /** The upload's refusal of a file or an image, `kind`, it stores under `name` on issue `key`
   *  where the slug it lands on is a role document's: Dispatch's own fileUnderRoleNameRefusal,
   *  given `found`, the artifact the name or the slug finds, or, where it finds none (undefined),
   *  `minted`, the slug a new artifact takes, through the role-name glue's form the build took
   *  (ROLE_NAME_GLUE_SOURCES); undefined where it refuses nothing, as a build whose api package
   *  declares no such refusal never does. */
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

  /** A comment's quote marked on a fork of the held document, as Dispatch's MarkQuote does:
   *  its covered text and containing block, or Dispatch's refusal. */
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

  /** The position GET /api/v1/comments/{id} gives `anchor`'s block in `document`, the anchored
   *  document's live text as the stand-in holds it, by that read's own step (dispatch-blocks.go
   *  `position`, Dispatch's anchorBlock). */
  position(document: ParsedText, anchor: Record<string, unknown>): AnchorPosition {
    return Positioned.parse(this.#call("position", { document: held(document), anchor })).position;
  }

  /** What `route`, one of Dispatch's two round trips by its method and pattern (`POST
   *  /api/v1/markdown/round-trip`, `POST /api/v1/markdown/file-round-trip`), answers `body` with:
   *  the status, the headers and the body its own handler writes (dispatch-blocks.go
   *  `round-trip`), a refusal of the text among them. A build whose api package declares no
   *  handler of the route answers through its router's own fallback. */
  roundTrip(route: string, body: string): RoundTripAnswer {
    return RoundTripped.parse(this.#call("round-trip", { route, body })).response;
  }

  /** What GET /api/v1/artifacts/{id}/versions/{number}?blocks=true answers of a version that
   *  stores `markdown`, as the build's own route reads that text (dispatch-blocks.go
   *  `version-blocks`): the rendering the answer carries and the version's typed blocks
   *  (VersionBlocksRead), or Dispatch's refusal of the text; undefined where the build's route reads
   *  no `blocks`, a commit whose docs package declares no VersionBlocks
   *  (VERSION_BLOCKS_GLUE), which answers the version as it answers it without one. */
  versionBlocks(markdown: string): VersionBlocksRead | ParserRefusal | undefined {
    const answer = this.#call("version-blocks", { markdown });
    const refused = Refused.safeParse(answer);
    if (refused.success) return refused.data.refusal;
    const read = VersionRead.safeParse(answer);
    if (read.success) return read.data.version;
    Read.parse(answer);
    return undefined;
  }

  /** Dispatch's refusal of `query`, a raw query, as GET /api/v1/issues/{key}/events reads it
   *  before it reads the issue (dispatch-blocks.go `event-query`); undefined where it reads it.
   *  The program is asked once per distinct query (`#eventQueries`). */
  eventQuery(query: string): ParserRefusal | undefined {
    if (!this.#eventQueries.has(query))
      this.#eventQueries.set(query, this.#refusalOrRead(this.#call("event-query", { query })));
    return this.#eventQueries.get(query);
  }

  /** The state GET /api/v1/issues/{key}/asks lists by for `query`, a raw query, as that route
   *  reads it before it reads the issue (dispatch-blocks.go `ask-state`, Dispatch's
   *  parseAskListState): `all`, `open` or `answered`, or that read's refusal. The program is asked
   *  once per distinct query (`#askStates`). */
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

  /** The served route layer's refusal of repeated scalar or undeclared query keys, with list
   *  cardinality read by its own middleware, not by the replay. Older builds refuse nothing.
   *  A raw query with no ampersand cannot repeat a key, as the middleware itself checks. */
  repeatedQuery(method: string, route: string): ParserRefusal | undefined {
    if (!route.includes("&")) return undefined;
    const asked = `${method} ${route}`;
    if (!this.#repeatedQueries.has(asked))
      this.#repeatedQueries.set(
        asked,
        this.#refusalOrRead(this.#call("repeated-query", { method, route }))
      );
    return this.#repeatedQueries.get(asked);
  }

  /** The refusal `answer` holds, or undefined where it is the program's answer of a read that
   *  refuses nothing (`Read`). */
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

/** What `build`'s program prints for `command`, given `input` on its stdin, run with
 *  PROGRAM_ENVIRONMENT alone. */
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

/** Whether `answer`, the parser's or a value beside it, is Dispatch's refusal. */
export function isRefusal<T extends object>(answer: T | ParserRefusal): answer is ParserRefusal {
  return "status" in answer && "body" in answer;
}

/** The held tree's stored markdown, block ids and ask entries. */
function held(document: ParsedText | undefined) {
  return document === undefined
    ? undefined
    : { markdown: document.markdown, ids: document.ids, asks: document.asks };
}
