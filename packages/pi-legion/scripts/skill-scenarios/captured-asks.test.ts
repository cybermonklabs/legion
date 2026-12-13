import { beforeAll, expect, test } from "bun:test";
import { mkdirSync, writeFileSync } from "node:fs";
import path from "node:path";
import { spawnWithin } from "@legion/test-fixtures/row-clock";
import {
  temporaryDirectories,
  temporaryDirectory,
} from "@legion/test-fixtures/temporary-directories";
import { blockSchemaRead } from "./block-schema";
import {
  type CapturedAsk,
  type DispatchBlocks,
  ENVOY_MODULE,
  isRefusal,
  type ParsedText,
} from "./dispatch-blocks";
import { BUILD_ENVIRONMENT, environmentOf } from "./dispatch-blocks-environment";
import { ASK_GLUE, askGlue } from "./dispatch-blocks-glue";
import {
  capturedAnswer,
  dispatchIssue,
  repositoryParser,
  send,
  servedCheckout,
  servedParser,
} from "./dispatch-fixtures";
import { dispatchReplayStandIn } from "./dispatch-replay";
import { withGoOverlay } from "./go-overlay";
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
const servedDirectory = temporaryDirectory("skill-scenarios-captured-asks-served", {
  removeInBackground: true,
});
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
 *  and an independent direct call of its ask writer, built from the checkout of the commit kept
 *  beside that parser (servedCheckout): one fetch, checkout and parser build serve the suite. */
function servedBuild() {
  if (served !== undefined) return served;
  const build = servedParser(commit, servedDirectory);
  const module = path.join(servedCheckout(commit, servedDirectory), "packages/envoy");
  served = { build, module, oracle: buildAskOracle(module, servedDirectory, false) };
  return served;
}

/** The oracle calls the checkout directly, without the parser program or its ask-state glue. */
function buildAskOracle(module: string, directory: string, nodeOnly: boolean): string {
  const oracle = path.join(directory, "ask-oracle");
  const docs = path.join(directory, "oracle-docs.go");
  const main = path.join(directory, "oracle-main.go");
  writeFileSync(
    docs,
    `package docs
import (
  "github.com/sjawhar/envoy/internal/dispatch/model"
  "github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)
func SkillScenariosAskOracle(markdown, id, copied string, ask model.Ask) (map[string]any, error) {
  tree, err := pmdoc.ParseRendering(markdown)
  if err != nil { return nil, err }
  pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
    if node.Type == "ask" && ${nodeOnly ? "node.ID()" : "node.Attrs[pmdoc.BlockIDAttr]"} == id {
      ${nodeOnly ? "keptAskState(ask, copied)(node)" : "setAskServerAttributes(node, ask, copied, false)"}
    }
    return true
  })
  markdown, blocks, err := documentBlocks(tree)
  if err != nil { return nil, err }
  result := map[string]any{"markdown": markdown, "blocks": blocks}
  ${
    nodeOnly
      ? `served, _ := servedAskTree(tree, false)
  markdown, blocks, err = documentBlocks(served)
  if err != nil { return nil, err }
  result["read"] = map[string]any{"markdown": markdown, "blocks": blocks}`
      : ""
  }
  return result, nil
}
`
  );
  writeFileSync(
    main,
    `package main
import (
  "encoding/json"
  "os"
  "github.com/sjawhar/envoy/internal/dispatch/docs"
  "github.com/sjawhar/envoy/internal/dispatch/model"
)
func main() {
  var req struct { Markdown, ID, Copied string; Ask model.Ask }
  if err := json.NewDecoder(os.Stdin).Decode(&req); err != nil { panic(err) }
  answer, err := docs.SkillScenariosAskOracle(req.Markdown, req.ID, req.Copied, req.Ask)
  if err != nil { panic(err) }
  json.NewEncoder(os.Stdout).Encode(answer)
}
`
  );
  const built = withGoOverlay(
    {
      [path.join(module, "internal/dispatch/docs/skill_scenarios_ask_oracle.go")]: docs,
      [path.join(module, "cmd/ask-oracle/main.go")]: main,
    },
    (overlay) =>
      spawnWithin(
        { ...PARSER_BUILD, part: "build served ask oracle" },
        [
          "go",
          "build",
          "-overlay",
          overlay,
          "-trimpath",
          "-buildvcs=false",
          "-o",
          oracle,
          "./cmd/ask-oracle",
        ],
        { cwd: module, env: environmentOf(BUILD_ENVIRONMENT) }
      ),
    directory
  );
  expect([built.exitCode, built.stderr.toString()]).toEqual([0, ""]);
  return oracle;
}

type OracleRendering = {
  markdown: string;
  blocks: Pick<ParsedText["blocks"][number], "id" | "type" | "attributes">[];
};

function oracleText(
  source: string,
  entry = answered,
  binary = servedBuild().oracle
): OracleRendering & { read?: OracleRendering } {
  const result = Bun.spawnSync([binary], {
    stdin: new TextEncoder().encode(
      JSON.stringify({
        Markdown: source,
        ID: entry.block_id,
        Copied: entry.copied_from_document ?? "",
        Ask: {
          id: entry.copied_from ?? "",
          state: entry.state,
          answer: {
            user: entry.answered_by,
            at: entry.answered_at,
            selected: entry.selected,
            text: entry.answer,
          },
        },
      })
    ),
    stdout: "pipe",
    stderr: "pipe",
  });
  expect([result.exitCode, result.stderr.toString()]).toEqual([0, ""]);
  return JSON.parse(result.stdout.toString());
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

/** The replay stand-in of `fixture(build)` on loopback, which answers its reads from the capture
 *  and from `writes`, the answered writes it holds, and a GET of it that gives the status and the
 *  JSON body. The caller stops `server`. */
async function fixtureStandIn(build: DispatchBlocks) {
  const { writes, reads } = fixture(build);
  const server = await dispatchReplayStandIn(fresh(), {
    issueReadCounts: true,
    at,
    reads,
    withheld: [],
    writes,
    session: "ses-owner",
    onFault: (fault) => {
      throw new Error(fault.fault);
    },
  });
  const get = async (route: string) => {
    const response = await fetch(new URL(route, server.url));
    return { status: response.status, body: (await response.json()) as unknown };
  };
  return { writes, server, get };
}

// Catches a captured answer omitted before the first render or lost by an edit's tree rebuild.
test(
  "a captured answered ask survives edits with the served commit's own rendering",
  ...rowWithLimit(async () => {
    const { writes } = fixture();
    const initial = oracleText(markdown).markdown;
    for (const suffix of ["", "?blocks=true"]) {
      expect(read(writes, `/api/v1/artifacts/art-21/text${suffix}`).markdown).toBe(initial);
    }
    for (const addition of ["First addition.", "Second addition."]) {
      const result = await send(writes, "POST", "/api/v1/artifacts/art-21/edits", {
        ops: [{ op: "replace", find: "Context after.", with: `Context after.\n\n${addition}` }],
        actor,
      });
      expect([result.status, result.body.changed]).toEqual([200, true]);
      const text = read(writes, "/api/v1/artifacts/art-21/text?blocks=true");
      expect(text).not.toHaveProperty("asks");
      const oracle = oracleText(text.markdown);
      expect(text.markdown).toBe(oracle.markdown);
      expect(text.markdown).toContain('state="answered"');
      expect(text.markdown).toContain('answer="Use the early train."');
      const ask = text.blocks.find((block: { id: string }) => block.id === blockID);
      expect(ask.attributes).toEqual(
        oracle.blocks.find((block) => block.id === blockID)?.attributes
      );
    }
  }, PARSER_BUILD)
);

// Catches /blocks rendering the captured markdown without restoring its ask state first.
test(
  "a captured blocks read restores answered and copied ask attributes before listing",
  ...rowWithLimit(() => {
    const build = servedBuild().build;
    const copied = {
      ...answered,
      copied_from: "source-ask",
      copied_from_document: "dispatch://DEMO-20/spec",
    };
    const { writes, reads } = fixture(build, markdown, [copied]);
    const plain = build.under(JSON.parse(build.embeddedSchema())).blocks(markdown);
    if (isRefusal(plain)) throw new Error(plain.body.error);
    const captured = new ReplayWrites(
      [...reads, capturedAnswer("/api/v1/artifacts/art-21/blocks", plain.blocks)],
      { at },
      build
    );
    for (const replay of [writes, captured]) {
      const blocks = read(replay, "/api/v1/artifacts/art-21/blocks");
      expect(blocks.find((block: { id: string }) => block.id === blockID).attributes).toEqual(
        oracleText(markdown, copied).blocks.find((block) => block.id === blockID)?.attributes
      );
    }
  }, PARSER_BUILD)
);

// Catches losing the capture's counts or embedding while recomputing ranges and attributes.
test(
  "captured block metadata survives restored text and blocks reads without counting an ask twice",
  ...rowWithLimit(async () => {
    const build = servedBuild().build;
    const { reads } = fixture(build);
    const plain = build.under(JSON.parse(build.embeddedSchema())).blocks(markdown);
    if (isRefusal(plain)) throw new Error(plain.body.error);
    reads.push(
      capturedAnswer("/api/v1/artifacts/art-21/text?blocks=true", {
        markdown,
        asks: [answered],
        blocks: plain.blocks.map((block) => ({
          ...block,
          embedding: "pending",
          references: { asks: 2, comments: 4 },
        })),
      })
    );
    reads.push(
      capturedAnswer("/api/v1/issues/DEMO-21/asks", [
        {
          id: "anchored-ask",
          state: "answered",
          anchor: { artifact_id: "art-21", block_id: blockID },
        },
      ])
    );
    const writes = new ReplayWrites(reads, { at }, build);
    for (const path of [
      "/api/v1/artifacts/art-21/text?blocks=true",
      "/api/v1/artifacts/art-21/blocks",
    ]) {
      const body = read(writes, path);
      const blocks = Array.isArray(body) ? body : body.blocks;
      expect(blocks.find((block: { id: string }) => block.id === blockID)).toMatchObject({
        embedding: "pending",
        references: { asks: 2, comments: 4 },
      });
    }
    const edited = await send(writes, "POST", "/api/v1/artifacts/art-21/edits", {
      ops: [{ op: "replace", find: "Context after.", with: "Edited." }],
      actor,
    });
    expect(edited.status).toBe(200);
    expect(
      read(writes, "/api/v1/artifacts/art-21/blocks").find(
        (block: { id: string }) => block.id === blockID
      )
    ).toMatchObject({ embedding: "pending", references: { asks: 2, comments: 4 } });
    const held = writes.memory.document("art-21")?.text;
    if (held === undefined || isRefusal(held)) throw new Error("edited text was not held");
    const changed = held.blocks.find((block) => block.markdown.includes("Edited."));
    if (changed === undefined) throw new Error("edited paragraph was not listed");
    expect(
      read(writes, "/api/v1/artifacts/art-21/blocks").find(
        (block: { id: string }) => block.id === changed.id
      )
    ).not.toHaveProperty("embedding");
  }, PARSER_BUILD)
);

// Catches restoration before nameListed, which would leave the captured id's answer unapplied.
test(
  "captured ask state is applied after the listing assigns the block ids",
  ...rowWithLimit(() => {
    const build = servedBuild().build;
    const parser = build.under(JSON.parse(build.embeddedSchema()));
    const plain = parser.blocks(markdown);
    if (isRefusal(plain)) throw new Error(plain.body.error);
    const current = repository;
    const captured = current.under(JSON.parse(current.embeddedSchema())).blocks(markdown);
    if (isRefusal(captured)) throw new Error(captured.body.error);
    expect(captured.blocks.map((block) => block.type)).toEqual(
      plain.blocks.map((block) => block.type)
    );
    const entry = { ...answered, block_id: "a-listed" };
    const listed = captured.blocks.map((block, index) => ({
      ...block,
      id: block.id === blockID ? entry.block_id : `captured-${index}`,
    }));
    const restored = parser.blocks(markdown, { listed, asks: [entry] });
    if (isRefusal(restored)) throw new Error(restored.body.error);
    expect(restored.blocks.map((block) => block.id)).toEqual(listed.map((block) => block.id));
    expect(restored.markdown).toBe(
      oracleText(markdown.replace(`#${blockID}`, "#a-listed"), entry).markdown
    );
    const empty = parser.blocks(markdown, { asks: [{ block_id: blockID }] });
    if (isRefusal(empty)) throw new Error(empty.body.error);
    expect(empty.markdown).toBe(plain.markdown);
  }, PARSER_BUILD)
);

// Catches positional naming when a captured listing is incomplete or disagrees in type: such a
// listing names a block only where a listed block has its type and its exact range.
test(
  "a missing or differently typed listed block retains the sparse range fallback",
  ...rowWithLimit(() => {
    const build = servedBuild().build;
    const parser = build.under(JSON.parse(build.embeddedSchema()));
    const source = "First paragraph.\n\nSecond paragraph.\n\nThird paragraph.\n";
    const plain = parser.blocks(source);
    if (isRefusal(plain)) throw new Error(plain.body.error);
    expect(plain.blocks).toHaveLength(3);
    const listed = plain.blocks.map((block, index) => ({ ...block, id: `listed-${index}` }));
    const missing = parser.blocks(source, { listed: listed.slice(1) });
    if (isRefusal(missing)) throw new Error(missing.body.error);
    expect(missing.blocks[0]?.id).not.toBe("listed-1");
    expect(missing.blocks.slice(1).map((block) => block.id)).toEqual(["listed-1", "listed-2"]);
    const changedType = parser.blocks(source, {
      listed: listed.map((block, index) => (index === 1 ? { ...block, type: "heading" } : block)),
    });
    if (isRefusal(changedType)) throw new Error(changedType.body.error);
    expect(changedType.blocks[0]?.id).toBe("listed-0");
    expect(changedType.blocks[1]?.id).not.toBe("listed-1");
    expect(changedType.blocks[2]?.id).toBe("listed-2");
  }, PARSER_BUILD)
);

// Catches replacement parsing resetting server state even though the upload carries the ask's id.
test(
  "uploads over a captured document retain the served ask answer through repeated replacements",
  ...rowWithLimit(async () => {
    const { writes } = fixture();
    for (const [source, expected] of [
      [`${markdown}\nFirst upload.\n`, `${markdown}\nFirst upload.\n`],
      [
        `${markdown.replace(`#${blockID} `, "")}\nSecond upload.\n`,
        `${markdown}\nSecond upload.\n`,
      ],
    ] as const) {
      const uploaded = await send(writes, "POST", "/api/v1/issues/DEMO-21/artifacts", {
        name: "spec.md",
        content: source,
        actor,
      });
      expect(uploaded.status).toBe(201);
      const text = read(writes, "/api/v1/artifacts/art-21/text");
      const oracle = oracleText(expected);
      expect(text.markdown).toBe(oracle.markdown);
      expect(text.markdown).toContain('state="answered"');
      expect(
        read(writes, "/api/v1/artifacts/art-21/blocks").find(
          (block: { id: string }) => block.id === blockID
        ).attributes
      ).toEqual(oracle.blocks.find((block) => block.id === blockID)?.attributes);
    }
  }, PARSER_BUILD)
);

// Catches a captured answer dropped once a write removes its ask block, so the block a later write
// brings back under the same id reads open, where Dispatch gives it back the state it had: it keeps
// the row of an answered ask whose block leaves the document, and the block that comes back is
// indexed by that row again (docs/ask_blocks.go reconcileAskBlocks). Both forms of the ask-state
// glue: the served commit's attributes, against the oracle of its own writer, and this
// repository's node asks, whose text read answers the entry in its asks member.
test(
  "an answered ask whose block a write removes reads answered again once a later write brings the block back",
  ...rowWithLimit(async () => {
    const textPath = "/api/v1/artifacts/art-21/text";
    const remove = { ops: [{ op: "delete", block: blockID }], actor };
    const restore = { name: "spec.md", content: markdown, actor };
    const { writes } = fixture();
    expect((await send(writes, "POST", "/api/v1/artifacts/art-21/edits", remove)).status).toBe(200);
    expect(read(writes, textPath).markdown).not.toContain(":::ask");
    const restored = await send(writes, "POST", "/api/v1/issues/DEMO-21/artifacts", restore);
    expect(restored.status).toBe(201);
    const oracle = oracleText(markdown);
    const text = read(writes, textPath);
    expect(text.markdown).toBe(oracle.markdown);
    expect(text.markdown).toContain('state="answered"');
    expect(text.markdown).toContain('answer="Use the early train."');
    expect(
      read(writes, "/api/v1/artifacts/art-21/blocks").find(
        (block: { id: string }) => block.id === blockID
      ).attributes
    ).toEqual(oracle.blocks.find((block) => block.id === blockID)?.attributes);

    const nodes = fixture(repository).writes;
    expect((await send(nodes, "POST", "/api/v1/artifacts/art-21/edits", remove)).status).toBe(200);
    expect(read(nodes, textPath)).not.toHaveProperty("asks");
    expect((await send(nodes, "POST", "/api/v1/issues/DEMO-21/artifacts", restore)).status).toBe(
      201
    );
    expect(read(nodes, textPath).asks).toEqual([answered]);
  }, PARSER_BUILD)
);

// Catches answering held text with an empty asks member when this build stores answers on nodes.
test(
  "node-only served builds retain captured text asks through edits and uploads without writing answer attributes",
  ...rowWithLimit(async () => {
    const build = repository;
    const { writes } = fixture(build);
    const oracle = buildAskOracle(ENVOY_MODULE, fresh(), true);
    const initial = oracleText(markdown, answered, oracle);
    if (initial.read === undefined) throw new Error("node oracle omitted the served rendering");
    expect(read(writes, "/api/v1/artifacts/art-21/text").markdown).toBe(initial.read.markdown);
    expect(writes.memory.document("art-21")?.markdown).toBe(initial.markdown);
    const textPath = "/api/v1/artifacts/art-21/text";
    expect(read(writes, textPath).asks).toEqual([answered]);
    const edit = await send(writes, "POST", "/api/v1/artifacts/art-21/edits", {
      ops: [{ op: "replace", find: "Context after.", with: "Edited." }],
      actor,
    });
    expect(edit.status).toBe(200);
    const upload = await send(writes, "POST", "/api/v1/issues/DEMO-21/artifacts", {
      name: "spec.md",
      content: `${markdown}\nUploaded.\n`,
      actor,
    });
    expect(upload.status).toBe(201);
    const expected = oracleText(`${markdown}\nUploaded.\n`, answered, oracle);
    if (expected.read === undefined) throw new Error("node oracle omitted the served rendering");
    expect(read(writes, "/api/v1/artifacts/art-21/versions/3").markdown).toBe(expected.markdown);
    const storedAsk = read(writes, "/api/v1/artifacts/art-21/blocks").find(
      (block: { id: string }) => block.id === blockID
    );
    expect(storedAsk.attributes).toEqual(
      expected.blocks.find((block) => block.id === blockID)?.attributes
    );
    for (const suffix of ["", "?blocks=true"]) {
      const text = read(writes, `${textPath}${suffix}`);
      expect(text.asks).toEqual([answered]);
      expect(text.markdown).toBe(expected.read.markdown);
      if (suffix !== "") {
        const servedAsk = text.blocks.find((block: { id: string }) => block.id === blockID);
        expect(servedAsk.attributes).toEqual(
          expected.read.blocks.find((block) => block.id === blockID)?.attributes
        );
      }
      expect(text.markdown).not.toContain("answered_by=");
      expect(text.markdown).not.toContain("answer=");
    }
    const dropped = await send(writes, "POST", "/api/v1/artifacts/art-21/edits", {
      ops: [{ op: "delete", block: blockID }],
      actor,
    });
    expect(dropped.status).toBe(200);
    expect(read(writes, textPath)).not.toHaveProperty("asks");
  }, PARSER_BUILD)
);

// Catches a text read's asks member listing only the ask blocks the capture answered, where
// Dispatch's lists every ask block of the text in document order, one no ask indexes by its id
// alone.
test("a node-asks build's text read lists each ask block in document order, one the run added by its id alone", async () => {
  const { writes } = fixture(repository);
  const added = `:::ask{#a-added urgency="med" multiple="false"}
Ship the docs too?

- Yes: With the code.
- No: After it.
:::
`;
  const upload = await send(writes, "POST", "/api/v1/issues/DEMO-21/artifacts", {
    name: "spec.md",
    content: `${markdown}\n${added}`,
    actor,
  });
  expect(upload.status).toBe(201);
  for (const route of [
    "/api/v1/artifacts/art-21/text",
    "/api/v1/artifacts/art-21/text?blocks=true",
    "/api/v1/issues/DEMO-21/artifacts/spec/text",
  ]) {
    expect([route, read(writes, route).asks]).toEqual([route, [answered, { block_id: "a-added" }]]);
  }
});

// Catches asks anchored to blocks being hard-coded to zero, double-counted across reads, or
// counted from inline metadata instead of the asks table's anchors; and a table cell listed as a
// block of its own, or named otherwise than the captured read lists it under its table, which
// leaves the asks anchored to it off the table's count.
test("block references count captured anchored asks in every state and include table descendants", () => {
  const build = repository;
  const source = "| Heading |\n| --- |\n| Value |\n";
  const parser = build.under(JSON.parse(build.embeddedSchema()));
  const parsed = parser.blocks(source);
  if (isRefusal(parsed)) throw new Error(parsed.body.error);
  const table = parsed.blocks.find((block) => block.type === "table");
  const cell = table?.table?.rows.at(-1)?.cells.at(-1)?.id;
  if (table === undefined || cell === undefined || !table.descendants?.includes(cell))
    throw new Error("table fixture has no descendant cell");
  const { reads } = fixture(build, source, []);
  const row = (id: string, state: string) => ({
    id,
    state,
    kind: "question",
    issue_key: "DEMO-21",
    artifact_id: null,
    anchor: { artifact_id: "art-21", block_id: cell },
  });
  const asks = [
    row("open-ask", "open"),
    row("answered-ask", "answered"),
    row("resolved-ask", "resolved"),
  ];
  // Dispatch's read answers each block without the parser's `markdown` and `descendants`
  // (model.ArtifactBlock), so the cell's id reaches the replay only under the table's rows.
  reads.push(
    capturedAnswer("/api/v1/artifacts/art-21/text?blocks=true", {
      markdown: source,
      blocks: parsed.blocks.map(
        ({ markdown: _markdown, descendants: _descendants, ...block }) => block
      ),
      asks: [],
    })
  );
  reads.push(capturedAnswer("/api/v1/issues/DEMO-21/asks", asks));
  reads.push(capturedAnswer("/api/v1/asks/answered-ask", { ask: asks[1] }));
  const writes = new ReplayWrites(reads, { at }, build);
  const blocks = read(writes, "/api/v1/artifacts/art-21/blocks");
  expect(blocks.map((block: { id: string }) => block.id)).toEqual([table.id]);
  const listed = blocks.find((block: { id: string }) => block.id === table.id);
  expect(listed.table.rows.at(-1).cells.at(-1).id).toBe(cell);
  expect(listed.references.asks).toBe(3);
});

// Catches the proxy bypassing restoration for a text read that precedes every write.
test(
  "the replay serves restored captured text before the first write",
  ...rowWithLimit(async () => {
    const { writes, reads } = fixture();
    const directory = fresh();
    const server = await dispatchReplayStandIn(directory, {
      issueReadCounts: true,
      at,
      reads,
      withheld: [],
      writes,
      session: "ses-owner",
      onFault: (fault) => {
        throw new Error(fault.fault);
      },
    });
    try {
      const initial = oracleText(markdown).markdown;
      for (const path of [
        "/api/v1/artifacts/art-21/text?blocks=true",
        "/api/v1/issues/DEMO-21/artifacts/spec/text",
        "/api/v1/issues/DEMO-21/artifacts/spec-md/text?blocks=true",
      ]) {
        const response = await fetch(new URL(path, server.url));
        expect(response.status).toBe(200);
        const text = (await response.json()) as { markdown: string };
        expect(text.markdown).toBe(initial);
      }
    } finally {
      await server.stop(true);
    }
  }, PARSER_BUILD)
);

// Catches the stand-in answering a document read that names its one-value `blocks` member twice
// with the first value, where the served Dispatch's route layer refuses the repeat before any
// handler reads it, 400 INVALID_QUERY (api/server.go refuseRepeatedQueryKeys): the read as a run's
// `dispatch api --path` or curl sends it, of captured text before any write and of held text and
// a held version after one. The row below is its control.
test(
  "[repeat-query] where the served Dispatch refuses a repeated query key, the stand-in refuses a document read that repeats blocks 400 INVALID_QUERY",
  ...rowWithLimit(async () => {
    const { writes, server, get } = await fixtureStandIn(repository);
    try {
      const refusesRepeat = async (route: string) => {
        const once = await get(`${route}?blocks=true`);
        expect({ route, ...once }).toEqual({
          route,
          status: 200,
          body: read(writes, `${route}?blocks=true`),
        });
        const twice = await get(`${route}?blocks=true&blocks=false`);
        expect({ route, ...twice }).toMatchObject({
          route,
          status: 400,
          body: { code: "INVALID_QUERY" },
        });
      };
      await refusesRepeat("/api/v1/artifacts/art-21/text");
      const edited = await send(writes, "POST", "/api/v1/artifacts/art-21/edits", {
        ops: [{ op: "replace", find: "Context after.", with: "Edited." }],
        actor,
      });
      expect(edited.status).toBe(200);
      await refusesRepeat("/api/v1/artifacts/art-21/text");
      await refusesRepeat("/api/v1/artifacts/art-21/versions/2");
    } finally {
      await server.stop(true);
    }
  }, PARSER_BUILD)
);

// Catches the stand-in refusing a repeated query member, or answering it with its last value,
// where the served Dispatch is older than the route layer's repeated-key refusal and its handlers
// read each member's first value (api/artifacts.go reads `blocks` with url.Values.Get), on the
// reads of the row above, which is its control.
test(
  "[repeat-query] where the served Dispatch reads a repeated query key's first value, the stand-in answers a document read that repeats blocks with the first value",
  ...rowWithLimit(async () => {
    const { writes, server, get } = await fixtureStandIn(servedBuild().build);
    try {
      const text = "/api/v1/artifacts/art-21/text";
      const listed = read(writes, `${text}?blocks=true`).blocks;
      expect(listed.find((block: { id: string }) => block.id === blockID)).toMatchObject({
        type: "ask",
      });
      expect(read(writes, `${text}?blocks=false`)).not.toHaveProperty("blocks");
      const answersFirst = async (route: string) => {
        for (const [first, second] of [
          ["true", "false"],
          ["false", "true"],
        ]) {
          const twice = await get(`${route}?blocks=${first}&blocks=${second}`);
          expect({ route, ...twice }).toEqual({
            route,
            status: 200,
            body: read(writes, `${route}?blocks=${first}`),
          });
        }
      };
      await answersFirst(text);
      const edited = await send(writes, "POST", "/api/v1/artifacts/art-21/edits", {
        ops: [{ op: "replace", find: "Context after.", with: "Edited." }],
        actor,
      });
      expect(edited.status).toBe(200);
      await answersFirst(text);
      await answersFirst("/api/v1/artifacts/art-21/versions/2");
    } finally {
      await server.stop(true);
    }
  }, PARSER_BUILD)
);

// Catches guessed glue forms, test-only declarations, comments, or unsupported signatures.
test(
  "ask-state glue follows the served docs declarations and rejects unknown writers",
  ...rowWithLimit(() => {
    expect(askGlue(servedBuild().module, commit)).toBe(ASK_GLUE.forms.attributes.source);
    expect(askGlue(ENVOY_MODULE, commit)).toBe(ASK_GLUE.forms.nodes.source);
    const module = fresh();
    const docs = path.join(module, "internal/dispatch/docs");
    mkdirSync(docs, { recursive: true });
    const declaration =
      "func setAskServerAttributes(node *pmdoc.Node, ask model.Ask, copied string, withholdAnswer bool) (changed, answered bool)";
    writeFileSync(path.join(docs, "ask_test.go"), `package docs\n${declaration} { return }\n`);
    writeFileSync(path.join(docs, "ask.go"), `package docs\n// ${declaration}\n`);
    expect(() => askGlue(module, commit)).toThrow("it declares none");
    writeFileSync(
      path.join(docs, "ask.go"),
      "package docs\nfunc setAskServerAttributes(node *pmdoc.Node) bool { return false }\n"
    );
    expect(() => askGlue(module, commit)).toThrow("setAskServerAttributes(node *pmdoc.Node) bool");
    writeFileSync(path.join(docs, "ask.go"), `package docs\n${declaration} { return }\n`);
    expect(askGlue(module, commit)).toBe(ASK_GLUE.forms.attributes.source);
  }, PARSER_BUILD)
);
