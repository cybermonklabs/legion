/** The parser program's sources and the glue forms a checkout's Go declarations choose: the glue,
 *  the docs glue, the version-blocks, role-name and ask-state glues, and the declared glues
 *  (DECLARED_GLUES) a selector reads by signature (declaredForm). */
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
export const SOURCES = [
  ["cmd/dispatch-blocks/main.go", "dispatch-blocks.go"],
  ["internal/dispatch/docs/skill_scenarios_blocks.go", "dispatch-blocks-docs.go"],
  ["internal/dispatch/docs/skill_scenarios_anchor.go", "dispatch-blocks-docs-anchor.go"],
  ["internal/dispatch/api/skill_scenarios_blocks.go", "dispatch-blocks-api.go"],
  ["internal/dispatch/routes/skill_scenarios_blocks.go", "dispatch-blocks-routes.go"],
] as const;

/** Where the glue's form goes in an envoy module, beside dispatch-blocks-api.go. */
export const GLUE_PLACED = "internal/dispatch/api/skill_scenarios_glue.go";

/** Each form of the glue (scored-runs-contracts.ts PARSER_GLUE_FORMS), the program's call of
 *  Dispatch's own mapping of an error to its answer, `writeHandlerError`, as a commit's api
 *  package declares it: its source, which holds that call alone (skillScenariosWriteHandlerError,
 *  which dispatch-blocks-api.go's SkillScenariosRefusal calls), and the declaration it calls. A
 *  build takes the form whose declaration the module holds (glueForm); a commit that declares the
 *  method in another way takes a form of its own here, the call as that commit declares it, and
 *  never a copy of Dispatch's code. */
export const GLUE_SOURCES: Readonly<Record<ParserGlue, { source: string; declaration: RegExp }>> = {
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
export const DOCS_GLUE_PLACED = "internal/dispatch/docs/skill_scenarios_glue.go";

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
 *  database (dispatch-blocks.ts DispatchParser checksCheckBlocks). */
export const DOCS_GLUE_SOURCES: Readonly<
  Record<ParserDocsGlue, { source: string; declares: boolean }>
> = {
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
export const ROLE_NAME_GLUE_PLACED = "internal/dispatch/api/skill_scenarios_role_name.go";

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
export type RoleNameGlue = (typeof ROLE_NAME_GLUE_SOURCES)[keyof typeof ROLE_NAME_GLUE_SOURCES];

/** The role-name glue's form (ROLE_NAME_GLUE_SOURCES) that `declares`, what a module's api and
 *  model packages declare (parserDeclarations), chooses: the one that calls Dispatch's refusal
 *  where it declares `fileUnderRoleNameRefusal`, else the one that refuses nothing. */
export function roleNameGlue(declares: ParserDeclarations): RoleNameGlue {
  return ROLE_NAME_GLUE_SOURCES[declares.fileUnderRoleNameRefusal ? "declared" : "undeclared"];
}

/** Where the version-blocks glue's form goes in an envoy module, beside dispatch-blocks-docs.go. */
export const VERSION_BLOCKS_GLUE_PLACED =
  "internal/dispatch/docs/skill_scenarios_version_blocks.go";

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

/** The source of a form of the version-blocks glue (VERSION_BLOCKS_GLUE_SOURCES). */
export type VersionBlocksGlue =
  (typeof VERSION_BLOCKS_GLUE_SOURCES)[keyof typeof VERSION_BLOCKS_GLUE_SOURCES]["source"];

/** Each declaration of `VersionBlocks` a Go file holds, as a line of it. */
const VERSION_BLOCKS = /^func VersionBlocks\(.*$/gm;

/**
 * The source of the version-blocks glue's form (VERSION_BLOCKS_GLUE_SOURCES) that `module`, a
 * checkout's envoy module at `commit`, whose docs package's code (goSources) is `docs`, takes: the
 * one that calls VersionBlocks where the Go files of its docs package declare it once, as the
 * form's declaration matches, and the one that reads nothing where they declare none. A module
 * that declares it in another way throws, naming what it declares: a rig error, as a build that
 * fails is, never a form chosen otherwise.
 */
export function versionBlocksGlue(
  module: string,
  commit: string,
  docs: readonly string[] = goSources(docsPackage(module))
): VersionBlocksGlue {
  const declared = docs.flatMap((source) => source.match(VERSION_BLOCKS) ?? []);
  const [only] = declared;
  if (only === undefined) return VERSION_BLOCKS_GLUE_SOURCES.undeclared.source;
  if (declared.length === 1 && VERSION_BLOCKS_GLUE_SOURCES.declared.declaration.test(only))
    return VERSION_BLOCKS_GLUE_SOURCES.declared.source;
  throw new Error(
    `dispatch-blocks.go does not build against ${module} at ${commit}: no form of its version-blocks glue calls VersionBlocks as ${docsPackage(module)} declares it: ${declared.join("; ")}`
  );
}

/** The ask-state glue restores the checkout's stored attributes and, where its text route uses
 *  a different tree, renders that served form through the checkout's own functions. */
export const ASK_GLUE_PLACED = "internal/dispatch/docs/skill_scenarios_asks.go";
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

/** The source of a form of the ask-state glue (ASK_GLUE_SOURCES). */
export type AskGlue = (typeof ASK_GLUE_SOURCES)[keyof typeof ASK_GLUE_SOURCES]["source"];

/** The source of the ask-state glue's form (ASK_GLUE_SOURCES) whose declarations `docs`, the code
 *  (goSources) of the docs package of `module` at `commit`, all hold, where one form alone
 *  matches. Selects a call by its declaration, never by a commit's date or by the captured
 *  answer's state. */
export function askGlue(
  module: string,
  commit: string,
  docs: readonly string[] = goSources(docsPackage(module))
): AskGlue {
  const declared = docs.flatMap(
    (source) =>
      source.match(/^func (?:setAskServerAttributes|keptAskState|servedAskTree)\(.*$/gm) ?? []
  );
  const forms = Object.values(ASK_GLUE_SOURCES).filter(({ declarations }) =>
    declarations.every((declaration) => declared.some((line) => declaration.test(line)))
  );
  const [form] = forms;
  if (form !== undefined && forms.length === 1) return form.source;
  throw new Error(
    `dispatch-blocks.go does not build against ${module} at ${commit}: no one form of its ask-state glue matches what ${docsPackage(module)} declares: ${declared.join("; ") || "it declares none"}`
  );
}

/** A declaration a declared glue's selector reads: its name, each line of a package's code
 *  (goSources) that declares it, and the signature a form that calls it calls it with. */
type Declaration = {
  readonly name: string;
  readonly lines: (code: readonly string[]) => string[];
  readonly signature: RegExp;
};

/** The declaration of the function, or the method, `name` (its receiver's type before a dot),
 *  each found by its `func` line. */
function declaredFunction(name: string, signature: RegExp): Declaration {
  const line = new RegExp(`^func (?:\\([^)]*\\) )?${name.split(".").at(-1)}\\(.*$`, "gm");
  return { name, lines: (code) => code.flatMap((source) => source.match(line) ?? []), signature };
}

/** The declaration of the struct type `name`, found by its `type` line. */
function declaredStruct(name: string): Declaration {
  const line = new RegExp(`^type ${name}\\b.*$`, "gm");
  return {
    name,
    lines: (code) => code.flatMap((source) => source.match(line) ?? []),
    signature: new RegExp(`^type ${name} struct \\{`),
  };
}

/** The declaration of the member `field` of the struct type `owner`, found by its line inside
 *  that type's declaration, trimmed. */
function declaredMember(owner: string, field: string, signature: RegExp): Declaration {
  const body = new RegExp(`^type ${owner} struct \\{([\\s\\S]*?)^\\}`, "gm");
  const line = new RegExp(`^\\s*${field}\\b.*$`, "gm");
  return {
    name: `${owner}.${field}`,
    lines: (code) =>
      code.flatMap((source) =>
        [...source.matchAll(body)].flatMap(([, held]) =>
          (held?.match(line) ?? []).map((found) => found.trim())
        )
      ),
    signature,
  };
}

/** The Go package of an envoy module a declared glue reads and adds its form to. */
type GluePackage = "api" | "docs" | "pmdoc";

/** A glue whose form the declarations of one package of a commit's choose (declaredForm): what it
 *  is called, the package (`reads`) and where in it its form goes (`placed`), the declarations it
 *  reads, and each form's source with the names of those declarations a package it is for
 *  declares, each as its signature reads: it declares none of the others. */
type DeclaredGlue = {
  readonly what: string;
  readonly reads: GluePackage;
  readonly placed: string;
  readonly declarations: readonly Declaration[];
  readonly forms: Readonly<
    Record<string, { readonly source: string; readonly declares: readonly string[] }>
  >;
};

/** The source of a form of `G`, a declared glue. */
type FormOf<G extends DeclaredGlue> = G["forms"][keyof G["forms"]]["source"];

/** The written-ask glue, the rules a commit's docs package holds a written text's ask blocks to:
 *  dispatch-blocks-docs-with-written-ask-reads.go calls readWrittenAskBlockStrictly for an upload's
 *  changed ask blocks, validateWrittenAskBlocks for a seed's and askRefusalInstead in place of a
 *  replacement's parse refusal; dispatch-blocks-docs-with-written-ask-blocks.go, for a package
 *  that declares validateWrittenAskBlocks alone, calls readAskBlockStrictly and
 *  validateWrittenAskBlocks; dispatch-blocks-docs-with-ask-content-errors.go, for one that
 *  declares none, calls pmdoc.AskContentError for both. The last two leave out the ask refusal in
 *  place of the parse's, which such a package does not make. */
export const WRITTEN_ASK_GLUE = {
  what: "written-ask glue",
  reads: "docs",
  placed: "internal/dispatch/docs/skill_scenarios_written_asks.go",
  declarations: [
    declaredFunction(
      "readWrittenAskBlockStrictly",
      /^func readWrittenAskBlockStrictly\(\w+ \*pmdoc\.Node\) error/
    ),
    declaredFunction(
      "validateWrittenAskBlocks",
      /^func validateWrittenAskBlocks\(\w+ \*pmdoc\.Node\) error/
    ),
    declaredFunction("askRefusalInstead", /^func askRefusalInstead\(\w+ string, \w+ error\) error/),
  ],
  forms: {
    reads: {
      source: "dispatch-blocks-docs-with-written-ask-reads.go",
      declares: ["readWrittenAskBlockStrictly", "validateWrittenAskBlocks", "askRefusalInstead"],
    },
    blocks: {
      source: "dispatch-blocks-docs-with-written-ask-blocks.go",
      declares: ["validateWrittenAskBlocks"],
    },
    contentErrors: { source: "dispatch-blocks-docs-with-ask-content-errors.go", declares: [] },
  },
} as const satisfies DeclaredGlue;

/** The layout glue, a commit's docs package's render of the text an upload stores, its refusal of
 *  an edit's precondition, and whether its writes hold a check block's own attributes to a rule
 *  at all (refuseCICheckBlocks, in either of the two signatures it was declared with):
 *  dispatch-blocks-docs-with-layout.go calls renderTreeWithLayout and
 *  adviseRemovedPreconditionBlock and says the rule is held;
 *  dispatch-blocks-docs-without-layout.go, for a package that declares none of the three, calls
 *  renderTree and leaves out the advice on a precondition's block the document no longer holds
 *  and the rule, which such a package neither gives nor makes (DispatchParser
 *  holdsCheckBlockRule). */
export const LAYOUT_GLUE = {
  what: "layout glue",
  reads: "docs",
  placed: "internal/dispatch/docs/skill_scenarios_layout.go",
  declarations: [
    declaredFunction(
      "renderTreeWithLayout",
      /^func renderTreeWithLayout\(\w+ \*pmdoc\.Node\) \(string, \[\]pmdoc\.BlockOffset, \*pmdoc\.Layout, error\)/
    ),
    declaredFunction(
      "adviseRemovedPreconditionBlock",
      /^func adviseRemovedPreconditionBlock\(\w+ \*batchTree, \w+ \[\]model\.EditOp, \w+ error\) error/
    ),
    declaredFunction(
      "refuseCICheckBlocks",
      /^func refuseCICheckBlocks\(\w+ context\.Context, \w+ pgx\.Tx, \w+ string, (?:\w+, \w+ \*pmdoc\.Node|\w+ \[\]introducedCICheck)\) error/
    ),
  ],
  forms: {
    declared: {
      source: "dispatch-blocks-docs-with-layout.go",
      declares: ["renderTreeWithLayout", "adviseRemovedPreconditionBlock", "refuseCICheckBlocks"],
    },
    undeclared: { source: "dispatch-blocks-docs-without-layout.go", declares: [] },
  },
} as const satisfies DeclaredGlue;

/** The read-back glue, what a commit's docs package reads back of an edit that changed the
 *  document and its edit route answers as `written`: dispatch-blocks-docs-with-read-back.go calls
 *  editBatch.readBack and answers EditOutcome.Written; dispatch-blocks-docs-without-read-back.go,
 *  for a package that declares neither, leaves out the read-back and the member, which such a
 *  commit neither reads nor answers. */
export const READ_BACK_GLUE = {
  what: "read-back glue",
  reads: "docs",
  placed: "internal/dispatch/docs/skill_scenarios_read_back.go",
  declarations: [
    declaredFunction(
      "editBatch.readBack",
      /^func \(\w+ editBatch\) readBack\(\w+ pmdoc\.ValidDocument\) \(string, error\)/
    ),
    declaredMember("EditOutcome", "Written", /^Written\s+string\b/),
  ],
  forms: {
    declared: {
      source: "dispatch-blocks-docs-with-read-back.go",
      declares: ["editBatch.readBack", "EditOutcome.Written"],
    },
    undeclared: { source: "dispatch-blocks-docs-without-read-back.go", declares: [] },
  },
} as const satisfies DeclaredGlue;

/** The schema glue, a commit's install of the block schema a case's bundle holds:
 *  dispatch-blocks-pmdoc-with-install.go calls pmdoc's Install;
 *  dispatch-blocks-pmdoc-without-install.go, for a pmdoc package that declares none, leaves out
 *  the install, since such a commit reads by the schema its build embeds and installs none. */
export const SCHEMA_GLUE = {
  what: "schema glue",
  reads: "pmdoc",
  placed: "internal/dispatch/pmdoc/skill_scenarios_install.go",
  declarations: [declaredFunction("Install", /^func Install\(\w+ BlockSchema\) error/)],
  forms: {
    declared: { source: "dispatch-blocks-pmdoc-with-install.go", declares: ["Install"] },
    undeclared: { source: "dispatch-blocks-pmdoc-without-install.go", declares: [] },
  },
} as const satisfies DeclaredGlue;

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
  what: "input glue",
  reads: "api",
  placed: "internal/dispatch/api/skill_scenarios_inputs.go",
  declarations: INPUT_TYPES.map(declaredStruct),
  forms: {
    declared: { source: "dispatch-blocks-api-with-input-types.go", declares: INPUT_TYPES },
    undeclared: { source: "dispatch-blocks-api-without-input-types.go", declares: [] },
  },
} as const satisfies DeclaredGlue;

/** The JSON-body glue, a commit's read of an edit's body: dispatch-blocks-api-with-json-body.go
 *  calls decodeJSONBody and replaceFieldsRefusal; dispatch-blocks-api-without-json-body.go, for an
 *  api package that declares neither, calls decodeJSON and leaves out the refusal of a replace op
 *  by the members its body names, which such a commit does not make. */
export const JSON_BODY_GLUE = {
  what: "JSON-body glue",
  reads: "api",
  placed: "internal/dispatch/api/skill_scenarios_json_body.go",
  declarations: [
    declaredFunction(
      "decodeJSONBody",
      /^func decodeJSONBody\(\w+ \*http\.Request, \w+ any\) \(\[\]byte, error\)/
    ),
    declaredFunction(
      "replaceFieldsRefusal",
      /^func replaceFieldsRefusal\(\w+ \[\]model\.EditOp, \w+ \[\]byte\) error/
    ),
  ],
  forms: {
    declared: {
      source: "dispatch-blocks-api-with-json-body.go",
      declares: ["decodeJSONBody", "replaceFieldsRefusal"],
    },
    undeclared: { source: "dispatch-blocks-api-without-json-body.go", declares: [] },
  },
} as const satisfies DeclaredGlue;

/** The blank-upload glue, a commit's refusals of an upload with no content:
 *  dispatch-blocks-api-with-blank-refusals.go calls createRoleNameRefusal and
 *  blankWriteToADocumentThatExists; dispatch-blocks-api-without-blank-refusals.go, for an api
 *  package that declares neither, refuses nothing, since such a commit refuses an inline upload
 *  with no content in its handler before either and makes neither refusal. */
export const BLANK_UPLOAD_GLUE = {
  what: "blank-upload glue",
  reads: "api",
  placed: "internal/dispatch/api/skill_scenarios_blank_uploads.go",
  declarations: [
    declaredFunction(
      "createRoleNameRefusal",
      /^func createRoleNameRefusal\(\w+, \w+, \w+ string\) error/
    ),
    declaredFunction(
      "blankWriteToADocumentThatExists",
      /^func blankWriteToADocumentThatExists\(\w+ string, \w+ model\.Artifact\) error/
    ),
  ],
  forms: {
    declared: {
      source: "dispatch-blocks-api-with-blank-refusals.go",
      declares: ["createRoleNameRefusal", "blankWriteToADocumentThatExists"],
    },
    undeclared: { source: "dispatch-blocks-api-without-blank-refusals.go", declares: [] },
  },
} as const satisfies DeclaredGlue;

/** The source of a form of each declared glue. */
export type WrittenAskGlue = FormOf<typeof WRITTEN_ASK_GLUE>;
export type LayoutGlue = FormOf<typeof LAYOUT_GLUE>;
export type ReadBackGlue = FormOf<typeof READ_BACK_GLUE>;
export type SchemaGlue = FormOf<typeof SCHEMA_GLUE>;
export type InputGlue = FormOf<typeof INPUT_GLUE>;
export type JsonBodyGlue = FormOf<typeof JSON_BODY_GLUE>;
export type BlankUploadGlue = FormOf<typeof BLANK_UPLOAD_GLUE>;

/** Every declared glue, each of whose forms a build adds where `placed` says (declaredOverlay). */
const DECLARED_GLUES = [
  WRITTEN_ASK_GLUE,
  LAYOUT_GLUE,
  READ_BACK_GLUE,
  SCHEMA_GLUE,
  INPUT_GLUE,
  JSON_BODY_GLUE,
  BLANK_UPLOAD_GLUE,
] as const;

/**
 * The source of the form of `glue` that `code`, the Go code (goSources) of the package of
 * `module`, a checkout's envoy module at `commit`, that the glue reads, chooses: the one whose
 * names are the declarations the code holds, each declared once and as its signature reads, and
 * none of the others. A package that declares one of them otherwise, or twice, or a mix no form
 * is for, throws, naming each line it declares them in: a rig error, as a build that fails is,
 * never a form chosen otherwise.
 */
function declaredForm<G extends DeclaredGlue>(
  glue: G,
  module: string,
  commit: string,
  code: readonly string[]
): FormOf<G> {
  const held = glue.declarations.map((declaration) => ({
    declaration,
    lines: declaration.lines(code),
  }));
  const declared = held.filter(({ lines }) => lines.length > 0);
  const fits = declared.every(
    ({ declaration, lines: [line, ...more] }) =>
      line !== undefined && more.length === 0 && declaration.signature.test(line)
  );
  const names = declared.map(({ declaration }) => declaration.name);
  const form = Object.values(glue.forms).find(
    ({ declares }) =>
      fits && declares.length === names.length && names.every((name) => declares.includes(name))
  );
  if (form !== undefined) return form.source as FormOf<G>;
  throw new Error(
    `dispatch-blocks.go does not build against ${module} at ${commit}: no one form of its ${glue.what} matches what ${path.join(module, "internal", "dispatch", glue.reads)} declares of ${glue.declarations.map(({ name }) => name).join(", ")}: ${held.flatMap(({ lines }) => lines).join("; ") || "it declares none"}`
  );
}

/** The Go code (goSources) of each package of a module the declared glues read. */
export type GlueCode = Readonly<Record<GluePackage, readonly string[]>>;

/** Each declared glue's form `module` at `commit` takes, whose packages' code is `code`, by the
 *  path a build places it at and the path of its source: what a build adds to its overlay. */
export function declaredOverlay(
  module: string,
  commit: string,
  code: GlueCode
): [string, string][] {
  return DECLARED_GLUES.map((glue): [string, string] => [
    path.join(module, glue.placed),
    path.join(import.meta.dir, declaredForm(glue, module, commit, code[glue.reads])),
  ]);
}

/** The form of the written-ask glue (WRITTEN_ASK_GLUE) `module` at `commit` takes, whose docs
 *  package's code is `docs`. */
export function writtenAskGlue(
  module: string,
  commit: string,
  docs: readonly string[] = goSources(docsPackage(module))
): WrittenAskGlue {
  return declaredForm(WRITTEN_ASK_GLUE, module, commit, docs);
}

/** The form of the layout glue (LAYOUT_GLUE) `module` at `commit` takes, whose docs package's code
 *  is `docs`. */
export function layoutGlue(
  module: string,
  commit: string,
  docs: readonly string[] = goSources(docsPackage(module))
): LayoutGlue {
  return declaredForm(LAYOUT_GLUE, module, commit, docs);
}

/** The form of the read-back glue (READ_BACK_GLUE) `module` at `commit` takes, whose docs
 *  package's code is `docs`. */
export function readBackGlue(
  module: string,
  commit: string,
  docs: readonly string[] = goSources(docsPackage(module))
): ReadBackGlue {
  return declaredForm(READ_BACK_GLUE, module, commit, docs);
}

/** The form of the schema glue (SCHEMA_GLUE) `module` at `commit` takes, whose pmdoc package's
 *  code is `pmdoc`. */
export function schemaGlue(
  module: string,
  commit: string,
  pmdoc: readonly string[] = goSources(pmdocPackage(module))
): SchemaGlue {
  return declaredForm(SCHEMA_GLUE, module, commit, pmdoc);
}

/** The form of the input glue (INPUT_GLUE) `module` at `commit` takes, whose api package's code is
 *  `api`. */
export function inputGlue(
  module: string,
  commit: string,
  api: readonly string[] = goSources(apiPackage(module))
): InputGlue {
  return declaredForm(INPUT_GLUE, module, commit, api);
}

/** The form of the JSON-body glue (JSON_BODY_GLUE) `module` at `commit` takes, whose api package's
 *  code is `api`. */
export function jsonBodyGlue(
  module: string,
  commit: string,
  api: readonly string[] = goSources(apiPackage(module))
): JsonBodyGlue {
  return declaredForm(JSON_BODY_GLUE, module, commit, api);
}

/** The form of the blank-upload glue (BLANK_UPLOAD_GLUE) `module` at `commit` takes, whose api
 *  package's code is `api`. */
export function blankUploadGlue(
  module: string,
  commit: string,
  api: readonly string[] = goSources(apiPackage(module))
): BlankUploadGlue {
  return declaredForm(BLANK_UPLOAD_GLUE, module, commit, api);
}

/** The paths of the program's sources in this checkout, each form of its glue, of its docs glue,
 *  of its version-blocks glue, of its role-name glue, of its ask-state glue and of each declared
 *  glue among them. */
export const SOURCE_FILES = [
  ...SOURCES.map(([, source]) => source),
  ...Object.values(GLUE_SOURCES).map(({ source }) => source),
  ...Object.values(DOCS_GLUE_SOURCES).map(({ source }) => source),
  ...Object.values(VERSION_BLOCKS_GLUE_SOURCES).map(({ source }) => source),
  ...Object.values(ROLE_NAME_GLUE_SOURCES),
  ...Object.values(ASK_GLUE_SOURCES).map(({ source }) => source),
  ...DECLARED_GLUES.flatMap((glue) => Object.values(glue.forms).map(({ source }) => source)),
].map((source) => path.join(import.meta.dir, source));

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
export function apiPackage(module: string): string {
  return path.join(module, "internal", "dispatch", "api");
}

/** The docs package of `module`, a checkout's envoy module. */
export function docsPackage(module: string): string {
  return path.join(module, "internal", "dispatch", "docs");
}

/** The pmdoc package of `module`, a checkout's envoy module. */
export function pmdocPackage(module: string): string {
  return path.join(module, "internal", "dispatch", "pmdoc");
}

/** glueForm of `module` at `commit`, whose api package's code (goSources) is `api`. */
export function glueOf(module: string, commit: string, api: readonly string[]): ParserGlue {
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
export function goSources(directory: string): string[] {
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
 * `commit`, whose docs package's code (goSources) is `docs`, takes: the one for a docs package
 * that declares every one of DOCS_NAMES where the Go files of its docs package declare them all,
 * and the one for a docs package that declares none where they declare none. A module that
 * declares some of them and not the others matches no form and throws, naming what it declares: a
 * rig error, as a build that fails is, never a form chosen otherwise.
 */
export function docsGlueForm(
  module: string,
  commit: string,
  docs: readonly string[] = goSources(docsPackage(module))
): ParserDocsGlue {
  const declared = DOCS_NAMES.filter((name) => declaresFunction(docs, name));
  const forms = parserDocsGlue.options.filter(
    (form) => declared.length === (DOCS_GLUE_SOURCES[form].declares ? DOCS_NAMES.length : 0)
  );
  const [form] = forms;
  if (form === undefined || forms.length > 1) {
    throw new Error(
      `dispatch-blocks.go does not build against ${module} at ${commit}: no one form of its docs glue (${parserDocsGlue.options.join(", ")}) matches what ${docsPackage(module)} declares of ${DOCS_NAMES.join(", ")}: ${declared.join(", ")}, and not ${DOCS_NAMES.filter((name) => !declared.includes(name)).join(", ")}`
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
export function declarationsOf(module: string, api: readonly string[]): ParserDeclarations {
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
