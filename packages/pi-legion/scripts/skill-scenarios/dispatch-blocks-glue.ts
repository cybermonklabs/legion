/** The parser program's sources and the glue forms a checkout's Go declarations choose. */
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

/** The paths of the program's sources in this checkout, each form of its glue, of its docs glue,
 *  of its version-blocks glue, of its role-name glue and of its ask-state glue among them. */
export const SOURCE_FILES = [
  ...SOURCES.map(([, source]) => source),
  ...Object.values(GLUE_SOURCES).map(({ source }) => source),
  ...Object.values(DOCS_GLUE_SOURCES).map(({ source }) => source),
  ...Object.values(VERSION_BLOCKS_GLUE_SOURCES).map(({ source }) => source),
  ...Object.values(ROLE_NAME_GLUE_SOURCES),
  ...Object.values(ASK_GLUE_SOURCES).map(({ source }) => source),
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
