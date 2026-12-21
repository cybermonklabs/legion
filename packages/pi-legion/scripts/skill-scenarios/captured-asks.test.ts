import { beforeAll, expect } from "bun:test";
import path from "node:path";
import {
  temporaryDirectories,
  temporaryDirectory,
} from "@legion/test-fixtures/temporary-directories";
import { blockSchemaRead } from "./block-schema";
import type { CapturedAsk, DispatchBlocks } from "./dispatch-blocks";
import {
  capturedAnswer,
  dispatchIssue,
  repositoryParser,
  servedAskOracle,
  servedCheckout,
  servedParser,
} from "./dispatch-fixtures";
import { ReplayWrites } from "./replay-writes";
import { PARSER_BUILD, rowWithLimit } from "./test-limit";

/** The tests' parser (repositoryParser), built or opened in this file's beforeAll under one
 *  shared PARSER_BUILD allowance for the kept-build wait and any cold Go build after a holder dies.
 *  A run that selects no row of this file builds nothing. */
let repository: DispatchBlocks;
beforeAll(
  ...rowWithLimit(() => {
    repository = repositoryParser();
  }, PARSER_BUILD)
);

const fresh = temporaryDirectories("skill-scenarios-captured-asks");
const servedDirectory = temporaryDirectory("skill-scenarios-captured-asks-served");
const commit = "36267ca7f326fe9dc622d65c27a76e24c028df27";
const at = "2026-01-01T00:00:00Z";
const actor = { kind: "session", id: "ses-owner" };
const blockID = "a-answer";
const markdown = `:::ask{#${blockID} urgency="med" multiple="false"}
Ship on Monday?

- Yes: Monday.
- No: Later.
:::

Context after.
`;
const answered: CapturedAsk = {
  block_id: blockID,
  state: "answered",
  answered_by: "person",
  answered_at: "2026-01-01T00:00:00.123456789Z",
  selected: ["Yes: Monday."],
  answer: "Use the early train.",
};

let served: { build: DispatchBlocks; module: string; oracle: string } | undefined;

/** The served commit's parser, kept and shared with the other files that read it (servedParser),
 *  and an independent direct call of its ask writer (servedAskOracle), both from the checkout of
 *  the commit kept beside that parser (servedCheckout), or the builds served-parsers.ts made of it
 *  ahead of the run: one fetch, checkout and parser build serve the suite. */
function servedBuild() {
  if (served !== undefined) return served;
  const build = servedParser(commit, servedDirectory);
  const module = path.join(servedCheckout(commit, servedDirectory), "packages/envoy");
  served = { build, module, oracle: servedAskOracle(commit, servedDirectory) };
  return served;
}

function fixture(build = servedBuild().build, source = markdown, asks = [answered]) {
  const artifact = {
    id: "art-21",
    issue_key: "DEMO-21",
    project: "DEMO",
    kind: "doc",
    name: "spec.md",
    slug: "spec-md",
    ref_key: "DEMO-21/spec-md",
    primary: true,
    created_by: actor,
    created_at: at,
    session_id: null,
    versions: [{ number: 1, authors: [actor], created_at: at, named: false, summary: null }],
  };
  const reads = [
    blockSchemaRead(build.embeddedSchema()),
    capturedAnswer(
      "/api/v1/issues/DEMO-21",
      dispatchIssue("DEMO-21", null, {
        created_at: at,
        artifacts: [artifact],
        primary_artifact_id: artifact.id,
      })
    ),
    capturedAnswer("/api/v1/artifacts/art-21/text", {
      markdown: source,
      asks,
      token: `sha256:${"a".repeat(64)}`,
      version: 1,
      unsettled: false,
    }),
  ];
  return { writes: new ReplayWrites(reads, { at }, build), reads };
}

function read(writes: ReplayWrites, route: string) {
  const url = new URL(route, "http://127.0.0.1");
  const result =
    writes.memory.read(url.pathname, url.searchParams) ??
    writes.memory.capturedText(url.pathname, url.searchParams) ??
    writes.memory.capturedBlocks(url.pathname, url.searchParams);
  if (result === undefined) throw new Error(`no replay answer for ${route}`);
  expect(result.status).toBe(200);
  return JSON.parse(String(result.body));
}
