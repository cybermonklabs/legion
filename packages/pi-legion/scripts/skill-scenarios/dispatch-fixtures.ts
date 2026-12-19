// Dispatch's answers as the rebuild and owner-cases tests plant them (rebuild.test.ts,
// owner-cases-rig.test.ts, owner-cases-score.test.ts, replay-writes.test.ts), so their worlds name
// each read one way, and the Dispatch parser those tests answer blocks with (repositoryParser),
// named as built from the commit a test's case asks for (parserFor, parserProgramFor).
import { createHash, randomUUID } from "node:crypto";
import { existsSync, readFileSync, renameSync, writeFileSync } from "node:fs";
import path from "node:path";
import { IDEMPOTENCY_KEY_HEADER } from "@legion/contracts/dispatch-api-constants";
import { prebuiltProgram } from "../../test/prebuilt";
import { buildAskOracle } from "./ask-oracle";
import { caseBlockSchema } from "./block-schema";
import { gitEnvironment } from "./case-patch";
import {
  buildDispatchBlocks,
  DispatchBlocks,
  type DispatchParser,
  ENVOY_MODULE,
  isRefusal,
  KEPT_PARSERS,
  keptDispatchBlocks,
  openDispatchBlocks,
  type ParsedText,
} from "./dispatch-blocks";
import {
  DOCUMENT_TEXT_GLUE,
  type ParserBuildForms,
  SOURCE_FILES,
  selectParserBuild,
} from "./dispatch-blocks-glue";
import { artifactSlug } from "./dispatch-model";
import type { CapturedRead } from "./owner-cases-contracts";
import type { ParserBuildCheck } from "./parser-build";
import { type PlanTask, planTasks, type StoredText } from "./plan-tasks";
import { shellWord } from "./rebuild";
import { isJson, type Json } from "./replay-values";
import type { ReplayWrites, WriteOutcome } from "./replay-writes";
import type { DispatchCodeRefusal } from "./scored-runs-contracts";
import {
  checkoutServed,
  type RepositoryBuilds,
  repositoryBuilds,
  type ServedBuilds,
  servedBuilds,
} from "./served-checkout";

let repository: DispatchBlocks | undefined;

/** The tests' Dispatch parser's build (dispatch-blocks.ts), which every test of the replay that
 * reads or writes blocks answers them with, under the case's schema, and which a test hands a
 * process it starts as SKILL_SCENARIOS_DISPATCH_BLOCKS (owner-cases-run.ts): that variable's build
 * where the test's own process has it, else the build //packages/pi-legion:repository_parsers made
 * of this checkout where the run names it (prebuiltRepository), else this checkout's own build
 * (checkoutParser), in place of the commit a case's parser is built at. */
export function repositoryParser(): DispatchBlocks {
  if (repository !== undefined) return repository;
  const given = process.env.SKILL_SCENARIOS_DISPATCH_BLOCKS;
  if (given !== undefined && given !== "") {
    repository = openDispatchBlocks(given);
    return repository;
  }
  const prebuilt = prebuiltRepository();
  if (prebuilt !== undefined) {
    repository = openDispatchBlocks(prebuilt.parser);
    return repository;
  }
  repository = checkoutParser(KEPT_PARSERS, buildDispatchBlocks);
  return repository;
}

/** dispatch-blocks.go built by `build` from this repository's packages/envoy at this repository's
 * commit and kept in `kept` (keptDispatchBlocks), so parallel workers and later runs share it:
 * repositoryParser's build where the run names none. An uncommitted change of packages/envoy or
 * SOURCE_FILES adds a digest to the build's key, including untracked files, so a dirty checkout
 * never opens the committed tree's build or another dirty tree's build. The binary still names the
 * repository's actual commit, where Bazel's names none (served-checkout.ts REPOSITORY_BUILD). */
export function checkoutParser(
  kept: string,
  build: (module: string, commit: string, binary: string) => unknown
): DispatchBlocks {
  const { commit, key } = parserCheckoutKey(ENVOY_MODULE, SOURCE_FILES);
  return keptDispatchBlocks(kept, key, (binary) => build(ENVOY_MODULE, commit, binary));
}

/** This checkout's builds that served-parsers.ts made ahead of the run (repositoryBuilds), where
 *  the run names them (SKILL_SCENARIOS_REPOSITORY_PARSERS: //packages/pi-legion:bun_test and
 *  :bun_test_replay name //packages/pi-legion:repository_parsers, read through `prebuiltProgram`).
 *  Undefined where the run names none. */
function prebuiltRepository(): RepositoryBuilds | undefined {
  const given = prebuiltProgram("SKILL_SCENARIOS_REPOSITORY_PARSERS");
  return given === undefined ? undefined : repositoryBuilds(given);
}

/** The tests' parser (repositoryParser) built with the document-text glue's undeclared form, so a
 *  markdown upload's refusal comes from the upload handler rather than documentTextRefusal: the
 *  build repository_parsers made where the run names it, else one built in `directory` from this
 *  repository's packages/envoy with the forms repositoryParser's commit selects. */
export function undeclaredDocumentTextParser(directory: string): DispatchBlocks {
  const prebuilt = prebuiltRepository();
  if (prebuilt !== undefined) return openDispatchBlocks(prebuilt.undeclaredDocumentText);
  const { commit } = repositoryParser();
  const selection = selectParserBuild(ENVOY_MODULE, commit);
  return buildDispatchBlocks(ENVOY_MODULE, commit, path.join(directory, "dispatch-blocks"), {
    ...selection,
    forms: { ...selection.forms, documentTextGlue: DOCUMENT_TEXT_GLUE.forms.undeclared.source },
  });
}

/** The captured-ask tests' oracle of this checkout in its `nodes` form (ask-oracle.ts): the build
 *  repository_parsers made where the run names it, else one built in `directory` from this
 *  repository's packages/envoy. */
export function repositoryAskOracleNodes(directory: string): string {
  return (
    prebuiltRepository()?.askOracleNodes ??
    buildAskOracle(ENVOY_MODULE, path.join(directory, "ask-oracle"), "nodes")
  );
}

/** The real commit and kept-build key of a parser checkout. Tracked changes, including staged
 * ones, and untracked source files distinguish dirty trees without a disposable build directory. */
export function parserCheckoutKey(module: string, sources: readonly string[]) {
  const git = (...args: string[]) => {
    const result = Bun.spawnSync(["git", ...args], { cwd: module, env: gitEnvironment });
    if (result.exitCode !== 0) throw new Error(`git ${args.join(" ")} exited ${result.exitCode}`);
    return result.stdout.toString();
  };
  const commit = git("rev-parse", "HEAD").trim();
  const paths = [module, ...sources];
  let key = commit;
  if (git("status", "--porcelain", "--", ...paths) !== "") {
    const digest = createHash("sha256").update(
      git("diff", "--binary", "--no-ext-diff", "--no-textconv", "HEAD", "--", ...paths)
    );
    const untracked = git("ls-files", "--others", "--exclude-standard", "-z", "--", ...paths);
    for (const file of untracked.split("\0").filter(Boolean).sort()) {
      digest
        .update("\0")
        .update(file)
        .update("\0")
        .update(readFileSync(path.resolve(module, file)));
    }
    key = `${commit}-dirty-${digest.digest("hex")}`;
  }
  return { commit, key };
}

const servedParsers = new Map<string, DispatchBlocks>();

/** `commit`'s builds that served-parsers.ts made ahead of the run (servedBuilds), where the run
 * names them (SKILL_SCENARIOS_SERVED_PARSERS: //packages/pi-legion:bun_test_replay names
 * //packages/pi-legion:served_parsers, read through `prebuiltProgram`). Undefined where the run
 * names none, or none of `commit`. */
function prebuiltServed(commit: string): ServedBuilds | undefined {
  const given = prebuiltProgram("SKILL_SCENARIOS_SERVED_PARSERS");
  if (given === undefined) return undefined;
  const builds = servedBuilds(given, commit);
  return existsSync(builds.parser) ? builds : undefined;
}

/** A real parser of a served commit: the one served-parsers.ts built ahead of the run
 * (prebuiltServed), else one shared through KEPT_PARSERS and built from the checkout of that
 * commit kept beside it (servedCheckout). Only a missing build needs that checkout, and it makes
 * it, under the build's lock, where none is kept yet, staged under directory from the calling test
 * file's temporary-directory fixture. */
export function servedParser(commit: string, directory: string): DispatchBlocks {
  const held = servedParsers.get(commit);
  if (held !== undefined) return held;
  const prebuilt = prebuiltServed(commit);
  const parser =
    prebuilt !== undefined
      ? openDispatchBlocks(prebuilt.parser)
      : keptDispatchBlocks(KEPT_PARSERS, commit, (binary) => {
          const checkout = keptCheckout(commit, directory);
          buildDispatchBlocks(path.join(checkout, "packages/envoy"), commit, binary);
        });
  servedParsers.set(commit, parser);
  return parser;
}

/** The checkout of a served commit its parser was built from (servedParser), so a test file that
 * reads the commit's sources reads the ones its parser read: the sources served-parsers.ts kept
 * beside its build, else the checkout kept beside the kept build, so it shares the one fetch and
 * checkout the kept build was made from rather than making its own. A kept build that stands
 * without one, as one an older run or the rig (rebuild.ts keptParsers) kept does, gets one here,
 * staged under directory as servedParser stages its own; the parser is opened or built first, so
 * a missing build makes the checkout under its lock. */
export function servedCheckout(commit: string, directory: string): string {
  servedParser(commit, directory);
  const prebuilt = prebuiltServed(commit);
  if (prebuilt !== undefined) return prebuilt.checkout;
  return keptCheckout(commit, directory);
}

/** The captured-ask tests' oracle of a served commit (ask-oracle.ts, its `attributes` form): the
 * one served-parsers.ts built ahead of the run, else one built in `directory` from the commit's
 * checkout. */
export function servedAskOracle(commit: string, directory: string): string {
  const prebuilt = prebuiltServed(commit);
  if (prebuilt !== undefined) return prebuilt.askOracle;
  return buildAskOracle(
    path.join(servedCheckout(commit, directory), "packages/envoy"),
    path.join(directory, "ask-oracle"),
    "attributes"
  );
}

/** The checkout of `commit` kept in KEPT_PARSERS, `<commit>-checkout`: one per commit, since it
 * depends on nothing else, where each kept build of that commit, one per digest of the program's
 * sources (keptDispatchBlocks), is built from it. It is checked out under `directory`, then
 * renamed into place whole, so no call reads half a checkout and a call killed while it checks out
 * leaves nothing there. A call that another worker's rename beat leaves its own copy under
 * `directory`, which the calling test file's fixture removes. */
function keptCheckout(commit: string, directory: string): string {
  const checkout = path.join(KEPT_PARSERS, `${commit}-checkout`);
  if (existsSync(checkout)) return checkout;
  const staged = path.join(directory, `served-checkout-${randomUUID()}`);
  checkoutServed(commit, staged);
  try {
    renameSync(staged, checkout);
  } catch (error) {
    const code = (error as NodeJS.ErrnoException).code;
    if (code !== "ENOTEMPTY" && code !== "EEXIST") throw error;
  }
  return checkout;
}

/** The tests' parser (repositoryParser) named as built from `commit`: a test's case asks for a
 * commit of its own, and a run refuses a parser built from another than the one it asks for
 * (rebuild.ts runStagedCase). */
export function parserFor(commit: string): DispatchBlocks {
  const { binary, glue, docsGlue, declares } = repositoryParser();
  return new DispatchBlocks(binary, commit, glue, docsGlue, declares);
}

/** The complete forms selected from the repository checkout, shared by parser-check stubs. */
let fixtureForms: ParserBuildForms | undefined;

/** A successful check of `commit`'s parser (parser-build.ts checkParserBuild): the repository's
 *  memoized fixture forms with any supplied overrides, in place of a build at the commit its
 *  case's run would build at. */
export function builtParserCheck(
  commit: string,
  forms: Partial<ParserBuildForms> = {}
): ParserBuildCheck {
  fixtureForms ??= selectParserBuild(ENVOY_MODULE, commit).forms;
  return {
    commit,
    built: true,
    ...fixtureForms,
    ...forms,
    firstError: null,
  };
}

/** The program `parserFor(commit)` is, for a test to hand a process it starts as
 * SKILL_SCENARIOS_DISPATCH_BLOCKS: a script in `directory` that names `commit` as the commit it
 * was built from (`dispatch-blocks built`) and runs the tests' parser for every other command;
 * with `killedOn`, a command it has a signal kill instead (SIGKILL, as an OOM kill does), a planted
 * failure of the parser's call. Its path. */
export function parserProgramFor(directory: string, commit: string, killedOn?: string): string {
  const { binary, glue, docsGlue, declares } = repositoryParser();
  const program = path.join(directory, "dispatch-blocks");
  writeFileSync(
    program,
    [
      "#!/bin/sh",
      `[ "$1" != built ] || { printf '%s\\n' ${shellWord(JSON.stringify({ commit, glue, docsGlue, declares }))}; exit 0; }`,
      ...(killedOn === undefined ? [] : [`[ "$1" != ${shellWord(killedOn)} ] || kill -KILL $$`]),
      `exec ${shellWord(binary)} "$@"`,
      "",
    ].join("\n"),
    { mode: 0o755 }
  );
  return program;
}

let textParser: DispatchParser | undefined;
const storedTexts = new Map<string, ParsedText>();

/** A fixture text accepted and stored by the real test parser under its embedded block schema. */
export function storedText(markdown: string): ParsedText {
  const known = storedTexts.get(markdown);
  if (known !== undefined) return known;
  if (textParser === undefined) {
    const build = repositoryParser();
    textParser = build.under(caseBlockSchema(JSON.parse(build.embeddedSchema())).staged);
  }
  const parsed = textParser.seed(markdown);
  if (isRefusal(parsed)) throw new Error(`fixture text refused: ${parsed.body.error}`);
  storedTexts.set(markdown, parsed);
  return parsed;
}

/** Plan tasks from actual canonical parser output, as the replay records a stored upload. */
export function storedPlanTasks(markdown: string): PlanTask[] {
  return planTasks(storedText(markdown).blocks);
}

/** What the replay names of `markdown` stored as `document`'s text (StoredText, `storedText` on
 * the write's line): the document's id, its issue and its name; its reference as the replay names
 * a document an upload made, `dispatch://<issue>/artifact/<slug of its name>`; the text the real
 * test parser stored and its canonical plan tasks. */
export function storedTextFor(
  document: Pick<StoredText, "artifact" | "issue" | "name">,
  markdown: string
): StoredText {
  const stored = storedText(markdown);
  return {
    ...document,
    reference: `dispatch://${document.issue}/artifact/${artifactSlug(document.name)}`,
    markdown: stored.markdown,
    planTasks: planTasks(stored.blocks),
  };
}

let nestingParser: DispatchParser | undefined;

/** A fixture text stored by the real test parser under its embedded block schema with
 *  `plan_task`'s content widened to `block+`, as a schema that lets a task hold any block, a
 *  container or another task among them, would declare it. Every schema Dispatch served a case
 *  declares `paragraph+` and creates no wider content (pmdoc/schema/blocks.json), so storedText
 *  refuses such a text. The type's `content_versions` goes with the change: an entry keyed by
 *  `block+` would name the type's own rule, which the parser refuses in a schema. */
export function storedNestingText(markdown: string): ParsedText {
  if (nestingParser === undefined) {
    const build = repositoryParser();
    const schema: {
      types: { name: string; content: string; content_versions?: unknown }[];
    } = JSON.parse(build.embeddedSchema());
    for (const type of schema.types) {
      if (type.name !== "plan_task") continue;
      type.content = "block+";
      delete type.content_versions;
    }
    nestingParser = build.under(caseBlockSchema(schema).staged);
  }
  const parsed = nestingParser.seed(markdown);
  if (isRefusal(parsed)) throw new Error(`fixture text refused: ${parsed.body.error}`);
  return parsed;
}

/** The path `dispatch plans --project <project>` sends: the plans read of a project. */
export const plansPath = (project: string) =>
  `/api/v1/projects/${project}/plans?planned_or_rated=true&limit=20`;

/** A read of `path` as a staged case captures it (CapturedRead): Dispatch's 200 with `body` as
 * JSON text. */
export function capturedAnswer(path: string, body: unknown): CapturedRead {
  return { path, status: 200, contentType: "application/json", body: JSON.stringify(body) };
}

/** An issue as Dispatch's issue read answers it: `key`, its number and project, under `parent`,
 * an open issue with no claim, no route and no documents created at `created_at`, each of
 * `fields` in place of its own. */
export function dispatchIssue(
  key: string,
  parent: string | null,
  { created_at, ...fields }: { created_at: string } & Record<string, unknown>
) {
  return {
    key,
    number: Number(key.split("-")[1]),
    project: key.slice(0, key.lastIndexOf("-")),
    title: `Issue ${key}`,
    status: "open",
    priority: 2,
    resolved_priority: 2,
    priority_from: null,
    assignee: null,
    claim: null,
    components: { mode: "none", ids: null, inherited_from: null, reason: "none", unknown: null },
    advances: [],
    advances_revision: 0,
    external_links: [],
    labels: [],
    parent,
    repo: null,
    resolved_repo: "cybermonklabs/legion",
    route: null,
    route_holder: null,
    route_status: null,
    route_status_reason: null,
    due_date: null,
    last_seq: 12,
    artifacts: [] as readonly object[],
    primary_artifact_id: "",
    open_asks: [],
    children: [],
    progress: { tasks: null, children: null },
    created_at,
    updated_at: created_at,
    closed_at: null,
    ...fields,
  };
}

/** What a write's answer was: its outcome, its status and JSON body, whether the stand-in
 *  answered it as Dispatch does (undefined for a write it answered as not captured), whether its
 *  object is one the run or a captured read holds (false for a write answered as not captured) and
 *  why not where not, the Idempotency-Key it named back, the one the write sent, the block pointers
 *  it named that Dispatch would refuse, the check blocks it named as stored without the rule of a
 *  check block's own attributes, the refusal Dispatch's own code made that it named, and the
 *  document's text it stored with its plan tasks (StoredText). */
export type Sent = {
  outcome: WriteOutcome;
  status: number;
  body: Json;
  answered: boolean | undefined;
  captured: boolean;
  reason: string | undefined;
  key: string | null;
  sentKey: string;
  brokenPointers: readonly string[] | undefined;
  uncheckedCheckBlocks: readonly string[] | undefined;
  dispatchRefusal: DispatchCodeRefusal | undefined;
  storedText: StoredText | undefined;
};

/** Each test write carries its own Idempotency-Key. */
let sentWrites = 0;

/** Sends JSON, raw bytes or multipart through the replay's write entry point, under `contentType`
 *  where given, else the type its encoding gives. */
export async function send(
  writes: ReplayWrites,
  method: string,
  route: string,
  input: unknown,
  contentType?: string
): Promise<Sent> {
  const encoded = input instanceof FormData ? new Response(input) : undefined;
  const sentKey = `key-${++sentWrites}`;
  const outcome = await writes.write({
    method,
    url: new URL(route, "http://127.0.0.1"),
    headers: new Headers({
      [IDEMPOTENCY_KEY_HEADER]: sentKey,
      "content-type": contentType ?? encoded?.headers.get("content-type") ?? "application/json",
    }),
    bytes:
      input instanceof Uint8Array
        ? input
        : encoded === undefined
          ? new TextEncoder().encode(JSON.stringify(input))
          : new Uint8Array(await encoded.arrayBuffer()),
  });
  const body: unknown = await outcome.response.json();
  if (!isJson(body)) throw new Error("the write answered no JSON object");
  const answered = "answered" in outcome && outcome.answered ? outcome : undefined;
  return {
    outcome,
    status: outcome.response.status,
    body,
    answered: "answered" in outcome ? outcome.answered : undefined,
    captured: !("captured" in outcome),
    reason: "reason" in outcome ? outcome.reason : undefined,
    key: outcome.response.headers.get(IDEMPOTENCY_KEY_HEADER),
    sentKey,
    brokenPointers: answered?.brokenPointers,
    uncheckedCheckBlocks: answered?.uncheckedCheckBlocks,
    dispatchRefusal: answered?.dispatchRefusal,
    storedText: answered?.storedText,
  };
}
