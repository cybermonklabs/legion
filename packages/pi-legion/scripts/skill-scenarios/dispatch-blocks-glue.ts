/** The parser program's sources and the glue forms a checkout's Go declarations choose: the glue,
 *  the docs glue, the version-blocks, role-name, upload-precondition and ask-state glues, and the
 *  declared glues, each chosen once per checkout by the one selector of them all
 *  (selectParserBuild). Every glue but the docs, role-name and upload-precondition glues is a table
 *  of one type (Glue) whose form the one chooser picks by the signatures the package declares
 *  (chosenForm). */
import { readdirSync, readFileSync } from "node:fs";
import path from "node:path";
import {
  type ParserDeclarations,
  type ParserDocsGlue,
  type ParserGlue,
  parserDocsGlue,
  parserGlue,
} from "./scored-runs-contracts";

/** The program and the files it adds to Dispatch's packages whatever the commit, each with the
 *  path the overlay gives it in an envoy module. */
const SOURCES = [
  ["cmd/dispatch-blocks/main.go", "dispatch-blocks.go"],
  ["internal/dispatch/docs/skill_scenarios_blocks.go", "dispatch-blocks-docs.go"],
  ["internal/dispatch/docs/skill_scenarios_anchor.go", "dispatch-blocks-docs-anchor.go"],
  ["internal/dispatch/api/skill_scenarios_blocks.go", "dispatch-blocks-api.go"],
  ["internal/dispatch/routes/skill_scenarios_blocks.go", "dispatch-blocks-routes.go"],
] as const;

/** A module whose declarations no one form of a glue fits: a rig error by name, as a build Go
 *  refuses is, never a form chosen otherwise. Its message names the glue and each line the
 *  package declares what the glue reads in. */
class NoGlueForm extends Error {}

/** A non-test Go file of a package, or a part of one, as the declaration scans read it
 *  (goSources): its text, and its code, that text with each comment and each string, rune and raw
 *  string literal blanked (blanked), so a span of the one is the same part of the file as the same
 *  span of the other. A scan finds what it reads in the code alone, so nothing a comment or a
 *  literal holds reads as declared, and names what it found as the text holds it. */
type GoCode = { readonly text: string; readonly code: string };

/** The lines of a package's files (goSources) that declare one name a glue reads. */
type Declared = (files: readonly GoCode[]) => GoCode[];

/** The Go package of an envoy module a glue reads and adds its form to. */
type GluePackage = "api" | "docs" | "pmdoc";

/** What a glue's refusal names (Glue `refusal`): the package it read, the names it reads, the text
 *  of each line of the package's files that declares one of them, by name, and those files. */
type Held = {
  readonly directory: string;
  readonly names: readonly string[];
  readonly lines: readonly string[];
  readonly code: readonly GoCode[];
};

/**
 * A glue whose form the declarations of one package of a commit choose (chosenForm): the package
 * it reads (`reads`) and where in it its form goes (`placed`); each name of a declaration its
 * forms are chosen by, with the lines that declare it (`declarations`); each form, by the name
 * it is known by, with its source and the signature of each of those declarations a package it is
 * for declares (`declares`), the others being ones such a package declares none of; and the words
 * of its refusal of a package no one form fits, after the module and the commit (`refusal`).
 */
type Glue = {
  readonly reads: GluePackage;
  readonly placed: string;
  readonly declarations: Readonly<Record<string, Declared>>;
  readonly forms: Readonly<
    Record<string, { readonly source: string; readonly declares: Readonly<Record<string, RegExp>> }>
  >;
  readonly refusal: (held: Held) => string;
};

/** The source of a form of `G`, a glue. */
type SourceOf<G extends Glue> = G["forms"][keyof G["forms"]]["source"];

/** Each line of a package's files whose code `pattern`, a global and multiline one, matches. */
function linesOf(pattern: RegExp): Declared {
  return (files) => files.flatMap((file) => spansOf(pattern, file));
}

/** Each span of `file` whose code `pattern`, a global one, matches. */
function spansOf(pattern: RegExp, { text, code }: GoCode): GoCode[] {
  return [...code.matchAll(pattern)].map(({ index, 0: found }) => ({
    text: text.slice(index, index + found.length),
    code: found,
  }));
}

/** The declaration of the function, or the method, `name` (its receiver's type before a dot),
 *  each found by its `func` line. */
function declaredFunction(name: string): Declared {
  const [owner, method] = name.split(".");
  return linesOf(
    new RegExp(
      method === undefined
        ? `^func ${name}\\(.*$`
        : `^func \\(\\w+ \\*?${owner}\\) ${method}\\(.*$`,
      "gm"
    )
  );
}

/** The declaration of the member `field` of the struct type `owner`, found by its line inside
 *  that type's declaration, trimmed. */
function declaredMember(owner: string, field: string): Declared {
  const body = new RegExp(`^type ${owner} struct \\{([\\s\\S]*?)^\\}`, "gm");
  const line = new RegExp(`^\\s*${field}\\b.*$`, "gm");
  return (files) =>
    files.flatMap(({ text, code }) =>
      [...code.matchAll(body)].flatMap(({ index, 0: struct, 1: held = "" }) => {
        // The type's body ends its declaration, all but the closing brace.
        const start = index + struct.length - held.length - 1;
        return spansOf(line, { text: text.slice(start, start + held.length), code: held }).map(
          (found) => ({ text: found.text.trim(), code: found.code.trim() })
        );
      })
    );
}

/**
 * The name of the form of `glue` that `code`, the Go files (goSources) of the package of `module`,
 * a checkout's envoy module at `commit`, that the glue reads, chooses: the one form whose
 * declarations the code holds, each declared once and as that form's signature of it reads, and
 * none of the glue's other names. A package that declares one of them otherwise, or twice, or a
 * mix no one form is for, throws NoGlueForm in the glue's own words, naming each line it declares
 * them in: a rig error, as a build that fails is, never a form chosen otherwise.
 */
function chosenForm<G extends Glue>(
  glue: G,
  module: string,
  commit: string,
  code: readonly GoCode[]
): keyof G["forms"] & string {
  const table: Glue = glue;
  const held = Object.entries(table.declarations).map(([name, declared]) => ({
    name,
    lines: declared(code),
  }));
  const fits = Object.entries(table.forms).filter(([, { declares }]) =>
    held.every(({ name, lines }) => {
      const signature = declares[name];
      return signature === undefined
        ? lines.length === 0
        : lines.length === 1 && signature.test(lines[0].code);
    })
  );
  if (fits.length === 1) return fits[0][0] as keyof G["forms"] & string;
  throw new NoGlueForm(
    `dispatch-blocks.go does not build against ${module} at ${commit}: ${table.refusal({
      directory: path.join(module, "internal", "dispatch", table.reads),
      names: held.map(({ name }) => name),
      lines: held.flatMap(({ lines }) => lines.map(({ text }) => text)),
      code,
    })}`
  );
}

/** The source of the form of `glue` that `module` at `commit` takes (chosenForm), whose package's
 *  code is `code`. */
function formSource<G extends Glue>(
  glue: G,
  module: string,
  commit: string,
  code: readonly GoCode[]
): SourceOf<G> {
  return glue.forms[chosenForm(glue, module, commit, code)].source as SourceOf<G>;
}

/** The refusal words of a glue whose form is the one whose declarations a package holds by name,
 *  `what` it is called: the names it reads, and each line that declares one, by name. */
function namedRefusal(what: string): Glue["refusal"] {
  return ({ directory, names, lines }) =>
    `no one form of its ${what} matches what ${directory} declares of ${names.join(", ")}: ${lines.join("; ") || "it declares none"}`;
}

/** The glue (scored-runs-contracts.ts PARSER_GLUE_FORMS), the program's call of Dispatch's own
 *  mapping of an error to its answer, `writeHandlerError`, as a commit's api package declares it,
 *  with the request or without it: each form's source holds that call alone
 *  (skillScenariosWriteHandlerError, which dispatch-blocks-api.go's SkillScenariosRefusal calls).
 *  A commit that declares the method in another way takes a form of its own here, the call as
 *  that commit declares it, and never a copy of Dispatch's code. A check records the form by its
 *  name (glueForm). */
const HANDLER_ERROR_GLUE = {
  reads: "api",
  placed: "internal/dispatch/api/skill_scenarios_glue.go",
  declarations: {
    writeHandlerError: linesOf(/^func \(\w+ \*server\) writeHandlerError\(.*$/gm),
  },
  forms: {
    "writeHandlerError(w, r, err)": {
      source: "dispatch-blocks-api-with-request.go",
      declares: {
        writeHandlerError:
          /^func \(\w+ \*server\) writeHandlerError\(\w+ http\.ResponseWriter, \w+ \*http\.Request, \w+ error\)/,
      },
    },
    "writeHandlerError(w, err)": {
      source: "dispatch-blocks-api-without-request.go",
      declares: {
        writeHandlerError:
          /^func \(\w+ \*server\) writeHandlerError\(\w+ http\.ResponseWriter, \w+ error\)/,
      },
    },
  },
  refusal: ({ directory, lines }) =>
    `no one form of its glue (${parserGlue.options.join(", ")}) calls writeHandlerError as ${directory} declares it: ${lines.length === 0 ? "it declares none" : lines.join("; ")}`,
} as const satisfies Glue & { forms: Record<ParserGlue, unknown> };

/**
 * The form of the glue (HANDLER_ERROR_GLUE) whose call `module`, a checkout's envoy module at
 * `commit`, whose api package's code (goSources) is `api`, declares `writeHandlerError` for: the
 * one whose declaration the Go files of its api package hold. A module that declares it in no
 * form's way, or not at all, throws, naming what it declares: a rig error, as a build that fails
 * is, never a form chosen otherwise.
 */
export function glueForm(
  module: string,
  commit: string,
  api: readonly GoCode[] = goSources(apiPackage(module))
): ParserGlue {
  return chosenForm(HANDLER_ERROR_GLUE, module, commit, api);
}

/** Where the docs glue's form goes in an envoy module, beside dispatch-blocks-docs.go. */
const DOCS_GLUE_PLACED = "internal/dispatch/docs/skill_scenarios_glue.go";

/** The functions of Dispatch's docs package that two forms of the docs glue call, the forms for a
 *  commit whose docs package declares them: the steps of a new document's seed and of the most
 *  permissive replacement that read the text alone, and the rule of a check block's own attributes
 *  apart from the database. */
const DOCS_NAMES = [
  "SeedRendering",
  "ReplacementRendering",
  "refuseCICheckText",
  "introducedCIChecks",
] as const;

/** The names of DOCS_NAMES that a docs package declares either as functions of the text alone or
 *  as methods of its Service that take a context, whose spelling searches run within a place the
 *  service holds. */
const SERVICE_RENDERINGS: readonly (typeof DOCS_NAMES)[number][] = [
  "SeedRendering",
  "ReplacementRendering",
];

/** Each form of the docs glue (scored-runs-contracts.ts PARSER_DOCS_GLUE_FORMS), the program's
 *  calls of the steps of a write that read the text alone, which a commit's docs package declares
 *  in one of three ways: its source, which holds those calls alone (SkillScenariosSeed,
 *  SkillScenariosReplacement, skillScenariosReplaceRefusal and skillScenariosCheckText, which
 *  dispatch-blocks-docs.go calls), whether it is a form for a docs package that declares
 *  DOCS_NAMES, every one of them, or for one that declares none of them, and, for one that
 *  declares them, whether it declares SERVICE_RENDERINGS as methods of its Service (`methods`)
 *  rather than as functions. A build takes the form that matches what the module's docs package
 *  declares (docsGlueForm). Only a form that calls refuseCICheckText holds a write to the rule of
 *  a check block's own attributes: in a docs package that declares none of DOCS_NAMES that rule
 *  sits inside refuseCICheckBlocks, which reads the database (dispatch-blocks.ts DispatchBlocks
 *  checksCheckBlocks). */
export const DOCS_GLUE_SOURCES: Readonly<
  Record<ParserDocsGlue, { source: string; declares: boolean; methods: boolean }>
> = {
  "SeedRendering and ReplacementRendering": {
    source: "dispatch-blocks-docs-with-renderings.go",
    declares: true,
    methods: false,
  },
  "SeedRendering and ReplacementRendering of the service": {
    source: "dispatch-blocks-docs-with-service-renderings.go",
    declares: true,
    methods: true,
  },
  "SeedText's and ReplaceText's steps": {
    source: "dispatch-blocks-docs-without-renderings.go",
    declares: false,
    methods: false,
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

/** The source of a form of the role-name glue (ROLE_NAME_GLUE_SOURCES). */
type RoleNameGlue = (typeof ROLE_NAME_GLUE_SOURCES)[keyof typeof ROLE_NAME_GLUE_SOURCES];

/** The role-name glue's form (ROLE_NAME_GLUE_SOURCES) that `declares`, what a module's api and
 *  model packages declare (parserDeclarations), chooses: the one that calls Dispatch's refusal
 *  where it declares `fileUnderRoleNameRefusal`, else the one that refuses nothing. */
export function roleNameGlue(declares: ParserDeclarations): RoleNameGlue {
  return ROLE_NAME_GLUE_SOURCES[declares.fileUnderRoleNameRefusal ? "declared" : "undeclared"];
}

/** Where the upload-precondition glue's form goes in an envoy module, beside
 *  dispatch-blocks-api.go. */
const UPLOAD_PRECONDITION_GLUE_PLACED =
  "internal/dispatch/api/skill_scenarios_upload_precondition.go";

/** Each form of the upload-precondition glue, the program's read of artifactUploadInput's
 *  `precondition` (skillScenariosUploadPrecondition, which SkillScenariosReadUpload calls), by
 *  whether a commit's api package declares that member (`uploadPrecondition`, parserDeclarations):
 *  the member itself where it declares it, else none. */
export const UPLOAD_PRECONDITION_GLUE_SOURCES = {
  declared: "dispatch-blocks-api-with-upload-precondition.go",
  undeclared: "dispatch-blocks-api-without-upload-precondition.go",
} as const;
type UploadPreconditionGlue =
  (typeof UPLOAD_PRECONDITION_GLUE_SOURCES)[keyof typeof UPLOAD_PRECONDITION_GLUE_SOURCES];

/** The upload-precondition glue's form (UPLOAD_PRECONDITION_GLUE_SOURCES) that `declares`, what a
 *  module's api and model packages declare (parserDeclarations), chooses: the one that reads
 *  artifactUploadInput's precondition where it declares that member, else the one that reads none. */
export function uploadPreconditionGlue(declares: ParserDeclarations): UploadPreconditionGlue {
  return UPLOAD_PRECONDITION_GLUE_SOURCES[declares.uploadPrecondition ? "declared" : "undeclared"];
}

/** The version-blocks glue, the program's read of a version's text as GET
 *  /api/v1/artifacts/{id}/versions/{number}?blocks=true reads it (SkillScenariosVersionBlocks,
 *  which dispatch-blocks.go's `version-blocks` calls), by how a commit's docs package declares
 *  VersionBlocks, the function that route calls for blocks=true: for a package that declares it
 *  over a version's markdown (`declared`) or over a version as the versions accessor reads it
 *  (`stored`), its source holds that call alone; for one that declares none, whose route reads no
 *  `blocks` and answers the version as it answers it without one, its source reads nothing and
 *  says so. */
export const VERSION_BLOCKS_GLUE = {
  reads: "docs",
  placed: "internal/dispatch/docs/skill_scenarios_version_blocks.go",
  declarations: { VersionBlocks: linesOf(/^func VersionBlocks\(.*$/gm) },
  forms: {
    declared: {
      source: "dispatch-blocks-docs-with-version-blocks.go",
      declares: {
        VersionBlocks:
          /^func VersionBlocks\(\w+ string\) \(string, \[\]model\.ArtifactBlock, error\)/,
      },
    },
    stored: {
      source: "dispatch-blocks-docs-with-stored-version-blocks.go",
      declares: {
        VersionBlocks:
          /^func VersionBlocks\(\w+ versions\.Stored\) \(string, \[\]model\.ArtifactBlock, error\)/,
      },
    },
    undeclared: { source: "dispatch-blocks-docs-without-version-blocks.go", declares: {} },
  },
  refusal: ({ directory, lines }) =>
    `no form of its version-blocks glue calls VersionBlocks as ${directory} declares it: ${lines.join("; ")}`,
} as const satisfies Glue;

/** The source of a form of the version-blocks glue (VERSION_BLOCKS_GLUE). */
export type VersionBlocksGlue = SourceOf<typeof VERSION_BLOCKS_GLUE>;

/** The form of the version-blocks glue (VERSION_BLOCKS_GLUE) `module` at `commit` takes, whose
 *  docs package's code is `docs`. */
export function versionBlocksGlue(
  module: string,
  commit: string,
  docs: readonly GoCode[] = goSources(docsPackage(module))
): VersionBlocksGlue {
  return formSource(VERSION_BLOCKS_GLUE, module, commit, docs);
}

/** Each line of a docs package's code that declares one of the ask-state glue's names, in the
 *  order the code holds them, which its refusal names. */
const ASK_DECLARATIONS = /^func (?:setAskServerAttributes|keptAskState|servedAskTree)\(.*$/gm;

/** The ask-state glue restores the checkout's stored attributes and, where its text route uses a
 *  different tree, renders that served form through the checkout's own functions: its form for a
 *  docs package that writes the state onto the ask block (`attributes`), and its form for one
 *  that keeps it on the ask's node and serves its text routes an attribute-free tree beside an
 *  asks member (`nodes`). Chosen by declaration, never by a commit's date or by the captured
 *  answer's state. */
export const ASK_GLUE = {
  reads: "docs",
  placed: "internal/dispatch/docs/skill_scenarios_asks.go",
  declarations: {
    setAskServerAttributes: linesOf(/^func setAskServerAttributes\(.*$/gm),
    keptAskState: linesOf(/^func keptAskState\(.*$/gm),
    servedAskTree: linesOf(/^func servedAskTree\(.*$/gm),
  },
  forms: {
    attributes: {
      source: "dispatch-blocks-docs-with-ask-attributes.go",
      declares: {
        setAskServerAttributes:
          /^func setAskServerAttributes\(\w+ \*pmdoc\.Node, \w+ model\.Ask, \w+ string, \w+ bool\) \(changed, answered bool\)/,
      },
    },
    nodes: {
      source: "dispatch-blocks-docs-with-node-asks.go",
      declares: {
        keptAskState: /^func keptAskState\(\w+ model\.Ask, \w+ string\) func\(\*pmdoc\.Node\) bool/,
        servedAskTree: /^func servedAskTree\(\w+ \*pmdoc\.Node, \w+ bool\) \(\*pmdoc\.Node, bool\)/,
      },
    },
  },
  refusal: ({ directory, code }) => {
    const declarations = linesOf(ASK_DECLARATIONS)(code)
      .map(({ text }) => text)
      .join("; ");
    return `no one form of its ask-state glue matches what ${directory} declares: ${declarations || "it declares none"}`;
  },
} as const satisfies Glue;

/** The source of a form of the ask-state glue (ASK_GLUE). */
type AskGlue = SourceOf<typeof ASK_GLUE>;

/** The form of the ask-state glue (ASK_GLUE) `module` at `commit` takes, whose docs package's code
 *  is `docs`. */
export function askGlue(
  module: string,
  commit: string,
  docs: readonly GoCode[] = goSources(docsPackage(module))
): AskGlue {
  return formSource(ASK_GLUE, module, commit, docs);
}

/** The signature of validateWrittenAskBlocks, which two forms of the written-ask glue call. */
const VALIDATE_WRITTEN_ASK_BLOCKS = /^func validateWrittenAskBlocks\(\w+ \*pmdoc\.Node\) error/;

/** The written-ask glue, the rules a commit's docs package holds a written text's ask blocks to:
 *  dispatch-blocks-docs-with-written-ask-reads.go calls readWrittenAskBlockStrictly for an upload's
 *  changed ask blocks, validateWrittenAskBlocks for a seed's and askRefusalInstead in place of a
 *  replacement's parse refusal; dispatch-blocks-docs-with-written-ask-blocks.go, for a package
 *  that declares validateWrittenAskBlocks alone, calls readAskBlockStrictly and
 *  validateWrittenAskBlocks; dispatch-blocks-docs-with-ask-content-errors.go, for one that
 *  declares none, calls pmdoc.AskContentError for both. The last two leave out the ask refusal in
 *  place of the parse's, which such a package does not make. */
export const WRITTEN_ASK_GLUE = {
  reads: "docs",
  placed: "internal/dispatch/docs/skill_scenarios_written_asks.go",
  declarations: {
    readWrittenAskBlockStrictly: declaredFunction("readWrittenAskBlockStrictly"),
    validateWrittenAskBlocks: declaredFunction("validateWrittenAskBlocks"),
    askRefusalInstead: declaredFunction("askRefusalInstead"),
  },
  forms: {
    reads: {
      source: "dispatch-blocks-docs-with-written-ask-reads.go",
      declares: {
        readWrittenAskBlockStrictly: /^func readWrittenAskBlockStrictly\(\w+ \*pmdoc\.Node\) error/,
        validateWrittenAskBlocks: VALIDATE_WRITTEN_ASK_BLOCKS,
        askRefusalInstead: /^func askRefusalInstead\(\w+ string, \w+ error\) error/,
      },
    },
    blocks: {
      source: "dispatch-blocks-docs-with-written-ask-blocks.go",
      declares: { validateWrittenAskBlocks: VALIDATE_WRITTEN_ASK_BLOCKS },
    },
    contentErrors: { source: "dispatch-blocks-docs-with-ask-content-errors.go", declares: {} },
  },
  refusal: namedRefusal("written-ask glue"),
} as const satisfies Glue;

/** The declaration of refuseCICheckBlocks, in either of the two signatures it was declared with. */
const REFUSE_CI_CHECK_BLOCKS =
  /^func refuseCICheckBlocks\(\w+ context\.Context, \w+ pgx\.Tx, \w+ string, (?:\w+, \w+ \*pmdoc\.Node|\w+ \[\]introducedCICheck)\) error/;

/** The declaration of adviseRemovedPreconditionBlock every commit that declares it holds. */
const ADVISE_REMOVED_PRECONDITION_BLOCK =
  /^func adviseRemovedPreconditionBlock\(\w+ \*batchTree, \w+ \[\]model\.EditOp, \w+ error\) error/;

/** The layout glue, a commit's docs package's render of the text an upload stores, its refusal of
 *  an edit's precondition, and whether its writes hold a check block's own attributes to a rule
 *  at all (refuseCICheckBlocks, in either of the two signatures it was declared with):
 *  dispatch-blocks-docs-with-layout.go calls renderTreeWithLayout and
 *  adviseRemovedPreconditionBlock and says the rule is held;
 *  dispatch-blocks-docs-with-searched-layout.go does the same for a package that declares
 *  renderTreeWithLayout as a method of writeSearches, whose spelling searches run within a place
 *  the document service holds; dispatch-blocks-docs-without-layout.go, for a package that declares
 *  none of them, calls renderTree and leaves out the advice on a precondition's block the document
 *  no longer holds and the rule, which such a package neither gives nor makes (dispatch-blocks.ts
 *  DispatchParser holdsCheckBlockRule). */
export const LAYOUT_GLUE = {
  reads: "docs",
  placed: "internal/dispatch/docs/skill_scenarios_layout.go",
  declarations: {
    renderTreeWithLayout: declaredFunction("renderTreeWithLayout"),
    "writeSearches.renderTreeWithLayout": declaredFunction("writeSearches.renderTreeWithLayout"),
    adviseRemovedPreconditionBlock: declaredFunction("adviseRemovedPreconditionBlock"),
    refuseCICheckBlocks: declaredFunction("refuseCICheckBlocks"),
  },
  forms: {
    declared: {
      source: "dispatch-blocks-docs-with-layout.go",
      declares: {
        renderTreeWithLayout:
          /^func renderTreeWithLayout\(\w+ \*pmdoc\.Node\) \(string, \[\]pmdoc\.BlockOffset, \*pmdoc\.Layout, error\)/,
        adviseRemovedPreconditionBlock: ADVISE_REMOVED_PRECONDITION_BLOCK,
        refuseCICheckBlocks: REFUSE_CI_CHECK_BLOCKS,
      },
    },
    searched: {
      source: "dispatch-blocks-docs-with-searched-layout.go",
      declares: {
        "writeSearches.renderTreeWithLayout":
          /^func \(\w+ writeSearches\) renderTreeWithLayout\(\w+ \*pmdoc\.Node\) \(string, \[\]pmdoc\.BlockOffset, \*pmdoc\.Layout, error\)/,
        adviseRemovedPreconditionBlock: ADVISE_REMOVED_PRECONDITION_BLOCK,
        refuseCICheckBlocks: REFUSE_CI_CHECK_BLOCKS,
      },
    },
    undeclared: { source: "dispatch-blocks-docs-without-layout.go", declares: {} },
  },
  refusal: namedRefusal("layout glue"),
} as const satisfies Glue;

/** The declaration of editBatch.readBack that takes the written node and its rendering. */
const RENDERED_READ_BACK =
  /^func \(\w+ editBatch\) readBack\(\w+ \*pmdoc\.Node, \w+ string, \w+ \[\]pmdoc\.BlockOffset\) string/;

/** The read-back glue delegates to the docs package's declared readBack API: either a valid
 * document, or its node with the exact rendering and offsets finishBatch supplies, rendered by
 * documentRenderingValidWithLayout or, where the package declares it, through the write's searches
 * (writeSearches.documentRendering). A package with neither readBack nor Written omits the
 * read-back, as its edit route does. */
export const READ_BACK_GLUE = {
  reads: "docs",
  placed: "internal/dispatch/docs/skill_scenarios_read_back.go",
  declarations: {
    "editBatch.readBack": declaredFunction("editBatch.readBack"),
    "EditOutcome.Written": declaredMember("EditOutcome", "Written"),
    "writeSearches.documentRendering": declaredFunction("writeSearches.documentRendering"),
  },
  forms: {
    declared: {
      source: "dispatch-blocks-docs-with-read-back.go",
      declares: {
        "editBatch.readBack":
          /^func \(\w+ editBatch\) readBack\(\w+ pmdoc\.ValidDocument\) \(string, error\)/,
        "EditOutcome.Written": /^Written\s+string\b/,
      },
    },
    rendered: {
      source: "dispatch-blocks-docs-with-rendered-read-back.go",
      declares: {
        "editBatch.readBack": RENDERED_READ_BACK,
        "EditOutcome.Written": /^Written\s+string\b/,
      },
    },
    searched: {
      source: "dispatch-blocks-docs-with-searched-read-back.go",
      declares: {
        "editBatch.readBack": RENDERED_READ_BACK,
        "EditOutcome.Written": /^Written\s+string\b/,
        "writeSearches.documentRendering":
          /^func \(\w+ writeSearches\) documentRendering\(\w+ pmdoc\.ValidDocument\) \(string, \[\]pmdoc\.BlockOffset, \*pmdoc\.Layout, error\)/,
      },
    },
    undeclared: { source: "dispatch-blocks-docs-without-read-back.go", declares: {} },
  },
  refusal: namedRefusal("read-back glue"),
} as const satisfies Glue;

/** The schema glue, a commit's install of the block schema a case's bundle holds:
 *  dispatch-blocks-pmdoc-with-install.go calls pmdoc's Install;
 *  dispatch-blocks-pmdoc-without-install.go, for a pmdoc package that declares none, leaves out
 *  the install, since such a commit reads by the schema its build embeds and installs none. */
export const SCHEMA_GLUE = {
  reads: "pmdoc",
  placed: "internal/dispatch/pmdoc/skill_scenarios_install.go",
  declarations: { Install: declaredFunction("Install") },
  forms: {
    declared: {
      source: "dispatch-blocks-pmdoc-with-install.go",
      declares: { Install: /^func Install\(\w+ BlockSchema\) error/ },
    },
    undeclared: { source: "dispatch-blocks-pmdoc-without-install.go", declares: {} },
  },
  refusal: namedRefusal("schema glue"),
} as const satisfies Glue;

/** The input types the input glue reads, each a write route's whose input a commit's api package
 *  may name or leave to a type its handler declares inside itself. */
const INPUT_TYPES = [
  "createIssueInput",
  "updateIssueInput",
  "claimIssueInput",
  "actorInput",
  "approvalRequestInput",
  "editArtifactInput",
] as const;

/** The input glue, a commit's read of those routes' bodies:
 *  dispatch-blocks-api-with-input-types.go reads each into the route's own type with decodeJSON;
 *  dispatch-blocks-api-without-input-types.go, for an api package that declares none of
 *  INPUT_TYPES, reads each with decodeJSON into a map of its members and an edit's `ops` and
 *  `precondition` from theirs, and leaves out the refusals the handler's own type makes, of a
 *  member it does not declare and of a member whose value it cannot hold, which no function of
 *  such a commit exposes: each answer it gives says so (`untyped`). */
export const INPUT_GLUE = {
  reads: "api",
  placed: "internal/dispatch/api/skill_scenarios_inputs.go",
  // Each type found by its `type` line.
  declarations: Object.fromEntries(
    INPUT_TYPES.map((name) => [name, linesOf(new RegExp(`^type ${name}\\b.*$`, "gm"))])
  ),
  forms: {
    declared: {
      source: "dispatch-blocks-api-with-input-types.go",
      declares: Object.fromEntries(
        INPUT_TYPES.map((name) => [name, new RegExp(`^type ${name} struct \\{`)])
      ),
    },
    undeclared: { source: "dispatch-blocks-api-without-input-types.go", declares: {} },
  },
  refusal: namedRefusal("input glue"),
} as const satisfies Glue;

/** The JSON-body glue, a commit's read of an edit's body: dispatch-blocks-api-with-json-body.go
 *  calls decodeJSONBody and replaceFieldsRefusal; dispatch-blocks-api-without-json-body.go, for an
 *  api package that declares neither, calls decodeJSON and leaves out the refusal of a replace op
 *  by the members its body names, which such a commit does not make. */
export const JSON_BODY_GLUE = {
  reads: "api",
  placed: "internal/dispatch/api/skill_scenarios_json_body.go",
  declarations: {
    decodeJSONBody: declaredFunction("decodeJSONBody"),
    replaceFieldsRefusal: declaredFunction("replaceFieldsRefusal"),
  },
  forms: {
    declared: {
      source: "dispatch-blocks-api-with-json-body.go",
      declares: {
        decodeJSONBody: /^func decodeJSONBody\(\w+ \*http\.Request, \w+ any\) \(\[\]byte, error\)/,
        replaceFieldsRefusal:
          /^func replaceFieldsRefusal\(\w+ \[\]model\.EditOp, \w+ \[\]byte\) error/,
      },
    },
    undeclared: { source: "dispatch-blocks-api-without-json-body.go", declares: {} },
  },
  refusal: namedRefusal("JSON-body glue"),
} as const satisfies Glue;

/** The blank-upload glue, a commit's refusals of an upload with no content:
 *  dispatch-blocks-api-with-blank-refusals.go calls createRoleNameRefusal and
 *  blankWriteToADocumentThatExists; dispatch-blocks-api-without-blank-refusals.go, for an api
 *  package that declares neither, refuses nothing, since such a commit refuses an inline upload
 *  with no content in its handler before either and makes neither refusal. */
export const BLANK_UPLOAD_GLUE = {
  reads: "api",
  placed: "internal/dispatch/api/skill_scenarios_blank_uploads.go",
  declarations: {
    createRoleNameRefusal: declaredFunction("createRoleNameRefusal"),
    blankWriteToADocumentThatExists: declaredFunction("blankWriteToADocumentThatExists"),
  },
  forms: {
    declared: {
      source: "dispatch-blocks-api-with-blank-refusals.go",
      declares: {
        createRoleNameRefusal: /^func createRoleNameRefusal\(\w+, \w+, \w+ string\) error/,
        blankWriteToADocumentThatExists:
          /^func blankWriteToADocumentThatExists\(\w+ string, \w+ model\.Artifact\) error/,
      },
    },
    undeclared: { source: "dispatch-blocks-api-without-blank-refusals.go", declares: {} },
  },
  refusal: namedRefusal("blank-upload glue"),
} as const satisfies Glue;

/** The document-text glue, a commit's refusal of the text an upload would store as a markdown
 *  document, which SkillScenariosReadUpload asks once artifactKind has read the upload:
 *  dispatch-blocks-api-with-document-text.go calls documentTextRefusal;
 *  dispatch-blocks-api-without-document-text.go, for an api package that declares none, answers
 *  whether that handler's condition holds, so SkillScenariosReadUpload calls the handler for its
 *  own refusal. documentTextRefusal is generic, so its `func` line is found by its name alone,
 *  which its type parameters follow (not declaredFunction). */
export const DOCUMENT_TEXT_GLUE = {
  reads: "api",
  placed: "internal/dispatch/api/skill_scenarios_document_text.go",
  declarations: { documentTextRefusal: linesOf(/^func documentTextRefusal\b.*$/gm) },
  forms: {
    declared: {
      source: "dispatch-blocks-api-with-document-text.go",
      declares: {
        documentTextRefusal:
          /^func documentTextRefusal\[(\w+) string \| \[\]byte\]\(\w+ \1, \w+ bool\) error/,
      },
    },
    undeclared: { source: "dispatch-blocks-api-without-document-text.go", declares: {} },
  },
  refusal: namedRefusal("document-text glue"),
} as const satisfies Glue;

/** The block-id glue, the program's read and write of a node's block id
 *  (pmdoc.SkillScenariosBlockID and SkillScenariosSetBlockID, which dispatch-blocks.go and
 *  dispatch-blocks-docs.go call), by how a commit's pmdoc package declares Attrs:
 *  dispatch-blocks-pmdoc-with-attribute-map.go, for a package that declares it as
 *  map[string]any, reads and writes the string it maps BlockIDAttr to;
 *  dispatch-blocks-pmdoc-with-attribute-struct.go, for one that declares it as a struct and
 *  declares Node.ID and Node.SetID, which read and replace the block id it holds, calls them. */
export const BLOCK_ID_GLUE = {
  reads: "pmdoc",
  placed: "internal/dispatch/pmdoc/skill_scenarios_block_ids.go",
  declarations: {
    Attrs: linesOf(/^type Attrs\b.*$/gm),
    "Node.ID": declaredFunction("Node.ID"),
    "Node.SetID": declaredFunction("Node.SetID"),
  },
  forms: {
    map: {
      source: "dispatch-blocks-pmdoc-with-attribute-map.go",
      declares: { Attrs: /^type Attrs map\[string\]any\b/ },
    },
    struct: {
      source: "dispatch-blocks-pmdoc-with-attribute-struct.go",
      declares: {
        Attrs: /^type Attrs struct \{/,
        "Node.ID": /^func \(\w+ \*Node\) ID\(\) string/,
        "Node.SetID": /^func \(\w+ \*Node\) SetID\(\w+ string\)/,
      },
    },
  },
  refusal: namedRefusal("block-id glue"),
} as const satisfies Glue;

/** The fork-copy glue, the program's copy of a held tree into the empty fork it marks a quote on
 *  (pmdoc.SkillScenariosForkCopy, which dispatch-blocks-docs-anchor.go's SkillScenariosAnchor
 *  calls), by whether a commit's pmdoc package declares UpdateHolding:
 *  dispatch-blocks-pmdoc-with-update-holding.go, for a package that declares it, calls it with the
 *  held tree as both the tree it writes and the tree the write starts from: the copy sets nothing
 *  the held tree does not hold, so it keeps a stored element or value the build reads but cannot
 *  write yet; dispatch-blocks-pmdoc-without-update-holding.go, for one that declares none, calls
 *  Update, that package's one write of a tree into a fragment. */
export const FORK_COPY_GLUE = {
  reads: "pmdoc",
  placed: "internal/dispatch/pmdoc/skill_scenarios_fork_copy.go",
  declarations: { UpdateHolding: declaredFunction("UpdateHolding") },
  forms: {
    declared: {
      source: "dispatch-blocks-pmdoc-with-update-holding.go",
      declares: {
        UpdateHolding:
          /^func UpdateHolding\(\w+ \*crdt\.Transaction, \w+ \*crdt\.YXmlFragment, \w+, \w+ \*Node\) error/,
      },
    },
    undeclared: { source: "dispatch-blocks-pmdoc-without-update-holding.go", declares: {} },
  },
  refusal: namedRefusal("fork-copy glue"),
} as const satisfies Glue;

/** The coverage glue, a commit's docs package's hold of an edit's block guard to the blocks its
 *  batch requires and what its edit's outcome holds of the blocks the guard left unnamed
 *  (skillScenariosCoverage and skillScenariosUnguarded, which dispatch-blocks-docs.go's
 *  skillScenariosEdit calls): dispatch-blocks-docs-with-unguarded-blocks.go, for a package whose
 *  requirePreconditionCoverage answers those blocks beside its refusal and whose EditOutcome
 *  holds them (UnguardedBlocks), puts what it answers on the outcome, as that commit's ApplyOps
 *  does, and dispatch-blocks-docs-with-searched-coverage.go does the same for a package whose
 *  requirePreconditionCoverage first takes the write's searches (writeSearches), which run within
 *  a place the document service holds; dispatch-blocks-docs-without-unguarded-blocks.go, for one
 *  whose batch-tree call answers its refusal alone, and dispatch-blocks-docs-with-node-coverage.go,
 *  for the older three-argument node-tree call, leave the outcome unchanged and answer no
 *  unguarded member. */
export const COVERAGE_GLUE = {
  reads: "docs",
  placed: "internal/dispatch/docs/skill_scenarios_coverage.go",
  declarations: {
    requirePreconditionCoverage: declaredFunction("requirePreconditionCoverage"),
    "EditOutcome.UnguardedBlocks": declaredMember("EditOutcome", "UnguardedBlocks"),
  },
  forms: {
    unguarded: {
      source: "dispatch-blocks-docs-with-unguarded-blocks.go",
      declares: {
        requirePreconditionCoverage:
          /^func requirePreconditionCoverage\(\w+ \*batchTree, \w+ \[\]model\.EditOp, \w+ model\.EditPrecondition, \w+ string\) \(\w+ \[\]model\.EditBlockPrecondition, \w+ error\)/,
        "EditOutcome.UnguardedBlocks": /^UnguardedBlocks\s+\[\]model\.EditBlockPrecondition\b/,
      },
    },
    searched: {
      source: "dispatch-blocks-docs-with-searched-coverage.go",
      declares: {
        requirePreconditionCoverage:
          /^func requirePreconditionCoverage\(\w+ writeSearches, \w+ \*batchTree, \w+ \[\]model\.EditOp, \w+ model\.EditPrecondition, \w+ string\) \(\w+ \[\]model\.EditBlockPrecondition, \w+ error\)/,
        "EditOutcome.UnguardedBlocks": /^UnguardedBlocks\s+\[\]model\.EditBlockPrecondition\b/,
      },
    },
    refusalOnly: {
      source: "dispatch-blocks-docs-without-unguarded-blocks.go",
      declares: {
        requirePreconditionCoverage:
          /^func requirePreconditionCoverage\(\w+ \*batchTree, \w+ \[\]model\.EditOp, \w+ model\.EditPrecondition, \w+ string\) error/,
      },
    },
    nodeTree: {
      source: "dispatch-blocks-docs-with-node-coverage.go",
      declares: {
        requirePreconditionCoverage:
          /^func requirePreconditionCoverage\(\w+ \*pmdoc\.Node, \w+ \[\]model\.EditOp, \w+ model\.EditPrecondition\) error\s*\{/,
      },
    },
  },
  refusal: namedRefusal("coverage glue"),
} as const satisfies Glue;

/** The searches glue, a commit's docs package's render of a tree, its parse of an upload's text over
 *  the live document, its stamp of an edit's ask blocks and its apply of an edit's batch, which
 *  dispatch-blocks-docs.go calls (skillScenariosRenderTree, skillScenariosParseWrittenReplacing,
 *  skillScenariosStampAskBlockIDs and skillScenariosApplyBatch):
 *  dispatch-blocks-docs-with-searches.go, for a package that declares renderTree as a method of
 *  writeSearches, whose spelling searches run within a place the document service holds, calls
 *  each through a service's searches; dispatch-blocks-docs-without-searches.go, for one that
 *  declares none, calls each as a function of its inputs alone. */
export const SEARCHES_GLUE = {
  reads: "docs",
  placed: "internal/dispatch/docs/skill_scenarios_searches.go",
  declarations: { "writeSearches.renderTree": declaredFunction("writeSearches.renderTree") },
  forms: {
    searched: {
      source: "dispatch-blocks-docs-with-searches.go",
      declares: {
        "writeSearches.renderTree":
          /^func \(\w+ writeSearches\) renderTree\(\w+ \*pmdoc\.Node\) \(string, error\)/,
      },
    },
    unsearched: { source: "dispatch-blocks-docs-without-searches.go", declares: {} },
  },
  refusal: namedRefusal("searches glue"),
} as const satisfies Glue;

/** The source of a form of each declared glue. */
type WrittenAskGlue = SourceOf<typeof WRITTEN_ASK_GLUE>;
type LayoutGlue = SourceOf<typeof LAYOUT_GLUE>;
type ReadBackGlue = SourceOf<typeof READ_BACK_GLUE>;
type SchemaGlue = SourceOf<typeof SCHEMA_GLUE>;
type InputGlue = SourceOf<typeof INPUT_GLUE>;
type JsonBodyGlue = SourceOf<typeof JSON_BODY_GLUE>;
type BlankUploadGlue = SourceOf<typeof BLANK_UPLOAD_GLUE>;
type DocumentTextGlue = SourceOf<typeof DOCUMENT_TEXT_GLUE>;
type BlockIdGlue = SourceOf<typeof BLOCK_ID_GLUE>;
type ForkCopyGlue = SourceOf<typeof FORK_COPY_GLUE>;
type CoverageGlue = SourceOf<typeof COVERAGE_GLUE>;
type SearchesGlue = SourceOf<typeof SEARCHES_GLUE>;

/** The form of the written-ask glue (WRITTEN_ASK_GLUE) `module` at `commit` takes, whose docs
 *  package's code is `docs`. */
export function writtenAskGlue(
  module: string,
  commit: string,
  docs: readonly GoCode[] = goSources(docsPackage(module))
): WrittenAskGlue {
  return formSource(WRITTEN_ASK_GLUE, module, commit, docs);
}

/** The form of the layout glue (LAYOUT_GLUE) `module` at `commit` takes, whose docs package's code
 *  is `docs`. */
export function layoutGlue(
  module: string,
  commit: string,
  docs: readonly GoCode[] = goSources(docsPackage(module))
): LayoutGlue {
  return formSource(LAYOUT_GLUE, module, commit, docs);
}

/** The form of the read-back glue (READ_BACK_GLUE) `module` at `commit` takes, whose docs
 *  package's code is `docs`. */
export function readBackGlue(
  module: string,
  commit: string,
  docs: readonly GoCode[] = goSources(docsPackage(module))
): ReadBackGlue {
  return formSource(READ_BACK_GLUE, module, commit, docs);
}

/** The form of the schema glue (SCHEMA_GLUE) `module` at `commit` takes, whose pmdoc package's
 *  code is `pmdoc`. */
export function schemaGlue(
  module: string,
  commit: string,
  pmdoc: readonly GoCode[] = goSources(pmdocPackage(module))
): SchemaGlue {
  return formSource(SCHEMA_GLUE, module, commit, pmdoc);
}

/** The form of the input glue (INPUT_GLUE) `module` at `commit` takes, whose api package's code is
 *  `api`. */
export function inputGlue(
  module: string,
  commit: string,
  api: readonly GoCode[] = goSources(apiPackage(module))
): InputGlue {
  return formSource(INPUT_GLUE, module, commit, api);
}

/** The form of the JSON-body glue (JSON_BODY_GLUE) `module` at `commit` takes, whose api package's
 *  code is `api`. */
export function jsonBodyGlue(
  module: string,
  commit: string,
  api: readonly GoCode[] = goSources(apiPackage(module))
): JsonBodyGlue {
  return formSource(JSON_BODY_GLUE, module, commit, api);
}

/** The form of the blank-upload glue (BLANK_UPLOAD_GLUE) `module` at `commit` takes, whose api
 *  package's code is `api`. */
export function blankUploadGlue(
  module: string,
  commit: string,
  api: readonly GoCode[] = goSources(apiPackage(module))
): BlankUploadGlue {
  return formSource(BLANK_UPLOAD_GLUE, module, commit, api);
}

/** The form of the document-text glue (DOCUMENT_TEXT_GLUE) `module` at `commit` takes, whose api
 *  package's code is `api`. */
export function documentTextGlue(
  module: string,
  commit: string,
  api: readonly GoCode[] = goSources(apiPackage(module))
): DocumentTextGlue {
  return formSource(DOCUMENT_TEXT_GLUE, module, commit, api);
}

/** The form of the block-id glue (BLOCK_ID_GLUE) `module` at `commit` takes, whose pmdoc
 *  package's code is `pmdoc`. */
export function blockIdGlue(
  module: string,
  commit: string,
  pmdoc: readonly GoCode[] = goSources(pmdocPackage(module))
): BlockIdGlue {
  return formSource(BLOCK_ID_GLUE, module, commit, pmdoc);
}

/** The form of the fork-copy glue (FORK_COPY_GLUE) `module` at `commit` takes, whose pmdoc
 *  package's code is `pmdoc`. */
export function forkCopyGlue(
  module: string,
  commit: string,
  pmdoc: readonly GoCode[] = goSources(pmdocPackage(module))
): ForkCopyGlue {
  return formSource(FORK_COPY_GLUE, module, commit, pmdoc);
}

/** The form of the coverage glue (COVERAGE_GLUE) `module` at `commit` takes, whose docs package's
 *  code is `docs`. */
export function coverageGlue(
  module: string,
  commit: string,
  docs: readonly GoCode[] = goSources(docsPackage(module))
): CoverageGlue {
  return formSource(COVERAGE_GLUE, module, commit, docs);
}

/** The form of the searches glue (SEARCHES_GLUE) `module` at `commit` takes, whose docs package's
 *  code is `docs`. */
export function searchesGlue(
  module: string,
  commit: string,
  docs: readonly GoCode[] = goSources(docsPackage(module))
): SearchesGlue {
  return formSource(SEARCHES_GLUE, module, commit, docs);
}

/** Every glue the one chooser holds (chosenForm), each of whose forms a build may add where its
 *  `placed` says. */
const CHOSEN_GLUES: readonly Glue[] = [
  HANDLER_ERROR_GLUE,
  VERSION_BLOCKS_GLUE,
  ASK_GLUE,
  WRITTEN_ASK_GLUE,
  LAYOUT_GLUE,
  READ_BACK_GLUE,
  SCHEMA_GLUE,
  INPUT_GLUE,
  JSON_BODY_GLUE,
  BLANK_UPLOAD_GLUE,
  DOCUMENT_TEXT_GLUE,
  BLOCK_ID_GLUE,
  FORK_COPY_GLUE,
  COVERAGE_GLUE,
  SEARCHES_GLUE,
];

/** The form of each of the parser's glues a checkout's declarations choose (selectParserBuild):
 *  the glue's and the docs glue's by name (parserGlue, parserDocsGlue), every other by its
 *  source. */
export type ParserBuildForms = {
  glue: ParserGlue;
  docsGlue: ParserDocsGlue;
  versionBlocksGlue: VersionBlocksGlue;
  roleNameGlue: RoleNameGlue;
  uploadPreconditionGlue: UploadPreconditionGlue;
  askGlue: AskGlue;
  writtenAskGlue: WrittenAskGlue;
  layoutGlue: LayoutGlue;
  readBackGlue: ReadBackGlue;
  schemaGlue: SchemaGlue;
  inputGlue: InputGlue;
  jsonBodyGlue: JsonBodyGlue;
  blankUploadGlue: BlankUploadGlue;
  documentTextGlue: DocumentTextGlue;
  blockIdGlue: BlockIdGlue;
  forkCopyGlue: ForkCopyGlue;
  coverageGlue: CoverageGlue;
  searchesGlue: SearchesGlue;
};

/** What a build of the parser in one checkout takes (selectParserBuild): the form of each glue,
 *  and what the checkout's api and model packages declare, which the build stamps into the
 *  program. */
export type ParserBuildSelection = {
  readonly forms: ParserBuildForms;
  readonly declares: ParserDeclarations;
};

/** The Go files (goSources) of each package of a module the chosen glues read. */
type GlueCode = Readonly<Record<GluePackage, readonly GoCode[]>>;

/**
 * The one selector of the parser's glues: what `module`, a checkout's envoy module at `commit`,
 * takes for a build (ParserBuildSelection), reading its api, docs, pmdoc and model packages' code
 * once each. It returns every selected form, or throws NoGlueForm when unsupported or ambiguous
 * declarations match no one form (glueForm, docsGlueForm, versionBlocksGlue, askGlue and each
 * declared glue's selector). That is a rig error, never a form chosen otherwise.
 */
export function selectParserBuild(module: string, commit: string): ParserBuildSelection {
  const code: GlueCode = {
    api: goSources(apiPackage(module)),
    docs: goSources(docsPackage(module)),
    pmdoc: goSources(pmdocPackage(module)),
  };
  const declares = declarationsOf(module, code.api);
  return {
    forms: {
      glue: glueForm(module, commit, code.api),
      docsGlue: docsGlueForm(module, commit, code.docs),
      versionBlocksGlue: versionBlocksGlue(module, commit, code.docs),
      roleNameGlue: roleNameGlue(declares),
      uploadPreconditionGlue: uploadPreconditionGlue(declares),
      askGlue: askGlue(module, commit, code.docs),
      writtenAskGlue: writtenAskGlue(module, commit, code.docs),
      layoutGlue: layoutGlue(module, commit, code.docs),
      readBackGlue: readBackGlue(module, commit, code.docs),
      schemaGlue: schemaGlue(module, commit, code.pmdoc),
      inputGlue: inputGlue(module, commit, code.api),
      jsonBodyGlue: jsonBodyGlue(module, commit, code.api),
      blankUploadGlue: blankUploadGlue(module, commit, code.api),
      documentTextGlue: documentTextGlue(module, commit, code.api),
      blockIdGlue: blockIdGlue(module, commit, code.pmdoc),
      forkCopyGlue: forkCopyGlue(module, commit, code.pmdoc),
      coverageGlue: coverageGlue(module, commit, code.docs),
      searchesGlue: searchesGlue(module, commit, code.docs),
    },
    declares,
  };
}

/** What a build of the program in `module` adds to its overlay (`go build -overlay`), by the path
 *  it places each file at: the program's sources (SOURCES) and the source of each form of `forms`,
 *  each where its glue places it. */
export function parserOverlay(module: string, forms: ParserBuildForms): Record<string, string> {
  const placed = (at: string, source: string): [string, string] => [
    path.join(module, at),
    path.join(import.meta.dir, source),
  ];
  return Object.fromEntries([
    ...SOURCES.map(([at, source]) => placed(at, source)),
    placed(HANDLER_ERROR_GLUE.placed, HANDLER_ERROR_GLUE.forms[forms.glue].source),
    placed(DOCS_GLUE_PLACED, DOCS_GLUE_SOURCES[forms.docsGlue].source),
    placed(VERSION_BLOCKS_GLUE.placed, forms.versionBlocksGlue),
    placed(ROLE_NAME_GLUE_PLACED, forms.roleNameGlue),
    placed(UPLOAD_PRECONDITION_GLUE_PLACED, forms.uploadPreconditionGlue),
    placed(ASK_GLUE.placed, forms.askGlue),
    placed(WRITTEN_ASK_GLUE.placed, forms.writtenAskGlue),
    placed(LAYOUT_GLUE.placed, forms.layoutGlue),
    placed(READ_BACK_GLUE.placed, forms.readBackGlue),
    placed(SCHEMA_GLUE.placed, forms.schemaGlue),
    placed(INPUT_GLUE.placed, forms.inputGlue),
    placed(JSON_BODY_GLUE.placed, forms.jsonBodyGlue),
    placed(BLANK_UPLOAD_GLUE.placed, forms.blankUploadGlue),
    placed(DOCUMENT_TEXT_GLUE.placed, forms.documentTextGlue),
    placed(BLOCK_ID_GLUE.placed, forms.blockIdGlue),
    placed(FORK_COPY_GLUE.placed, forms.forkCopyGlue),
    placed(COVERAGE_GLUE.placed, forms.coverageGlue),
    placed(SEARCHES_GLUE.placed, forms.searchesGlue),
  ]);
}

/** The paths of the program's sources in this checkout: SOURCES, and each form of its docs glue,
 *  of its role-name and upload-precondition glues and of each glue the one chooser holds
 *  (CHOSEN_GLUES). */
export const SOURCE_FILES = [
  ...SOURCES.map(([, source]) => source),
  ...Object.values(DOCS_GLUE_SOURCES).map(({ source }) => source),
  ...Object.values(ROLE_NAME_GLUE_SOURCES),
  ...Object.values(UPLOAD_PRECONDITION_GLUE_SOURCES),
  ...CHOSEN_GLUES.flatMap((glue) => Object.values(glue.forms).map(({ source }) => source)),
].map((source) => path.join(import.meta.dir, source));

/** The api package of `module`, a checkout's envoy module. */
function apiPackage(module: string): string {
  return path.join(module, "internal", "dispatch", "api");
}

/** The docs package of `module`, a checkout's envoy module. */
function docsPackage(module: string): string {
  return path.join(module, "internal", "dispatch", "docs");
}

/** The pmdoc package of `module`, a checkout's envoy module. */
function pmdocPackage(module: string): string {
  return path.join(module, "internal", "dispatch", "pmdoc");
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

/** A Go string, rune or raw string literal. */
const GO_LITERAL = /"(?:\\[\s\S]|[^"\\])*"|'(?:\\[\s\S]|[^'\\])*'|`[^`]*`/g;

/** A Go line or block comment. */
const GO_COMMENT = /\/\/[^\n]*|\/\*[\s\S]*?\*\//;

/** A Go literal or comment, a literal first, so the marks of a comment inside a literal stay in
 *  it. */
const GO_LITERAL_OR_COMMENT = new RegExp(`${GO_LITERAL.source}|${GO_COMMENT.source}`, "g");

/** `part`, Go code, with every character but a newline blanked, so each line keeps its place. */
function blanked(part: string): string {
  return part.replace(/[^\n]/g, " ");
}

/** Each non-test Go file of `directory`, with comments and literals blanked for declaration
 *  scans and the original text kept for diagnostics and the SQL statement choice. */
function goSources(directory: string): GoCode[] {
  return entriesOf(directory)
    .filter((file) => file.endsWith(".go") && !file.endsWith("_test.go"))
    .map((file) => {
      const text = readFileSync(path.join(directory, file), "utf8");
      return { text, code: text.replace(GO_LITERAL_OR_COMMENT, blanked) };
    });
}

/** Whether one of `sources`, Go files of one package, declares the function `name`. */
function declaresFunction(sources: readonly GoCode[], name: string): boolean {
  return sources.some(({ code }) => new RegExp(`^func ${name}\\(`, "m").test(code));
}

/** Whether one of `sources`, Go files of one package, declares `name` as a method of `owner`. */
function declaresMethod(sources: readonly GoCode[], owner: string, name: string): boolean {
  return sources.some(({ code }) =>
    new RegExp(`^func \\(\\w+ \\*?${owner}\\) ${name}\\(`, "m").test(code)
  );
}

/**
 * The form of the docs glue (DOCS_GLUE_SOURCES) that `module`, a checkout's envoy module at
 * `commit`, whose docs package's code (goSources) is `docs`, takes: for a docs package whose Go
 * files declare every one of DOCS_NAMES, the form that calls SERVICE_RENDERINGS as they declare
 * them, as functions or as methods of its Service, and the one for a docs package that declares
 * none where they declare none. A module that declares some of them and not the others, or one of
 * SERVICE_RENDERINGS as a function and the other as a method, matches no form and throws
 * NoGlueForm, naming what it declares: a rig error, as a build that fails is, never a form chosen
 * otherwise.
 */
export function docsGlueForm(
  module: string,
  commit: string,
  docs: readonly GoCode[] = goSources(docsPackage(module))
): ParserDocsGlue {
  const functions = DOCS_NAMES.filter((name) => declaresFunction(docs, name));
  const methods = SERVICE_RENDERINGS.filter((name) => declaresMethod(docs, "Service", name));
  const forms = parserDocsGlue.options.filter((form) => {
    const { declares, methods: called } = DOCS_GLUE_SOURCES[form];
    const asMethods = called ? SERVICE_RENDERINGS : [];
    const asFunctions = declares ? DOCS_NAMES.filter((name) => !asMethods.includes(name)) : [];
    return (
      functions.length === asFunctions.length &&
      asFunctions.every((name) => functions.includes(name)) &&
      methods.length === asMethods.length
    );
  });
  const [form] = forms;
  if (form === undefined || forms.length > 1) {
    const declared = [...functions, ...methods.map((name) => `Service.${name}`)];
    const missing = DOCS_NAMES.filter(
      (name) => !functions.includes(name) && !methods.includes(name)
    );
    throw new NoGlueForm(
      `dispatch-blocks.go does not build against ${module} at ${commit}: no one form of its docs glue (${parserDocsGlue.options.join(", ")}) matches what ${docsPackage(module)} declares of ${DOCS_NAMES.join(", ")}: ${declared.join(", ")}${missing.length === 0 ? "" : `, and not ${missing.join(", ")}`}`
    );
  }
  return form;
}

/** storeArtifact's statement that makes a file or an image at a role's slug that role's document,
 *  by a Markdown upload over it (api/artifacts.go): no function of Dispatch's holds that
 *  conversion, so its statement is what a read of the api package finds it by. */
const ROLE_FILE_CONVERSION = /update artifacts set kind = 'doc', role = /;

/** The code shape of uploadArtifactFor's file-precondition refusal. Find the branch in code
 *  with literals blanked, then read its own comparison, not a branch quoted inside a literal. */
const FILE_PRECONDITION_REFUSAL =
  /if\s+kind\s*!=\s*\{\s*\w+\.writeHandlerError\([^;{}]*&docs\.ErrInvalidPrecondition\s*\{/g;

/** What the api package of `module`, a checkout's envoy module, declares, read from its Go files
 *  and never from a test's: Dispatch's refusal of a file under a role document's name
 *  (`fileUnderRoleNameRefusal`), which chooses the role-name glue's form (ROLE_NAME_GLUE_SOURCES),
 *  its check of who writes an issue's spec (`refuseSpecWriter`), its conversion of a file or
 *  an image at a role's slug into that role's document (ROLE_FILE_CONVERSION), and its refusal of a
 *  file or image upload naming a precondition (FILE_PRECONDITION_REFUSAL). The model package's
 *  Version fields decide whether file versions carry tokens, and ArtifactApproval's CarriesVersion
 *  field whether approval answers name carry versions; artifactUploadInput's precondition field
 *  decides whether uploads read a precondition. */
export function parserDeclarations(module: string): ParserDeclarations {
  return declarationsOf(module, goSources(apiPackage(module)));
}

/** Whether the Dispatch of `module`, a checkout's envoy module, reads the `referenced_by_count`
 *  of `GET /api/v1/issues/{key}`: its api package's own Go files, never a test's, declare
 *  `issueReadCountsBacklinks` (api/issue_queries.go), which answers `none` with a null count and
 *  refuses another value. A Dispatch whose api package declares none ignores the member and
 *  counts, as envoy-client's `DispatchClient.getIssue` says (dispatch-replay.ts issueReadForm). */
export function issueReadCounts(module: string): boolean {
  return declaresFunction(goSources(apiPackage(module)), "issueReadCountsBacklinks");
}

/** parserDeclarations of `module`, whose api package's files (goSources) are `api`. */
function declarationsOf(module: string, api: readonly GoCode[]): ParserDeclarations {
  const model = goSources(path.join(module, "internal", "dispatch", "model"));
  // Only the SQL choice reads a view with literals kept; declaration scans use code alone.
  const sql = api.map(({ text }) =>
    text.replace(GO_LITERAL_OR_COMMENT, (part) =>
      part.startsWith("//") || part.startsWith("/*") ? blanked(part) : part
    )
  );
  return {
    fileUnderRoleNameRefusal: declaresFunction(api, "fileUnderRoleNameRefusal"),
    specWriter: declaresFunction(api, "refuseSpecWriter"),
    roleFileConversion: sql.some((source) => ROLE_FILE_CONVERSION.test(source)),
    filePreconditionRefusal: api.some((file) =>
      spansOf(FILE_PRECONDITION_REFUSAL, file).some(({ text }) =>
        /^if\s+kind\s*!=\s*"doc"\s*\{/.test(text)
      )
    ),
    fileVersionTokens: declaredMember(
      "Version",
      "Token"
    )(model).some(({ code }) => /^Token\s+\*string\b/.test(code)),
    uploadPrecondition: declaredMember("artifactUploadInput", "precondition")(api).length !== 0,
    approvalCarriesVersion:
      declaredMember("ArtifactApproval", "CarriesVersion")(model).length !== 0,
  };
}
