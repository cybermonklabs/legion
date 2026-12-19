import { afterAll, afterEach, beforeAll, describe, expect, test } from "bun:test";
import { mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { mkdir, realpath, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { BUN_START_MS } from "@legion/test-fixtures/process-bounds";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { cliRefusals } from "../../../packages/envoy-client/src/dispatch-cli.ts";
import fixture from "../__fixtures__/display-read-census.json" with { type: "json" };
import {
  CLASSES,
  canonicalTree,
  censusReport,
  classify,
  type Group,
  get,
  isSubsequence,
  MIN_STORED_PARAGRAPH,
  type PmNode,
  paragraphs,
  Rate,
  readingMode,
  type StoredText,
  storedParagraphs,
  storedTextIn,
  type TextClass,
  versionOrder,
  visibleText,
} from "../display-read-census.ts";
import { holdDeadlines } from "./held-deadlines.ts";

const script = join(import.meta.dir, "..", "display-read-census.ts");
const makeDirectory = temporaryDirectories("display-read-census");
const servers: Array<{ stop: (force?: boolean) => void }> = [];

afterEach(() => {
  for (const server of servers.splice(0)) server.stop(true);
});

interface FixtureCase {
  readonly id: string;
  readonly group: Group;
  readonly markdown: string;
  /** `the readers` for a reading this repository's own two readers made of `markdown`, `written`
   * for a pair written by hand because no text produced it. */
  readonly from: string;
  readonly why: string;
  readonly go: PmNode | null;
  readonly browser: PmNode | null;
  readonly browserError?: string;
  readonly class: TextClass;
}

const cases = fixture.cases as unknown as readonly FixtureCase[];

function reading(one: FixtureCase) {
  return {
    go: one.go,
    browser: one.browser,
    ...(one.browserError === undefined ? {} : { browserError: one.browserError }),
  };
}

describe("the display read census classes a text", () => {
  for (const one of cases) {
    test(`${one.class}: ${one.id}`, () => {
      expect(classify(reading(one))).toBe(one.class);
    });
  }

  test("every class the census can report has a case", () => {
    expect([...new Set(cases.map((one) => one.class))].sort()).toEqual([...CLASSES].sort());
  });

  test("the readers themselves made every case but the two the fixture says are written", () => {
    expect(cases.filter((one) => one.from === "written").map((one) => one.class)).toEqual([
      "format differs",
      "Go cannot read it",
    ]);
  });

  test("a document version is held to the editing engine, every other text to the read-only one", () => {
    expect(readingMode("document-version")).toBe("version");
    expect(readingMode("comment")).toBe("latest");
    expect(readingMode("ask-answer")).toBe("latest");
  });
});

describe("the comparison the classes rest on", () => {
  test("block ids, null attributes and mark order do not make two trees differ", () => {
    const left: PmNode = {
      type: "doc",
      content: [
        {
          type: "paragraph",
          attrs: { blockId: "b-1" },
          content: [
            {
              type: "text",
              text: "x",
              marks: [{ type: "strong" }, { type: "emphasis", attrs: { marker: "*" } }],
            },
          ],
        },
      ],
    };
    const right: PmNode = {
      type: "doc",
      content: [
        {
          type: "paragraph",
          attrs: { blockId: "b-9", title: null },
          content: [
            {
              type: "text",
              text: "x",
              marks: [{ type: "emphasis", attrs: { marker: "*" } }, { type: "strong" }],
            },
          ],
        },
      ],
    };
    expect(canonicalTree(left)).toBe(canonicalTree(right));
  });

  test("an attribute that is not the block id does make them differ", () => {
    expect(canonicalTree({ type: "doc", attrs: { a: 1 } })).not.toBe(
      canonicalTree({ type: "doc", attrs: { a: 2 } })
    );
  });

  test("a short table body row is padded to the header's width", () => {
    const cell = (alignment: string): PmNode => ({
      type: "table_cell",
      attrs: { alignment, colspan: 1, colwidth: null, rowspan: 1 },
      content: [{ type: "paragraph" }],
    });
    const table = (row: readonly PmNode[]): PmNode => ({
      type: "doc",
      content: [
        {
          type: "table",
          content: [
            { type: "table_header_row", content: [cell("left"), cell("right")] },
            { type: "table_row", content: [...row] },
          ],
        },
      ],
    });
    expect(canonicalTree(table([cell("left")]))).toBe(
      canonicalTree(table([cell("left"), cell("right")]))
    );
    expect(canonicalTree(table([cell("left")]))).not.toBe(
      canonicalTree(table([cell("left"), cell("left")]))
    );
    // A row holding no cell is a table with no body row to either reader, and stays empty.
    expect(canonicalTree(table([]))).not.toBe(canonicalTree(table([cell("left"), cell("right")])));
  });

  test("the visible text is every text node's text, run together", () => {
    expect(
      visibleText({
        type: "doc",
        content: [
          { type: "heading", content: [{ type: "text", text: "Head" }] },
          {
            type: "paragraph",
            content: [
              { type: "text", text: "a" },
              { type: "hardbreak" },
              { type: "text", text: "b" },
            ],
          },
        ],
      })
    ).toBe("Headab");
  });

  test("a subsequence is the whole with characters deleted, equality included", () => {
    expect(isSubsequence("ace", "abcde")).toBe(true);
    expect(isSubsequence("abcde", "abcde")).toBe(true);
    expect(isSubsequence("aec", "abcde")).toBe(false);
    expect(isSubsequence("", "abc")).toBe(true);
    expect(isSubsequence("abc", "")).toBe(false);
  });

  test("versions are read newest first, one document at a time round the documents", () => {
    expect(
      versionOrder([
        { artifact: "long", number: 1 },
        { artifact: "long", number: 2 },
        { artifact: "long", number: 3 },
        { artifact: "short", number: 1 },
      ])
    ).toEqual([
      { artifact: "long", number: 3 },
      { artifact: "short", number: 1 },
      { artifact: "long", number: 2 },
      { artifact: "long", number: 1 },
    ]);
    expect(versionOrder([])).toEqual([]);
  });
});

describe("the report", () => {
  const classed = cases.map((one) => ({
    id: one.id,
    group: one.group,
    class: one.class,
  }));
  const spent = [
    { unit: "issue-comments/A-1", texts: [], requests: 3, at: 10_000, ms: 1_000 },
    { unit: "issue-asks/A-1", texts: [], requests: 2, at: 12_000, ms: 500, error: "404" },
  ];
  const report = censusReport(classed, spent, 4);

  test("every class is printed, a class with nothing in it as zero", () => {
    expect(report.classes.map((count) => count.class)).toEqual([...CLASSES]);
    expect(report.classes.reduce((total, count) => total + count.texts, 0)).toBe(classed.length);
  });

  test("each class splits by group", () => {
    const agree = report.classes.find((count) => count.class === "the two agree");
    expect(agree?.groups).toEqual({ comment: 2, "document-version": 1 });
  });

  test("the groups count the same texts as the classes", () => {
    expect(report.groups.reduce((total, row) => total + row.texts, 0)).toBe(classed.length);
  });

  test("a class that must be empty is reported text by text", () => {
    expect(report.defects.map((row) => row.class).sort()).toEqual([
      "Go cannot read it",
      "Go loses text",
      "the text differs both ways",
    ]);
  });

  test("the requests, the reading time and the refused units come from the units read", () => {
    expect(report.requests).toBe(5);
    expect(report.readSeconds).toBe(3);
    expect(report.classSeconds).toBe(4);
    expect(report.failedUnits).toBe(1);
  });
});

describe("--check-no-stored-text", () => {
  const stored = fixture.guard.stored as readonly StoredText[];
  const index = storedParagraphs(stored);

  test("a paragraph shorter than the guard's length is not indexed", () => {
    expect(paragraphs("Short.")).toEqual([]);
    expect(paragraphs("x".repeat(MIN_STORED_PARAGRAPH))).toEqual([
      "x".repeat(MIN_STORED_PARAGRAPH),
    ]);
  });

  test("a file holding a stored paragraph is refused, and the stored text named", () => {
    const hits = storedTextIn("findings.md", fixture.guard.holds, index);
    expect(hits.map((hit) => hit.id)).toEqual(["version/guard-2/1"]);
    expect(hits[0].group).toBe("document-version");
  });

  test("a file holding none is accepted", () => {
    expect(storedTextIn("findings.md", fixture.guard.clean, index)).toEqual([]);
  });

  test("re-wrapping a stored paragraph does not hide it", () => {
    const wrapped = fixture.guard.holds.replace(/ /gu, "\n");
    expect(storedTextIn("wrapped.md", wrapped, index).map((hit) => hit.id)).toEqual([
      "version/guard-2/1",
    ]);
  });
});

describe("reading production", () => {
  test("display-read-census's read hands its credential the request's deadline", async () => {
    const held = holdDeadlines(() => Response.json([]));
    try {
      const config = { url: "http://dispatch.test", credential: held.credential };
      await get(config, "/api/v1/projects", new Rate(1000), { requests: 0 });
      held.expectEachRequestBoundByItsDeadline("display-read-census's read");
    } finally {
      held.restore();
    }
  });

  // An outage (`outage`: a 5xx, a 408 or a 429) is the server's weather and is read again; any
  // other refusal is this run's own answer, thrown at once. Each read again waits a second.
  test.each([408, 429, 503])("a read answered %i is read again, as an outage", async (status) => {
    let calls = 0;
    const held = holdDeadlines(() => {
      calls += 1;
      return calls === 1
        ? Response.json({ code: "BUSY", error: "busy" }, { status })
        : Response.json(["read"]);
    });
    try {
      const config = { url: "http://dispatch.test", credential: held.credential };
      const spend = { requests: 0 };
      const read = await get<string[]>(config, "/api/v1/projects", new Rate(1000), spend);
      expect(read).toEqual(["read"]);
      expect(spend.requests).toBe(2);
    } finally {
      held.restore();
    }
  });

  test("a read answered 404 is this run's own answer, thrown at once", async () => {
    const held = holdDeadlines(() =>
      Response.json({ code: "NOT_FOUND", error: "not found" }, { status: 404 })
    );
    try {
      const config = { url: "http://dispatch.test", credential: held.credential };
      const spend = { requests: 0 };
      await expect(get(config, "/api/v1/projects", new Rate(1000), spend)).rejects.toThrow("404");
      expect(spend.requests).toBe(1);
    } finally {
      held.restore();
    }
  });

  // A version that stores a file is answered as the file's bytes with `Content-Disposition:
  // attachment` (serveFileVersion), whatever its Content-Type says and whatever the bytes spell:
  // JSON shaped like a document version's answer, or bytes that are no JSON at all. Either is the
  // server's own answer for that path, refused before its body is read, and never asked again.
  test.each([
    [
      "JSON shaped like a document version",
      'attachment; filename="plan.json"',
      "application/json",
      JSON.stringify({
        markdown: "A stored file's bytes, shaped as a version.",
        number: 1,
        blocks: [],
      }),
    ],
    [
      "bytes that are no JSON",
      "ATTACHMENT;filename=plan.png",
      "image/png",
      "\u0089PNG\r\n\u001a\n",
    ],
  ])(
    "a 2xx attachment, %s, is a stored file refused at once",
    async (_, disposition, type, body) => {
      const held = holdDeadlines(
        () =>
          new Response(body, {
            headers: { "content-type": type, "content-disposition": disposition },
          })
      );
      try {
        const config = { url: "http://dispatch.test", credential: held.credential };
        const spend = { requests: 0 };
        await expect(
          get(config, "/api/v1/artifacts/doc-a/versions/1", new Rate(1000), spend)
        ).rejects.toThrow("a stored file's bytes (Content-Disposition: attachment), not JSON");
        expect(spend.requests).toBe(1);
      } finally {
        held.restore();
      }
    }
  );

  // An empty version is a document version too: only the attachment marks a stored file, so a
  // version with none, or with another disposition, is read as the JSON it is.
  test("a version answered with no attachment is read as its JSON, an empty one too", async () => {
    const answers: Record<string, string>[] = [
      {},
      { "content-disposition": 'inline; filename="spec.md"' },
    ];
    for (const headers of answers) {
      const held = holdDeadlines(() => Response.json({ markdown: "", number: 1 }, { headers }));
      try {
        const config = { url: "http://dispatch.test", credential: held.credential };
        const spend = { requests: 0 };
        const read = await get(config, "/api/v1/artifacts/doc-a/versions/1", new Rate(1000), spend);
        expect(read).toEqual({ markdown: "", number: 1 });
        expect(spend.requests).toBe(1);
      } finally {
        held.restore();
      }
    }
  });
});

/**
 * The census run as its operator runs it, on a corpus whose version units hold a text and no
 * `served`, against a fake Dispatch that answers version 1 of `doc-a` as a stored JSON file's
 * bytes, an attachment, and version 2 as the version's JSON. A text is no evidence of which it
 * was, so the census refuses to read the corpus's texts until a run that fetches has read both
 * versions again, and reads nothing else again.
 */
describe("a corpus whose version units hold a text and no served", () => {
  const script = join(import.meta.dir, "..", "display-read-census.ts");
  // Each is a paragraph the guard indexes, of MIN_STORED_PARAGRAPH characters at least.
  const fileText =
    "These words are the bytes of a stored JSON file, which no version of the document held as Markdown.";
  const documentText =
    "These words are version 2 of the document, its own Markdown, which the version route answers as JSON.";
  const commentText =
    "These words are a comment on the issue, which the census read without a version and keeps as it was.";
  const served: string[] = [];
  let directory = "";
  let server: { stop(closeActiveConnections?: boolean): void | Promise<void> } | undefined;
  let dispatchUrl = "";

  beforeAll(() => {
    directory = mkdtempSync(join(tmpdir(), "display-read-census-"));
    const started = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      fetch(request) {
        const path = new URL(request.url).pathname;
        served.push(path);
        if (path === "/api/v1/artifacts/doc-a/versions/1") {
          return new Response(JSON.stringify({ markdown: fileText, number: 1, blocks: [] }), {
            headers: {
              "content-type": "application/json",
              "content-disposition": 'attachment; filename="plan.json"',
            },
          });
        }
        if (path === "/api/v1/artifacts/doc-a/versions/2") {
          return Response.json({ markdown: documentText, number: 2 });
        }
        return Response.json({ code: "NOT_FOUND", error: "not found" }, { status: 404 });
      },
    });
    server = started;
    dispatchUrl = `http://127.0.0.1:${started.port}`;
    const line = (record: Record<string, unknown>) =>
      `${JSON.stringify({ texts: [], requests: 1, at: 1_000, ms: 10, ...record })}\n`;
    const version = (number: number, markdown?: string) =>
      line({
        unit: `version/doc-a/${number}`,
        texts:
          markdown === undefined
            ? []
            : [{ id: `version/doc-a/${number}`, group: "document-version", markdown }],
      });
    writeFileSync(
      join(directory, "corpus.jsonl"),
      line({ unit: "project-issues/ACME", issues: ["ACME-1"] }) +
        line({ unit: "project-architecture/ACME" }) +
        line({
          unit: "project-artifacts/ACME",
          versions: [1, 2, 3].map((number) => ({ artifact: "doc-a", number })),
        }) +
        line({
          unit: "issue-comments/ACME-1",
          texts: [{ id: "comment/c-1", group: "comment", markdown: commentText }],
        }) +
        line({ unit: "issue-messages/ACME-1" }) +
        line({ unit: "issue-asks/ACME-1" }) +
        line({ unit: "issue-artifacts/ACME-1", versions: [] }) +
        // What the older census made of the attachment, of version 2's JSON and of an empty
        // version 3: the empty one put nothing false in the corpus and is not read again.
        version(1, fileText) +
        version(2, documentText) +
        version(3)
    );
    for (const [name, text] of [
      ["file", fileText],
      ["document", documentText],
      ["comment", commentText],
    ]) {
      writeFileSync(join(directory, `${name}.md`), `${text}\n`);
    }
  });

  afterAll(async () => {
    await server?.stop(true);
    if (directory !== "") rmSync(directory, { recursive: true, force: true });
  });

  async function census(...args: string[]): Promise<{ status: number; out: string; err: string }> {
    const child = Bun.spawn(
      [
        process.execPath,
        script,
        "--corpus",
        join(directory, "corpus.jsonl"),
        "--work",
        join(directory, "work"),
        ...args,
      ],
      {
        cwd: directory,
        env: {
          PATH: process.env.PATH ?? "",
          HOME: join(directory, "home"),
          TMPDIR: directory,
          DISPATCH_URL: dispatchUrl,
          DISPATCH_TOKEN: "token",
          BUN_RUNTIME_TRANSPILER_CACHE_PATH: "0",
        },
        stdout: "pipe",
        stderr: "pipe",
      }
    );
    const [out, err, status] = await Promise.all([
      new Response(child.stdout).text(),
      new Response(child.stderr).text(),
      child.exited,
    ]);
    return { status, out, err };
  }

  const guard = (name: string) => census("--check-no-stored-text", join(directory, `${name}.md`));

  test("no run reads its texts, and the refusal names the versions to read again", async () => {
    const refused = await guard("file");
    expect(refused.status).not.toBe(0);
    expect(refused.err).toContain(
      "holds 2 document versions with a text and no `served`, whose text may be the bytes of a stored file"
    );
    expect(refused.err).toContain("Run the census without --no-fetch to read those versions again");
    expect(refused.out).not.toContain("--check-no-stored-text:");
    expect(served).toEqual([]);
  }, 30_000);

  test("a run that fetches reads those two versions again, and the file's bytes are no text", async () => {
    const fetched = await census("--fetch-only", "--project", "ACME");
    expect(fetched.status).toBe(0);
    expect([...served].sort()).toEqual([
      "/api/v1/artifacts/doc-a/versions/1",
      "/api/v1/artifacts/doc-a/versions/2",
    ]);
    const file = await guard("file");
    expect(file.status).toBe(0);
    expect(file.out).toContain("no stored text");
    const document = await guard("document");
    expect(document.status).toBe(1);
    expect(document.err).toContain("the stored text version/doc-a/2 (document-version)");
    const comment = await guard("comment");
    expect(comment.status).toBe(1);
    expect(comment.err).toContain("the stored text comment/c-1 (comment)");
  }, 30_000);
});

describe("the census command", () => {
  test(
    "fetch-only prints a checkout's unread config warning on stderr without starting either reader",
    async () => {
      const root = await realpath(makeDirectory());
      const home = join(root, "home");
      const tmp = join(root, "tmp");
      const chosen = join(root, "envoy.json");
      await mkdir(home);
      await mkdir(tmp);
      await writeFile(chosen, "{}");

      const requests: string[] = [];
      const server = Bun.serve({
        hostname: "127.0.0.1",
        port: 0,
        fetch(request) {
          const url = new URL(request.url);
          requests.push(`${request.method} ${url.pathname}${url.search}`);
          if (request.method !== "GET") return new Response("method not allowed", { status: 405 });
          if (url.pathname !== "/api/v1/projects") {
            return new Response("not found", { status: 404 });
          }
          return Response.json([]);
        },
      });
      servers.push(server);
      const isolatedEnv = {
        PATH: process.env.PATH ?? "",
        HOME: home,
        TMPDIR: tmp,
        ENVOY_CONFIG_FILE: chosen,
        DISPATCH_URL: `http://127.0.0.1:${server.port}`,
        DISPATCH_TOKEN: "token",
      };

      const cases = [
        ["plain", ""],
        ["LF", "\n"],
        ["CR", "\r"],
        ["CRLF", "\r\n"],
        ["U+2028", "\u2028"],
        ["U+2029", "\u2029"],
      ] as const;

      const results = await Promise.all(
        cases.map(async ([name, separator]) => {
          const directory = join(root, name);
          const checkout = join(
            directory,
            `checkout${separator}dispatch: refused${separator}dispatch projects was not called: 1 problem`
          );
          const work = join(directory, "display-work");
          const corpus = join(work, "corpus.jsonl");
          const old = join(checkout, ".opencode", "envoy.json");
          await mkdir(join(checkout, ".opencode"), { recursive: true });
          await mkdir(work);
          await writeFile(old, "{}");

          const census = Bun.spawn(
            ["bun", script, "--fetch-only", "--work", work, "--corpus", corpus],
            { cwd: checkout, env: isolatedEnv, stdout: "pipe", stderr: "pipe" }
          );
          const [stdout, stderr, exitCode] = await Promise.all([
            new Response(census.stdout).text(),
            new Response(census.stderr).text(),
            census.exited,
          ]);
          return { name, separator, checkout, corpus, old, stdout, stderr, exitCode };
        })
      );

      for (const { name, separator, checkout, corpus, old, stdout, stderr, exitCode } of results) {
        expect(exitCode, `${name}: ${stderr}`).toBe(0);
        expect(stdout, name).toBe("");
        const notice = `${old} is not read: mkdir -p ${join(checkout, ".envoy")} && mv ${old} ${join(checkout, ".envoy", "envoy.json")}`;
        const categorized =
          separator === ""
            ? notice
            : notice.replaceAll(separator, `${separator}dispatch: warning: `);
        const warning = `dispatch: warning: ${categorized}\n`;
        expect(stderr, name).toBe(
          warning +
            `census: 0 projects into ${corpus}\n` +
            "projects: 0 of 0 units left to read\n" +
            "issues: 0 of 0 units left to read\n" +
            "versions: 0 of 0 units left to read\n" +
            `census: 0 units, 0 requests, in ${corpus}\n`
        );
        for (const line of stderr.slice(0, warning.length - 1).split(/\r\n|[\n\r\u2028\u2029]/)) {
          expect(line, name).toStartWith("dispatch: warning: ");
        }
        expect(cliRefusals(stderr), name).toEqual([]);
        for (const line of stderr.split("\n")) {
          expect(cliRefusals(line), `${name}: ${JSON.stringify(line)}`).toEqual([]);
        }
      }
      expect(requests).toEqual(Array(cases.length).fill("GET /api/v1/projects"));
    },
    6 * BUN_START_MS
  );
});
