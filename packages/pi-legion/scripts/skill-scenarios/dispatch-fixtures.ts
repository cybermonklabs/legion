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
import { goModuleFile } from "./dispatch-blocks-environment";
import { type ParserBuildForms, SOURCE_FILES, selectParserBuild } from "./dispatch-blocks-glue";
import { artifactSlug } from "./dispatch-model";
import { artifactV2, picked, rows, without } from "./dispatch-v2";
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

export function checkoutParser(
  kept: string,
  build: (module: string, commit: string, binary: string) => unknown
): DispatchBlocks {
  const { commit, key } = parserCheckoutKey(ENVOY_MODULE, SOURCE_FILES);
  return keptDispatchBlocks(kept, key, (binary) => build(ENVOY_MODULE, commit, binary));
}

function prebuiltRepository(): RepositoryBuilds | undefined {
  const given = prebuiltProgram("SKILL_SCENARIOS_REPOSITORY_PARSERS");
  return given === undefined ? undefined : repositoryBuilds(given);
}

export function repositoryAskOracleNodes(directory: string): string {
  return (
    prebuiltRepository()?.askOracleNodes ??
    buildAskOracle(ENVOY_MODULE, path.join(directory, "ask-oracle"), "ownType")
  );
}

export function parserCheckoutKey(module: string, sources: readonly string[]) {
  const git = (...args: string[]) => {
    const result = Bun.spawnSync(["git", ...args], { cwd: module, env: gitEnvironment });
    if (result.exitCode !== 0) throw new Error(`git ${args.join(" ")} exited ${result.exitCode}`);
    return result.stdout.toString();
  };
  const commit = git("rev-parse", "HEAD").trim();
  const moduleFile = goModuleFile(module);
  const paths = [module, ...sources, moduleFile, path.join(path.dirname(moduleFile), "go.sum")];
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

function prebuiltServed(commit: string): ServedBuilds | undefined {
  const given = prebuiltProgram("SKILL_SCENARIOS_SERVED_PARSERS");
  if (given === undefined) return undefined;
  const builds = servedBuilds(given, commit);
  return existsSync(builds.parser) ? builds : undefined;
}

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

export function servedCheckout(commit: string, directory: string): string {
  servedParser(commit, directory);
  const prebuilt = prebuiltServed(commit);
  if (prebuilt !== undefined) return prebuilt.checkout;
  return keptCheckout(commit, directory);
}

export function servedAskOracle(commit: string, directory: string): string {
  const prebuilt = prebuiltServed(commit);
  if (prebuilt !== undefined) return prebuilt.askOracle;
  return buildAskOracle(
    path.join(servedCheckout(commit, directory), "packages/envoy"),
    path.join(directory, "ask-oracle"),
    "attributes"
  );
}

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

export function parserFor(commit: string): DispatchBlocks {
  const { binary, glue, docsGlue, declares } = repositoryParser();
  return new DispatchBlocks(binary, commit, glue, docsGlue, declares);
}

let fixtureForms: ParserBuildForms | undefined;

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

export function storedPlanTasks(markdown: string): PlanTask[] {
  return planTasks(storedText(markdown).blocks);
}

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

export const plansPath = (project: string) =>
  `/api/v2/projects/${project}/plans?planned_or_rated=true&limit=20`;
export const plansCountPath = (project: string) => `/api/v2/projects/${project}/plans?limit=1`;

export function capturedAnswer(path: string, body: unknown): CapturedRead {
  return { path, status: 200, contentType: "application/json", body: JSON.stringify(body) };
}

/**
 * Answers a read of documents at /api/v2 as Dispatch does, from `held`, which holds each document
 * under its /api/v1 address and in that form.
 */
export function documentsAtV2(route: string, held: Readonly<Record<string, unknown>>): unknown {
  const { pathname, searchParams } = new URL(route, "http://localhost");
  const own = pathname.replace("/api/v2/", "/api/v1/");
  const page = (items: readonly unknown[]) => ({
    items,
    total: items.length,
    limit: Number(searchParams.get("limit")),
    offset: Number(searchParams.get("offset")),
  });
  const [, id, versions, bytes] =
    /^\/api\/v1\/artifacts\/([^/]+)(\/versions(\/.+)?)?$/.exec(own) ?? [];
  if (id === undefined || bytes !== undefined) {
    const listed = held[own];
    return Array.isArray(listed) ? page(listed.map((artifact) => artifactV2(artifact))) : listed;
  }
  if (versions !== undefined) {
    const artifact = Object.values(held)
      .flat()
      .filter(isJson)
      .find((each) => each.id === id && Array.isArray(each.versions));
    return artifact === undefined ? undefined : page(rows(artifact.versions));
  }
  const include = searchParams.get("include");
  const version = searchParams.get("version");
  if (version !== null) {
    const read =
      held[`${own}/versions/${version}${include?.includes("blocks") ? "?blocks=true" : ""}`];
    if (read === undefined) return undefined;
    return isJson(read)
      ? {
          ...picked(read, ["markdown", "blocks"]),
          selected_version: without(read, ["markdown", "blocks"]),
        }
      : { selected_version: { number: Number(version) } };
  }
  if (include !== null)
    return held[`${own}/text${include.includes("blocks") ? "?blocks=true" : ""}`];
  const artifact = held[own];
  return isJson(artifact) ? artifactV2(artifact) : undefined;
}

/** The requests that a capture makes for `route`, a read at /api/v1 whose answer is in `held`. */
export function sentForDocument(route: string, held: Readonly<Record<string, unknown>>): string[] {
  const versions = (id: unknown) => `/api/v2/artifacts/${id}/versions?limit=200&offset=0`;
  const [, text, blocks] =
    /^\/api\/v1\/(artifacts\/[^/]+)\/text(\?blocks=true)?$/.exec(route) ?? [];
  if (text !== undefined)
    return [`/api/v2/${text}?include=${blocks === undefined ? "text" : "text%2Cblocks"}`];
  const [, list] = /^\/api\/v1\/(issues\/[^/]+\/artifacts)$/.exec(route) ?? [];
  if (list !== undefined)
    return [
      `/api/v2/${list}?limit=200&offset=0`,
      ...rows(held[route]).map((artifact) => versions(artifact.id)),
    ];
  const [, id, version] = /^\/api\/v1\/artifacts\/([^/]+)(\/versions\/.+)?$/.exec(route) ?? [];
  if (id === undefined) return [route];
  const own = `/api/v2/artifacts/${id}`;
  if (version === undefined) return [own, versions(id)];
  const named = `${own}?version=${version.slice("/versions/".length)}&include=text`;
  return isJson(held[route]) ? [named] : [named, `${own}${version}`];
}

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
    status: "todo",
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
    rank: "a0",
    needs: [],
    blocked_by: [],
    last_seq: 12,
    artifacts: [] as readonly object[],
    primary_artifact_id: "",
    plan_artifact_id: "",
    verification_artifact_id: "",
    decisions_artifact_id: "",
    open_asks: [],
    children: [],
    progress: { tasks: null, children: null },
    created_at,
    created_by: { kind: "session", id: "ses-architect" },
    updated_at: created_at,
    closed_at: null,
    ...fields,
  };
}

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

let sentWrites = 0;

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
