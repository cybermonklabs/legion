import { expect, test } from "bun:test";
import { mkdtemp, rm, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { newEntry, renderEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { stringField } from "../../../skills/owner-proxy/scripts/lib/json.ts";
import { attestDispatchFixture } from "./fixtures/dispatch-attestation.ts";
import { DispatchDocuments, slugOf } from "./fixtures/dispatch-documents.ts";
import { matrixServer, readMatrixBody } from "./fixtures/t2-matrix-http.ts";

const cli = new URL("../../../skills/owner-proxy/scripts/owner-proxy.ts", import.meta.url).pathname;
const preload = new URL("./fixtures/t2-ledger-day-recovery-transport.ts", import.meta.url).pathname;
const owner = "00000000-0000-0000-0000-000000000001";
const successor = "00000000-0000-0000-0000-000000000002";
const startNonce = "00000000-0000-4000-8000-000000000003";
const path = "/api/v1/projects/PROBE/artifacts";
const comments = "/api/v1/issues/PROBE-9/comments";
const day = "2026-12-30";
const next = "2026-12-31";
const name = `owner-proxy-record-${day}.md`;
const slug = slugOf(name);
const nextName = `owner-proxy-record-${next}.md`;
const target = `dispatch://PROBE/artifact/${slug}`;
const createKey = /^owner-proxy:[a-f0-9]{64}$/;
const firstTime = `${day}T00:00:00.000Z`;

interface Body {
  name?: string;
  content?: string;
  body?: string;
  actor?: { kind: "session"; id: string };
}

async function probe(
  scenario:
    | "missing"
    | "rollover"
    | "canonical"
    | "wrong-day"
    | "wrong-author"
    | "wrong-token"
    | "wrong-checkpoint"
    | "refused"
    | "committed"
) {
  const directory = await mkdtemp(join(memoryRoot(), "owner-proxy-day-recovery-"));
  const config = join(directory, "owner-proxy.yaml");
  const docs = new DispatchDocuments();
  const names = new Set<string>();
  function put(date: string, text: string) {
    const name = `owner-proxy-record-${date}.md`;
    docs.put("PROBE", name, text);
    names.add(name);
  }
  const prior = "2026-12-29";
  const start = newEntry({
    kind: "proxy",
    type: "start",
    state: "running",
    session: owner,
    actor: owner,
    at: `${prior}T23:59:00.000Z`,
    event_cursor: 0,
    grants: [],
    downtime_nonce: startNonce,
  });
  const published = newEntry({
    type: "report",
    kind: "proxy",
    session: owner,
    actor: owner,
    at: `${prior}T23:59:01.000Z`,
    downtime_published: startNonce,
  });
  put(
    prior,
    `# Owner proxy record ${prior}\n\n## proxy\n\n${renderEntry(start)}\n\n${renderEntry(published)}\n`
  );
  const posts: { path: string; key: string | undefined; body: Body }[] = [];
  const receipts: {
    id: string;
    issue_key: string;
    artifact_id: null;
    body: string;
    author: { kind: "session"; id: string; proven: true };
  }[] = [];
  const requests: string[] = [];
  const unexpected: string[] = [];
  let failReadBack = false;
  let nextVersion: { path: string; markdown: string; author: string | undefined } | undefined;
  let readBackFailures = 0;
  const server = await matrixServer(async (request) => {
    const route = request.url ?? "";
    requests.push(`${request.method} ${route}`);
    if (request.method === "POST") {
      const body = JSON.parse(await readMatrixBody(request)) as Body;
      posts.push({ path: route, key: request.headers["idempotency-key"]?.toString(), body });
      if (route === path) {
        if (scenario === "refused")
          return { status: 403, body: { status: "refused", code: "FORBIDDEN" } };
        if (scenario === "committed") {
          failReadBack = true;
          return { body: { status: "committed_no_receipt" } };
        }
        if (body.name === nextName) {
          const markdown = body.content ?? "";
          put(next, markdown);
          const receipt = docs.answer(`${path}/${slugOf(nextName)}`)?.body;
          const artifact = stringField(receipt, "id");
          nextVersion = {
            path: `/api/v1/artifacts/${artifact}/versions/1`,
            markdown,
            author: body.actor?.id,
          };
          return { body: { status: "created", receipt } };
        }
        return { status: 503, body: "UNAVAILABLE: fixture hid the day" };
      }
      if (route === comments) {
        if (typeof body.body !== "string" || body.actor?.kind !== "session") {
          throw new Error("Expected a native issue-comment body and actor");
        }
        const receipt = {
          id: `notice-${receipts.length + 1}`,
          issue_key: "PROBE-9",
          artifact_id: null,
          body: body.body,
          author: { ...body.actor, proven: true as const },
        };
        receipts.push(receipt);
        return { body: { status: "created", receipt } };
      }
    }
    if (request.method === "PUT" && route.startsWith("/fixture/edit/")) {
      const edit = JSON.parse(await readMatrixBody(request));
      const reply = await docs.docEdit({
        project: "PROBE",
        slug: route.split("/").at(-1) ?? "",
        token: edit.document,
        ...edit,
      });
      return { status: reply.ok ? 200 : 409, body: reply.text };
    }
    if (route === `${path}?unlinked=true`)
      return { body: [...names].map((name) => ({ name, kind: "doc" })) };
    if (route.startsWith("/api/v1/issues/PROBE-8/events?")) {
      return {
        body: [
          {
            type: "comment.created",
            issue_key: "PROBE-8",
            actor: { kind: "session", id: owner, proven: true },
            payload: { body: `owner-proxy example-owner route ${successor} PROBE-9` },
          },
        ],
      };
    }
    if (route === comments) return { body: receipts };
    if (request.method === "GET" && route === "/api/v2/events?after=0&limit=1000")
      return { body: { items: [], next: null } };
    if (request.method === "GET" && route === "/api/v2/asks?state=open&waiting_on=me&limit=200")
      return { body: { items: [], total: 0, limit: 200, offset: 0 } };
    if (route === `${path}/${slug}` && failReadBack) {
      readBackFailures++;
      return { status: 503, body: "UNAVAILABLE: fixture failed the day receipt read" };
    }
    if (nextVersion && route === nextVersion.path) {
      return {
        body: {
          number: 1,
          markdown: nextVersion.markdown,
          authors: [{ kind: "session", id: nextVersion.author, proven: true }],
        },
      };
    }
    const dayMetadata = docs.answer(`${path}/${slug}`);
    const dayArtifact = stringField(dayMetadata?.body, "id");
    if (dayArtifact && route === `/api/v1/artifacts/${dayArtifact}/versions/1`) {
      return {
        body: {
          number: 1,
          markdown: `# Owner proxy record ${day}\n`,
          authors: [
            {
              kind: "session",
              id: scenario === "wrong-author" ? successor : owner,
              proven: true,
              ...(scenario === "wrong-token" && { act: { token_id: "unrelated-fixture-token" } }),
            },
          ],
        },
      };
    }
    const canned = docs.answer(route);
    if (canned)
      return canned.status === 200
        ? canned
        : { status: 404, body: "ARTIFACT_NOT_FOUND: fixture day not found" };
    unexpected.push(`${request.method} ${route}`);
    return { status: 404, body: "Unexpected day recovery fixture call" };
  });
  const env = {
    ...process.env,
    ...attestDispatchFixture(directory, server.origin),
    XDG_STATE_HOME: directory,
    OWNER_PROXY_DOWNTIME_ISSUE: "PROBE-8",
    FIXTURE_START_NONCE: startNonce,
  };
  async function wake(at: string, session: string) {
    const firstRequest = requests.length;
    const child = Bun.spawn(
      [process.execPath, "--no-env-file", "--preload", preload, cli, "wake", "--config", config],
      {
        env: { ...env, OMP_SESSION_ID: session, OWNER_PROXY_DAY_RECOVERY_AT: at },
        stdout: "pipe",
        stderr: "pipe",
      }
    );
    const [status, out, err] = await Promise.all([
      child.exited,
      new Response(child.stdout).text(),
      new Response(child.stderr).text(),
    ]);
    expect(out, `${scenario} wake at ${at} exited ${status}: ${err}`).toStartWith("{");
    const result = JSON.parse(out);
    expect(result.deadline_exceeded, `${scenario} wake at ${at}: ${out}${err}`).toBeUndefined();
    return { status, result, requests: requests.slice(firstRequest) };
  }
  try {
    await writeFile(
      config,
      JSON.stringify({
        owner: { email: "owner@example.com", github: "example-owner" },
        model: "fixture",
        ledger: "dispatch://PROBE",
        report_to: "dispatch://PROBE-9",
        credentials: { dispatch: "FIXTURE_DISPATCH" },
        kinds: {
          questions: "shadow",
          approvals: "off",
          code_owner_reviews: "off",
          deployments: "off",
        },
      })
    );
    const first = await wake(firstTime, owner);
    expect(first.status).toBe(1);
    expect(posts[0]).toMatchObject({ path, body: { name } });
    failReadBack = false;
    if (scenario === "canonical" || scenario === "wrong-author" || scenario === "wrong-token") {
      put(day, `# Owner proxy record ${day}\n`);
    }
    if (scenario === "wrong-day") docs.put("PROBE", name, "# Another document\n");
    if (scenario === "wrong-checkpoint") {
      const journal = join(
        directory,
        "legion",
        "owner-proxy",
        "reports.jsonl.dispatch-creates.jsonl"
      );
      const original = await Bun.file(journal).text();
      const altered = original
        .replaceAll(name, nextName)
        .replaceAll(`# Owner proxy record ${day}`, `# Owner proxy record ${next}`);
      expect(altered).not.toBe(original);
      await writeFile(journal, altered);
    }
    const laterAt =
      scenario === "rollover"
        ? `${next}T00:01:00.000Z`
        : scenario === "wrong-checkpoint" || scenario === "committed"
          ? `${day}T00:05:00.000Z`
          : `${day}T23:01:00.000Z`;
    const later = await wake(laterAt, successor);
    if (scenario === "committed") {
      failReadBack = false;
      put(day, `# Owner proxy record ${day}\n`);
    }
    const again = await wake(laterAt, successor);
    expect(unexpected).toEqual([]);
    expect(server.errors).toEqual([]);
    const reportFile = Bun.file(join(directory, "legion", "owner-proxy", "reports.jsonl"));
    const reports = (await reportFile.exists())
      ? (await reportFile.text())
          .trim()
          .split("\n")
          .map((line) => JSON.parse(line))
      : [];
    return {
      posts,
      first,
      later,
      again,
      requests,
      nextVersionPath: nextVersion?.path,
      nextMarkdown: docs.markdown("PROBE", slugOf(nextName)),
      readBackFailures,
      reports,
      markdown: docs.markdown("PROBE", slug),
    };
  } finally {
    await server.stop();
    await rm(directory, { recursive: true, force: true });
  }
}

test("an absent project day stays pending after the replay window while the key is retained", async () => {
  const { posts, later, again } = await probe("missing");
  expect(posts).toEqual([
    {
      path,
      key: expect.stringMatching(createKey),
      body: {
        name,
        content: `# Owner proxy record ${day}\n`,
        actor: { kind: "session", id: owner },
      },
    },
  ]);
  for (const attempt of [later, again]) {
    expect(attempt.requests).toContain(`GET ${path}/${slug}`);
    expect(attempt.status).toBe(1);
    expect(attempt.result.error).toContain("The Dispatch key is still within its retention period");
  }
});

test("rollover reads the absent old day and writes the new day without replaying the old create", async () => {
  const { posts, later, again, nextVersionPath, nextMarkdown } = await probe("rollover");
  expect(posts).toEqual([
    {
      path,
      key: expect.stringMatching(createKey),
      body: {
        name,
        content: `# Owner proxy record ${day}\n`,
        actor: { kind: "session", id: owner },
      },
    },
    {
      path,
      key: expect.stringMatching(createKey),
      body: {
        name: nextName,
        content: `# Owner proxy record ${next}\n`,
        actor: { kind: "session", id: successor },
      },
    },
  ]);
  expect(posts[1]?.key).not.toBe(posts[0]?.key);
  expect(later.requests).toContain(`GET ${path}/${slug}`);
  expect(later.requests).toContain(`GET ${nextVersionPath}`);
  expect(again.requests).toContain(`GET ${path}/${slug}`);
  expect(nextMarkdown).toContain('"type":"wake"');
  expect(later.status).toBe(0);
  expect(again.status).toBe(later.status);
});

test("an existing canonical project day is reused after the replay window with no notice", async () => {
  const { posts, later, markdown } = await probe("canonical");
  expect(posts).toHaveLength(1);
  expect(later.status).toBe(0);
  expect(markdown).toContain('"type":"wake"');
});

test("a different document at the day slug cannot confirm the original create", async () => {
  const { posts, later, markdown, requests } = await probe("wrong-day");
  const creates = posts.filter((post) => post.path === path);
  const notices = posts.filter((post) => post.path === comments);
  expect(creates).toHaveLength(1);
  expect(notices[0]?.key).not.toBe(creates[0]?.key);
  expect(notices).toMatchObject([
    { key: expect.stringMatching(createKey), body: { body: expect.stringContaining(target) } },
  ]);
  expect(later.requests).toContain(`GET ${path}/${slug}`);
  expect(requests).not.toContain(`PUT /fixture/edit/${slug}`);
  expect(markdown).toBe("# Another document\n");
});

test.each(["wrong-author", "wrong-token"] as const)(
  "a canonical document with %s cannot confirm the original create",
  async (scenario) => {
    const { posts, later, again, requests } = await probe(scenario);
    const creates = posts.filter((post) => post.path === path);
    const notices = posts.filter((post) => post.path === comments);
    expect(creates).toHaveLength(1);
    expect(notices[0]?.key).not.toBe(creates[0]?.key);
    expect(notices).toMatchObject([
      { key: expect.stringMatching(createKey), body: { body: expect.stringContaining(target) } },
    ]);
    expect(requests.some((request) => request.endsWith("/versions/1"))).toBe(true);
    expect(later.status).toBe(0);
    expect(again.status).toBe(0);
  }
);

test("a saved request body naming another project day blocks the replay", async () => {
  const { posts, later } = await probe("wrong-checkpoint");
  expect(posts).toMatchObject([{ path, body: { name } }]);
  expect(later.status).toBe(1);
  expect(later.result.error).toContain(`saved Dispatch create request ${posts[0]?.key}`);
});

test("a committed project-day create yields one notice and stays read-only across a cold retry", async () => {
  const { posts, later, again, readBackFailures, markdown, reports } = await probe("committed");
  expect(readBackFailures).toBeGreaterThan(0);
  const creates = posts.filter((post) => post.path === path);
  const notices = posts.filter((post) => post.path === comments);
  expect(creates).toMatchObject([{ path, body: { name } }]);
  expect(later.requests).toContain(`GET ${comments}`);
  expect(notices[0]?.key).toMatch(createKey);
  expect(notices[0]?.key).not.toBe(creates[0]?.key);
  expect(notices).toMatchObject([{ body: { body: expect.stringContaining(target) } }]);
  expect(reports.filter((row) => row.state === "committed_unattributed")).toMatchObject([
    {
      type: "report",
      kind: "proxy",
      state: "committed_unattributed",
      failure_type: "dispatch_committed_unattributed",
      failure_key: creates[0]?.key,
      failure_item: target,
      write_operation: "project_day_create",
    },
  ]);
  expect(later.status).toBe(1);
  expect(again.status).toBe(0);
  expect(markdown).toContain('"type":"wake"');
});

test("a definitive project-day refusal remains terminal across wakes and expiry", async () => {
  const { posts, first, later, again } = await probe("refused");
  expect(posts).toMatchObject([{ path, body: { name } }]);
  for (const attempt of [first, later, again]) {
    expect(attempt.status).toBe(1);
    expect(attempt.result.error).toContain("FORBIDDEN");
  }
});
