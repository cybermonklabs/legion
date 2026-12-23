import { mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import path from "node:path";
import { type Checkout, checkoutFrom } from "./case-patch";
import { buildDispatchBlocks, ParserBuildFailed } from "./dispatch-blocks";
import { type ParserBuildForms, selectParserBuild } from "./dispatch-blocks-glue";
import { commitId } from "./record-values";

type CheckedBuild = { built: true; firstError: null } | { built: false; firstError: string };

export type ParserBuildCheck = { commit: string } & ParserBuildForms & CheckedBuild;

const COMPILER_DIAGNOSTIC = /^\S+\.go:\d+:\d+: /;

function compilerRefusal(error: unknown): string | undefined {
  if (
    !(error instanceof ParserBuildFailed) ||
    typeof error.ended.exitCode !== "number" ||
    error.ended.signal !== null
  )
    return undefined;
  let heading = false;
  let first: string | undefined;
  for (const output of error.stderr.split(/\r?\n/)) {
    const line = output.trim();
    if (line.includes(": internal compiler error:")) return undefined;
    if (line.startsWith("# ")) heading = true;
    else if (first === undefined && heading && COMPILER_DIAGNOSTIC.test(line)) first = line;
  }
  return first;
}

export async function checkParserBuild(
  commit: string,
  {
    checkout = checkoutFrom(),
    build = buildDispatchBlocks,
  }: { checkout?: Checkout; build?: typeof buildDispatchBlocks } = {}
): Promise<ParserBuildCheck> {
  commitId.parse(commit);
  const scratch = await mkdtemp(path.join(tmpdir(), "skill-parser-check-"));
  try {
    const directory = path.join(scratch, "checkout");
    await checkout(commit, directory);
    const module = path.join(directory, "packages", "envoy");
    try {
      const selection = selectParserBuild(module, commit);
      try {
        build(module, commit, path.join(scratch, "dispatch-blocks"), selection);
      } catch (error) {
        const refusal = compilerRefusal(error);
        if (refusal === undefined) throw error;
        return { commit, built: false, ...selection.forms, firstError: refusal };
      }
      return { commit, built: true, ...selection.forms, firstError: null };
    } catch (error) {
      throw new Error(
        `the parser's build at ${commit} failed for a cause other than Go's compiler refusing it, a rig error that a rerun builds again: ${error instanceof Error ? error.message : String(error)}`,
        { cause: error }
      );
    }
  } finally {
    await rm(scratch, { recursive: true, force: true });
  }
}
