/** A disposable build of the parser a replay would build, shared by staging and the commit census. */
import { mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import path from "node:path";
import { type Checkout, checkoutFrom } from "./case-patch";
import { buildDispatchBlocks } from "./dispatch-blocks";
import {
  askGlue,
  docsGlueForm,
  glueForm,
  parserDeclarations,
  roleNameGlue,
  versionBlocksGlue,
} from "./dispatch-blocks-glue";
import { commitId } from "./record-values";
import type { ParserDocsGlue, ParserGlue } from "./scored-runs-contracts";

export type ParserBuildCheck = {
  commit: string;
  built: boolean;
  glue: ParserGlue | null;
  docsGlue: ParserDocsGlue | null;
  versionBlocksGlue: string | null;
  roleNameGlue: string | null;
  askGlue: string | null;
  firstError: string | null;
};

/** The first diagnostic, not Go's package heading or module-download progress. */
function firstError(error: unknown, buildPrefix: string): string {
  const message = error instanceof Error ? error.message : String(error);
  const diagnostic = message.startsWith(buildPrefix) ? message.slice(buildPrefix.length) : message;
  return (
    diagnostic
      .split(/\r?\n/)
      .map((line) => line.trim())
      .find(
        (line) => line !== "" && !line.startsWith("# ") && !line.startsWith("go: downloading ")
      ) ??
    message.split(/\r?\n/)[0] ??
    "parser build failed"
  );
}

/**
 * Builds this program against `commit` in a fresh checkout, with the same selectors and builder
 * as a replay. No binary is kept or handed to a run. A checkout failure throws; a selection or
 * build failure returns the forms selected before it and its first diagnostic.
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
  const result: ParserBuildCheck = {
    commit,
    built: false,
    glue: null,
    docsGlue: null,
    versionBlocksGlue: null,
    roleNameGlue: null,
    askGlue: null,
    firstError: null,
  };
  try {
    const directory = path.join(scratch, "checkout");
    await checkout(commit, directory);
    const module = path.join(directory, "packages", "envoy");
    try {
      result.glue = glueForm(module, commit);
      result.docsGlue = docsGlueForm(module, commit);
      result.versionBlocksGlue = versionBlocksGlue(module, commit);
      result.roleNameGlue = roleNameGlue(parserDeclarations(module));
      result.askGlue = askGlue(module, commit);
      build(module, commit, path.join(scratch, "dispatch-blocks"));
      result.built = true;
    } catch (error) {
      result.firstError = firstError(
        error,
        `dispatch-blocks.go does not build against ${module} at ${commit} with the glue's form ${result.glue} and the docs glue's form ${result.docsGlue}: `
      );
    }
    return result;
  } finally {
    await rm(scratch, { recursive: true, force: true });
  }
}
