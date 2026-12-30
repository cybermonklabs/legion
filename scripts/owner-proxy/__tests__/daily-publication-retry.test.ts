import { expect, test } from "bun:test";
import { mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { attestDispatchFixture } from "./fixtures/dispatch-attestation.ts";

const issue = "FIXTURE-7";
const recipient = "owner@example.test";
const session = "review-publisher";
const day = "2026-11-06";
const entryId = "01KAA000000000000000000001";
const heading = `## Review ${entryId}`;
const markdown = `${heading}\n\nA decision to review.`;
const reviewName = `owner-proxy-review-${day}.md`;
const reviewSlug = `owner-proxy-review-${day}-md`;
const api = `/api/v1/issues/${issue}`;
const documentId = "review-document";
const client = new URL(
  "../../../skills/owner-proxy/scripts/lib/daily-review-dispatch.ts",
  import.meta.url
).pathname;

type Interruption =
  | "503 before any write"
  | "write accepted but response lost"
  | "first request in flight";

const operations = {
  "daily review ask": {
    path: `${api}/asks`,
    lookup: `${api}/asks`,
    source: `delivery.openAsk({key:"daily-review-${day}",question:"Read the isolated review."})`,
    result: { id: "item-1", link: `dispatch://${issue}/ask/item-1` },
  },
  "review document": {
    path: `${api}/artifacts`,
    lookup: `${api}/artifacts/${reviewSlug}`,
    source: `delivery.publishReview(${JSON.stringify(day)},${JSON.stringify(markdown)})`,
    result: {
      document: `dispatch://${issue}/artifact/${reviewSlug}`,
      sections: { section: entryId },
    },
  },
  "daily report": {
    path: `${api}/comments`,
    lookup: `${api}/comments`,
    source: `delivery.postReport("daily-report-${day}", "The isolated report.")`,
    result: { link: `dispatch://${issue}/comment/item-1` },
  },
  "mode hold ask": {
    path: `${api}/asks`,
    lookup: `${api}/asks`,
    source:
      'delivery.openAsk({key:"mode-hold-fixture",question:"Resume decide?",options:["Resume decide","Keep shadow"]})',
    result: { id: "item-1", link: `dispatch://${issue}/ask/item-1` },
  },
  "mode hold notice": {
    path: `${api}/comments`,
    lookup: `${api}/comments`,
    source: `delivery.postReport("mode-hold-fixture", "Answer the mode hold ask at dispatch://${issue}/ask/hold")`,
    result: { link: `dispatch://${issue}/comment/item-1` },
  },
} satisfies Record<string, { path: string; lookup: string; source: string; result: object }>;
type Operation = keyof typeof operations;

interface Attempt {
  key: string | null;
  body: string;
}

async function fixture(operation: Operation, interruption: Interruption) {
  const directory = await mkdtemp(join(tmpdir(), "owner-proxy-publication-"));
  const { path, lookup, source } = operations[operation];
  const attempts: Attempt[] = [];
  const rows: Record<string, unknown>[] = [];
  let pending: Attempt | undefined;
  let hideRead = false;
  let inFlightReplays = 0;
  const write = (attempt: Attempt) => {
    const input = JSON.parse(attempt.body);
    const id = operation === "review document" ? documentId : `item-${rows.length + 1}`;
    const row = { ...input, id, author: { kind: "session", id: session } };
    rows.push(row);
    return row;
  };
  const unavailable = () => Response.json({ code: "UNAVAILABLE" }, { status: 503 });
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      const url = new URL(request.url);
      if (request.method === "GET" && url.pathname === lookup) {
        const visible = hideRead ? [] : rows;
        hideRead = false;
        if (operation !== "review document") return Response.json(visible);
        const artifact = visible[0];
        return artifact
          ? Response.json({ id: artifact.id, kind: "doc" })
          : new Response("ARTIFACT_NOT_FOUND: fixture", { status: 404 });
      }
      if (request.method === "GET" && url.pathname === `/api/v1/artifacts/${documentId}/text`) {
        if (!rows[0]) return new Response(null, { status: 404 });
        return Response.json({
          markdown: rows[0].content,
          token: "fixture-document-token",
          blocks: [{ id: "section", type: "heading", from: 0, to: Buffer.byteLength(heading) }],
        });
      }
      if (request.method !== "POST" || url.pathname !== path) {
        return new Response(null, { status: 404 });
      }
      const attempted = { key: request.headers.get("Idempotency-Key"), body: await request.text() };
      attempts.push(attempted);
      if (attempts.length === 1) {
        if (interruption === "503 before any write") return unavailable();
        if (interruption === "write accepted but response lost") {
          write(attempted);
          hideRead = true;
          return unavailable();
        }
        pending = attempted;
        // The source holds the first write even after the CLI loses its reply.
        return new Response(new ReadableStream({ start: (stream) => stream.enqueue(" ") }), {
          headers: { "x-fixture-in-flight": "1" },
        });
      }
      if (pending && attempted.key && attempted.key === pending.key) {
        inFlightReplays++;
        return Response.json({ code: "KEY_IN_FLIGHT" }, { status: 409 });
      }
      if (attempted.key && attempted.key === attempts[0]?.key && rows[0]) {
        return Response.json(rows[0], { status: 201 });
      }
      return Response.json(write(attempted), { status: 201 });
    },
  });
  const environment = attestDispatchFixture(directory, server.url.origin);
  const entry = join(directory, "publication.ts");
  await writeFile(
    join(directory, "dispatch"),
    `#!${process.execPath}
const [command, ...args] = process.argv.slice(2);
const flag = (name) => args.includes(name) ? args[args.indexOf(name) + 1] : undefined;
const method = command === 'artifact' ? 'POST' : flag('--method') ?? 'GET';
const path = command === 'artifact' ? ${JSON.stringify(`${api}/artifacts`)} : flag('--path');
const body = method !== 'POST' ? undefined : command === 'artifact' ?
  JSON.stringify({name: flag('--name'), content: await Bun.stdin.text()}) : await Bun.stdin.text();
const key = flag('--idempotency-key');
const answer = await fetch(process.env.DISPATCH_URL + path, {
  method, body, headers: key ? {'Idempotency-Key': key} : {},
});
if (answer.headers.has('x-fixture-in-flight')) {
  await answer.body.cancel();
  process.exit(1);
}
const text = await answer.text();
if (answer.ok || text.startsWith('ARTIFACT_NOT_FOUND:')) console.log(text);
else console.error('dispatch: status: ' + answer.status);
process.exitCode = answer.ok ? 0 : 1;
`,
    { mode: 0o700 }
  );
  await writeFile(
    entry,
    `import { dailyReviewDispatch } from ${JSON.stringify(client)};
const delivery = dailyReviewDispatch({report_to:${JSON.stringify(`dispatch://${issue}`)},owner:{email:${JSON.stringify(recipient)}}}, ${JSON.stringify(session)}, []);
try { console.log(JSON.stringify(await ${source})); }
catch (error) { console.log(JSON.stringify({error:error.message})); }
`
  );
  return {
    attempts,
    rows,
    get inFlightReplays() {
      return inFlightReplays;
    },
    finishPending() {
      if (!pending) throw new Error("Fixture first write is not pending");
      write(pending);
      pending = undefined;
    },
    async publish() {
      const child = Bun.spawn([process.execPath, entry], {
        env: {
          ...process.env,
          ...environment,
          PATH: `${directory}:/usr/bin:/bin`,
          XDG_STATE_HOME: directory,
          OMP_SESSION_ID: session,
        },
        stdout: "pipe",
        stderr: "pipe",
        timeout: 90_000,
      });
      const [code, out, err] = await Promise.all([
        child.exited,
        new Response(child.stdout).text(),
        new Response(child.stderr).text(),
      ]);
      if (code !== 0) throw new Error(`Publisher exited ${code}: ${err}`);
      return JSON.parse(out);
    },
    async close() {
      await server.stop(true);
      await rm(directory, { recursive: true, force: true });
    },
  };
}

const interruptions: Interruption[] = [
  "503 before any write",
  "write accepted but response lost",
  "first request in flight",
];
const cases = (Object.keys(operations) as Operation[]).flatMap((operation) =>
  interruptions.map((interruption) => [operation, interruption] as const)
);

test.each(cases)(
  "%s recovers exactly one write after %s",
  async (operation, interruption) => {
    const f = await fixture(operation, interruption);
    try {
      expect(await f.publish()).toMatchObject({ error: expect.any(String) });
      if (interruption === "first request in flight") {
        expect(await f.publish()).toMatchObject({ error: expect.any(String) });
        expect(f.inFlightReplays).toBe(1);
        expect(f.rows).toHaveLength(0);
        f.finishPending();
      }
      expect(await f.publish()).toEqual(operations[operation].result);
      expect(f.rows).toHaveLength(1);
      const first = f.attempts[0];
      expect(first?.key).toBeTruthy();
      expect(f.attempts).toEqual(Array(f.attempts.length).fill(first));
      if (operation === "review document") {
        expect(JSON.parse(first?.body ?? "{}")).toEqual({ name: reviewName, content: markdown });
      }
      expect(f.attempts).toHaveLength(interruption === "write accepted but response lost" ? 1 : 2);
    } finally {
      await f.close();
    }
  },
  120_000
);
