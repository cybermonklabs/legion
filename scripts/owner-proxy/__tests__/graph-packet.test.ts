import { expect, test } from "bun:test";
import { mkdirSync, readdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import type { Coverage, PullRequest } from "../graph/coverage.ts";
import type { CtxResult, RunCtx } from "../graph/ctx.ts";
import { sha256Hex } from "../graph/frontmatter.ts";
import type { GraphWorkItem } from "../graph/listing.ts";
import { buildPacket, type PacketDeps, PacketUnreadable, packetText } from "../graph/packet.ts";

const root = temporaryDirectory("graph-packet");

const RECORD = `---
type: question
title: "Does Ada Lovelace review acme/app#4?"
status: open
owner: unassigned
waiting_on:
  - Ada Lovelace
tracked_by:
  - "https://dispatch.example/issues/ACME-7"
quotes:
  - quote: "Can you review this?"
    source: github:acme/app#4
    tier: 1
  - quote: "Ping."
    source: slack:C1/1700000000.000100
    tier: 1
---

Body names ACME-9 and SHA-256.
`;

function work(over: Partial<GraphWorkItem> = {}): GraphWorkItem {
  return {
    kind: "graph_items",
    entry_id: "e1",
    item: "questions/review-app-4.md",
    reason: "new",
    revision: sha256Hex(RECORD),
    roles: ["waiting_on"],
    mode: "shadow",
    title: "Does Ada Lovelace review acme/app#4?",
    opened: "2026-11-02",
    previous: null,
    answer: null,
    ...over,
  };
}

function ok(stdout: string): CtxResult {
  return { code: 0, stdout, stderr: "", timedOut: false };
}

function deps(over: Partial<PacketDeps> = {}): PacketDeps & { calls: string[] } {
  const calls: string[] = [];
  const run: RunCtx = async (args) => {
    calls.push(`ctx ${args.join(" ")}`);
    if (args[1] === "record" && args[2] === "show") {
      return ok(
        JSON.stringify({
          version: 1,
          command: "record show",
          data: {
            path: args[3],
            sha256: sha256Hex(RECORD),
            text: RECORD,
            frontmatter: { status: "open" },
            cites: ["github:acme/app#4", "slack:C1/1700000000.000100"],
          },
        })
      );
    }
    if (args[1] === "resolve") {
      const pointer = args[args.length - 1] as string;
      return ok(
        JSON.stringify({
          version: 1,
          command: "resolve",
          data: {
            results: [
              {
                input: pointer,
                pointer,
                text: `[2026-11-02T10:00:00+00:00] Grace Hopper\nAbout ${pointer}`,
                error: null,
              },
            ],
          },
        })
      );
    }
    throw new Error(`unexpected ctx ${args.join(" ")}`);
  };
  return {
    calls,
    run,
    dispatchRead: async (key) => {
      calls.push(`dispatch read ${key}`);
      return key === "ACME-404"
        ? { ok: false, text: "no such issue" }
        : {
            ok: true,
            text: `Title: Issue ${key}\nKey: ${key}\nLink: https://dispatch.example/issues/${key}\nStatus: in_progress\nReferences:\n- a very long list\nEvents:\n- #1 issue.created`,
          };
    },
    dispatchGet: async (path) => {
      calls.push(`GET ${path}`);
      const url = new URL(path, "https://dispatch.example");
      if (
        url.pathname !== "/api/v2/asks" ||
        url.searchParams.get("state") !== "open" ||
        !url.searchParams.has("project")
      )
        return { status: 404, body: {} };
      return {
        status: 200,
        body: {
          items: [
            {
              id: "a1",
              question: "Review acme/app#4?",
              waiting_on_person: "ada@example.org",
              created_at: "2026-12-01T00:00:00Z",
              ref: "dispatch://ACME-5/ask/a1",
            },
            {
              id: "a2",
              question: "Someone else's",
              waiting_on_person: "grace@example.org",
              created_at: "2026-12-01T00:00:00Z",
              ref: "dispatch://ACME-6/ask/a2",
            },
          ],
          total: 2,
          limit: 200,
          offset: 0,
        },
      };
    },
    gh: async (path) => {
      calls.push(`gh ${path}`);
      if (path === "repos/acme/app/issues/4") {
        return {
          status: 200,
          body: {
            html_url: "https://github.com/acme/app/pull/4",
            title: "Fix it",
            state: "open",
            state_reason: null,
            closed_at: null,
            user: { login: "grace" },
            assignees: [],
            pull_request: { merged_at: null },
            body: "x".repeat(10_000),
          },
        };
      }
      if (path === "repos/acme/app/contents/ARCHITECTURE.md") {
        return {
          status: 200,
          body: { content: Buffer.from("# Architecture\n").toString("base64") },
        };
      }
      return { status: 404, body: {} };
    },
    coverage: async (pr: PullRequest): Promise<Coverage> => {
      calls.push(`coverage ${pr.owner}/${pr.repo}#${pr.number}`);
      return {
        covered: true,
        mode: "shadow",
        reason: "review requested of ada",
        ask: { id: "a1", ref: "dispatch://ACME-5/ask/a1" },
      };
    },
    projects: new Set(["ACME", "REC"]),
    repoProjects: new Map([["acme/app", "ACME"]]),
    recordsProject: "REC",
    owner: { person: "Ada Lovelace", email: "ada@example.org", github: "ada" },
    alwaysAsk: ["a change of a permission boundary"],
    ...over,
  };
}

test("a packet holds the record, each thread, each named issue of a known project, each GitHub item and the owner's open asks", async () => {
  const d = deps();
  const packet = await buildPacket(work(), d, root);
  const files = readdirSync(packet.dir).sort();
  expect(files).toEqual([
    "architecture-acme-app.md",
    "asks-open.json",
    "dispatch-ACME-7.md",
    "dispatch-ACME-9.md",
    "github-acme-app-4.json",
    "packet-status.json",
    "record.json",
    "record.md",
    "thread-1.md",
    "thread-2.md",
    "work-item.json",
  ]);
  expect(readFileSync(join(packet.dir, "record.md"), "utf8")).toBe(RECORD);
  expect(readFileSync(join(packet.dir, "thread-2.md"), "utf8")).toContain(
    "About slack:C1/1700000000.000100"
  );
  expect(d.calls).toContain("ctx --json resolve --thread --newest 40 slack:C1/1700000000.000100");
  expect(readFileSync(join(packet.dir, "dispatch-ACME-7.md"), "utf8")).not.toContain(
    "a very long list"
  );
  expect(readFileSync(join(packet.dir, "dispatch-ACME-7.md"), "utf8")).toContain("Events:");
  const github = JSON.parse(readFileSync(join(packet.dir, "github-acme-app-4.json"), "utf8"));
  expect(github).toMatchObject({
    state: "open",
    merged_at: null,
    coverage: { covered: true, ask: { ref: "dispatch://ACME-5/ask/a1" } },
  });
  expect(github.body.length).toBeLessThanOrEqual(2_000);
  const asks = JSON.parse(readFileSync(join(packet.dir, "asks-open.json"), "utf8"));
  expect(asks).toEqual([
    {
      ref: "dispatch://ACME-5/ask/a1",
      question: "Review acme/app#4?",
      created_at: "2026-12-01T00:00:00Z",
    },
  ]);
  expect(packet).toMatchObject({ revision: sha256Hex(RECORD), skipped: [] });
});

test("the work item names the ask line, the records project and the hash read", async () => {
  const packet = await buildPacket(work({ revision: "f".repeat(64) }), deps(), root);
  const item = JSON.parse(readFileSync(join(packet.dir, "work-item.json"), "utf8"));
  expect(item).toMatchObject({
    item: "questions/review-app-4.md",
    ask_line: "Owner proxy graph item: questions/review-app-4.md",
    records_project: "REC",
    revision_listed: "f".repeat(64),
    revision_read: sha256Hex(RECORD),
  });
});

test("an issue that cannot be read is skipped and named, never fatal", async () => {
  const packet = await buildPacket(
    work(),
    deps({
      dispatchRead: async (key) =>
        key === "ACME-9" ? { ok: false, text: "HTTP 404" } : { ok: true, text: `Key: ${key}` },
    }),
    root
  );
  expect(packet.skipped).toEqual(["dispatch ACME-9: HTTP 404"]);
});

test("a record ctx cannot show makes the packet unreadable", async () => {
  await expect(
    buildPacket(
      work(),
      deps({ run: async () => ({ code: 1, stdout: "", stderr: "", timedOut: false }) }),
      root
    )
  ).rejects.toThrow(PacketUnreadable);
});

test("a failed coverage read makes the packet unreadable, never not covered", async () => {
  await expect(
    buildPacket(
      work(),
      deps({
        coverage: async () => {
          throw new Error("requested_reviewers answered 502");
        },
      }),
      root
    )
  ).rejects.toThrow("coverage of acme/app#4: requested_reviewers answered 502");
});

test("a GitHub answer that is not a JSON object is skipped, and a thread with no results says error", async () => {
  const d = deps({ gh: async () => ({ status: 200, body: "<html>" }) });
  const run: RunCtx = async (args, options) =>
    args[1] === "resolve"
      ? ok(JSON.stringify({ version: 1, command: "resolve", data: {} }))
      : d.run(args, options);
  const packet = await buildPacket(work(), { ...d, run }, root);
  expect(packet.skipped).toEqual([
    "thread-1.md (github:acme/app#4): ctx resolve printed no results",
    "thread-2.md (slack:C1/1700000000.000100): ctx resolve printed no results",
    "github acme/app#4: answered no JSON object",
    "ARCHITECTURE.md of acme/app: answered 200",
  ]);
  expect(readFileSync(join(packet.dir, "thread-1.md"), "utf8")).toContain(
    "error: ctx resolve printed no results"
  );
});

test("a malformed GitHub object is named unreadable instead of losing its review coverage", async () => {
  const packet = await buildPacket(
    work(),
    deps({ gh: async () => ({ status: 200, body: {} }) }),
    root
  );
  expect(packet.skipped).toContain("github acme/app#4: answered no issue state or URL");
  expect(readdirSync(packet.dir)).not.toContain("github-acme-app-4.json");
});

test("a malformed open ask row makes the packet unreadable instead of disappearing", async () => {
  await expect(
    buildPacket(
      work(),
      deps({
        dispatchGet: async () => ({
          status: 200,
          body: { items: [null], total: 1, limit: 200, offset: 0 },
        }),
      }),
      root
    )
  ).rejects.toThrow(PacketUnreadable);
});

test("an open ask without a person is accepted and omitted from the owner's packet", async () => {
  const row = {
    id: "a3",
    question: "No person is assigned",
    created_at: "2026-12-01T00:00:00Z",
    ref: "dispatch://ACME-5/ask/a3",
  };
  const packet = await buildPacket(
    work(),
    deps({
      dispatchGet: async () => ({
        status: 200,
        body: { items: [row], total: 1, limit: 200, offset: 0 },
      }),
    }),
    root
  );
  expect(JSON.parse(readFileSync(join(packet.dir, "asks-open.json"), "utf8"))).toEqual([]);
});

test("an empty resolve result says unreadable rather than presenting a blank source", async () => {
  const d = deps();
  const packet = await buildPacket(
    work(),
    {
      ...d,
      run: (args, options) =>
        args[1] === "resolve"
          ? Promise.resolve(ok(JSON.stringify({ command: "resolve", data: { results: [] } })))
          : d.run(args, options),
    },
    root
  );
  expect(readFileSync(join(packet.dir, "thread-1.md"), "utf8")).toContain("error:");
});

test.each(["no frontmatter\n", "---\n[question, open]\n---\n"])(
  "an unreadable record text is a packet error (vector %#)",
  async (text) => {
    await expect(
      buildPacket(
        work(),
        deps({
          run: async () =>
            ok(
              JSON.stringify({
                command: "record show",
                data: { text, sha256: sha256Hex(text), frontmatter: {} },
              })
            ),
        }),
        root
      )
    ).rejects.toThrow(PacketUnreadable);
  }
);

test("a skipped read is visible in the packet, not just in the builder's return value", async () => {
  const packet = await buildPacket(
    work(),
    deps({ dispatchRead: async () => ({ ok: false, text: "read unavailable" }) }),
    root
  );
  const status = JSON.parse(readFileSync(join(packet.dir, "packet-status.json"), "utf8"));
  expect(status.skipped).toEqual([
    "dispatch ACME-7: read unavailable",
    "dispatch ACME-9: read unavailable",
  ]);
});

function githubAnswering(issue: number, file: number): PacketDeps {
  const base = deps();
  return deps({
    gh: async (path) => {
      if (path === "repos/acme/app/contents/ARCHITECTURE.md") {
        const content = Buffer.from("# Architecture\n").toString("base64");
        return { status: file, body: file === 200 ? { content } : {} };
      }
      if (path === "repos/acme/app/issues/4" && issue !== 200) return { status: issue, body: {} };
      return base.gh(path);
    },
  });
}

test("an ARCHITECTURE.md that answers 404 is absent when a read of its repository answered 200, and named unread when none did", async () => {
  const absent = await buildPacket(
    work({ entry_id: "arch-absent" }),
    githubAnswering(200, 404),
    root
  );
  const status = JSON.parse(readFileSync(join(absent.dir, "packet-status.json"), "utf8"));
  expect(status.skipped).toEqual([]);
  expect(absent.skipped).toEqual([]);
  expect(readdirSync(absent.dir)).not.toContain("architecture-acme-app.md");

  const unread = await buildPacket(
    work({ entry_id: "arch-unread" }),
    githubAnswering(404, 404),
    root
  );
  const unreadStatus = JSON.parse(readFileSync(join(unread.dir, "packet-status.json"), "utf8"));
  expect(unreadStatus.skipped).toEqual([
    "github acme/app#4: answered 404",
    expect.stringMatching(/^ARCHITECTURE\.md of acme\/app: answered 404, .*\bunread\b/),
  ]);
  expect(unread.skipped).toEqual(unreadStatus.skipped);
  expect(readdirSync(unread.dir)).not.toContain("architecture-acme-app.md");

  const read = await buildPacket(work({ entry_id: "arch-200" }), githubAnswering(200, 200), root);
  expect(read.skipped).toEqual([]);
  expect(readFileSync(join(read.dir, "architecture-acme-app.md"), "utf8")).toBe("# Architecture\n");
});

test("an owner ask without a usable reference makes the packet unreadable", async () => {
  await expect(
    buildPacket(
      work(),
      deps({
        dispatchGet: async () => ({
          status: 200,
          body: {
            items: [{ id: "a1", question: "Review?", waiting_on_person: "ada@example.org" }],
            total: 1,
            limit: 200,
            offset: 0,
          },
        }),
      }),
      root
    )
  ).rejects.toThrow(PacketUnreadable);
});

const NAMED_RECORD = `---
type: question
title: "Is the web change wanted?"
status: open
owner: unassigned
waiting_on:
  - Ada Lovelace
quotes:
  - quote: "Is this still wanted?"
    source: gmail:abc123
    tier: 1
---

The pull request is https://github.com/acme/app/pull/9, and the earlier question was
dispatch://REC/artifact/daily-md/ask/01930000-0000-7000-8000-0000000000a1.
`;

function showing(text: string, base: PacketDeps): RunCtx {
  return async (args, options) =>
    args[1] === "record" && args[2] === "show"
      ? ok(
          JSON.stringify({
            version: 1,
            command: "record show",
            data: { path: args[3], sha256: sha256Hex(text), text, frontmatter: { status: "open" } },
          })
        )
      : base.run(args, options);
}

test("a GitHub item and a Dispatch ask the record names only in its text are read, with the repository's ARCHITECTURE.md", async () => {
  const base = deps();
  const run = showing(NAMED_RECORD, base);
  const architecture = Buffer.from("# Architecture\n\nPrefer the standard tool.\n").toString(
    "base64"
  );
  const packet = await buildPacket(
    work({ entry_id: "named-1", revision: sha256Hex(NAMED_RECORD) }),
    deps({
      run,
      gh: async (path) => {
        if (path === "repos/acme/app/issues/9") {
          return {
            status: 200,
            body: {
              html_url: "https://github.com/acme/app/pull/9",
              title: "Web",
              state: "open",
              pull_request: { merged_at: null },
            },
          };
        }
        if (path === "repos/acme/app/contents/ARCHITECTURE.md")
          return { status: 200, body: { content: architecture } };
        return { status: 404, body: {} };
      },
      dispatchGet: async (path) => {
        if (path === "/api/v2/asks/01930000-0000-7000-8000-0000000000a1") {
          return {
            status: 200,
            body: {
              id: "01930000-0000-7000-8000-0000000000a1",
              state: "answered",
              question: "Keep the web change?",
              answer: { selected: ["Drop"], text: null },
            },
          };
        }
        return base.dispatchGet(path);
      },
    }),
    root
  );
  const files = readdirSync(packet.dir);
  expect(files).toContain("github-acme-app-9.json");
  expect(files).toContain("ask-01930000-0000-7000-8000-0000000000a1.json");
  expect(readFileSync(join(packet.dir, "architecture-acme-app.md"), "utf8")).toContain(
    "Prefer the standard tool."
  );
  expect(
    JSON.parse(
      readFileSync(join(packet.dir, "ask-01930000-0000-7000-8000-0000000000a1.json"), "utf8")
    )
  ).toMatchObject({
    state: "answered",
    answer: { selected: ["Drop"] },
  });
  const item = JSON.parse(readFileSync(join(packet.dir, "work-item.json"), "utf8"));
  expect(item).toMatchObject({
    item_project: "ACME",
    always_ask: ["a change of a permission boundary"],
    owner: { person: "Ada Lovelace", email: "ada@example.org", github: "ada" },
  });
});

test("a cited ask whose answer carries another id is skipped and named, never written as that ask", async () => {
  const cited = "01930000-0000-7000-8000-0000000000a1";
  const base = deps();
  const answering = (id: string) =>
    deps({
      run: showing(NAMED_RECORD, base),
      dispatchGet: async (path) =>
        path === `/api/v2/asks/${cited}`
          ? {
              status: 200,
              body: {
                id,
                state: "answered",
                question: "Keep it?",
                answer: { selected: ["Drop"] },
              },
            }
          : base.dispatchGet(path),
    });
  const revision = sha256Hex(NAMED_RECORD);
  const other = await buildPacket(
    work({ entry_id: "ask-other", revision }),
    answering("01930000-0000-7000-8000-0000000000b2"),
    root
  );
  expect(other.skipped.filter((s) => s.startsWith(`ask ${cited}: `))).toHaveLength(1);
  const status = JSON.parse(readFileSync(join(other.dir, "packet-status.json"), "utf8"));
  expect(status.skipped).toEqual(other.skipped);
  expect(readdirSync(other.dir).filter((name) => name.startsWith("ask-"))).toEqual([]);
  const own = await buildPacket(work({ entry_id: "ask-own", revision }), answering(cited), root);
  expect(own.skipped.some((s) => s.startsWith("ask "))).toBe(false);
  expect(readdirSync(own.dir).filter((name) => name.startsWith("ask-"))).toEqual([
    `ask-${cited}.json`,
  ]);
});

test("a thread cut to its newest part is named in the packet's status, and the packet text holds every file", async () => {
  const base = deps();
  const long = "x".repeat(70_000);
  const run: RunCtx = async (args, options) =>
    args[1] === "resolve"
      ? ok(
          JSON.stringify({
            version: 1,
            command: "resolve",
            data: { results: [{ text: long, error: null, omitted_messages: 12 }] },
          })
        )
      : base.run(args, options);
  const packet = await buildPacket(work({ entry_id: "cut-1" }), deps({ run }), root);
  expect(packet.cut).toContain("thread-1.md: only its newest 60000 characters");
  expect(packet.cut).toContain("thread-1.md: only the newest 40 messages; 12 older left out");
  const status = JSON.parse(readFileSync(join(packet.dir, "packet-status.json"), "utf8"));
  expect(status.cut).toEqual(packet.cut);
  const text = await packetText(packet.dir);
  for (const name of readdirSync(packet.dir)) expect(text).toContain(`### ${name}`);
  expect(text.indexOf("### work-item.json")).toBeLessThan(text.indexOf("### record.md"));
});

test("a thread ctx could not resolve is named in skipped, not only in its file", async () => {
  const base = deps();
  const run: RunCtx = async (args, options) =>
    args[1] === "resolve"
      ? { code: 1, stdout: "", stderr: "source unreachable", timedOut: false }
      : base.run(args, options);
  const packet = await buildPacket(work({ entry_id: "fail-1" }), deps({ run }), root);
  expect(packet.skipped.some((s) => s.startsWith("thread-1.md ("))).toBe(true);
  expect(packet.skipped.find((s) => s.startsWith("thread-1.md ("))).toContain("source unreachable");
  const fine = await buildPacket(work({ entry_id: "fine-1" }), deps(), root);
  expect(fine.skipped.some((s) => s.startsWith("thread-"))).toBe(false);
});

const FLAG_POINTER = "--memory=/elsewhere";
const FLAG_RECORD = `---
type: question
title: "Is the other tree read?"
status: open
owner: unassigned
waiting_on:
  - Ada Lovelace
quotes:
  - quote: "Read it there."
    source: "${FLAG_POINTER}"
    tier: 1
  - quote: "Ping."
    source: slack:C1/1700000000.000100
    tier: 1
---

Body.
`;

test("a cited pointer that starts with - never reaches ctx, and its thread read fails naming it", async () => {
  const base = deps();
  const run = showing(FLAG_RECORD, base);
  const packet = await buildPacket(
    work({ entry_id: "flag-1", revision: sha256Hex(FLAG_RECORD) }),
    deps({ run }),
    root
  );
  const resolves = base.calls.filter((c) => c.startsWith("ctx --json resolve "));
  expect(resolves.some((c) => c.split(" ").includes(FLAG_POINTER))).toBe(false);
  expect(
    packet.skipped.filter((s) => s.startsWith(`thread-1.md (${FLAG_POINTER}): `))
  ).toHaveLength(1);
  expect(readFileSync(join(packet.dir, "thread-1.md"), "utf8")).toStartWith(
    `# ${FLAG_POINTER}\n\nerror: `
  );
  const status = JSON.parse(readFileSync(join(packet.dir, "packet-status.json"), "utf8"));
  expect(
    status.skipped.filter((s: string) => s.startsWith(`thread-1.md (${FLAG_POINTER}): `))
  ).toHaveLength(1);
  expect(resolves).toEqual(["ctx --json resolve --thread --newest 40 slack:C1/1700000000.000100"]);
  expect(packet.skipped.some((s) => s.startsWith("thread-2.md"))).toBe(false);
});

test("a packet file's backtick runs cannot close its fence, so the next file's heading stays outside", async () => {
  const dir = join(root, "fence-1");
  mkdirSync(dir);
  const notes = "before\n```\ninside\n````\nafter";
  writeFileSync(join(dir, "notes.md"), `${notes}\n`);
  writeFileSync(join(dir, "z.md"), "next\n");
  const lines = (await packetText(dir)).split("\n");
  const opening = lines.indexOf("### notes.md") + 2;
  const fence = lines[opening] as string;
  const longest = Math.max(...[...notes.matchAll(/`+/g)].map((m) => m[0].length));
  expect(fence).toMatch(/^`+$/);
  expect(fence.length).toBeGreaterThan(longest);
  const closing = lines.findIndex(
    (line, i) => i > opening && /^ {0,3}`+[ \t]*$/.test(line) && line.trim().length >= fence.length
  );
  expect(closing).toBeGreaterThan(opening);
  expect(lines.slice(opening + 1, closing).join("\n")).toBe(notes);
  expect(lines.indexOf("### z.md")).toBeGreaterThan(closing);
});
