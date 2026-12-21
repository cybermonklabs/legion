import { expect, setDefaultTimeout, test } from "bun:test";
import { mkdirSync } from "node:fs";
import path from "node:path";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { main } from "./fetch-spec-sources";
import { fileRowLimit } from "./test-limit";

// Each row reads and writes its files in this process, which a loaded machine stretches: each test
// and hook gets the limit test-limit.ts computes from the bounds of what they wait for.
setDefaultTimeout(fileRowLimit());

const scratch = temporaryDirectory("fetch-spec-sources", { real: true });

function dir(name: string): string {
  const made = path.join(scratch, name);
  mkdirSync(made, { recursive: true });
  return made;
}

const alice = { kind: "user", id: "alice@example.com" };
const bob = { kind: "user", id: "bob@example.com" };
const agent = (title?: string) => ({
  kind: "session",
  id: "session-1",
  ...(title === undefined ? {} : { origin: { session_title: title } }),
});

function message(id: string, author: object, body: string, createdAt: string) {
  return {
    id,
    issue_key: "ACME-7",
    author,
    body,
    target: null,
    in_reply_to: null,
    deliveries: [],
    created_at: createdAt,
  };
}

function comment(id: string, author: object, body: string, createdAt: string, quote?: string) {
  return {
    id,
    issue_key: "ACME-7",
    author,
    body,
    anchor:
      quote === undefined
        ? null
        : {
            artifact_id: "art-7",
            block_id: "b1",
            mark_id: "m1",
            version: 2,
            quote,
            orphaned: false,
          },
    reply_to: null,
    ask_id: null,
    created_at: createdAt,
  };
}

function ask(fields: {
  id: string;
  author: object;
  kind: string;
  question: string;
  options: object[];
  state: string;
  created_at: string;
  answer: object | null;
}) {
  return {
    ...fields,
    issue_key: "ACME-7",
    multiple: false,
    urgency: "normal",
    anchor: null,
    opened_event_id: 1,
    edited_at: null,
    last_reply: null,
  };
}

/** Production Dispatch as the test serves it: path to answer. */
const ROUTES: Record<string, unknown> = {
  "/api/v1/issues": [
    { key: "ACME-7", title: "Make the widget faster", status: "done" },
    { key: "ACME-8", title: "Other", status: "todo" },
  ],
  "/api/v1/issues/ACME-7": {
    key: "ACME-7",
    title: "Make the widget faster",
    primary_artifact_id: "art-7",
  },
  "/api/v1/issues/ACME-7/messages": [
    {
      message: message("m1", alice, "Please make the widget faster.", "2026-10-16T10:00:00Z"),
      replies: [
        message("m2", agent("widget work"), "On it.", "2026-10-16T12:00:00Z"),
        message("m3", alice, "Thanks.\n", "2026-10-16T14:00:00.000001Z"),
      ],
    },
  ],
  "/api/v1/issues/ACME-7/comments": [
    comment("c1", bob, "Why 5 s?", "2026-10-16T11:00:00Z", "The widget waits 5 s.\n\nIt is slow."),
    comment("c2", agent(), "Fixed.", "2026-10-16T13:00:00Z"),
    comment("c3", bob, "Good.", "2026-10-16T15:00:00Z"),
    // An unanchored comment whose body starts with a block quote: the person's own paste.
    comment("c4", bob, "> The ticket says 5 s.\n\nIt is wrong.", "2026-10-16T15:30:00Z"),
  ],
  "/api/v1/issues/ACME-7/asks": [
    ask({
      id: "a2",
      author: agent("widget work"),
      kind: "question",
      question: "Which cache?",
      options: [{ label: "Redis", description: "A cache server." }, { label: "None" }],
      state: "answered",
      created_at: "2026-10-16T16:00:00Z",
      answer: {
        user: "alice@example.com",
        selected: ["Redis"],
        text: "Use Redis.",
        at: "2026-10-16T17:00:00Z",
      },
    }),
    ask({
      id: "a1",
      author: agent(),
      kind: "approval",
      question: "Approve the spec?",
      options: [{ label: "Approve" }, { label: "Request changes" }],
      state: "open",
      created_at: "2026-10-15T09:00:00Z",
      answer: null,
    }),
  ],
  "/api/v1/issues/ACME-8/messages": [],
  "/api/v1/issues/ACME-8/comments": [],
  "/api/v1/issues/ACME-8/asks": [],
  "/api/v1/artifacts/art-7/text": { markdown: "## Summary\n\nThe widget is slow.\n", version: 3 },
  "/api/v1/projects/ACME/artifacts/brief-md": {
    id: "art-9",
    name: "brief.md",
    slug: "brief-md",
    created_at: "2026-10-20T08:00:00Z",
    versions: [
      { number: 1, created_at: "2026-10-20T08:00:00Z" },
      { number: 2, created_at: "2026-10-21T09:30:00Z" },
    ],
  },
  "/api/v1/projects/ACME/artifacts/brief-md/text": {
    markdown: "# Brief\n\nMake specs short.\n",
    version: 2,
  },
};

function world(routes: Record<string, unknown> = ROUTES) {
  const sent: { url: URL; init: RequestInit }[] = [];
  const fetch = async (input: string, init: RequestInit): Promise<Response> => {
    const url = new URL(input);
    sent.push({ url, init });
    const body = url.host === "dispatch.test" ? routes[url.pathname] : undefined;
    return body === undefined
      ? new Response(JSON.stringify({ error: "not found", code: "NOT_FOUND" }), {
          status: 404,
          headers: { "content-type": "application/json" },
        })
      : new Response(JSON.stringify(body), { headers: { "content-type": "application/json" } });
  };
  return { fetch, sent };
}

function io(fetch: ReturnType<typeof world>["fetch"]) {
  const stdout: string[] = [];
  const stderr: string[] = [];
  return {
    stdout,
    stderr,
    io: {
      env: {
        HOME: scratch,
        DISPATCH_URL: "http://dispatch.test",
        DISPATCH_TOKEN: fixtureSecret("dsp"),
      },
      cwd: scratch,
      fetch,
      sleep: async () => {},
      out: (line: string) => stdout.push(line),
      err: (line: string) => stderr.push(line),
    },
  };
}

test("an --out inside a checkout, or a reference of another shape, exits 2 and reads nothing", async () => {
  const checkout = dir("checkout");
  mkdirSync(path.join(checkout, ".git"));
  const { fetch, sent } = world();
  const inside = io(fetch);
  const out = path.join(checkout, "sources");
  expect(await main(["--out", out, "ACME-7"], inside.io)).toBe(2);
  expect(inside.stderr).toEqual([
    `fetch-spec-sources: Output directory ${out} is inside the checkout ${checkout}. Production text must stay out of a checkout, where git or jj can record it. Name a directory outside every checkout.`,
  ]);
  const bad = io(fetch);
  expect(await main(["--out", path.join(dir("bad"), "s"), "acme-7"], bad.io)).toBe(2);
  expect(bad.stderr).toEqual([
    "fetch-spec-sources: acme-7 is neither an issue key (ACME-1) nor a project document (dispatch://ACME/artifact/<slug>)",
  ]);
  expect(sent).toEqual([]);
});
