import {
  copyFileSync,
  existsSync,
  mkdirSync,
  mkdtempSync,
  readdirSync,
  readFileSync,
  realpathSync,
} from "node:fs";
import path from "node:path";
import { goOutputSync } from "@legion/test-fixtures/go-command";
import { spawnWithin } from "@legion/test-fixtures/row-clock";
import {
  BUILD_ENVIRONMENT,
  environmentOf,
  envoyImportPrefix,
  PROGRAM_ENVIRONMENT,
  templateEnvoyImportPrefix,
} from "./dispatch-blocks-environment";
import {
  type ParserDeclarations,
  type ParserDocsGlue,
  type ParserGlue,
  parserDocsGlue,
  parserGlue,
} from "./scored-runs-contracts";
import { PARSER_BUILD } from "./test-limit";

const SOURCES = [
  ["cmd/dispatch-blocks/main.go", "dispatch-blocks.go"],
  ["internal/dispatch/docs/skill_scenarios_blocks.go", "dispatch-blocks-docs.go"],
  ["internal/dispatch/docs/skill_scenarios_anchor.go", "dispatch-blocks-docs-anchor.go"],
  ["internal/dispatch/api/skill_scenarios_blocks.go", "dispatch-blocks-api.go"],
  ["internal/dispatch/routes/skill_scenarios_blocks.go", "dispatch-blocks-routes.go"],
] as const;

class NoGlueForm extends Error {}

type GoCode = { readonly text: string; readonly code: string };

type Declared = (files: readonly GoCode[]) => GoCode[];

type GluePackage = "api" | "api/core" | "api/documents" | "docs" | "pmdoc";

type Held = {
  readonly directory: string;
  readonly names: readonly string[];
  readonly lines: readonly string[];
  readonly code: readonly GoCode[];
};

type Glue = {
  readonly reads: GluePackage;
  readonly placed: string;
  readonly declarations: Readonly<Record<string, Declared>>;
  readonly forms: Readonly<
    Record<string, { readonly source: string; readonly declares: Readonly<Record<string, RegExp>> }>
  >;
  readonly refusal: (held: Held) => string;
};

type SourceOf<G extends Glue> = G["forms"][keyof G["forms"]]["source"];

function linesOf(pattern: RegExp): Declared {
  return (files) => files.flatMap((file) => spansOf(pattern, file));
}

function spansOf(pattern: RegExp, { text, code }: GoCode): GoCode[] {
  return [...code.matchAll(pattern)].map(({ index, 0: found }) => ({
    text: text.slice(index, index + found.length),
    code: found,
  }));
}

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

/** The packages whose declarations api/core gives a name: its own, and those of the packages below it. */
const CORE_PACKAGES = ["core", "wirekit"];

function inPackage(names: string | readonly string[], declared: Declared): Declared {
  const held = new RegExp(`^package (?:${[names].flat().join("|")})\\b`, "m");
  return (files) => declared(files.filter(({ code }) => held.test(code)));
}

function declaredMember(owner: string, field: string): Declared {
  const body = new RegExp(`^type ${owner} struct \\{([\\s\\S]*?)^\\}`, "gm");
  const line = new RegExp(`^\\s*${field}\\b.*$`, "gm");
  return (files) =>
    files.flatMap(({ text, code }) =>
      [...code.matchAll(body)].flatMap(({ index, 0: struct, 1: held = "" }) => {
        const start = index + struct.length - held.length - 1;
        return spansOf(line, { text: text.slice(start, start + held.length), code: held }).map(
          (found) => ({ text: found.text.trim(), code: found.code.trim() })
        );
      })
    );
}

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

function formSource<G extends Glue>(
  glue: G,
  module: string,
  commit: string,
  code: readonly GoCode[]
): SourceOf<G> {
  return glue.forms[chosenForm(glue, module, commit, code)].source as SourceOf<G>;
}

function namedRefusal(what: string): Glue["refusal"] {
  return ({ directory, names, lines }) =>
    `no one form of its ${what} matches what ${directory} declares of ${names.join(", ")}: ${lines.join("; ") || "it declares none"}`;
}

const SPLIT_HANDLER = "WriteHandlerError(w, r, err)";
const SPLIT_API_SOURCE = "dispatch-blocks-api-split.go";
const SPLIT_CORE_SOURCE = "dispatch-blocks-api-core.go";
const SPLIT_SUBJECT_INPUTS_SOURCE = "dispatch-blocks-api-split-subject-inputs.go";
const SPLIT_SUBJECT_INPUTS_PLACED = "internal/dispatch/api/skill_scenarios_subject_inputs.go";
const SPLIT_KITS_API_SOURCE = "dispatch-blocks-api-split-kits.go";
const SPLIT_DOCUMENTKIT_SOURCE = "dispatch-blocks-api-documentkit.go";
const LEGACY_SERVER_SOURCE = "dispatch-blocks-api-legacy-server.go";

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
} as const satisfies Glue & { forms: Record<Exclude<ParserGlue, typeof SPLIT_HANDLER>, unknown> };

const DOCS_GLUE_PLACED = "internal/dispatch/docs/skill_scenarios_glue.go";

const DOCS_NAMES = [
  "SeedRendering",
  "ReplacementRendering",
  "refuseCICheckText",
  "introducedCIChecks",
] as const;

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

const ROLE_NAME_GLUE_PLACED = "internal/dispatch/api/skill_scenarios_role_name.go";

export const ROLE_NAME_GLUE_SOURCES = {
  declared: "dispatch-blocks-api-with-role-name.go",
  undeclared: "dispatch-blocks-api-without-role-name.go",
} as const;

type RoleNameGlue = (typeof ROLE_NAME_GLUE_SOURCES)[keyof typeof ROLE_NAME_GLUE_SOURCES];

export function roleNameGlue(declares: ParserDeclarations): RoleNameGlue {
  return ROLE_NAME_GLUE_SOURCES[declares.fileUnderRoleNameRefusal ? "declared" : "undeclared"];
}

const UPLOAD_PRECONDITION_GLUE_PLACED =
  "internal/dispatch/api/skill_scenarios_upload_precondition.go";

export const UPLOAD_PRECONDITION_GLUE_SOURCES = {
  declared: "dispatch-blocks-api-with-upload-precondition.go",
  undeclared: "dispatch-blocks-api-without-upload-precondition.go",
} as const;
type UploadPreconditionGlue =
  (typeof UPLOAD_PRECONDITION_GLUE_SOURCES)[keyof typeof UPLOAD_PRECONDITION_GLUE_SOURCES];

export function uploadPreconditionGlue(declares: ParserDeclarations): UploadPreconditionGlue {
  return UPLOAD_PRECONDITION_GLUE_SOURCES[declares.uploadPrecondition ? "declared" : "undeclared"];
}

export const VERSION_BLOCKS_GLUE = {
  reads: "docs",
  placed: "internal/dispatch/docs/skill_scenarios_version_blocks.go",
  declarations: { VersionBlocks: linesOf(/^func VersionBlocks\(.*$/gm) },
  forms: {
    artifact: {
      source: "dispatch-blocks-docs-with-artifact-version-blocks.go",
      declares: {
        VersionBlocks:
          /^func VersionBlocks\(\w+ string, \w+ versions\.Stored\) \(string, \[\]model\.ArtifactBlock, error\)/,
      },
    },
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

export type VersionBlocksGlue = SourceOf<typeof VERSION_BLOCKS_GLUE>;

export function versionBlocksGlue(
  module: string,
  commit: string,
  docs: readonly GoCode[] = goSources(docsPackage(module))
): VersionBlocksGlue {
  return formSource(VERSION_BLOCKS_GLUE, module, commit, docs);
}

const ASK_DECLARATIONS = /^func (?:setAskServerAttributes|keptAskState|servedAskTree)\(.*$/gm;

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
    ownType: {
      source: "dispatch-blocks-docs-with-own-ask-type.go",
      declares: {
        keptAskState: /^func keptAskState\(\w+ asks\.Ask, \w+ string\) func\(\*pmdoc\.Node\) bool/,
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

type AskGlue = SourceOf<typeof ASK_GLUE>;

export function askGlue(
  module: string,
  commit: string,
  docs: readonly GoCode[] = goSources(docsPackage(module))
): AskGlue {
  return formSource(ASK_GLUE, module, commit, docs);
}

const VALIDATE_WRITTEN_ASK_BLOCKS = /^func validateWrittenAskBlocks\(\w+ \*pmdoc\.Node\) error/;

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

export const LAYOUT_GLUE = {
  reads: "docs",
  placed: "internal/dispatch/docs/skill_scenarios_layout.go",
  declarations: {
    renderTreeWithLayout: declaredFunction("renderTreeWithLayout"),
    adviseRemovedPreconditionBlock: declaredFunction("adviseRemovedPreconditionBlock"),
    refuseCICheckBlocks: declaredFunction("refuseCICheckBlocks"),
  },
  forms: {
    declared: {
      source: "dispatch-blocks-docs-with-layout.go",
      declares: {
        renderTreeWithLayout:
          /^func renderTreeWithLayout\(\w+ \*pmdoc\.Node\) \(string, \[\]pmdoc\.BlockOffset, \*pmdoc\.Layout, error\)/,
        adviseRemovedPreconditionBlock:
          /^func adviseRemovedPreconditionBlock\(\w+ \*batchTree, \w+ \[\]model\.EditOp, \w+ error\) error/,
        refuseCICheckBlocks:
          /^func refuseCICheckBlocks\(\w+ context\.Context, \w+ pgx\.Tx, \w+ string, (?:\w+, \w+ \*pmdoc\.Node|(?:\w+ \*pmdoc\.Node, )?\w+ \[\]introducedCICheck)\) error/,
      },
    },
    undeclared: { source: "dispatch-blocks-docs-without-layout.go", declares: {} },
  },
  refusal: namedRefusal("layout glue"),
} as const satisfies Glue;

export const READ_BACK_GLUE = {
  reads: "docs",
  placed: "internal/dispatch/docs/skill_scenarios_read_back.go",
  declarations: {
    "editBatch.readBack": declaredFunction("editBatch.readBack"),
    "EditOutcome.Written": declaredMember("EditOutcome", "Written"),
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
        "editBatch.readBack":
          /^func \(\w+ editBatch\) readBack\(\w+ \*pmdoc\.Node, \w+ string, \w+ \[\]pmdoc\.BlockOffset\) string/,
        "EditOutcome.Written": /^Written\s+string\b/,
      },
    },
    undeclared: { source: "dispatch-blocks-docs-without-read-back.go", declares: {} },
  },
  refusal: namedRefusal("read-back glue"),
} as const satisfies Glue;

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

const INPUT_TYPES = [
  "createIssueInput",
  "updateIssueInput",
  "claimIssueInput",
  "actorInput",
  "approvalRequestInput",
  "editArtifactInput",
] as const;

const ROOT_INPUT_TYPES = ["claimIssueInput", "approvalRequestInput"] as const;
/** ROOT_INPUT_TYPES as the packages under api/ name them once the api package declares none of
 * them, each with the folder under api/ that declares it. */
const SUBJECT_INPUT_TYPES = [
  ["ClaimIssueInput", "issues"],
  ["ApprovalRequestInput", "documents"],
] as const;
const CORE_INPUT_TYPES = [
  "CreateIssueInput",
  "UpdateIssueInput",
  "ActorInput",
  "EditArtifactInput",
  "CreateMessageInput",
  "CommentInput",
] as const;

function inputDeclarations(names: readonly string[]): Record<string, Declared> {
  return Object.fromEntries(
    names.map((name) => [name, linesOf(new RegExp(`^type ${name}\\b.*$`, "gm"))])
  );
}

function inputSignatures(names: readonly string[]): Record<string, RegExp> {
  return Object.fromEntries(
    names.map((name) => [
      name,
      name === "ActorInput"
        ? /^type ActorInput (?:struct\s*\{|= resource\.ActorInput$)/
        : new RegExp(`^type ${name} struct\\s*\\{`),
    ])
  );
}

function inputsOfPackage(
  names: string | readonly string[],
  inputs: readonly string[]
): Record<string, Declared> {
  return Object.fromEntries(
    Object.entries(inputDeclarations(inputs)).map(([input, declared]) => [
      input,
      inPackage(names, declared),
    ])
  );
}

const embeddedCoreServer = declaredMember("server", "\\*core\\.Server");
const writeCoreHandlerError = declaredFunction("Server.WriteHandlerError");

const SPLIT_ROOT_GLUE = {
  reads: "api",
  placed: HANDLER_ERROR_GLUE.placed,
  declarations: {
    ...inputDeclarations([...INPUT_TYPES, "createMessageInput", "commentInput"]),
    "server.*core.Server": embeddedCoreServer,
    writeHandlerError: HANDLER_ERROR_GLUE.declarations.writeHandlerError,
    decodeJSON: declaredFunction("decodeJSON"),
    decodeJSONBody: declaredFunction("decodeJSONBody"),
    replaceFieldsRefusal: declaredFunction("replaceFieldsRefusal"),
  },
  forms: {
    split: {
      source: SPLIT_API_SOURCE,
      declares: {
        ...inputSignatures(ROOT_INPUT_TYPES),
        "server.*core.Server": /^\*core\.Server$/,
      },
    },
    subjectInputs: {
      source: SPLIT_SUBJECT_INPUTS_SOURCE,
      declares: { "server.*core.Server": /^\*core\.Server$/ },
    },
  },
  refusal: namedRefusal("split API input glue"),
} as const satisfies Glue;

const SPLIT_CORE_GLUE = {
  reads: "api/core",
  placed: "internal/dispatch/api/core/skill_scenarios_blocks.go",
  declarations: {
    ...inputDeclarations(CORE_INPUT_TYPES),
    "Server.Deps": declaredMember("Server", "Deps"),
    "Deps.Docs": declaredMember("Deps", "Docs"),
    WriteHandlerError: writeCoreHandlerError,
    DecodeJSON: declaredFunction("DecodeJSON"),
    DecodeJSONBody: declaredFunction("DecodeJSONBody"),
    replaceFieldsRefusal: declaredFunction("replaceFieldsRefusal"),
    fileUnderRoleNameRefusal: declaredFunction("fileUnderRoleNameRefusal"),
    createRoleNameRefusal: declaredFunction("createRoleNameRefusal"),
    blankWriteToADocumentThatExists: declaredFunction("blankWriteToADocumentThatExists"),
    documentTextRefusal: linesOf(/^func documentTextRefusal\b.*$/gm),
    PrepareArtifactUpload: declaredFunction("Server.PrepareArtifactUpload"),
    readPreparedArtifactUpload: declaredFunction("Server.readPreparedArtifactUpload"),
  },
  forms: {
    split: {
      source: SPLIT_CORE_SOURCE,
      declares: {
        ...inputSignatures(CORE_INPUT_TYPES),
        "Server.Deps": /^Deps\s+Deps$/,
        "Deps.Docs": /^Docs\s+docs\.API$/,
        WriteHandlerError:
          /^func \(\w+ \*Server\) WriteHandlerError\(\w+ http\.ResponseWriter, \w+ \*http\.Request, \w+ error\)/,
        DecodeJSON: /^func DecodeJSON\(\w+ \*http\.Request, \w+ any\) error/,
        DecodeJSONBody: /^func DecodeJSONBody\(\w+ \*http\.Request, \w+ any\) \(\[\]byte, error\)/,
        replaceFieldsRefusal:
          /^func replaceFieldsRefusal\(\w+ \[\]model\.EditOp, \w+ \[\]byte\) error/,
        fileUnderRoleNameRefusal:
          /^func fileUnderRoleNameRefusal\(\w+ ArtifactTarget, \w+, \w+ string, \w+ \*model\.Artifact, \w+ string\) error/,
        createRoleNameRefusal: /^func createRoleNameRefusal\(\w+, \w+, \w+ string\) error/,
        blankWriteToADocumentThatExists:
          /^func blankWriteToADocumentThatExists\(\w+ string, \w+ model\.Artifact\) error/,
        documentTextRefusal:
          /^func documentTextRefusal\[(\w+) string \| \[\]byte\]\(\w+ \1, \w+ bool\) error/,
        PrepareArtifactUpload:
          /^func \(\w+ \*Server\) PrepareArtifactUpload\(\w+ http\.ResponseWriter, \w+ \*http\.Request, \w+ \*ArtifactUploadPreparation, \w+ ArtifactUploadMedia\) \{/,
        readPreparedArtifactUpload:
          /^func \(\w+ \*Server\) readPreparedArtifactUpload\(\w+ http\.ResponseWriter, \w+ \*http\.Request, \w+ \*ArtifactUploadPreparation\) \(artifactUploadInput, bool\)/,
      },
    },
  },
  refusal: namedRefusal("split core input glue"),
} as const satisfies Glue;

/** The glue of a checkout whose api/core gave the documents and the issues their own packages: what
 * the root glue SPLIT_KITS_API_SOURCE names, each in the package that declares it. The glue in
 * api/documents and the one in api/core/documentkit open the private functions of their package. */
const SPLIT_KITS_GLUE = {
  reads: "api/documents",
  placed: "internal/dispatch/api/documents/skill_scenarios_blocks.go",
  declarations: {
    "server.*core.Server": inPackage("api", embeddedCoreServer),
    WriteHandlerError: inPackage(CORE_PACKAGES, writeCoreHandlerError),
    DecodeJSON: inPackage(CORE_PACKAGES, declaredFunction("DecodeJSON")),
    DecodeJSONBody: inPackage(CORE_PACKAGES, declaredFunction("DecodeJSONBody")),
    ...inputsOfPackage(CORE_PACKAGES, [
      "UpdateIssueInput",
      "ActorInput",
      "CreateMessageInput",
      "CommentInput",
    ]),
    ...inputsOfPackage("issuekit", ["CreateIssueInput"]),
    ...inputsOfPackage("issues", ["ClaimIssueInput"]),
    ...inputsOfPackage("documentkit", ["EditArtifactInput", "ArtifactUploadInput"]),
    ReplaceFieldsRefusal: inPackage("documentkit", declaredFunction("ReplaceFieldsRefusal")),
    DocumentTextRefusal: inPackage("documentkit", linesOf(/^func DocumentTextRefusal\b.*$/gm)),
    PrepareArtifactUpload: inPackage(
      "documentkit",
      declaredFunction("Server.PrepareArtifactUpload")
    ),
    readPreparedArtifactUpload: inPackage(
      "documents",
      declaredFunction("Server.readPreparedArtifactUpload")
    ),
    FileUnderRoleNameRefusal: inPackage(
      "documentkit",
      declaredFunction("FileUnderRoleNameRefusal")
    ),
    createRoleNameRefusal: inPackage("documentkit", declaredFunction("createRoleNameRefusal")),
    blankWriteToADocumentThatExists: inPackage(
      "documentkit",
      declaredFunction("blankWriteToADocumentThatExists")
    ),
    AnswerMarkdownRoundTrip: inPackage("graph", declaredFunction("Server.AnswerMarkdownRoundTrip")),
    AnswerFileRoundTrip: inPackage("graph", declaredFunction("Server.AnswerFileRoundTrip")),
  },
  forms: {
    kits: {
      source: "dispatch-blocks-api-documents.go",
      declares: {
        "server.*core.Server": /^\*core\.Server$/,
        WriteHandlerError:
          /^func \(\w+ \*Server\) WriteHandlerError\(\w+ http\.ResponseWriter, \w+ \*http\.Request, \w+ error\)/,
        DecodeJSON: /^func DecodeJSON\(\w+ \*http\.Request, \w+ any\) error/,
        DecodeJSONBody: /^func DecodeJSONBody\(\w+ \*http\.Request, \w+ any\) \(\[\]byte, error\)/,
        ...inputSignatures([
          "UpdateIssueInput",
          "ActorInput",
          "CreateMessageInput",
          "CommentInput",
          "CreateIssueInput",
          "ClaimIssueInput",
          "EditArtifactInput",
          "ArtifactUploadInput",
        ]),
        ReplaceFieldsRefusal:
          /^func ReplaceFieldsRefusal\(\w+ \[\]model\.EditOp, \w+ \[\]byte\) error/,
        DocumentTextRefusal:
          /^func DocumentTextRefusal\[(\w+) string \| \[\]byte\]\(\w+ \1, \w+ bool\) error/,
        PrepareArtifactUpload:
          /^func \(\w+ \*Server\) PrepareArtifactUpload\(\w+ http\.ResponseWriter, \w+ \*http\.Request, \w+ \*ArtifactUploadPreparation, \w+ ArtifactUploadMedia\) \{/,
        readPreparedArtifactUpload:
          /^func \(\w+ \*Server\) readPreparedArtifactUpload\(\w+ http\.ResponseWriter, \w+ \*http\.Request, \w+ \*documentkit\.ArtifactUploadPreparation\) \(documentkit\.ArtifactUploadInput, bool\)/,
        FileUnderRoleNameRefusal:
          /^func FileUnderRoleNameRefusal\(\w+ (?:core|sightkit)\.ArtifactTarget, \w+, \w+ string, \w+ \*model\.Artifact, \w+ string\) error/,
        createRoleNameRefusal: /^func createRoleNameRefusal\(\w+, \w+, \w+ string\) error/,
        blankWriteToADocumentThatExists:
          /^func blankWriteToADocumentThatExists\(\w+ string, \w+ model\.Artifact\) error/,
        AnswerMarkdownRoundTrip:
          /^func \(\w+ \*Server\) AnswerMarkdownRoundTrip\(\w+ http\.ResponseWriter, \w+ \*http\.Request, \w+ MarkdownRoundTripInput\)/,
        AnswerFileRoundTrip:
          /^func \(\w+ \*Server\) AnswerFileRoundTrip\(\w+ http\.ResponseWriter, \w+ \*http\.Request, \w+ FileRoundTripInput\)/,
      },
    },
  },
  refusal: namedRefusal("glue of the packages below the split API"),
} as const satisfies Glue;

/** The input of an approval request, which api/documents declares or takes from the package of the
 * approval operations. */
export const APPROVAL_INPUT_GLUE = {
  reads: "api/documents",
  placed: "internal/dispatch/api/documents/skill_scenarios_approval_input.go",
  declarations: {
    "documents.ApprovalRequestInput": inPackage(
      "documents",
      linesOf(/^type ApprovalRequestInput\b.*$/gm)
    ),
    "approvals.ApprovalRequestInput": inPackage(
      "approvals",
      linesOf(/^type ApprovalRequestInput\b.*$/gm)
    ),
  },
  forms: {
    documents: {
      source: "dispatch-blocks-api-documents-with-approval-input.go",
      declares: { "documents.ApprovalRequestInput": /^type ApprovalRequestInput struct\s*\{/ },
    },
    approvals: {
      source: "dispatch-blocks-api-documents-without-approval-input.go",
      declares: { "approvals.ApprovalRequestInput": /^type ApprovalRequestInput struct\s*\{/ },
    },
  },
  refusal: namedRefusal("approval-input glue"),
} as const satisfies Glue;

type SplitInputGlue = SourceOf<typeof SPLIT_ROOT_GLUE> | typeof SPLIT_KITS_API_SOURCE;

function hasSplitApi(root: readonly GoCode[], core: readonly GoCode[]): boolean {
  return embeddedCoreServer(root).length !== 0 || writeCoreHandlerError(core).length !== 0;
}

export function glueForm(
  module: string,
  commit: string,
  api: readonly GoCode[] = goSources(apiPackage(module)),
  core: readonly GoCode[] = goSources(coreApiPackage(module))
): ParserGlue {
  if (!hasSplitApi(api, core)) return chosenForm(HANDLER_ERROR_GLUE, module, commit, api);
  splitInputGlue(module, commit, api, core);
  return SPLIT_HANDLER;
}

/** The split API's input glue: the api package declares ROOT_INPUT_TYPES, or it declares none of
 * them and the packages under api/ declare SUBJECT_INPUT_TYPES, whose aliases the subjectInputs
 * form places, or api/core/documentkit is there and SPLIT_KITS_GLUE holds. */
function splitInputGlue(
  module: string,
  commit: string,
  api: readonly GoCode[],
  core: readonly GoCode[]
): SplitInputGlue {
  const kits = kitSources(module);
  if (kits.length !== 0) {
    chosenForm(SPLIT_KITS_GLUE, module, commit, [...api, ...core, ...kits]);
    return SPLIT_KITS_API_SOURCE;
  }
  chosenForm(SPLIT_CORE_GLUE, module, commit, core);
  const root = chosenForm(SPLIT_ROOT_GLUE, module, commit, api);
  if (root === "subjectInputs") {
    for (const [name, folder] of SUBJECT_INPUT_TYPES) {
      const directory = path.join(apiPackage(module), folder);
      const lines = inputDeclarations([name])[name](goSources(directory));
      if (lines.length !== 1 || !inputSignatures([name])[name].test(lines[0].code)) {
        throw new NoGlueForm(
          `dispatch-blocks.go does not build against ${module} at ${commit}: ${apiPackage(module)} declares none of ${ROOT_INPUT_TYPES.join(", ")}, and ${directory} does not declare ${name} as one struct: ${lines.map(({ text }) => text).join("; ") || "it declares none"}`
        );
      }
    }
  }
  return SPLIT_ROOT_GLUE.forms[root].source;
}

export const INPUT_GLUE = {
  reads: "api",
  placed: "internal/dispatch/api/skill_scenarios_inputs.go",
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

export const ASK_ROUTE_GLUE = {
  reads: "api",
  placed: "internal/dispatch/api/skill_scenarios_ask_routes.go",
  declarations: {
    parseAskListState: inPackage("api", declaredFunction("parseAskListState")),
    anchorBlock: inPackage("api", declaredFunction("server.anchorBlock")),
    ParseAskListState: inPackage("core", declaredFunction("ParseAskListState")),
    AnchorBlock: inPackage("core", declaredFunction("Server.AnchorBlock")),
    ListState: inPackage("routes", declaredFunction("ListState")),
    PositionOf: inPackage("docs", declaredFunction("PositionOf")),
  },
  forms: {
    api: {
      source: "dispatch-blocks-api-with-ask-routes.go",
      declares: {
        parseAskListState: /^func parseAskListState\(\w+ \*http\.Request\) \(string, error\)/,
        anchorBlock:
          /^func \(\w+ \*server\) anchorBlock\(\w+ context\.Context, \w+ \*model\.Anchor\) \(model\.AnchorPosition, error\)/,
      },
    },
    core: {
      source: "dispatch-blocks-api-core-ask-routes.go",
      declares: {
        ParseAskListState: /^func ParseAskListState\(\w+ \*http\.Request\) \(string, error\)/,
        AnchorBlock:
          /^func \(\w+ \*Server\) AnchorBlock\(\w+ context\.Context, \w+ \*model\.Anchor\) \(model\.AnchorPosition, error\)/,
      },
    },
    asks: {
      source: "dispatch-blocks-api-without-ask-routes.go",
      declares: {
        ListState: /^func ListState\(\w+ \*http\.Request\) \(string, error\)/,
        PositionOf:
          /^func PositionOf\(\w+ context\.Context, \w+ API, \w+ \*model\.Anchor, \w+ string, \w+ bool\) \(model\.AnchorPosition, error\)/,
      },
    },
  },
  refusal: namedRefusal("ask-route glue"),
} as const satisfies Glue;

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

export const ADMITTED_CALLER_GLUE = {
  reads: "api",
  placed: "internal/dispatch/api/skill_scenarios_admitted_caller.go",
  declarations: { admittedCallerKey: linesOf(/^type admittedCallerKey\b.*$/gm) },
  forms: {
    declared: {
      source: "dispatch-blocks-api-with-admitted-caller.go",
      declares: { admittedCallerKey: /^type admittedCallerKey struct\{\}/ },
    },
    undeclared: { source: "dispatch-blocks-api-without-admitted-caller.go", declares: {} },
  },
  refusal: namedRefusal("admitted-caller glue"),
} as const satisfies Glue;

export const PREPARED_UPLOAD_GLUE = {
  reads: "api",
  placed: "internal/dispatch/api/skill_scenarios_prepared_upload.go",
  declarations: {
    prepareArtifactUpload: declaredFunction("server.prepareArtifactUpload"),
    readPreparedArtifactUpload: declaredFunction("server.readPreparedArtifactUpload"),
  },
  forms: {
    declared: {
      source: "dispatch-blocks-api-with-prepared-upload.go",
      declares: {
        prepareArtifactUpload:
          /^func \(\w+ \*server\) prepareArtifactUpload\(\w+ http\.ResponseWriter, \w+ \*http\.Request, \w+ \*artifactUploadPreparation, \w+ artifactUploadMedia\) \{/,
        readPreparedArtifactUpload:
          /^func \(\w+ \*server\) readPreparedArtifactUpload\(\w+ http\.ResponseWriter, \w+ \*http\.Request, \w+ \*artifactUploadPreparation\) \(artifactUploadInput, bool\)/,
      },
    },
    undeclared: { source: "dispatch-blocks-api-without-prepared-upload.go", declares: {} },
  },
  refusal: namedRefusal("prepared-upload glue"),
} as const satisfies Glue;

export const UPLOAD_RECOVERY_GLUE = {
  reads: "api/core",
  placed: "internal/dispatch/api/skill_scenarios_upload_recovery.go",
  declarations: { UploadArtifactFor: declaredFunction("Server.UploadArtifactFor") },
  forms: {
    withRecovery: {
      source: "dispatch-blocks-api-with-upload-recovery.go",
      declares: {
        UploadArtifactFor:
          /^func \(\w+ \*Server\) UploadArtifactFor\(\w+ http\.ResponseWriter, \w+ \*http\.Request, \w+ ArtifactTarget, \w+ RecoveryHandle\[UploadRecovery\]\)/,
      },
    },
    withoutRecovery: {
      source: "dispatch-blocks-api-without-upload-recovery.go",
      declares: {
        UploadArtifactFor:
          /^func \(\w+ \*Server\) UploadArtifactFor\(\w+ http\.ResponseWriter, \w+ \*http\.Request, \w+ ArtifactTarget\)/,
      },
    },
    kitsWithRecovery: {
      source: "dispatch-blocks-api-kits-with-upload-recovery.go",
      declares: {
        UploadArtifactFor:
          /^func \(\w+ \*Server\) UploadArtifactFor\(\w+ http\.ResponseWriter, \w+ \*http\.Request, \w+ (?:core|sightkit)\.ArtifactTarget, \w+ core\.RecoveryHandle\[(?:core|wirekit)\.UploadRecovery\]\)/,
      },
    },
    kitsWithoutRecovery: {
      source: "dispatch-blocks-api-kits-without-upload-recovery.go",
      declares: {
        UploadArtifactFor:
          /^func \(\w+ \*Server\) UploadArtifactFor\(\w+ http\.ResponseWriter, \w+ \*http\.Request, \w+ (?:core|sightkit)\.ArtifactTarget\)/,
      },
    },
  },
  refusal: namedRefusal("upload-recovery glue"),
} as const satisfies Glue;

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

export const COVERAGE_GLUE = {
  reads: "docs",
  placed: "internal/dispatch/docs/skill_scenarios_coverage.go",
  declarations: {
    requirePreconditionCoverage: declaredFunction("requirePreconditionCoverage"),
    "EditOutcome.UnguardedBlocks": declaredMember("EditOutcome", "UnguardedBlocks"),
  },
  forms: {
    hashedOnDemand: {
      source: "dispatch-blocks-docs-with-coverage-on-demand.go",
      declares: {
        requirePreconditionCoverage:
          /^func requirePreconditionCoverage\(\w+ \*batchTree, \w+ \[\]model\.EditOp, \w+ model\.EditPrecondition, \w+ stillWorking\) \(\w+ \[\]model\.EditBlockPrecondition, \w+ error\)/,
        "EditOutcome.UnguardedBlocks": /^UnguardedBlocks\s+\[\]model\.EditBlockPrecondition\b/,
      },
    },
    working: {
      source: "dispatch-blocks-docs-with-working-coverage.go",
      declares: {
        requirePreconditionCoverage:
          /^func requirePreconditionCoverage\(\w+ \*batchTree, \w+ \[\]model\.EditOp, \w+ model\.EditPrecondition, \w+ string, \w+ stillWorking\) \(\w+ \[\]model\.EditBlockPrecondition, \w+ error\)/,
        "EditOutcome.UnguardedBlocks": /^UnguardedBlocks\s+\[\]model\.EditBlockPrecondition\b/,
      },
    },
    unguarded: {
      source: "dispatch-blocks-docs-with-unguarded-blocks.go",
      declares: {
        requirePreconditionCoverage:
          /^func requirePreconditionCoverage\(\w+ \*batchTree, \w+ \[\]model\.EditOp, \w+ model\.EditPrecondition, \w+ string\) \(\w+ \[\]model\.EditBlockPrecondition, \w+ error\)/,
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

export const MARK_QUOTE_GLUE = {
  reads: "docs",
  placed: "internal/dispatch/docs/skill_scenarios_mark_quote.go",
  declarations: { markQuoteInTxn: declaredFunction("markQuoteInTxn") },
  forms: {
    near: {
      source: "dispatch-blocks-docs-with-near-mark.go",
      declares: {
        markQuoteInTxn:
          /^func markQuoteInTxn\(\w+ \*crdt\.Transaction, \w+ \*crdt\.YXmlFragment, \w+ \*pmdoc\.Node, \w+ string, \w+, \w+ \*int, \w+ MarkSpec\) \(pmdoc\.Range, error\)/,
      },
    },
    occurrenceOnly: {
      source: "dispatch-blocks-docs-without-near-mark.go",
      declares: {
        markQuoteInTxn:
          /^func markQuoteInTxn\(\w+ \*crdt\.Transaction, \w+ \*crdt\.YXmlFragment, \w+ \*pmdoc\.Node, \w+ string, \w+ \*int, \w+ MarkSpec\) \(pmdoc\.Range, error\)/,
      },
    },
  },
  refusal: namedRefusal("mark-quote glue"),
} as const satisfies Glue;

export const REMOVAL_RULE_GLUE = {
  reads: "docs",
  placed: "internal/dispatch/docs/skill_scenarios_removal_rule.go",
  declarations: {
    refuseUnquotedRemoval: declaredFunction("refuseUnquotedRemoval"),
    applyJudgedBatch: declaredFunction("applyJudgedBatch"),
  },
  forms: {
    declared: {
      source: "dispatch-blocks-docs-with-removal-rule.go",
      declares: {
        refuseUnquotedRemoval:
          /^func refuseUnquotedRemoval\(\w+ \*pmdoc\.Node\) operationValidator\b/,
        applyJudgedBatch:
          /^func applyJudgedBatch\(\w+ \*batchTree, \w+ \[\]model\.EditOp, \w+, \w+ operationValidator, \w+ stillWorking\) \(editBatch, error\)/,
      },
    },
    undeclared: { source: "dispatch-blocks-docs-without-removal-rule.go", declares: {} },
  },
  refusal: namedRefusal("removal-rule glue"),
} as const satisfies Glue;

type WrittenAskGlue = SourceOf<typeof WRITTEN_ASK_GLUE>;
type LayoutGlue = SourceOf<typeof LAYOUT_GLUE>;
type ReadBackGlue = SourceOf<typeof READ_BACK_GLUE>;
type SchemaGlue = SourceOf<typeof SCHEMA_GLUE>;
type InputGlue = SourceOf<typeof INPUT_GLUE>;
type JsonBodyGlue = SourceOf<typeof JSON_BODY_GLUE>;
type BlankUploadGlue = SourceOf<typeof BLANK_UPLOAD_GLUE>;
type AskRouteGlue = SourceOf<typeof ASK_ROUTE_GLUE>;
type DocumentTextGlue = SourceOf<typeof DOCUMENT_TEXT_GLUE>;
type AdmittedCallerGlue = SourceOf<typeof ADMITTED_CALLER_GLUE>;
type PreparedUploadGlue = SourceOf<typeof PREPARED_UPLOAD_GLUE>;
type UploadRecoveryGlue = SourceOf<typeof UPLOAD_RECOVERY_GLUE>;
type ApprovalInputGlue = SourceOf<typeof APPROVAL_INPUT_GLUE>;
type BlockIdGlue = SourceOf<typeof BLOCK_ID_GLUE>;
type ForkCopyGlue = SourceOf<typeof FORK_COPY_GLUE>;
type CoverageGlue = SourceOf<typeof COVERAGE_GLUE>;
type MarkQuoteGlue = SourceOf<typeof MARK_QUOTE_GLUE>;
type RemovalRuleGlue = SourceOf<typeof REMOVAL_RULE_GLUE>;

export function writtenAskGlue(
  module: string,
  commit: string,
  docs: readonly GoCode[] = goSources(docsPackage(module))
): WrittenAskGlue {
  return formSource(WRITTEN_ASK_GLUE, module, commit, docs);
}

export function layoutGlue(
  module: string,
  commit: string,
  docs: readonly GoCode[] = goSources(docsPackage(module))
): LayoutGlue {
  return formSource(LAYOUT_GLUE, module, commit, docs);
}

export function readBackGlue(
  module: string,
  commit: string,
  docs: readonly GoCode[] = goSources(docsPackage(module))
): ReadBackGlue {
  return formSource(READ_BACK_GLUE, module, commit, docs);
}

export function schemaGlue(
  module: string,
  commit: string,
  pmdoc: readonly GoCode[] = goSources(pmdocPackage(module))
): SchemaGlue {
  return formSource(SCHEMA_GLUE, module, commit, pmdoc);
}

export function inputGlue(
  module: string,
  commit: string,
  api: readonly GoCode[] = goSources(apiPackage(module))
): InputGlue {
  return formSource(INPUT_GLUE, module, commit, api);
}

export function jsonBodyGlue(
  module: string,
  commit: string,
  api: readonly GoCode[] = goSources(apiPackage(module))
): JsonBodyGlue {
  return formSource(JSON_BODY_GLUE, module, commit, api);
}

export function blankUploadGlue(
  module: string,
  commit: string,
  api: readonly GoCode[] = goSources(apiPackage(module))
): BlankUploadGlue {
  return formSource(BLANK_UPLOAD_GLUE, module, commit, api);
}

export function askRouteGlue(
  module: string,
  commit: string,
  code: readonly GoCode[]
): AskRouteGlue {
  return formSource(ASK_ROUTE_GLUE, module, commit, code);
}

export function documentTextGlue(
  module: string,
  commit: string,
  api: readonly GoCode[] = goSources(apiPackage(module))
): DocumentTextGlue {
  return formSource(DOCUMENT_TEXT_GLUE, module, commit, api);
}

export function admittedCallerGlue(
  module: string,
  commit: string,
  api: readonly GoCode[] = goSources(apiPackage(module))
): AdmittedCallerGlue {
  return formSource(ADMITTED_CALLER_GLUE, module, commit, api);
}

export function preparedUploadGlue(
  module: string,
  commit: string,
  api: readonly GoCode[] = goSources(apiPackage(module))
): PreparedUploadGlue {
  return formSource(PREPARED_UPLOAD_GLUE, module, commit, api);
}

export function uploadRecoveryGlue(
  module: string,
  commit: string,
  api: readonly GoCode[] = [...goSources(coreApiPackage(module)), ...kitSources(module)]
): UploadRecoveryGlue {
  return formSource(UPLOAD_RECOVERY_GLUE, module, commit, api);
}

export function blockIdGlue(
  module: string,
  commit: string,
  pmdoc: readonly GoCode[] = goSources(pmdocPackage(module))
): BlockIdGlue {
  return formSource(BLOCK_ID_GLUE, module, commit, pmdoc);
}

export function forkCopyGlue(
  module: string,
  commit: string,
  pmdoc: readonly GoCode[] = goSources(pmdocPackage(module))
): ForkCopyGlue {
  return formSource(FORK_COPY_GLUE, module, commit, pmdoc);
}

export function coverageGlue(
  module: string,
  commit: string,
  docs: readonly GoCode[] = goSources(docsPackage(module))
): CoverageGlue {
  return formSource(COVERAGE_GLUE, module, commit, docs);
}

export function markQuoteGlue(
  module: string,
  commit: string,
  docs: readonly GoCode[] = goSources(docsPackage(module))
): MarkQuoteGlue {
  return formSource(MARK_QUOTE_GLUE, module, commit, docs);
}

export function removalRuleGlue(
  module: string,
  commit: string,
  docs: readonly GoCode[] = goSources(docsPackage(module))
): RemovalRuleGlue {
  return formSource(REMOVAL_RULE_GLUE, module, commit, docs);
}

const CHOSEN_GLUES: readonly Glue[] = [
  HANDLER_ERROR_GLUE,
  SPLIT_ROOT_GLUE,
  SPLIT_CORE_GLUE,
  SPLIT_KITS_GLUE,
  VERSION_BLOCKS_GLUE,
  ASK_GLUE,
  WRITTEN_ASK_GLUE,
  LAYOUT_GLUE,
  READ_BACK_GLUE,
  SCHEMA_GLUE,
  INPUT_GLUE,
  JSON_BODY_GLUE,
  BLANK_UPLOAD_GLUE,
  ASK_ROUTE_GLUE,
  DOCUMENT_TEXT_GLUE,
  ADMITTED_CALLER_GLUE,
  PREPARED_UPLOAD_GLUE,
  UPLOAD_RECOVERY_GLUE,
  APPROVAL_INPUT_GLUE,
  BLOCK_ID_GLUE,
  FORK_COPY_GLUE,
  COVERAGE_GLUE,
  MARK_QUOTE_GLUE,
  REMOVAL_RULE_GLUE,
];

export type ParserBuildForms = {
  glue: ParserGlue;
  splitInputGlue: SplitInputGlue | null;
  docsGlue: ParserDocsGlue;
  versionBlocksGlue: VersionBlocksGlue;
  roleNameGlue: RoleNameGlue;
  uploadPreconditionGlue: UploadPreconditionGlue | null;
  askGlue: AskGlue;
  writtenAskGlue: WrittenAskGlue;
  layoutGlue: LayoutGlue;
  readBackGlue: ReadBackGlue;
  schemaGlue: SchemaGlue;
  inputGlue: InputGlue;
  jsonBodyGlue: JsonBodyGlue;
  blankUploadGlue: BlankUploadGlue;
  askRouteGlue: AskRouteGlue;
  documentTextGlue: DocumentTextGlue;
  admittedCallerGlue: AdmittedCallerGlue | null;
  preparedUploadGlue: PreparedUploadGlue | null;
  uploadRecoveryGlue: UploadRecoveryGlue | null;
  approvalInputGlue: ApprovalInputGlue | null;
  blockIdGlue: BlockIdGlue;
  forkCopyGlue: ForkCopyGlue;
  coverageGlue: CoverageGlue;
  markQuoteGlue: MarkQuoteGlue;
  removalRuleGlue: RemovalRuleGlue;
};

export type ParserBuildSelection = {
  readonly forms: ParserBuildForms;
  readonly declares: ParserDeclarations;
};

type GlueCode = Readonly<Record<Exclude<GluePackage, "api/documents">, readonly GoCode[]>>;

export function selectParserBuild(module: string, commit: string): ParserBuildSelection {
  const code: GlueCode = {
    api: goSources(apiPackage(module)),
    "api/core": goSources(coreApiPackage(module)),
    docs: goSources(docsPackage(module)),
    pmdoc: goSources(pmdocPackage(module)),
  };
  const glue = glueForm(module, commit, code.api, code["api/core"]);
  const split = glue === SPLIT_HANDLER;
  const kits = split ? kitSources(module) : [];
  const api = split ? [...code["api/core"], ...kits] : code.api;
  const declares = declarationsOf(module, split ? [...code.api, ...api] : api);
  return {
    forms: {
      glue,
      splitInputGlue: split ? splitInputGlue(module, commit, code.api, code["api/core"]) : null,
      docsGlue: docsGlueForm(module, commit, code.docs),
      versionBlocksGlue: versionBlocksGlue(module, commit, code.docs),
      roleNameGlue: roleNameGlue(declares),
      uploadPreconditionGlue: split ? null : uploadPreconditionGlue(declares),
      askGlue: askGlue(module, commit, code.docs),
      writtenAskGlue: writtenAskGlue(module, commit, code.docs),
      layoutGlue: layoutGlue(module, commit, code.docs),
      readBackGlue: readBackGlue(module, commit, code.docs),
      schemaGlue: schemaGlue(module, commit, code.pmdoc),
      inputGlue: split ? INPUT_GLUE.forms.declared.source : inputGlue(module, commit, api),
      jsonBodyGlue: split
        ? JSON_BODY_GLUE.forms.declared.source
        : jsonBodyGlue(module, commit, api),
      blankUploadGlue: blankUploadGlue(module, commit, api),
      askRouteGlue: askRouteGlue(module, commit, [
        ...code.api,
        ...code["api/core"],
        ...goSources(path.join(module, "internal", "dispatch", "asks", "routes")),
        ...code.docs,
      ]),
      documentTextGlue:
        kits.length !== 0
          ? DOCUMENT_TEXT_GLUE.forms.declared.source
          : documentTextGlue(module, commit, api),
      admittedCallerGlue: split ? null : admittedCallerGlue(module, commit, api),
      preparedUploadGlue: split ? null : preparedUploadGlue(module, commit, api),
      uploadRecoveryGlue: split ? uploadRecoveryGlue(module, commit, api) : null,
      approvalInputGlue:
        kits.length !== 0 ? formSource(APPROVAL_INPUT_GLUE, module, commit, kits) : null,
      blockIdGlue: blockIdGlue(module, commit, code.pmdoc),
      forkCopyGlue: forkCopyGlue(module, commit, code.pmdoc),
      coverageGlue: coverageGlue(module, commit, code.docs),
      markQuoteGlue: markQuoteGlue(module, commit, code.docs),
      removalRuleGlue: removalRuleGlue(module, commit, code.docs),
    },
    declares,
  };
}

export function parserOverlay(
  module: string,
  forms: ParserBuildForms,
  directory: string
): Record<string, string> {
  const placed = (at: string, source: string): [string, string] => [
    path.join(module, at),
    path.join(import.meta.dir, source),
  ];
  const sources = Object.fromEntries([
    ...SOURCES.map(([at, source]) => placed(at, source)),
    ...(forms.splitInputGlue === SPLIT_KITS_API_SOURCE
      ? [
          placed(SPLIT_ROOT_GLUE.placed, SPLIT_KITS_API_SOURCE),
          placed(SPLIT_KITS_GLUE.placed, SPLIT_KITS_GLUE.forms.kits.source),
          placed(
            "internal/dispatch/api/core/documentkit/skill_scenarios_blocks.go",
            SPLIT_DOCUMENTKIT_SOURCE
          ),
        ]
      : forms.glue === SPLIT_HANDLER
        ? [
            placed(SPLIT_ROOT_GLUE.placed, SPLIT_API_SOURCE),
            placed(SPLIT_CORE_GLUE.placed, SPLIT_CORE_SOURCE),
            ...(forms.splitInputGlue === SPLIT_SUBJECT_INPUTS_SOURCE
              ? [placed(SPLIT_SUBJECT_INPUTS_PLACED, SPLIT_SUBJECT_INPUTS_SOURCE)]
              : []),
          ]
        : [
            placed(HANDLER_ERROR_GLUE.placed, HANDLER_ERROR_GLUE.forms[forms.glue].source),
            placed("internal/dispatch/api/skill_scenarios_server.go", LEGACY_SERVER_SOURCE),
          ]),
    placed(DOCS_GLUE_PLACED, DOCS_GLUE_SOURCES[forms.docsGlue].source),
    placed(VERSION_BLOCKS_GLUE.placed, forms.versionBlocksGlue),
    placed(ROLE_NAME_GLUE_PLACED, forms.roleNameGlue),
    ...(forms.uploadPreconditionGlue === null
      ? []
      : [placed(UPLOAD_PRECONDITION_GLUE_PLACED, forms.uploadPreconditionGlue)]),
    placed(ASK_GLUE.placed, forms.askGlue),
    placed(WRITTEN_ASK_GLUE.placed, forms.writtenAskGlue),
    placed(LAYOUT_GLUE.placed, forms.layoutGlue),
    placed(READ_BACK_GLUE.placed, forms.readBackGlue),
    placed(SCHEMA_GLUE.placed, forms.schemaGlue),
    placed(INPUT_GLUE.placed, forms.inputGlue),
    placed(JSON_BODY_GLUE.placed, forms.jsonBodyGlue),
    placed(BLANK_UPLOAD_GLUE.placed, forms.blankUploadGlue),
    placed(ASK_ROUTE_GLUE.placed, forms.askRouteGlue),
    placed(DOCUMENT_TEXT_GLUE.placed, forms.documentTextGlue),
    ...(forms.admittedCallerGlue === null
      ? []
      : [placed(ADMITTED_CALLER_GLUE.placed, forms.admittedCallerGlue)]),
    ...(forms.preparedUploadGlue === null
      ? []
      : [placed(PREPARED_UPLOAD_GLUE.placed, forms.preparedUploadGlue)]),
    ...(forms.uploadRecoveryGlue === null
      ? []
      : [placed(UPLOAD_RECOVERY_GLUE.placed, forms.uploadRecoveryGlue)]),
    ...(forms.approvalInputGlue === null
      ? []
      : [placed(APPROVAL_INPUT_GLUE.placed, forms.approvalInputGlue)]),
    placed(BLOCK_ID_GLUE.placed, forms.blockIdGlue),
    placed(FORK_COPY_GLUE.placed, forms.forkCopyGlue),
    placed(COVERAGE_GLUE.placed, forms.coverageGlue),
    placed(MARK_QUOTE_GLUE.placed, forms.markQuoteGlue),
    placed(REMOVAL_RULE_GLUE.placed, forms.removalRuleGlue),
  ]);
  const templates = path.resolve(import.meta.dir, "../../../envoy");
  if (existsSync(templates) && realpathSync(module) === realpathSync(templates)) return sources;
  const from = templateEnvoyImportPrefix(path.resolve(import.meta.dir, "../../../.."));
  const to = envoyImportPrefix(module);
  if (from === to) return sources;
  mkdirSync(directory, { recursive: true, mode: 0o700 });
  const tool = path.join(directory, "target-go");
  if (!existsSync(tool)) {
    const main = path.join(directory, "target-go-main.go");
    const rewriter = path.join(directory, "target-go-rewrite.go");
    copyFileSync(IMPORT_REWRITER, rewriter);
    copyFileSync(IMPORT_REWRITER_MAIN, main);
    goOutputSync(["build", "-trimpath", "-buildvcs=false", "-o", tool, main, rewriter], {
      cwd: directory,
      env: {
        ...environmentOf(BUILD_ENVIRONMENT),
        GOWORK: "off",
        GOFLAGS: "",
        CGO_ENABLED: "0",
      },
      quiet: true,
    });
  }
  const materialized = mkdtempSync(path.join(directory, "materialized-"));
  const pairs: string[] = [];
  const replacements = Object.fromEntries(
    Object.entries(sources).map(([at, source]) => {
      const output = path.join(materialized, path.basename(source));
      pairs.push(source, output);
      return [at, output];
    })
  );
  const rewritten = spawnWithin(
    { ...PARSER_BUILD, part: "materializing selected parser imports" },
    [tool, "rewrite", from, to, ...pairs],
    { cwd: directory, env: environmentOf(PROGRAM_ENVIRONMENT) }
  );
  if (rewritten.exitCode !== 0) {
    throw new Error(
      `parser import materialization from ${JSON.stringify(from)} to ${JSON.stringify(to)} exited ${rewritten.exitCode}: ${rewritten.stderr.toString()}`
    );
  }
  return replacements;
}

export const IMPORT_REWRITER = path.resolve(
  import.meta.dir,
  "../../../../scripts/e2e/lib/target-go.go.txt"
);

export const IMPORT_REWRITER_MAIN = path.resolve(
  import.meta.dir,
  "../../../../scripts/e2e/lib/target-go-main.go.txt"
);

export const SOURCE_FILES = [
  ...[
    ...SOURCES.map(([, source]) => source),
    LEGACY_SERVER_SOURCE,
    SPLIT_KITS_API_SOURCE,
    SPLIT_DOCUMENTKIT_SOURCE,
    ...Object.values(DOCS_GLUE_SOURCES).map(({ source }) => source),
    ...Object.values(ROLE_NAME_GLUE_SOURCES),
    ...Object.values(UPLOAD_PRECONDITION_GLUE_SOURCES),
    ...CHOSEN_GLUES.flatMap((glue) => Object.values(glue.forms).map(({ source }) => source)),
  ].map((source) => path.join(import.meta.dir, source)),
  IMPORT_REWRITER,
  IMPORT_REWRITER_MAIN,
];

function apiPackage(module: string): string {
  return path.join(module, "internal", "dispatch", "api");
}

function coreApiPackage(module: string): string {
  return path.join(apiPackage(module), "core");
}

/** The packages that hold what the glue reads of a split API, beside the api package: those under
 * api/, and the package of the approval operations. */
export const SPLIT_API_PACKAGES = [
  ...[
    "core",
    "core/wirekit",
    "core/documentkit",
    "documents",
    "graph",
    "issues",
    "issues/issuekit",
  ].map((name) => path.join("internal", "dispatch", "api", name)),
  path.join("dispatchops", "approvals"),
];

/** What the packages below a split API declare, or nothing for a checkout whose api/core still
 * holds the documents. */
function kitSources(module: string): GoCode[] {
  if (goSources(path.join(coreApiPackage(module), "documentkit")).length === 0) return [];
  return SPLIT_API_PACKAGES.filter(
    (at) => path.join(module, at) !== coreApiPackage(module)
  ).flatMap((at) => goSources(path.join(module, at)));
}

function docsPackage(module: string): string {
  return path.join(module, "internal", "dispatch", "docs");
}

function pmdocPackage(module: string): string {
  return path.join(module, "internal", "dispatch", "pmdoc");
}

function entriesOf(directory: string): string[] {
  try {
    return readdirSync(directory);
  } catch (error) {
    const code = (error as NodeJS.ErrnoException).code;
    if (code === "ENOENT" || code === "ENOTDIR") return [];
    throw error;
  }
}

const GO_LITERAL = /"(?:\\[\s\S]|[^"\\])*"|'(?:\\[\s\S]|[^'\\])*'|`[^`]*`/g;

const GO_COMMENT = /\/\/[^\n]*|\/\*[\s\S]*?\*\//;

const GO_LITERAL_OR_COMMENT = new RegExp(`${GO_LITERAL.source}|${GO_COMMENT.source}`, "g");

function blanked(part: string): string {
  return part.replace(/[^\n]/g, " ");
}

function goSources(directory: string): GoCode[] {
  return entriesOf(directory)
    .filter((file) => file.endsWith(".go") && !file.endsWith("_test.go"))
    .map((file) => {
      const text = readFileSync(path.join(directory, file), "utf8");
      return { text, code: text.replace(GO_LITERAL_OR_COMMENT, blanked) };
    });
}

function declaresFunction(sources: readonly GoCode[], name: string): boolean {
  return sources.some(({ code }) => new RegExp(`^func ${name}\\(`, "m").test(code));
}

export function docsGlueForm(
  module: string,
  commit: string,
  docs: readonly GoCode[] = goSources(docsPackage(module))
): ParserDocsGlue {
  const declared = DOCS_NAMES.filter((name) => declaresFunction(docs, name));
  const forms = parserDocsGlue.options.filter(
    (form) => declared.length === (DOCS_GLUE_SOURCES[form].declares ? DOCS_NAMES.length : 0)
  );
  const [form] = forms;
  if (form === undefined || forms.length > 1) {
    throw new NoGlueForm(
      `dispatch-blocks.go does not build against ${module} at ${commit}: no one form of its docs glue (${parserDocsGlue.options.join(", ")}) matches what ${docsPackage(module)} declares of ${DOCS_NAMES.join(", ")}: ${declared.join(", ")}, and not ${DOCS_NAMES.filter((name) => !declared.includes(name)).join(", ")}`
    );
  }
  return form;
}

const ROLE_FILE_CONVERSION = /update artifacts set kind = 'doc', role = /;

const FILE_PRECONDITION_REFUSAL =
  /if\s+kind\s*!=\s*\{\s*\w+\.[wW]riteHandlerError\([^;{}]*&docs\.ErrInvalidPrecondition\s*\{/g;

export function parserDeclarations(module: string): ParserDeclarations {
  const root = goSources(apiPackage(module));
  const core = goSources(coreApiPackage(module));
  return declarationsOf(
    module,
    hasSplitApi(root, core) ? [...root, ...core, ...kitSources(module)] : root
  );
}

export function issueReadCounts(module: string): boolean {
  return declaresFunction(goSources(apiPackage(module)), "issueReadCountsBacklinks");
}

function declarationsOf(module: string, api: readonly GoCode[]): ParserDeclarations {
  const model = goSources(path.join(module, "internal", "dispatch", "model"));
  const sql = api.map(({ text }) =>
    text.replace(GO_LITERAL_OR_COMMENT, (part) =>
      part.startsWith("//") || part.startsWith("/*") ? blanked(part) : part
    )
  );
  return {
    fileUnderRoleNameRefusal: declaresFunction(api, "[fF]ileUnderRoleNameRefusal"),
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
    uploadPrecondition:
      declaredMember("[aA]rtifactUploadInput", "[pP]recondition")(api).length !== 0,
    approvalCarriesVersion:
      declaredMember("ArtifactApproval", "CarriesVersion")(model).length !== 0,
  };
}
