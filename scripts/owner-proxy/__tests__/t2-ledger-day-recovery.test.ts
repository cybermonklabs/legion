import { expect, test } from "bun:test";
import { mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { newEntry, renderEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { stringField } from "../../../skills/owner-proxy/scripts/lib/json.ts";
import { attestDispatchFixture } from "./fixtures/dispatch-attestation.ts";
import { DispatchDocuments, slugOf } from "./fixtures/dispatch-documents.ts";
import { matrixServer, readMatrixBody } from "./fixtures/t2-matrix-http.ts";

const cli = new URL("../../../skills/owner-proxy/scripts/owner-proxy.ts", import.meta.url).pathname;
const owner = "00000000-0000-0000-0000-000000000001";
const successor = "00000000-0000-0000-0000-000000000002";
const path = "/api/v1/projects/PROBE/artifacts";
const comments = "/api/v1/issues/PROBE-9/comments";
const day = "2026-12-30";
const next = "2026-12-31";
const name = `owner-proxy-record-${day}.md`;
const slug = slugOf(name);
const firstTime = `${day}T00:00:00.000Z`;

const dispatch = `#!${process.execPath}
const [command, ...args] = Bun.argv.slice(2);
const flag = (name) => args.includes(name) ? args[args.indexOf(name) + 1] : undefined;
let path = flag("--path");
let method = flag("--method") ?? "GET";
let body;
if (command === "api" && method === "POST") body = JSON.parse(await Bun.stdin.text());
if (command === "artifact") {
  path = ${JSON.stringify(path)};
  method = "POST";
  body = { name: flag("--name"), content: flag("--content") };
}
if (command === "comment") {
  path = ${JSON.stringify(comments)};
  method = "POST";
  body = { body: await Bun.stdin.text() };
}
if (command === "doc-edit") {
  path = "/fixture/edit/" + flag("--artifact");
  method = "PUT";
  body = { ...JSON.parse(await Bun.stdin.text())[0], ...JSON.parse(flag("--precondition-json")) };
}
if (!path) process.exit(88);
const key = flag("--idempotency-key");
const response = await fetch(process.env.DISPATCH_URL + path, {
  method, headers: key ? { "Idempotency-Key": key } : {}, body: body ? JSON.stringify(body) : undefined,
});
const text = await response.text();
if (response.ok) {
  console.log(text);
} else {
  const value = JSON.parse(text);
  console.log(typeof value === "string" ? value : text);
  console.error("dispatch: status: " + response.status);
  process.exitCode = 1;
}
`;

interface Body {
  name?: string;
  content?: string;
  body?: string;
  actor?: { id: string };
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
  const directory = await mkdtemp(join(tmpdir(), "owner-proxy-day-recovery-"));
  const config = join(directory, "owner-proxy.yaml");
  const clock = join(directory, "clock.ts");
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
  });
  put(prior, `# Owner proxy record ${prior}\n\n## proxy\n\n${renderEntry(start)}\n`);
  const posts: { path: string; key: string | undefined; body: Body }[] = [];
  const requests: string[] = [];
  const unexpected: string[] = [];
  let failReadBack = false;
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
        const newName = `owner-proxy-record-${next}.md`;
        if (body.name === newName) {
          put(next, body.content ?? "");
          return {
            body: { status: "created", receipt: docs.answer(`${path}/${slugOf(newName)}`)?.body },
          };
        }
        return { status: 503, body: "UNAVAILABLE: fixture hid the day" };
      }
      if (route === comments) {
        return { body: { status: "created", receipt: { id: "notice-1", body: body.body } } };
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
    if (
      route === comments ||
      route.startsWith("/api/v1/events/log?") ||
      route.startsWith("/api/v1/inbox?")
    )
      return { body: [] };
    if (route === `${path}/${slug}` && failReadBack) {
      readBackFailures++;
      return { status: 503, body: "UNAVAILABLE: fixture failed the day receipt read" };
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
    PATH: `${directory}:${process.env.PATH}`,
    XDG_STATE_HOME: directory,
    OWNER_PROXY_DOWNTIME_ISSUE: "PROBE-8",
  };
  async function wake(at: string, session: string) {
    await writeFile(
      clock,
      `const NativeDate = Date; globalThis.Date = class extends NativeDate { constructor(...args) { super(...(args.length ? args : [${JSON.stringify(at)}])); } static now() { return NativeDate.parse(${JSON.stringify(at)}); } };`
    );
    const child = Bun.spawn(
      [process.execPath, "--preload", clock, cli, "wake", "--config", config],
      {
        env: { ...env, OMP_SESSION_ID: session },
        stdout: "pipe",
        stderr: "pipe",
      }
    );
    const [status, out, err] = await Promise.all([
      child.exited,
      new Response(child.stdout).text(),
      new Response(child.stderr).text(),
    ]);
    expect(out, err).toStartWith("{");
    return { status, result: JSON.parse(out) };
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
    await writeFile(join(directory, "dispatch"), dispatch, { mode: 0o700 });
    await writeFile(
      join(directory, "agent-secrets"),
      `#!/bin/bash
case "$1:\${!#}" in
  self:*) printf '%s\\n' '{"grants":[],"pending_requests":[]}' ;;
  DATADOG_HOST_INTAKE=DD_API_KEY:*) cat >/dev/null ;;
  *:/auth/whoami) printf '%s\\n' '{"event_head":"0"}' ;;
  *:/api/v1/events/log\\?*|*:/api/v1/inbox\\?*) printf '%s\\n' '[]' ;;
  *) exit 2 ;;
esac
`,
      { mode: 0o700 }
    );
    const first = await wake(firstTime, owner);
    expect(first.status).toBe(1);
    expect(posts[0]).toMatchObject({ path, body: { name } });
    failReadBack = false;
    if (scenario === "canonical" || scenario === "wrong-author" || scenario === "wrong-token") {
      put(day, `# Owner proxy record ${day}\n`);
    }
    if (scenario === "wrong-day") put(day, "# Another document\n");
    if (scenario === "wrong-checkpoint") {
      const journal = join(
        directory,
        "legion",
        "owner-proxy",
        "reports.jsonl.dispatch-creates.jsonl"
      );
      if (await Bun.file(journal).exists()) {
        const altered = (await Bun.file(journal).text())
          .replaceAll(name, `owner-proxy-record-${next}.md`)
          .replaceAll(`# Owner proxy record ${day}`, `# Owner proxy record ${next}`);
        await writeFile(journal, altered);
      }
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
      readBackFailures,
      reports,
      markdown: docs.markdown("PROBE", slug),
    };
  } finally {
    await server.stop();
    await rm(directory, { recursive: true, force: true });
  }
}

test.each(["missing", "rollover"] as const)(
  "an expired %s project day yields one keyed notice and no original replay",
  async (scenario) => {
    const { posts, later, again } = await probe(scenario);
    const original = posts.filter((post) => post.path === path && post.body.name === name);
    const notices = posts.filter((post) => post.path === comments);
    expect(original).toHaveLength(1);
    expect(notices).toMatchObject([
      { body: { body: expect.stringContaining(`dispatch://PROBE/artifact/${slug}`) } },
    ]);
    expect(original[0]?.key).toBeTruthy();
    expect(notices[0]?.key).toBeTruthy();
    expect(notices[0]?.key).not.toBe(original[0]?.key);
    expect(later.status).toBe(scenario === "rollover" ? 0 : 1);
    expect(again.status).toBe(later.status);
  }
);

test("an existing canonical project day is reused after expiry with no notice", async () => {
  const { posts, later, markdown } = await probe("canonical");
  expect(posts).toHaveLength(1);
  expect(later.status).toBe(0);
  expect(markdown).toContain('"type":"wake"');
});

test("a different document at the day slug cannot confirm the expired create", async () => {
  const { posts, markdown, requests } = await probe("wrong-day");
  expect(posts.filter((post) => post.path === path)).toHaveLength(1);
  expect(posts.filter((post) => post.path === comments)).toHaveLength(1);
  expect(requests).not.toContain(`PUT /fixture/edit/${slug}`);
  expect(markdown).toBe("# Another document\n");
});

test.each(["wrong-author", "wrong-token"] as const)(
  "a canonical document with %s cannot confirm the original expired create",
  async (scenario) => {
    const { posts, later, again, requests } = await probe(scenario);
    expect(posts.filter((post) => post.path === path)).toHaveLength(1);
    expect(posts.filter((post) => post.path === comments)).toHaveLength(1);
    expect(requests.some((request) => request.endsWith("/versions/1"))).toBe(true);
    expect(later.status).toBe(0);
    expect(again.status).toBe(0);
  }
);

test("a saved request body naming another project day blocks the replay", async () => {
  const { posts, later } = await probe("wrong-checkpoint");
  expect(posts).toMatchObject([{ path, body: { name } }]);
  expect(later.status).toBe(1);
  expect(later.result.error).toContain("saved Dispatch ledger day");
});

test("a committed project-day create yields one notice and stays read-only across a cold retry", async () => {
  const { posts, later, again, readBackFailures, markdown, reports } = await probe("committed");
  expect(readBackFailures).toBeGreaterThan(0);
  const creates = posts.filter((post) => post.path === path);
  const notices = posts.filter((post) => post.path === comments);
  const target = `dispatch://PROBE/artifact/${slug}`;
  expect(creates).toMatchObject([{ path, body: { name } }]);
  expect(notices).toMatchObject([{ body: { body: expect.stringContaining(target) } }]);
  expect(notices[0]?.key).toBeTruthy();
  expect(notices[0]?.key).not.toBe(creates[0]?.key);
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
