/** A disposable build of the parser a replay would build, shared by staging and by the CLI's
 *  `rebuild.ts parser`. */
import { mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import path from "node:path";
import { type Checkout, checkoutFrom } from "./case-patch";
import { buildDispatchBlocks, ParserBuildFailed } from "./dispatch-blocks";
import {
  type AskGlue,
  apiPackage,
  askGlue,
  type BlankUploadGlue,
  blankUploadGlue,
  declarationsOf,
  docsGlueForm,
  docsPackage,
  glueOf,
  goSources,
  type InputGlue,
  inputGlue,
  type JsonBodyGlue,
  jsonBodyGlue,
  type LayoutGlue,
  layoutGlue,
  type ReadBackGlue,
  readBackGlue,
  type RoleNameGlue,
  roleNameGlue,
  type SchemaGlue,
  schemaGlue,
  type VersionBlocksGlue,
  versionBlocksGlue,
  type WrittenAskGlue,
  writtenAskGlue,
} from "./dispatch-blocks-glue";
import { commitId } from "./record-values";
import type { ParserDocsGlue, ParserGlue } from "./scored-runs-contracts";

/** The forms of the parser's glues a check selected, each null where it selected none before a
 *  failure. */
export type ParserBuildForms = {
  glue: ParserGlue | null;
  docsGlue: ParserDocsGlue | null;
  versionBlocksGlue: VersionBlocksGlue | null;
  roleNameGlue: RoleNameGlue | null;
  askGlue: AskGlue | null;
  writtenAskGlue: WrittenAskGlue | null;
  layoutGlue: LayoutGlue | null;
  readBackGlue: ReadBackGlue | null;
  schemaGlue: SchemaGlue | null;
  inputGlue: InputGlue | null;
  jsonBodyGlue: JsonBodyGlue | null;
  blankUploadGlue: BlankUploadGlue | null;
};

/** A check of the parser's build at `commit`: the forms it selected, and whether the build
 *  succeeded, with its first diagnostic where it did not. */
export type ParserBuildCheck = { commit: string } & (
  | ({ built: true } & ParserBuildForms & { firstError: null })
  | ({ built: false } & ParserBuildForms & { firstError: string })
);

/** The first diagnostic, not Go's package heading or module-download progress: of the compiler's
 *  output for a build Go refused (ParserBuildFailed), else of the error's message; else the
 *  message's first line, else "parser build failed". */
function firstError(error: unknown): string {
  const message = error instanceof Error ? error.message : String(error);
  const diagnostic = error instanceof ParserBuildFailed ? error.stderr : message;
  return (
    diagnostic
      .split(/\r?\n/)
      .map((line) => line.trim())
      .find(
        (line) => line !== "" && !line.startsWith("# ") && !line.startsWith("go: downloading ")
      ) ||
    message.split(/\r?\n/)[0] ||
    "parser build failed"
  );
}

/**
 * Builds this program against `commit` in a fresh checkout, with the same selectors and builder
 * as a replay, reading the checkout's api and docs packages' code once each. No binary is kept or
 * handed to a run. A checkout failure throws; a selection or build failure returns the forms
 * selected before it and its first diagnostic.
 */
export async function checkParserBuild(
  commit: string,
  {
    checkout = checkoutFrom(),
    build = buildDispatchBlocks,
  }: { checkout?: Checkout; build?: typeof buildDispatchBlocks } = {}
): Promise<ParserBuildCheck> {
  commitId.parse(commit);
  const scratch = await mkdtemp(path.join(tmpdir(), "skill-parser-check-"));
  const forms: ParserBuildForms = {
    glue: null,
    docsGlue: null,
    versionBlocksGlue: null,
    roleNameGlue: null,
    askGlue: null,
    writtenAskGlue: null,
    layoutGlue: null,
    readBackGlue: null,
    schemaGlue: null,
    inputGlue: null,
    jsonBodyGlue: null,
    blankUploadGlue: null,
  };
  try {
    const directory = path.join(scratch, "checkout");
    await checkout(commit, directory);
    const module = path.join(directory, "packages", "envoy");
    try {
      const api = goSources(apiPackage(module));
      forms.glue = glueOf(module, commit, api);
      const docs = goSources(docsPackage(module));
      forms.docsGlue = docsGlueForm(module, commit, docs);
      forms.versionBlocksGlue = versionBlocksGlue(module, commit, docs);
      forms.roleNameGlue = roleNameGlue(declarationsOf(module, api));
      forms.askGlue = askGlue(module, commit, docs);
      forms.writtenAskGlue = writtenAskGlue(module, commit, docs);
      forms.layoutGlue = layoutGlue(module, commit, docs);
      forms.readBackGlue = readBackGlue(module, commit, docs);
      forms.schemaGlue = schemaGlue(module, commit);
      forms.inputGlue = inputGlue(module, commit, api);
      forms.jsonBodyGlue = jsonBodyGlue(module, commit, api);
      forms.blankUploadGlue = blankUploadGlue(module, commit, api);
      build(module, commit, path.join(scratch, "dispatch-blocks"));
      return { commit, built: true, ...forms, firstError: null };
    } catch (error) {
      return { commit, built: false, ...forms, firstError: firstError(error) };
    }
  } finally {
    await rm(scratch, { recursive: true, force: true });
  }
}
