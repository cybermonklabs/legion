import { expect, test } from "bun:test";
import assert from "node:assert/strict";
import { mkdir, mkdtemp, rm, writeFile } from "node:fs/promises";
import { dirname, join } from "node:path";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { dispatchCreateKey } from "../../../skills/owner-proxy/scripts/lib/dispatch-create-journal.ts";
import { newEntry, renderEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { listField, stringField } from "../../../skills/owner-proxy/scripts/lib/json.ts";
import { attestDispatchFixture } from "./fixtures/dispatch-attestation.ts";
import { DispatchDocuments, slugOf } from "./fixtures/dispatch-documents.ts";
import { matrixServer, readMatrixBody, readMatrixUpload } from "./fixtures/t2-matrix-http.ts";

const cli = new URL("../../../skills/owner-proxy/scripts/owner-proxy.ts", import.meta.url).pathname;
const preload = new URL("./fixtures/t2-ledger-day-recovery-transport.ts", import.meta.url).pathname;
const owner = "00000000-0000-0000-0000-000000000001";
const successor = "00000000-0000-0000-0000-000000000002";
const startNonce = "00000000-0000-4000-8000-000000000003";
const previousPath = "/api/v1/projects/PROBE/artifacts";
const path = "/api/v2/artifacts?project=PROBE";
const comments = "/api/v2/comments";
const commentList = `${comments}?issue=PROBE-9&limit=200`;
const day = "2026-12-30";
const next = "2026-12-31";
const name = `owner-proxy-record-${day}.md`;
const slug = slugOf(name);
const nextName = `owner-proxy-record-${next}.md`;
const nextSlug = slugOf(nextName);
const projectList = `${path}&issue=none&limit=200`;
const dayRead = `${path}&issue=none&slug=${slug}&limit=2`;
const nextRead = `${path}&issue=none&slug=${nextSlug}&limit=2`;
const target = `dispatch://PROBE/artifact/${slug}`;
const previousKey = dispatchCreateKey("ledger-day", "PROBE", day);
const nextKey = dispatchCreateKey("ledger-day", "PROBE", next);
const replacementKey = dispatchCreateKey("ledger-day-unkeyed", "PROBE", day);
const logicalKey = /^owner-proxy:[a-f0-9]{64}$/;
const wireKey = /^[a-f0-9]{8}-[a-f0-9]{4}-4[a-f0-9]{3}-[89ab][a-f0-9]{3}-[a-f0-9]{12}$/;
const firstTime = `${day}T00:00:00.000Z`;
const ownerActor = { kind: "session" as const, id: owner };
const successorActor = { kind: "session" as const, id: successor };
const originalBody = { name, content: `# Owner proxy record ${day}\n`, actor: ownerActor };
const nextBody = {
  name: nextName,
  content: `# Owner proxy record ${next}\n`,
  actor: successorActor,
};

interface Body {
  name?: string;
  content?: string;
  issue?: string;
  body?: string;
  actor?: { kind: "session"; id: string };
}

interface CreateCheckpoint {
  key: string;
  requestKey?: string;
  keyed?: false;
  body?: Body;
  session?: string;
}

interface JournalRow extends CreateCheckpoint {
  type: string;
  path: string;
  endpoint?: string;
  login?: string;
  at?: number;
  next?: Omit<CreateCheckpoint, "key"> & { path: string; logicalKey: string };
}

interface Post {
  path: string;
  key: string | undefined;
  body: Body;
  attempt: CreateCheckpoint;
  started: JournalRow;
}

function identity(session: string) {
  return { kind: "agent", person: null, session, service: null };
}

async function probe(
  scenario:
    | "missing"
    | "expired"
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
  const reportPath = join(directory, "legion", "owner-proxy", "reports.jsonl");
  const journal = `${reportPath}.dispatch-creates.jsonl`;
  const readJournal = async (): Promise<JournalRow[]> =>
    (await Bun.file(journal).text())
      .trim()
      .split("\n")
      .map((line) => JSON.parse(line));
  const docs = new DispatchDocuments();
  const versions = new Map<string, { number: number; markdown: string; authors: unknown[] }>();
  function put(date: string, markdown: string, author: unknown) {
    const documentName = `owner-proxy-record-${date}.md`;
    docs.put("PROBE", documentName, markdown);
    const listing = docs.answer(`${path}&issue=none&slug=${slugOf(documentName)}&limit=2`);
    const artifact = listField(listing?.body, "items")[0];
    const id = stringField(artifact, "id");
    expect(id).not.toBe("");
    const versionPath = `/api/v2/artifacts/${id}/versions/1`;
    versions.set(versionPath, { number: 1, markdown, authors: [author] });
    return { artifact, versionPath };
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
  docs.put(
    "PROBE",
    `owner-proxy-record-${prior}.md`,
    `# Owner proxy record ${prior}\n\n## proxy\n\n${renderEntry(start)}\n\n${renderEntry(published)}\n`
  );
  const posts: Post[] = [];
  const receipts: Record<string, unknown>[] = [];
  const requests: string[] = [];
  const unexpected: string[] = [];
  let failReadBack = scenario === "committed";
  let uploadVersionPath: string | undefined;
  let readBackFailures = 0;
  const server = await matrixServer(async (request) => {
    const route = request.url ?? "";
    requests.push(`${request.method} ${route}`);
    const authorization = request.headers.authorization;
    const session = authorization?.split("Bearer fixture-session:")[1];
    if (route === "/api/v2/me" && request.method === "GET") {
      assert.ok(session === owner || session === successor);
      return { body: identity(session) };
    }
    if (request.method === "POST" && (route === path || route === comments)) {
      const body: Body =
        route === path
          ? await readMatrixUpload(request)
          : JSON.parse(await readMatrixBody(request));
      const key = request.headers["idempotency-key"]?.toString() ?? "";
      expect(key).toMatch(wireKey);
      expect(authorization).toBe(`Bearer fixture-session:${successor}`);
      expect(body.actor).toEqual(successorActor);
      const rows = await readJournal();
      const prepared = rows.find(
        (row) => row.type === "dispatch_create_superseded" && row.next?.path === route
      )?.next;
      const attempt = prepared
        ? { ...prepared, key: prepared.logicalKey }
        : rows.find(
            (row) =>
              row.type === "dispatch_create_attempt" &&
              row.path === route &&
              row.requestKey === (route === path ? undefined : key)
          );
      const started = rows.find(
        (row) =>
          row.type === "dispatch_create_started" && row.path === route && row.key === attempt?.key
      );
      assert.ok(attempt, "The write reached Dispatch before its request was journaled");
      assert.ok(started, "The write reached Dispatch before its start was journaled");
      expect(started).toMatchObject({
        endpoint: route,
        login: JSON.stringify(identity(successor)),
      });
      posts.push({ path: route, key, body, attempt, started });
      if (route === path) {
        const date = scenario === "expired" ? day : next;
        expect(["expired", "rollover"]).toContain(scenario);
        expect(body).toEqual(date === day ? { ...originalBody, actor: successorActor } : nextBody);
        assert.ok(typeof body.content === "string");
        const { artifact, versionPath } = put(date, body.content, {
          ...successorActor,
          proven: true,
        });
        uploadVersionPath = versionPath;
        return {
          status: 201,
          headers: { "Idempotency-Key": key },
          body: { artifact, version: { number: 1 } },
        };
      }
      expect(body.issue).toBe("PROBE-9");
      expect(body.body).toContain(target);
      const receipt = {
        id: `notice-${receipts.length + 1}`,
        issue_key: "PROBE-9",
        artifact_id: null,
        ask_id: null,
        reply_to: null,
        deleted_at: null,
        body: body.body,
        author: { ...successorActor, proven: true },
      };
      receipts.push(receipt);
      if (scenario === "committed") {
        return {
          status: 201,
          body: {
            code: "ANSWER_NOT_KEPT",
            error: "Dispatch ran this request. Read what it wrote.",
          },
        };
      }
      return { status: 201, body: receipt };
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
    if (request.method === "GET") {
      if (route === commentList)
        return { body: { items: receipts, total: receipts.length, next: null } };
      if (route === "/auth/whoami") return { body: { event_head: "0" } };
      if (route === "/api/v2/events?after=0&limit=1000") return { body: { items: [], next: null } };
      if (route === "/api/v2/asks?state=open&waiting_on=me&kind=question&limit=200")
        return { body: { items: [], total: 0, limit: 200, offset: 0 } };
      if (route === dayRead && failReadBack) {
        readBackFailures++;
        return { status: 503, body: "UNAVAILABLE: fixture failed the day receipt read" };
      }
      const version = versions.get(route);
      if (version) return { body: version };
      const canned = docs.answer(route);
      // Let the wake load the valid start record before the conflicting document appears.
      if (scenario === "wrong-day" && route === projectList && !docs.markdown("PROBE", slug)) {
        docs.put("PROBE", name, "# Another document\n");
      }
      if (canned) return canned;
    }
    unexpected.push(`${request.method} ${route}`);
    return { status: 404, body: "Unexpected day recovery fixture call" };
  });
  const env = {
    ...process.env,
    ...attestDispatchFixture(directory, server.origin),
    XDG_STATE_HOME: directory,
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
    const historical = { origin: server.origin, path: previousPath, key: previousKey };
    const seeded = [
      {
        ...historical,
        type: "dispatch_create_attempt",
        session: owner,
        body: scenario === "wrong-checkpoint" ? { ...nextBody, actor: ownerActor } : originalBody,
      },
      {
        ...historical,
        type: "dispatch_create_started",
        at: Date.parse(
          ["missing", "expired", "refused"].includes(scenario)
            ? `${prior}T23:05:00.000Z`
            : firstTime
        ),
      },
      ...(scenario === "committed" ? [{ ...historical, type: "dispatch_create_committed" }] : []),
    ];
    const rows =
      scenario === "refused"
        ? [...seeded, { ...historical, type: "dispatch_create_refused", code: "FORBIDDEN" }]
        : seeded;
    const oldJournal = rows.map((row) => `${JSON.stringify(row)}\n`).join("");
    await mkdir(dirname(journal), { recursive: true, mode: 0o700 });
    await writeFile(journal, oldJournal, { mode: 0o600 });
    let savedVersionPath: string | undefined;
    if (scenario === "canonical" || scenario === "wrong-author" || scenario === "wrong-token") {
      const author = {
        ...(scenario === "wrong-author" ? successorActor : ownerActor),
        proven: true,
        ...(scenario === "wrong-token" && { act: { token_id: "unrelated-fixture-token" } }),
      };
      savedVersionPath = put(day, originalBody.content, author).versionPath;
    }
    const wakeTimes: Partial<Record<typeof scenario, string>> = {
      rollover: `${next}T00:01:00.000Z`,
      expired: `${day}T23:06:00.000Z`,
      refused: firstTime,
      "wrong-checkpoint": `${day}T00:05:00.000Z`,
      committed: `${day}T00:05:00.000Z`,
    };
    const laterAt = wakeTimes[scenario] ?? `${day}T23:01:00.000Z`;
    const later = await wake(laterAt, scenario === "refused" ? owner : successor);
    if (scenario === "committed") {
      failReadBack = false;
      savedVersionPath = put(day, originalBody.content, {
        ...ownerActor,
        proven: true,
      }).versionPath;
    }
    const again = await wake(scenario === "refused" ? `${day}T23:06:00.000Z` : laterAt, successor);
    expect(unexpected).toEqual([]);
    expect(server.errors).toEqual([]);
    expect(await Bun.file(journal).text()).toStartWith(oldJournal);
    const reportFile = Bun.file(reportPath);
    const reports = (await reportFile.exists())
      ? (await reportFile.text())
          .trim()
          .split("\n")
          .map((line) => JSON.parse(line))
      : [];
    return {
      posts,
      later,
      again,
      requests,
      history: await readJournal(),
      savedVersionPath,
      uploadVersionPath,
      nextMarkdown: docs.markdown("PROBE", nextSlug),
      readBackFailures,
      reports,
      markdown: docs.markdown("PROBE", slug),
    };
  } finally {
    await server.stop();
    await rm(directory, { recursive: true, force: true });
  }
}

function expectUnkeyedUpload(posts: Post[], history: JournalRow[], key: string, body: Body) {
  expect(key).not.toBe(previousKey);
  expect(posts).toMatchObject([
    {
      path,
      body,
      attempt: { key, keyed: false, session: successor },
      started: { key, keyed: false, login: JSON.stringify(identity(successor)) },
    },
  ]);
  expect(posts[0]?.key).toMatch(wireKey);
  expect(posts[0]?.attempt.requestKey).toBeUndefined();
  expect(posts[0]?.started.requestKey).toBeUndefined();
  const transitions = history
    .filter((row) => row.path === path && (row.key === key || row.next?.logicalKey === key))
    .map((row) => row.type);
  expect(transitions).toEqual([
    key === replacementKey ? "dispatch_create_superseded" : "dispatch_create_attempt",
    "dispatch_create_started",
    "dispatch_create_committed",
    "dispatch_create_confirmed",
  ]);
}

function expectNotice(posts: Post[]) {
  expect(posts).toHaveLength(1);
  const [post] = posts;
  assert.ok(post);
  expect(post.path).toBe(comments);
  expect(post.key).toMatch(wireKey);
  expect(post.body.body).toContain(target);
  expect(post.attempt.key).toMatch(logicalKey);
  expect(post.attempt.key).not.toBe(previousKey);
  expect(post.key).not.toBe(previousKey);
  expect(post.attempt.requestKey).toBe(post.key);
  expect(post.started.key).toBe(post.attempt.key);
}

test("an absent project day stays pending after the replay window while the key is retained", async () => {
  const { posts, later, again, history } = await probe("missing");
  expect(posts).toEqual([]);
  for (const attempt of [later, again]) {
    expect(attempt.requests).toContain(`GET ${dayRead}`);
    expect(attempt.status).toBe(1);
    expect(attempt.result.error).toContain("The saved create is absent");
  }
  expect(history.map((row) => row.type)).toEqual([
    "dispatch_create_attempt",
    "dispatch_create_started",
  ]);
});

test("an expired and absent keyed day gets one unkeyed successor", async () => {
  const { posts, later, again, history, uploadVersionPath, markdown } = await probe("expired");
  expectUnkeyedUpload(posts, history, replacementKey, { ...originalBody, actor: successorActor });
  expect(history).toContainEqual(
    expect.objectContaining({
      type: "dispatch_create_superseded",
      previousPath,
      previousKey,
      next: {
        path,
        logicalKey: replacementKey,
        keyed: false,
        session: successor,
        body: { ...originalBody, actor: successorActor },
        login: JSON.stringify(identity(successor)),
      },
    })
  );
  expect(later.status).toBe(0);
  expect(again.status).toBe(0);
  expect(later.requests).toContain(`GET ${dayRead}`);
  expect(later.requests).toContain(`GET ${uploadVersionPath}`);
  expect(markdown).toContain('"type":"wake"');
});

test("rollover reads the absent old day and writes the new day without replaying the old create", async () => {
  const { posts, later, again, uploadVersionPath, nextMarkdown, history } = await probe("rollover");
  expectUnkeyedUpload(posts, history, nextKey, nextBody);
  expect(later.requests).toContain(`GET ${dayRead}`);
  expect(later.requests).toContain(`GET ${nextRead}`);
  expect(later.requests).toContain(`GET ${uploadVersionPath}`);
  expect(again.requests).toContain(`GET ${dayRead}`);
  expect(nextMarkdown).toContain('"type":"wake"');
  expect(later.status).toBe(0);
  expect(again.status).toBe(later.status);
});

test("an existing canonical project day is reused after the replay window with no notice", async () => {
  const { posts, later, markdown, history, savedVersionPath } = await probe("canonical");
  expect(posts).toEqual([]);
  expect(later.status).toBe(0);
  expect(later.requests).toContain(`GET ${savedVersionPath}`);
  expect(history).toContainEqual(
    expect.objectContaining({
      type: "dispatch_create_confirmed",
      path: previousPath,
      key: previousKey,
    })
  );
  expect(markdown).toContain('"type":"wake"');
});

test("a different document at the day slug cannot confirm the original create", async () => {
  const { posts, later, markdown, requests } = await probe("wrong-day");
  expectNotice(posts);
  expect(later.requests).toContain(`GET ${dayRead}`);
  expect(requests).not.toContain(`PUT /fixture/edit/${slug}`);
  expect(markdown).toBe("# Another document\n");
});

test.each(["wrong-author", "wrong-token"] as const)(
  "a canonical document with %s cannot confirm the original create",
  async (scenario) => {
    const { posts, later, again, requests, savedVersionPath, history } = await probe(scenario);
    expectNotice(posts);
    expect(requests).toContain(`GET ${savedVersionPath}`);
    expect(history).not.toContainEqual(
      expect.objectContaining({
        type: "dispatch_create_confirmed",
        path: previousPath,
        key: previousKey,
      })
    );
    expect(later.status).toBe(0);
    expect(again.status).toBe(0);
  }
);

test("a saved request body naming another project day blocks the replay", async () => {
  const { posts, later } = await probe("wrong-checkpoint");
  expect(posts).toEqual([]);
  expect(later.status).toBe(1);
  expect(later.result.error).toContain(`saved Dispatch create request ${previousKey}`);
});

test("a committed project-day create yields one notice and stays read-only across a cold retry", async () => {
  const { posts, later, again, readBackFailures, markdown, reports, history, savedVersionPath } =
    await probe("committed");
  expect(readBackFailures).toBeGreaterThan(0);
  expectNotice(posts);
  expect(later.requests).toContain(`GET ${commentList}`);
  expect(again.requests).toContain(`GET ${savedVersionPath}`);
  expect(history.filter((row) => row.path === comments).map((row) => row.type)).toEqual([
    "dispatch_create_attempt",
    "dispatch_create_started",
    "dispatch_create_committed",
    "dispatch_create_confirmed",
  ]);
  expect(history.filter((row) => row.path === previousPath).map((row) => row.type)).toEqual([
    "dispatch_create_attempt",
    "dispatch_create_started",
    "dispatch_create_committed",
    "dispatch_create_confirmed",
  ]);
  expect(reports.filter((row) => row.state === "committed_unattributed")).toMatchObject([
    {
      type: "report",
      kind: "proxy",
      state: "committed_unattributed",
      failure_type: "dispatch_committed_unattributed",
      failure_key: previousKey,
      failure_item: target,
      write_operation: "project_day_create",
    },
  ]);
  expect(later.status).toBe(1);
  expect(again.status).toBe(0);
  expect(markdown).toContain('"type":"wake"');
});

test("a definitive project-day refusal remains terminal across wakes and expiry", async () => {
  const { posts, later, again, history } = await probe("refused");
  expect(posts).toEqual([]);
  expect(history.map((row) => row.type)).toEqual([
    "dispatch_create_attempt",
    "dispatch_create_started",
    "dispatch_create_refused",
  ]);
  for (const attempt of [later, again]) {
    expect(attempt.status).toBe(1);
    expect(attempt.result.error).toContain("FORBIDDEN");
  }
});
