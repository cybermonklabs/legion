/**
 * The rig's reading of Dispatch's parser: `dispatch-blocks.go`, built with `go build -overlay` as a
 * main inside a checkout's envoy module, beside its files in Dispatch's docs, api and routes
 * packages (dispatch-blocks-docs.go, dispatch-blocks-docs-anchor.go, the form of the docs glue
 * whose names the checkout's docs package declares, DOCS_GLUE_SOURCES, and the form of the
 * version-blocks glue the checkout's declaration of VersionBlocks chooses,
 * VERSION_BLOCKS_GLUE_SOURCES; dispatch-blocks-api.go, the form of the glue that calls Dispatch's
 * mapping of an error to its answer as the checkout declares it, GLUE_SOURCES, and the form of
 * the role-name glue the checkout's declaration of Dispatch's refusal of a file under a role
 * document's name chooses, ROLE_NAME_GLUE_SOURCES; dispatch-blocks-routes.go, SOURCES), which is
 * how it reaches the steps Dispatch keeps internal.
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
 * by a read of its blocks or by the pointer check (replay-memory.ts `capturedParsed`); a read of a
 * run-written version's blocks pays it once, and a read of a filed issue's events that names a
 * query once (replay-memory.ts `read`).
 */

import { createHash, randomUUID } from "node:crypto";
import {
  chmodSync,
  existsSync,
  linkSync,
  lstatSync,
  mkdirSync,
  readdirSync,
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

/** The program and the files it adds to Dispatch's packages whatever the commit, each with the
 *  path the overlay gives it in an envoy module. */
const SOURCES = [
  ["cmd/dispatch-blocks/main.go", "dispatch-blocks.go"],
  ["internal/dispatch/docs/skill_scenarios_blocks.go", "dispatch-blocks-docs.go"],
  ["internal/dispatch/docs/skill_scenarios_anchor.go", "dispatch-blocks-docs-anchor.go"],
  ["internal/dispatch/api/skill_scenarios_blocks.go", "dispatch-blocks-api.go"],
  ["internal/dispatch/routes/skill_scenarios_blocks.go", "dispatch-blocks-routes.go"],
] as const;

/** Where the glue's form goes in an envoy module, beside dispatch-blocks-api.go. */
const GLUE_PLACED = "internal/dispatch/api/skill_scenarios_glue.go";

/** Each form of the glue (scored-runs-contracts.ts PARSER_GLUE_FORMS), the program's call of
 *  Dispatch's own mapping of an error to its answer, `writeHandlerError`, as a commit's api
 *  package declares it: its source, which holds that call alone (skillScenariosWriteHandlerError,
 *  which dispatch-blocks-api.go's SkillScenariosRefusal calls), and the declaration it calls. A
 *  build takes the form whose declaration the module holds (glueForm); a commit that declares the
 *  method in another way takes a form of its own here, the call as that commit declares it, and
 *  never a copy of Dispatch's code. */
const GLUE_SOURCES: Readonly<Record<ParserGlue, { source: string; declaration: RegExp }>> = {
  "writeHandlerError(w, r, err)": {
    source: "dispatch-blocks-api-with-request.go",
    declaration:
      /^func \(\w+ \*server\) writeHandlerError\(\w+ http\.ResponseWriter, \w+ \*http\.Request, \w+ error\)/,
  },
  "writeHandlerError(w, err)": {
    source: "dispatch-blocks-api-without-request.go",
    declaration: /^func \(\w+ \*server\) writeHandlerError\(\w+ http\.ResponseWriter, \w+ error\)/,
  },
};

/** Each declaration of `writeHandlerError` a Go file holds, as a line of it. */
const HANDLER_ERROR = /^func \(\w+ \*server\) writeHandlerError\(.*$/gm;

/** Where the docs glue's form goes in an envoy module, beside dispatch-blocks-docs.go. */
const DOCS_GLUE_PLACED = "internal/dispatch/docs/skill_scenarios_glue.go";

/** The functions of Dispatch's docs package that one form of the docs glue calls, the form for a
 *  commit whose docs package declares them: the steps of a new document's seed and of the most
 *  permissive replacement that read the text alone, and the rule of a check block's own attributes
 *  apart from the database. */
const DOCS_NAMES = [
  "SeedRendering",
  "ReplacementRendering",
  "refuseCICheckText",
  "introducedCIChecks",
] as const;

/** Each form of the docs glue (scored-runs-contracts.ts PARSER_DOCS_GLUE_FORMS), the program's
 *  calls of the steps of a write that read the text alone, which a commit's docs package declares
 *  in one of two ways: its source, which holds those calls alone (SkillScenariosSeed,
 *  SkillScenariosReplacement, skillScenariosReplaceRefusal and skillScenariosCheckText, which
 *  dispatch-blocks-docs.go calls), and whether it is the form for a docs package that declares
 *  DOCS_NAMES, every one of them, or for one that declares none of them. A build takes the form
 *  that matches what the module's docs package declares (docsGlueForm). Only the form that calls
 *  refuseCICheckText holds a write to the rule of a check block's own attributes: in a docs package
 *  that declares none of DOCS_NAMES that rule sits inside refuseCICheckBlocks, which reads the
 *  database (DispatchParser checksCheckBlocks). */
const DOCS_GLUE_SOURCES: Readonly<Record<ParserDocsGlue, { source: string; declares: boolean }>> = {
  "SeedRendering and ReplacementRendering": {
    source: "dispatch-blocks-docs-with-renderings.go",
    declares: true,
  },
  "SeedText's and ReplaceText's steps": {
    source: "dispatch-blocks-docs-without-renderings.go",
    declares: false,
  },
};

/** Where the role-name glue's form goes in an envoy module, beside dispatch-blocks-api.go. */
const ROLE_NAME_GLUE_PLACED = "internal/dispatch/api/skill_scenarios_role_name.go";

/** Each form of the role-name glue, the program's call of Dispatch's own refusal of a file or an
 *  image an upload stores under the name of an issue's document that plays a role, by whether a
 *  commit's api package declares that refusal, `fileUnderRoleNameRefusal` (parserDeclarations):
 *  for a package that declares it, its source holds that call alone (SkillScenariosRoleNameRefusal,
 *  which dispatch-blocks.go's `role-name` calls); for one that does not, its source refuses
 *  nothing, as Dispatch at such a commit refuses no such upload. A build takes the form its
 *  declarations choose, so the refusal and its words are Dispatch's own, never a copy of its code. */
export const ROLE_NAME_GLUE_SOURCES = {
  declared: "dispatch-blocks-api-with-role-name.go",
  undeclared: "dispatch-blocks-api-without-role-name.go",
} as const;

/** The role-name glue's form (ROLE_NAME_GLUE_SOURCES) that `declares`, what a module's api and
 *  model packages declare (parserDeclarations), chooses: the one that calls Dispatch's refusal
 *  where it declares `fileUnderRoleNameRefusal`, else the one that refuses nothing. */
export function roleNameGlue(
  declares: ParserDeclarations
): (typeof ROLE_NAME_GLUE_SOURCES)[keyof typeof ROLE_NAME_GLUE_SOURCES] {
  return ROLE_NAME_GLUE_SOURCES[declares.fileUnderRoleNameRefusal ? "declared" : "undeclared"];
}

/** Where the version-blocks glue's form goes in an envoy module, beside dispatch-blocks-docs.go. */
const VERSION_BLOCKS_GLUE_PLACED = "internal/dispatch/docs/skill_scenarios_version_blocks.go";

/** Each form of the version-blocks glue, the program's read of a version's text as GET
 *  /api/v1/artifacts/{id}/versions/{number}?blocks=true reads it (SkillScenariosVersionBlocks,
 *  which dispatch-blocks.go's `version-blocks` calls), by how a commit's docs package declares
 *  VersionBlocks, the function that route calls for blocks=true: for a package that declares it as
 *  `declaration` matches, its source holds that call alone; for one that declares none, whose
 *  route reads no `blocks` and answers the version as it answers it without one, its source reads
 *  nothing and says so. A build takes the form the module's docs package chooses
 *  (versionBlocksGlue). */
export const VERSION_BLOCKS_GLUE_SOURCES = {
  declared: {
    source: "dispatch-blocks-docs-with-version-blocks.go",
    declaration: /^func VersionBlocks\(\w+ string\) \(string, \[\]model\.ArtifactBlock, error\)/,
  },
  undeclared: { source: "dispatch-blocks-docs-without-version-blocks.go" },
} as const;

/** Each declaration of `VersionBlocks` a Go file holds, as a line of it. */
const VERSION_BLOCKS = /^func VersionBlocks\(.*$/gm;

/**
 * The source of the version-blocks glue's form (VERSION_BLOCKS_GLUE_SOURCES) that `module`, a
 * checkout's envoy module at `commit`, takes: the one that calls VersionBlocks where the Go files of
 * its docs package declare it once, as the form's declaration matches, and the one that reads
 * nothing where they declare none. A module that declares it in another way throws, naming what it
 * declares: a rig error, as a build that fails is, never a form chosen otherwise.
 */
export function versionBlocksGlue(
  module: string,
  commit: string
): (typeof VERSION_BLOCKS_GLUE_SOURCES)[keyof typeof VERSION_BLOCKS_GLUE_SOURCES]["source"] {
  const docs = path.join(module, "internal", "dispatch", "docs");
  const declared = goSources(docs).flatMap((source) => source.match(VERSION_BLOCKS) ?? []);
  const [only] = declared;
  if (only === undefined) return VERSION_BLOCKS_GLUE_SOURCES.undeclared.source;
  if (declared.length === 1 && VERSION_BLOCKS_GLUE_SOURCES.declared.declaration.test(only))
    return VERSION_BLOCKS_GLUE_SOURCES.declared.source;
  throw new Error(
    `dispatch-blocks.go does not build against ${module} at ${commit}: no form of its version-blocks glue calls VersionBlocks as ${docs} declares it: ${declared.join("; ")}`
  );
}

/** The ask-state glue restores the checkout's stored attributes and, where its text route uses
 *  a different tree, renders that served form through the checkout's own functions. */
const ASK_GLUE_PLACED = "internal/dispatch/docs/skill_scenarios_asks.go";
export const ASK_GLUE_SOURCES = {
  attributes: {
    source: "dispatch-blocks-docs-with-ask-attributes.go",
    declarations: [
      /^func setAskServerAttributes\(\w+ \*pmdoc\.Node, \w+ model\.Ask, \w+ string, \w+ bool\) \(changed, answered bool\)/,
    ],
  },
  nodes: {
    source: "dispatch-blocks-docs-with-node-asks.go",
    declarations: [
      /^func keptAskState\(\w+ model\.Ask, \w+ string\) func\(\*pmdoc\.Node\) bool/,
      /^func servedAskTree\(\w+ \*pmdoc\.Node, \w+ bool\) \(\*pmdoc\.Node, bool\)/,
    ],
  },
} as const;

/** Selects a call by its declaration, never by a commit's date or by the captured answer's state. */
export function askGlue(module: string, commit: string): string {
  const docs = path.join(module, "internal", "dispatch", "docs");
  const declared = goSources(docs).flatMap(
    (source) =>
      source.match(/^func (?:setAskServerAttributes|keptAskState|servedAskTree)\(.*$/gm) ?? []
  );
  const forms = Object.values(ASK_GLUE_SOURCES).filter(({ declarations }) =>
    declarations.every((declaration) => declared.some((line) => declaration.test(line)))
  );
  const [form] = forms;
  if (form !== undefined && forms.length === 1) return form.source;
  throw new Error(
    `dispatch-blocks.go does not build against ${module} at ${commit}: no one form of its ask-state glue matches what ${docs} declares: ${declared.join("; ") || "it declares none"}`
  );
}

/** The paths of the program's sources in this checkout, each form of its glue, of its docs glue,
 *  of its version-blocks glue and of its role-name glue among them. */
export const SOURCE_FILES = [
  ...SOURCES.map(([, source]) => source),
  ...Object.values(GLUE_SOURCES).map(({ source }) => source),
  ...Object.values(DOCS_GLUE_SOURCES).map(({ source }) => source),
  ...Object.values(VERSION_BLOCKS_GLUE_SOURCES).map(({ source }) => source),
  ...Object.values(ROLE_NAME_GLUE_SOURCES),
  ...Object.values(ASK_GLUE_SOURCES).map(({ source }) => source),
].map((source) => path.join(import.meta.dir, source));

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
 *  counts as the table's (dispatch-blocks.go block, docs.SkillScenariosBlocks). */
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
 *  pointers, its captured ask answers, and the text route's rendering where it differs. */
const ParsedText = z.strictObject({
  markdown: z.string(),
  ids: z.array(z.string()),
  blocks: z.array(ParsedBlock),
  pointers: z.array(ParsedPointer),
  asks: z.array(CapturedAsk).optional(),
  read: z.strictObject({ markdown: z.string(), blocks: z.array(ParsedBlock) }).optional(),
  separateAsks: z.literal(true).optional(),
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
/** An edit body's operations, by name, as the edit route reads them. */
const EditOps = z.strictObject({ ops: z.array(z.string()).default([]) });
/** An answer that refuses nothing: a body its route reads, or an upload no role name refuses. */
const Read = z.strictObject({});
/** The role a document takes at a slug, absent where it takes none. */
const DocumentRole = z.strictObject({ role: z.string().optional() });
/** An edit's answer: the text it leaves and what the edit route reports of it. */
const Edited = z.strictObject({
  text: ParsedText,
  applied: z.number().int(),
  changed: z.boolean(),
  unchanged: z.array(z.number().int()).default([]),
  written: z.string(),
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

/** A block of a captured read of a document's blocks, which `blocks` names the block that stands
 *  where it stands by. */
export type ListedBlock = {
  readonly id: string;
  readonly type: string;
  readonly from: number;
  readonly to: number;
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

/**
 * The form of the glue (GLUE_SOURCES) whose call `module`, a checkout's envoy module at `commit`,
 * declares `writeHandlerError` for: the one whose declaration the Go files of its api package hold.
 * A module that declares it in no form's way, or not at all, throws, naming what it declares: a
 * rig error, as a build that fails is, never a form chosen otherwise.
 */
export function glueForm(module: string, commit: string): ParserGlue {
  return glueOf(module, commit, goSources(apiPackage(module)));
}

/** The api package of `module`, a checkout's envoy module. */
function apiPackage(module: string): string {
  return path.join(module, "internal", "dispatch", "api");
}

/** glueForm of `module` at `commit`, whose api package's code (goSources) is `api`. */
function glueOf(module: string, commit: string, api: readonly string[]): ParserGlue {
  const declared = api.flatMap((source) => source.match(HANDLER_ERROR) ?? []);
  const forms = parserGlue.options.filter((form) =>
    declared.some((line) => GLUE_SOURCES[form].declaration.test(line))
  );
  const [form] = forms;
  if (form === undefined || forms.length > 1) {
    throw new Error(
      `dispatch-blocks.go does not build against ${module} at ${commit}: no one form of its glue (${parserGlue.options.join(", ")}) calls writeHandlerError as ${apiPackage(module)} declares it: ${declared.length === 0 ? "it declares none" : declared.join("; ")}`
    );
  }
  return form;
}

/** The names `directory` holds: none where it is absent or no directory. */
function entriesOf(directory: string): string[] {
  try {
    return readdirSync(directory);
  } catch (error) {
    const code = (error as NodeJS.ErrnoException).code;
    if (code === "ENOENT" || code === "ENOTDIR") return [];
    throw error;
  }
}

/** The code of each non-test Go file of `directory`, with comments blanked but string and rune
 *  literals kept: SQL statements inside strings are code the declaration choices read. */
function goSources(directory: string): string[] {
  return entriesOf(directory)
    .filter((file) => file.endsWith(".go") && !file.endsWith("_test.go"))
    .map((file) =>
      readFileSync(path.join(directory, file), "utf8").replace(
        /"(?:\\[\s\S]|[^"\\])*"|'(?:\\[\s\S]|[^'\\])*'|`[^`]*`|\/\/[^\n]*|\/\*[\s\S]*?\*\//g,
        (part) =>
          part.startsWith("//") || part.startsWith("/*") ? part.replace(/[^\n]/g, " ") : part
      )
    );
}

/** Whether one of `sources`, Go files of one package, declares the function `name`. */
function declaresFunction(sources: readonly string[], name: string): boolean {
  return sources.some((source) => new RegExp(`^func ${name}\\(`, "m").test(source));
}

/**
 * The form of the docs glue (DOCS_GLUE_SOURCES) that `module`, a checkout's envoy module at
 * `commit`, takes: the one for a docs package that declares every one of DOCS_NAMES where the Go
 * files of its docs package declare them all, and the one for a docs package that declares none
 * where they declare none. A module that declares some of them and not the others matches no form
 * and throws, naming what it declares: a rig error, as a build that fails is, never a form chosen
 * otherwise.
 */
export function docsGlueForm(module: string, commit: string): ParserDocsGlue {
  const docs = path.join(module, "internal", "dispatch", "docs");
  const sources = goSources(docs);
  const declared = DOCS_NAMES.filter((name) => declaresFunction(sources, name));
  const forms = parserDocsGlue.options.filter(
    (form) => declared.length === (DOCS_GLUE_SOURCES[form].declares ? DOCS_NAMES.length : 0)
  );
  const [form] = forms;
  if (form === undefined || forms.length > 1) {
    throw new Error(
      `dispatch-blocks.go does not build against ${module} at ${commit}: no one form of its docs glue (${parserDocsGlue.options.join(", ")}) matches what ${docs} declares of ${DOCS_NAMES.join(", ")}: ${declared.join(", ")}, and not ${DOCS_NAMES.filter((name) => !declared.includes(name)).join(", ")}`
    );
  }
  return form;
}

/** storeArtifact's statement that makes a file or an image at a role's slug that role's document,
 *  by a Markdown upload over it (api/artifacts.go): no function of Dispatch's holds that
 *  conversion, so its statement is what a read of the api package finds it by. */
const ROLE_FILE_CONVERSION = /update artifacts set kind = 'doc', role = /;

/** uploadArtifactFor's refusal of a precondition on an upload stored as a file, before it checks
 *  the token's shape. The branch has no function of its own, so a read of the api package finds it
 *  by its code, as it finds ROLE_FILE_CONVERSION's statement. */
const FILE_PRECONDITION_REFUSAL =
  /if\s+kind\s*!=\s*"doc"\s*\{\s*\w+\.writeHandlerError\([^;{}]*&docs\.ErrInvalidPrecondition\s*\{/;

/** What the api package of `module`, a checkout's envoy module, declares, read from its Go files
 *  and never from a test's: Dispatch's refusal of a file under a role document's name
 *  (`fileUnderRoleNameRefusal`), which chooses the role-name glue's form (ROLE_NAME_GLUE_SOURCES),
 *  its check of who writes an issue's spec (`refuseSpecWriter`), its conversion of a file or
 *  an image at a role's slug into that role's document (ROLE_FILE_CONVERSION), and its refusal of a
 *  file or image upload naming a precondition (FILE_PRECONDITION_REFUSAL). The model package's
 *  Version fields decide whether file versions carry tokens. */
export function parserDeclarations(module: string): ParserDeclarations {
  return declarationsOf(module, goSources(apiPackage(module)));
}

/** parserDeclarations of `module`, whose api package's code (goSources) is `api`. */
function declarationsOf(module: string, api: readonly string[]): ParserDeclarations {
  const version =
    goSources(path.join(module, "internal", "dispatch", "model"))
      .join("\n")
      .match(/^type Version struct \{([\s\S]*?)^\}/m)?.[1] ?? "";
  return {
    fileUnderRoleNameRefusal: declaresFunction(api, "fileUnderRoleNameRefusal"),
    specWriter: declaresFunction(api, "refuseSpecWriter"),
    roleFileConversion: api.some((source) => ROLE_FILE_CONVERSION.test(source)),
    filePreconditionRefusal: api.some((source) => FILE_PRECONDITION_REFUSAL.test(source)),
    fileVersionTokens: /^\s*Token\s+\*string\s+`json:"token,omitempty"`/m.test(version),
  };
}

/**
 * Builds dispatch-blocks.go in `module`, a checkout's envoy module at `commit`, into `binary`,
 * stamped with that commit and what its api and model packages declare (parserDeclarations),
 * with the form of its glue that calls `writeHandlerError` as the module declares it (glueForm),
 * the form of its docs glue that matches what the module's docs package declares (docsGlueForm),
 * the form of its version-blocks glue the docs package's declaration of VersionBlocks chooses
 * (versionBlocksGlue) and the form of its role-name glue those declarations choose
 * (ROLE_NAME_GLUE_SOURCES); the program names the commit, the two glues' forms and the
 * declarations (`dispatch-blocks built`), the role-name glue's form follows from the declarations,
 * and the version-blocks glue's form shows in the program's answer of a version's blocks. Its
 * overlay file stands beside it until the build ends, and it answers the parser it is.
 * `-trimpath` keeps the checkout's path out of the build, so Go's cache serves a build of the same
 * sources in another checkout. A module that matches no one form of the glue, the docs glue or the
 * version-blocks glue throws as glueForm, docsGlueForm and versionBlocksGlue do, and one the
 * program does not build against with the forms it takes throws, naming the forms and the build's
 * error: a rig error, never a fall back to another parser or another form.
 */
export function buildDispatchBlocks(
  module: string,
  commit: string,
  binary: string
): DispatchBlocks {
  const api = goSources(apiPackage(module));
  const glue = glueOf(module, commit, api);
  const docsGlue = docsGlueForm(module, commit);
  const declares = declarationsOf(module, api);
  const replace = Object.fromEntries([
    ...SOURCES.map(([placed, source]) => [
      path.join(module, placed),
      path.join(import.meta.dir, source),
    ]),
    [path.join(module, GLUE_PLACED), path.join(import.meta.dir, GLUE_SOURCES[glue].source)],
    [
      path.join(module, DOCS_GLUE_PLACED),
      path.join(import.meta.dir, DOCS_GLUE_SOURCES[docsGlue].source),
    ],
    [
      path.join(module, VERSION_BLOCKS_GLUE_PLACED),
      path.join(import.meta.dir, versionBlocksGlue(module, commit)),
    ],
    [path.join(module, ROLE_NAME_GLUE_PLACED), path.join(import.meta.dir, roleNameGlue(declares))],
    [path.join(module, ASK_GLUE_PLACED), path.join(import.meta.dir, askGlue(module, commit))],
  ]);
  const result = withGoOverlay(
    replace,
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
    throw new Error(
      `dispatch-blocks.go does not build against ${module} at ${commit} with the glue's form ${glue} and the docs glue's form ${docsGlue}: ${result.stderr.toString().trim()}`
    );
  }
  return new DispatchBlocks(binary, commit, glue, docsGlue, declares);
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
    /** The form of the glue the program was built with (GLUE_SOURCES). */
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

  constructor(
    readonly build: DispatchBlocks,
    readonly schema: BlockSchemaFile
  ) {}

  /** The blocks of `markdown`, a stored text: each named by `held.ids` where given, else by the
   *  block of `held.listed` that stands where it stands, else by its typed block's id, else by a
   *  new id; then `held.asks` restored by the checkout's own writer before rendering, or
   *  Dispatch's refusal of the text. */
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
   *  by its method and pattern, each route into its own input with its own reader; undefined where
   *  the route reads it. */
  readBody(route: string, body: string): ParserRefusal | undefined {
    const answer = this.#call("body", { route, body });
    const refused = Refused.safeParse(answer);
    if (refused.success) return refused.data.refusal;
    Read.parse(answer);
    return undefined;
  }
  /** The name of each operation of `body`, an edit's, as the edit route reads its body before it
   *  reads the document, or that read's refusal. */
  editOps(body: string): string[] | ParserRefusal {
    const answer = this.#call("ops", { body });
    const refused = Refused.safeParse(answer);
    return refused.success ? refused.data.refusal : EditOps.parse(answer).ops;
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
    const answer = this.#call("role-name", {
      issue: key,
      kind,
      name,
      found:
        found === undefined
          ? null
          : { slug: found.slug, role: found.role, issue_key: found.issue_key },
      minted,
    });
    const refused = Refused.safeParse(answer);
    if (refused.success) return refused.data.refusal;
    Read.parse(answer);
    return undefined;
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
   *  (VERSION_BLOCKS_GLUE_SOURCES), which answers the version as it answers it without one. */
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
   *  before it reads the issue (dispatch-blocks.go `event-query`); undefined where it reads it. */
  eventQuery(query: string): ParserRefusal | undefined {
    const answer = this.#call("event-query", { query });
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

/** The held tree's stored markdown, block ids and captured ask entries. */
function held(document: ParsedText | undefined) {
  return document === undefined
    ? undefined
    : { markdown: document.markdown, ids: document.ids, asks: document.asks };
}
