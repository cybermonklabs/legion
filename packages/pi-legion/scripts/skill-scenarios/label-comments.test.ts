import { expect, setDefaultTimeout, test } from "bun:test";
import { chmodSync, mkdirSync, readdirSync, readFileSync, writeFileSync } from "node:fs";
import path from "node:path";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { main, QUESTIONS } from "./label-comments";
import { fileRowLimit } from "./test-limit";

// Each row reads and writes its files in this process, which a loaded machine stretches: each test
// and hook gets the limit test-limit.ts computes from the bounds of what they wait for.
fileRowLimit();
setDefaultTimeout(60_000);

const scratch = temporaryDirectory("label-comments", { real: true });

function dir(name: string): string {
  const made = path.join(scratch, name);
  mkdirSync(made, { recursive: true });
  return made;
}

const SINCE = "2026-10-16T00:00:00Z";
const UNTIL = "2026-10-23T00:00:00Z";

const person = (id: string) => ({ kind: "user", id });
const agent = { kind: "session", id: "session-1" };

interface CommentFixture {
  readonly id: string;
  readonly author: object;
  readonly created_at: string;
  /** Absent on a comment whose body Dispatch left out, as an answer at a cut leaves out the body
   * of a comment edited or deleted since. */
  readonly body?: string;
  readonly quote?: string;
  /** Set on a comment its author deleted, which Dispatch serves with an empty body. */
  readonly deleted_at?: string;
}

/** Three issues, one of them closed, and eight comments: two by sessions, one by a person at
 * exactly --until, four by people inside the window, one of them on the closed issue, and one by
 * a person inside the window that its author deleted. */
const COMMENTS: Record<string, CommentFixture[]> = {
  "ACME-1": [
    {
      id: "c1",
      author: person("alice@example.com"),
      created_at: "2026-10-16T00:00:00Z",
      body: "Too long.",
      quote: "The widget waits.",
    },
    { id: "c2", author: agent, created_at: "2026-10-17T00:00:00Z", body: "Fixed." },
    { id: "c3", author: person("alice@example.com"), created_at: UNTIL, body: "At the bound." },
  ],
  "ACME-2": [
    {
      id: "c4",
      author: person("bob@example.com"),
      created_at: "2026-10-19T09:00:00.000001Z",
      body: "That is wrong.",
    },
    { id: "c5", author: agent, created_at: "2026-10-20T00:00:00Z", body: "Agreed." },
    {
      id: "c6",
      author: person("alice@example.com"),
      created_at: "2026-10-22T23:59:59.999999Z",
      body: "What is a <widget> & why?",
    },
  ],
  "ACME-3": [
    {
      id: "c7",
      author: person("bob@example.com"),
      created_at: "2026-10-18T12:00:00Z",
      body: "You asked this already.",
    },
    {
      id: "c8",
      author: person("bob@example.com"),
      created_at: "2026-10-21T08:00:00Z",
      body: "",
      deleted_at: "2026-10-21T09:00:00Z",
    },
  ],
};

const ISSUES = [
  { key: "ACME-1", title: "One", status: "todo" },
  { key: "ACME-2", title: "Two", status: "in_progress" },
  { key: "ACME-3", title: "Three", status: "done" },
];

/** The fake model's answers, by comment text: the questions it answers yes. Every other is no. */
const YES: Record<string, readonly string[]> = {
  "Too long.": ["about_doc_writing", "length"],
  "That is wrong.": ["wrong_fact"],
  "What is a <widget> & why?": ["needless_ask", "jargon"],
  "You asked this already.": ["about_doc_writing", "needless_ask", "unclear"],
};

function json(value: unknown, status = 200): Response {
  return new Response(JSON.stringify(value), {
    status,
    headers: { "content-type": "application/json" },
  });
}

function reply(text: string): Response {
  return json({ content: [{ type: "text", text }], stop_reason: "end_turn" });
}

/** A reply that answers every question, one line each, in the order asked. */
function answerWith(comment: string): Response {
  const yes = YES[comment] ?? [];
  return reply(
    QUESTIONS.map(({ key }) => `${key}: ${yes.includes(key) ? "yes" : "no"}`).join("\n")
  );
}

/** The comment text in a model request's state message. */
function commentOf(request: { messages: { content: string }[] }): string {
  const match = /<comment>([\s\S]*?)<\/comment>/.exec(request.messages[0]?.content ?? "");
  return (match?.[1] ?? "")
    .replaceAll("&lt;", "<")
    .replaceAll("&gt;", ">")
    .replaceAll("&amp;", "&");
}

interface Sent {
  readonly url: URL;
  readonly init: RequestInit;
}

/** One fake for both ends: Dispatch at dispatch.test and the model at its two hosts. `model`
 * answers a model request, given the comment text in its state and the try's number. `byIssue`
 * is the comments Dispatch serves for each issue. */
function world(
  model: (comment: string, attempt: number) => Response = answerWith,
  byIssue: Record<string, CommentFixture[]> = COMMENTS
) {
  const sent: Sent[] = [];
  const attempts = new Map<string, number>();
  const fetch = async (input: string, init: RequestInit): Promise<Response> => {
    const url = new URL(input);
    sent.push({ url, init });
    if (url.host === "dispatch.test") {
      if (url.pathname === "/api/v1/issues") return json(ISSUES);
      const match = /^\/api\/v1\/issues\/([^/]+)\/comments$/.exec(url.pathname);
      const comments = match?.[1] === undefined ? undefined : byIssue[match[1]];
      if (comments === undefined) return json({ error: "not found", code: "NOT_FOUND" }, 404);
      return json(
        comments.map((comment) => ({
          id: comment.id,
          issue_key: match?.[1],
          author: comment.author,
          body: comment.body,
          anchor:
            comment.quote === undefined
              ? null
              : {
                  artifact_id: "art-1",
                  block_id: null,
                  mark_id: "m",
                  version: 1,
                  quote: comment.quote,
                  orphaned: false,
                },
          created_at: comment.created_at,
          ...(comment.deleted_at === undefined
            ? {}
            : { deleted_at: comment.deleted_at, deleted_by: comment.author }),
        }))
      );
    }
    const comment = commentOf(JSON.parse(String(init.body)));
    const attempt = (attempts.get(comment) ?? 0) + 1;
    attempts.set(comment, attempt);
    return model(comment, attempt);
  };
  return { fetch, sent };
}

function keyFile(): string {
  const file = path.join(dir("keys"), "anthropic-key");
  writeFileSync(file, "model-key\n");
  chmodSync(file, 0o600);
  return file;
}

function io(fetch: (input: string, init: RequestInit) => Promise<Response>) {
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

test("a 408, a 429, a 5xx or a reply that skips a question is asked again", async () => {
  const out = path.join(dir("retried"), "labels");
  const { fetch } = world((comment, attempt) => {
    if (comment === "Too long." && attempt < 4) {
      return new Response("overloaded", { status: [529, 429, 408][attempt - 1] });
    }
    if (comment === "What is a <widget> & why?") {
      // The first reply answers one question only. The second answers each in another layout.
      if (attempt === 1) return reply("jargon: yes");
      return reply(
        QUESTIONS.map(({ key }) =>
          ["needless_ask", "jargon"].includes(key) ? `- \`${key}\`: Yes.` : `${key} = no`
        ).join("\n")
      );
    }
    return answerWith(comment);
  });
  const run = io(fetch);
  const code = await main(
    ["--since", SINCE, "--until", UNTIL, "--out", out, "--key-file", keyFile()],
    run.io
  );
  expect(run.stderr).toEqual([]);
  expect(code).toBe(0);
  const rows = readFileSync(path.join(out, "labels.jsonl"), "utf8")
    .trimEnd()
    .split("\n")
    .map((line) => JSON.parse(line));
  expect(rows.map((row) => row.comment_id)).toEqual(["c1", "c7", "c4", "c6"]);
  const c6 = rows[3];
  // Yes in the order of QUESTIONS: jargon comes before needless_ask.
  expect(QUESTIONS.filter(({ key }) => c6.yes[key]).map(({ key }) => key)).toEqual([
    "jargon",
    "needless_ask",
  ]);
});

test("a comment with no label fails the run, and an earlier labels.jsonl keeps its bytes", async () => {
  const failing = (answer: () => Response) =>
    world((comment) => (comment === "That is wrong." ? answer() : answerWith(comment))).fetch;
  const notWritten = (out: string) =>
    `label-comments: 1 of 4 comments got no label. The run did not write ${path.join(out, "labels.jsonl")}.`;

  // --out holds the labels.jsonl of an earlier complete run.
  const out = path.join(dir("rerun"), "labels");
  const first = io(world().fetch);
  expect(
    await main(
      ["--since", SINCE, "--until", UNTIL, "--out", out, "--key-file", keyFile()],
      first.io
    )
  ).toBe(0);
  const before = readFileSync(path.join(out, "labels.jsonl"));
  expect(before.length).toBeGreaterThan(0);

  // A rerun in which one model call never succeeds: every try answers 529.
  const rerun = io(failing(() => new Response("overloaded", { status: 529 })));
  const code = await main(
    ["--since", SINCE, "--until", UNTIL, "--out", out, "--key-file", keyFile()],
    rerun.io
  );
  expect(code).toBe(1);
  expect(rerun.stdout).toEqual([]);
  expect(rerun.stderr).toEqual([
    "label-comments: no label for ACME-2 comment c4: the model answered 529, on each of 8 tries",
    notWritten(out),
  ]);
  expect(readFileSync(path.join(out, "labels.jsonl")).equals(before)).toBe(true);
  expect(readdirSync(out)).toEqual(["labels.jsonl"]);

  // With no earlier file, a run that fails at once (a 400 is not tried again) leaves no file.
  const fresh = path.join(dir("fresh-fail"), "labels");
  const once = io(
    failing(() =>
      json({ type: "error", error: { type: "invalid_request_error", message: "bad" } }, 400)
    )
  );
  expect(
    await main(
      ["--since", SINCE, "--until", UNTIL, "--out", fresh, "--key-file", keyFile()],
      once.io
    )
  ).toBe(1);
  expect(once.stderr).toEqual([
    "label-comments: no label for ACME-2 comment c4: the model answered 400 invalid_request_error: bad",
    notWritten(fresh),
  ]);
  expect(readdirSync(fresh)).toEqual([]);
});

test("an --out inside a checkout exits 2, names the rule and reads nothing", async () => {
  const checkout = dir("checkout");
  mkdirSync(path.join(checkout, ".jj"));
  const { fetch, sent } = world();
  const run = io(fetch);
  const out = path.join(checkout, "work", "labels");
  const code = await main(
    ["--since", SINCE, "--until", UNTIL, "--out", out, "--key-file", keyFile()],
    run.io
  );
  expect(code).toBe(2);
  expect(sent).toEqual([]);
  expect(run.stderr).toEqual([
    `label-comments: Output directory ${out} is inside the checkout ${checkout}. Production text must stay out of a checkout, where git or jj can record it. Name a directory outside every checkout.`,
  ]);
});
