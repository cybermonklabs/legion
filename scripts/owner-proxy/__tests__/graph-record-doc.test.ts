import { expect, test } from "bun:test";
import { Unreadable } from "../../../skills/owner-proxy/scripts/lib/commands.ts";
import { newEntry, renderEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import {
  artifactCreateReceipt,
  type RecordDeps,
  recordName,
  recordSlug,
} from "../../../skills/owner-proxy/scripts/lib/record-doc.ts";
import { type GraphEntry, parseGraphEntry, renderGraphEntry } from "../graph/entry.ts";
import { sha256Hex } from "../graph/frontmatter.ts";
import { appendRecordEntry, readDayRecord, readRecordEntries } from "../graph/record.ts";
import { DispatchDocuments } from "./fixtures/dispatch-documents.ts";

const DAY = "2026-12-10";
const NAME = recordName(DAY);
const SLUG = recordSlug(DAY);

function entry(over: Partial<GraphEntry>): GraphEntry {
  return parseGraphEntry({
    kind: "graph_items",
    id: "01930000-0000-7000-8000-000000000001",
    at: `${DAY}T12:00:00.000Z`,
    session: "01930000-0000-7000-8000-0000000000ff",
    item: "questions/a.md",
    revision: sha256Hex("questions/a.md"),
    roles: ["waiting_on"],
    mode: "shadow",
    state: "in_progress",
    verdict: null,
    act: null,
    evidence: [],
    reason: "listed: new",
    sha_after: null,
    sha_expected: null,
    reverse: null,
    ...over,
  });
}

const LISTED = entry({});
const CLOSED = entry({
  at: `${DAY}T12:05:00.000Z`,
  session: "judge-1",
  state: "final",
  verdict: "close",
  act: {
    type: "close",
    status: "answered",
    evidence: { source: "slack:C1/1", quote: "Decided: yes.", tier: 1 },
  },
  evidence: ["slack:C1/1"],
  reason: "The counterparty's later message settles it.",
});

test("the legacy graph reader can read its own entries beside a typed ledger entry", () => {
  const typed = newEntry({
    kind: "graph_items",
    type: "found",
    at: `${DAY}T12:01:00.000Z`,
    item: "dispatch://REC-1/ask/graph",
    revision: null,
    session: "proxy",
    actor: "proxy",
    mode: "shadow",
  });
  const markdown = `## graph_items\n\n${renderGraphEntry(LISTED)}\n${renderEntry(typed)}`;
  expect(readRecordEntries(markdown)).toEqual({ entries: [LISTED], bad: [] });
});

const OTHERS = `# Owner proxy record ${DAY}\n\n## graph_items\n\n## code_owner_reviews\n\n**code_owner_reviews** \`acme/app#4\` · approve (shadow) · The change touches only tests.\n`;

function depsOf(docs: DispatchDocuments): RecordDeps {
  return {
    dispatchGet: async (path) =>
      docs.answer(path) ?? { status: 404, body: { error: "NOT_FOUND: not found" } },
    dispatchArtifact: docs.artifact,
    dispatchDocEdit: docs.docEdit,
  };
}

function edits(docs: DispatchDocuments): string[] {
  return docs.calls.filter((call) => call.startsWith("dispatch doc-edit"));
}

test("a missing day document is created once, and a second writer's create is refused and reads it again", async () => {
  const docs = new DispatchDocuments();
  expect(await appendRecordEntry(depsOf(docs), "REC", LISTED)).toEqual({ ok: true, sends: 1 });
  expect(await appendRecordEntry(depsOf(docs), "REC", CLOSED)).toEqual({ ok: true, sends: 1 });
  expect(docs.calls.filter((call) => call.startsWith("dispatch artifact"))).toEqual([
    `dispatch artifact --project REC --name ${NAME}`,
  ]);
  const made = docs.markdown("REC", SLUG) ?? "";
  expect(made.startsWith(`# Owner proxy record ${DAY}\n\n## graph_items\n\n**graph_items**`)).toBe(
    true
  );
  expect(readRecordEntries(made)).toEqual({
    entries: [LISTED, { ...CLOSED, evidence: [] }],
    bad: [],
  });

  const raced = new DispatchDocuments();
  const deps = depsOf(raced);
  deps.dispatchArtifact = async (project, name, content) => {
    raced.put(project, name, OTHERS);
    return raced.artifact(project, name, content);
  };
  expect(await appendRecordEntry(deps, "REC", LISTED)).toEqual({ ok: true, sends: 1 });
  const kept = raced.markdown("REC", SLUG) ?? "";
  expect(kept.endsWith(OTHERS.slice(OTHERS.indexOf("## code_owner_reviews")))).toBe(true);
  expect(readRecordEntries(kept).entries).toEqual([LISTED]);
  expect(raced.version("REC", SLUG)).toBe(2);
});

test("the record keeps a close act's one source, and none of the judge's evidence list", async () => {
  const docs = new DispatchDocuments();
  const earlier = "https://dispatch.example/issues/ACME-1/asks/an-earlier-answer";
  const judged = { ...CLOSED, evidence: ["slack:C1/1", earlier] };
  expect(await appendRecordEntry(depsOf(docs), "REC", judged)).toEqual({ ok: true, sends: 1 });
  const made = docs.markdown("REC", SLUG) ?? "";
  expect(made).not.toContain(earlier);
  expect(made).toContain("slack:C1/1");
  expect(readRecordEntries(made).entries).toEqual([{ ...judged, evidence: [] }]);
  expect(await appendRecordEntry(depsOf(docs), "REC", judged)).toEqual({ ok: true, sends: 0 });
});

test("an entry recorded with its evidence list, as an older writer left it, is held: a retry sends nothing", async () => {
  const docs = new DispatchDocuments();
  docs.put(
    "REC",
    NAME,
    `# Owner proxy record ${DAY}\n\n## graph_items\n\n${renderGraphEntry(CLOSED)}`
  );
  expect(readRecordEntries(docs.markdown("REC", SLUG) ?? "").entries).toEqual([CLOSED]);
  expect(await appendRecordEntry(depsOf(docs), "REC", CLOSED)).toEqual({ ok: true, sends: 0 });
  expect(edits(docs)).toEqual([]);
});

test("another writer's version in between reads again and appends once", async () => {
  const docs = new DispatchDocuments();
  docs.put("REC", NAME, OTHERS);
  const deps = depsOf(docs);
  let between = true;
  deps.dispatchDocEdit = async (edit) => {
    if (between) {
      between = false;
      const theirs = docs.blockId("REC", SLUG, "**code_owner_reviews**");
      docs.insert("REC", SLUG, `block:${theirs}`, "**code_owner_reviews** `acme/app#5` · ask");
    }
    return docs.docEdit(edit);
  };
  expect(await appendRecordEntry(deps, "REC", LISTED)).toEqual({ ok: true, sends: 2 });
  const markdown = docs.markdown("REC", SLUG) ?? "";
  expect(readRecordEntries(markdown).entries).toEqual([LISTED]);
  const section = markdown.indexOf("## code_owner_reviews");
  expect(markdown.indexOf("**graph_items**")).toBeGreaterThan(markdown.indexOf("## graph_items"));
  expect(markdown.indexOf("**graph_items**")).toBeLessThan(section);
  expect(markdown.slice(section)).toContain("`acme/app#4` · approve");
  expect(markdown.slice(section)).toContain("`acme/app#5` · ask");
  expect(edits(docs)).toHaveLength(2);
});

test("an entry already in the document after a lost answer is not sent again", async () => {
  const docs = new DispatchDocuments();
  docs.put("REC", NAME, OTHERS);
  const deps = depsOf(docs);
  deps.dispatchDocEdit = async (edit) => {
    await docs.docEdit(edit);
    return { ok: false, text: "DATABASE_BUSY: the write may or may not have taken effect" };
  };
  expect(await appendRecordEntry(deps, "REC", LISTED)).toEqual({ ok: true, sends: 1 });
  expect(await appendRecordEntry(depsOf(docs), "REC", LISTED)).toEqual({ ok: true, sends: 0 });
  expect(readRecordEntries(docs.markdown("REC", SLUG) ?? "").entries).toEqual([LISTED]);
  expect(edits(docs)).toHaveLength(1);
});

test("three refused sends leave the entry out and say why, never a fourth send", async () => {
  const docs = new DispatchDocuments();
  docs.put("REC", NAME, OTHERS);
  const deps = depsOf(docs);
  deps.dispatchDocEdit = async () => ({
    ok: false,
    text: "EDIT_QUEUE_FULL: too many writes wait for this document\nRetry-After: 2",
  });
  expect(await appendRecordEntry(deps, "REC", LISTED)).toEqual({
    ok: false,
    sends: 3,
    full: false,
    reason:
      "3 sends were refused, the last: EDIT_QUEUE_FULL: too many writes wait for this document",
  });
  expect(readRecordEntries(docs.markdown("REC", SLUG) ?? "").entries).toEqual([]);
});

test("an accepted send whose entry does not read back is reported, never counted as written", async () => {
  const docs = new DispatchDocuments();
  docs.put("REC", NAME, OTHERS);
  const deps = depsOf(docs);
  deps.dispatchDocEdit = async () => ({ ok: true, text: "" });
  expect(await appendRecordEntry(deps, "REC", LISTED)).toEqual({
    ok: false,
    sends: 1,
    full: false,
    reason: "the send was accepted, but the entry does not read back",
  });
  expect(await appendRecordEntry(depsOf(docs), "REC", LISTED)).toEqual({ ok: true, sends: 1 });
});

test("a read Dispatch answers with no route is unreadable, never a document to make", async () => {
  const docs = new DispatchDocuments();
  const deps = depsOf(docs);
  const route = "NO_ROUTE: no route for GET /api/v2/artifacts";
  const seen: string[] = [];
  deps.dispatchGet = async (path) => {
    seen.push(path);
    return { status: 404, body: { error: route } };
  };
  const read = await readDayRecord(deps.dispatchGet, "REC", DAY).catch((e: unknown) => e);
  expect(read).toBeInstanceOf(Unreadable);
  const why = (read as Unreadable).message;
  const path = `/api/v2/artifacts?project=REC&issue=none&slug=${SLUG}&limit=2`;
  expect(why).toContain(NAME);
  expect(why.replace(path, "").replace(route, "")).toContain("REC");
  expect(why).toContain(path);
  expect(why).toContain("404");
  expect(why).toContain(route);
  expect(await appendRecordEntry(deps, "REC", LISTED)).toEqual({
    ok: false,
    sends: 0,
    full: false,
    reason: why,
  });
  expect(docs.calls).toEqual([]);
  expect(seen).toEqual([path, path]);
});

test("a document with no section of the kind gets its heading with the first entry", async () => {
  const docs = new DispatchDocuments();
  const theirs = `# Owner proxy record ${DAY}\n\n## code_owner_reviews\n\n**code_owner_reviews** \`acme/app#4\` · approve (shadow)\n`;
  docs.put("REC", NAME, theirs);
  expect(await appendRecordEntry(depsOf(docs), "REC", LISTED)).toEqual({ ok: true, sends: 1 });
  expect(await appendRecordEntry(depsOf(docs), "REC", CLOSED)).toEqual({ ok: true, sends: 1 });
  const markdown = docs.markdown("REC", SLUG) ?? "";
  expect(markdown.startsWith(theirs.trimEnd())).toBe(true);
  expect(markdown.match(/^## graph_items$/gm)).toHaveLength(1);
  expect(readRecordEntries(markdown).entries).toEqual([LISTED, { ...CLOSED, evidence: [] }]);
});

test("a graph entry follows the right heading after multibyte text", async () => {
  const docs = new DispatchDocuments();
  docs.put(
    "REC",
    NAME,
    "# Owner proxy record\n\nNotes from Montréal\n\n## graph_items\n\n## code_owner_reviews\n\nReview notes\n"
  );
  expect(await appendRecordEntry(depsOf(docs), "REC", LISTED)).toEqual({ ok: true, sends: 1 });

  const markdown = docs.markdown("REC", SLUG) ?? "";
  expect(markdown).toMatch(/^## graph_items\n\n\*\*graph_items\*\* .*$/m);
  expect(markdown).toEndWith("## code_owner_reviews\n\nReview notes\n");
});

function listedBlocks(markdown: string, blocks: readonly (readonly [string, string])[]) {
  const bytes = Buffer.from(markdown);
  let from = 0;
  return blocks.map(([type, text], n) => {
    from = bytes.indexOf(text, from);
    if (from === -1) throw new Error(`no ${type} ${text} in the document`);
    return { id: `b${n}`, type, from, to: from + Buffer.byteLength(text) };
  });
}

test.each([
  [
    "a list item holding two paragraphs",
    "- The operator's note on the day.\n\n  It goes on in a second paragraph.",
    [
      ["list_item", "- The operator's note on the day.\n\n  It goes on in a second paragraph."],
      ["paragraph", "The operator's note on the day."],
      ["paragraph", "It goes on in a second paragraph."],
    ],
  ],
  [
    "a block quote",
    "> Quoted from the thread.\n>\n> And a second paragraph.",
    [
      ["paragraph", "Quoted from the thread."],
      ["paragraph", "And a second paragraph."],
    ],
  ],
] as const)(
  "an entry goes after the section's last top-level block, never inside %s",
  async (_, outer, nested) => {
    const [line, fence] = renderGraphEntry(LISTED).trimEnd().split("\n\n") as [string, string];
    const theirs = "**code_owner_reviews** `acme/app#4` · approve (shadow)";
    const markdown = `# Owner proxy record ${DAY}\n\n## graph_items\n\n${line}\n\n${fence}\n\n${outer}\n\n## code_owner_reviews\n\n${theirs}\n`;
    const blocks = listedBlocks(markdown, [
      ["heading", `# Owner proxy record ${DAY}`],
      ["heading", "## graph_items"],
      ["paragraph", line],
      ["code_block", fence],
      [outer.startsWith(">") ? "blockquote" : "bullet_list", outer],
      ...nested,
      ["heading", "## code_owner_reviews"],
      ["paragraph", theirs],
    ]);
    const sent: string[] = [];
    const deps: RecordDeps = {
      dispatchGet: async (path) => {
        if (path === `/api/v2/artifacts?project=REC&issue=none&slug=${SLUG}&limit=2`) {
          return {
            status: 200,
            body: {
              items: [
                {
                  id: "doc-1",
                  kind: "doc",
                  slug: SLUG,
                  name: NAME,
                  project: "REC",
                  issue_key: null,
                  session_id: null,
                },
              ],
              total: 1,
              next: null,
            },
          };
        }
        if (path === "/api/v2/artifacts/doc-1?include=text,blocks") {
          return {
            status: 200,
            body: {
              id: "doc-1",
              kind: "doc",
              project: "REC",
              issue_key: null,
              session_id: null,
              slug: SLUG,
              markdown,
              token: "sha256:t",
              blocks,
            },
          };
        }
        return { status: 404, body: { error: "NOT_FOUND: not found" } };
      },
      dispatchArtifact: async () => ({ ok: false, text: "no document is made here" }),
      dispatchDocEdit: async (edit) => {
        sent.push(edit.after);
        return { ok: false, text: "PRECONDITION_FAILED: the document changed since that read" };
      },
    };
    await appendRecordEntry(deps, "REC", CLOSED);
    expect(sent).toEqual(["block:b4", "block:b4", "block:b4"]);
  }
);

test("a block after the kind's line that is not an entry is named, never read as no entry", () => {
  const text = `# Owner proxy record ${DAY}\n\n## graph_items\n\n**graph_items** \`questions/a.md\` · in_progress (shadow)\n\n\`\`\`json\n{"kind": "graph_items", "id": "x"\n\`\`\`\n`;
  const read = readRecordEntries(text);
  expect(read.entries).toEqual([]);
  expect(read.bad).toEqual([
    { line: 7, raw: null, why: expect.stringContaining("the block is not JSON") },
  ]);
  const missing = readRecordEntries(
    `## graph_items\n\n**graph_items** \`questions/a.md\` · in_progress (shadow)\n`
  );
  expect(missing.bad).toEqual([
    { line: 3, raw: null, why: "no json block follows the **graph_items** line" },
  ]);
});

test("a fence that is not json after the kind's line is no entry, whatever it holds", () => {
  const text = `## graph_items\n\n**graph_items** \`questions/a.md\` · close (shadow)\n\n\`\`\`text\n${JSON.stringify(CLOSED)}\n\`\`\`\n`;
  expect(readRecordEntries(text)).toEqual({
    entries: [],
    bad: [{ line: 3, raw: null, why: "no json block follows the **graph_items** line" }],
  });
  expect(readRecordEntries(text.replace("```text", "```json")).entries).toEqual([CLOSED]);
});

test("a kind line in another writer's section is not the kind's, and its block is no entry", () => {
  const text = `# Owner proxy record ${DAY}\n\n## graph_items\n\n${renderGraphEntry(LISTED)}\n## code_owner_reviews\n\n${renderGraphEntry(CLOSED)}`;
  expect(readRecordEntries(text)).toEqual({ entries: [LISTED], bad: [] });
  expect(
    readRecordEntries(text.replace("## code_owner_reviews", "## graph_items")).entries
  ).toEqual([LISTED, CLOSED]);
});

test("an entry is written as one line of JSON, and an indented entry reads as well", () => {
  const rendered = renderGraphEntry(CLOSED);
  expect(rendered.split("```json\n")[1]?.split("\n```")[0]).toBe(JSON.stringify(CLOSED));
  const indented = `**graph_items** \`questions/a.md\` · in_progress (shadow)\n\n\`\`\`json\n${JSON.stringify(LISTED, null, 2)}\n\`\`\`\n`;
  expect(readRecordEntries(`## graph_items\n\n${indented}\n${rendered}`)).toEqual({
    entries: [LISTED, CLOSED],
    bad: [],
  });
});

test("Dispatch's refusal of a document too large to store ends the sends, named as full", async () => {
  const docs = new DispatchDocuments();
  docs.put("REC", NAME, OTHERS);
  docs.maxBytes = Buffer.byteLength(OTHERS) + 100;
  expect(await appendRecordEntry(depsOf(docs), "REC", CLOSED)).toEqual({
    ok: false,
    sends: 1,
    full: true,
    reason: expect.stringMatching(
      new RegExp(
        `^${NAME.replaceAll(".", "\\.")} is full: CAP_EXCEEDED: document too large to store: `
      )
    ),
  });
  expect(edits(docs)).toHaveLength(1);
  const warned = depsOf(docs);
  warned.dispatchDocEdit = async (edit) => {
    const answer = await docs.docEdit(edit);
    return { ok: answer.ok, text: `dispatch: warning: an older client\n${answer.text}` };
  };
  expect(await appendRecordEntry(warned, "REC", CLOSED)).toMatchObject({ sends: 1, full: true });
  const capped = depsOf(docs);
  capped.dispatchDocEdit = async () => ({
    ok: false,
    text: "CAP_EXCEEDED: options is 1 over the 8-item limit (9/8)",
  });
  expect(await appendRecordEntry(capped, "REC", CLOSED)).toEqual({
    ok: false,
    sends: 3,
    full: false,
    reason:
      "3 sends were refused, the last: CAP_EXCEEDED: options is 1 over the 8-item limit (9/8)",
  });
});

test("an artifact under the day's slug whose kind is not doc is not read as the day's record", async () => {
  const docs = new DispatchDocuments();
  docs.put(
    "REC",
    NAME,
    `# Owner proxy record ${DAY}\n\n## graph_items\n\n${renderGraphEntry(LISTED)}`
  );
  const metaPath = `/api/v2/artifacts?project=REC&issue=none&slug=${SLUG}&limit=2`;
  const kinded = (kind: string): RecordDeps => {
    const deps = depsOf(docs);
    const get = deps.dispatchGet;
    deps.dispatchGet = async (path) => {
      const answer = await get(path);
      if (path !== metaPath) return answer;
      const body = answer.body as { items: Record<string, unknown>[] };
      return { ...answer, body: { ...body, items: body.items.map((item) => ({ ...item, kind })) } };
    };
    return deps;
  };
  const read = await readDayRecord(kinded("file").dispatchGet, "REC", DAY).catch((e: unknown) => e);
  expect(read).toBeInstanceOf(Unreadable);
  const why = (read as Unreadable).message;
  expect(why).toContain(NAME);
  expect(why).toContain(metaPath);
  expect(why.replace(metaPath, "")).toContain("REC");
  expect(await appendRecordEntry(kinded("file"), "REC", CLOSED)).toEqual({
    ok: false,
    sends: 0,
    full: false,
    reason: why,
  });
  expect(docs.calls).toEqual([]);
  expect(await readDayRecord(kinded("doc").dispatchGet, "REC", DAY)).toEqual({
    entries: [LISTED],
    bad: [],
  });
});

const recordPath = `/api/v2/artifacts?project=REC&issue=none&slug=${SLUG}&limit=2`;
const artifactRow = {
  id: "record",
  slug: SLUG,
  name: NAME,
  kind: "doc",
  project: "REC",
  issue_key: null,
  session_id: null,
};
const filenameTwin = { ...artifactRow, id: "twin", slug: `${SLUG}-2`, name: SLUG };

test("an upload receipt must name the expected owner, document and first version", () => {
  const reply = { artifact: artifactRow, version: { number: 1 } };
  expect(artifactCreateReceipt(reply, { project: "REC" }, SLUG, NAME)).toBe("record");
  expect(artifactCreateReceipt(reply, { project: "OTHER" }, SLUG, NAME)).toBe("");
  expect(artifactCreateReceipt(reply, { issue: "REC-1" }, SLUG, NAME)).toBe("");
  expect(
    artifactCreateReceipt({ ...reply, artifact: filenameTwin }, { project: "REC" }, SLUG, NAME)
  ).toBe("");
  expect(
    artifactCreateReceipt({ ...reply, version: { number: 2 } }, { project: "REC" }, SLUG, NAME)
  ).toBe("");
});

test.each([
  ["retired record", [{ ...artifactRow, retired: true }], true],
  ["file-name twin before the exact slug", [filenameTwin, artifactRow], true],
  ["file-name twin alone", [filenameTwin], false],
] as const)(
  "the final scoped list selects only the exact slug with a %s",
  async (_, items, found) => {
    const paths: string[] = [];
    const record = await readDayRecord(
      async (path) => {
        paths.push(path);
        if (path === recordPath) {
          return { status: 200, body: { items, total: items.length, next: null } };
        }
        expect(path).toBe("/api/v2/artifacts/record?include=text,blocks");
        return {
          status: 200,
          body: {
            id: "record",
            kind: "doc",
            project: "REC",
            issue_key: null,
            session_id: null,
            slug: SLUG,
            retired: items.some((item) => "retired" in item && item.retired),
            markdown: `# Owner proxy record ${DAY}\n\n## graph_items\n\n${renderGraphEntry(LISTED)}`,
            token: "sha256:fixture",
            blocks: [],
          },
        };
      },
      "REC",
      DAY
    );
    expect(record).toEqual(found ? { entries: [LISTED], bad: [] } : null);
    expect(paths).toHaveLength(found ? 2 : 1);
  }
);

test.each([
  ["foreign project", { items: [{ ...artifactRow, project: "OTHER" }], total: 1, next: null }],
  ["linked issue", { items: [{ ...artifactRow, issue_key: "REC-1" }], total: 1, next: null }],
  [
    "unrelated slug and name",
    { items: [{ ...artifactRow, slug: `${SLUG}-2`, name: "other.md" }], total: 1, next: null },
  ],
  ["incomplete page", { items: [], total: 1, next: null }],
  ["missing continuation", { items: [], total: 0 }],
  [
    "foreign continuation",
    {
      items: [artifactRow],
      total: 2,
      next: "/api/v2/artifacts?project=OTHER&issue=none&page_token=next",
    },
  ],
  [
    "two documents at the slug",
    { items: [artifactRow, { ...artifactRow, id: "second" }], total: 2, next: null },
  ],
] as const)("a %s fails the document read without creating a replacement", async (_, body) => {
  const docs = new DispatchDocuments();
  const deps = depsOf(docs);
  const paths: string[] = [];
  deps.dispatchGet = async (path) => {
    paths.push(path);
    return { status: 200, body };
  };
  expect(await appendRecordEntry(deps, "REC", LISTED)).toMatchObject({
    ok: false,
    sends: 0,
    reason: expect.stringContaining(recordPath),
  });
  expect(paths).toEqual([recordPath]);
  expect(docs.calls).toEqual([]);
});

test("an artifact create refusal never sends a second create", async () => {
  const docs = new DispatchDocuments();
  const deps = depsOf(docs);
  deps.dispatchArtifact = async (project, name) => {
    docs.calls.push(`create ${project} ${name}`);
    return { ok: false, text: "PRECONDITION_REQUIRED: an existing document needs its token" };
  };
  expect(await appendRecordEntry(deps, "REC", LISTED)).toMatchObject({
    ok: false,
    sends: 0,
    reason: expect.stringContaining("PRECONDITION_REQUIRED"),
  });
  expect(docs.calls).toEqual([`create REC ${NAME}`]);
});
