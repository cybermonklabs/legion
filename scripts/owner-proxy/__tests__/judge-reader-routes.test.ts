import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { cp, mkdir, mkdtemp, readdir, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { decisionReadPath } from "../../../skills/owner-proxy/scripts/lib/decision-read-answer.ts";
import {
  privateJudgeEnvironment,
  runInPrivateJudgeWorker,
} from "./fixtures/private-judge-environment.ts";

const activate = new URL(
  "../../../skills/owner-proxy/scripts/lib/judge-reader-tools.ts",
  import.meta.url
).href;
const ask = "01222222-1111-4222-8333-444444444444";
const artifact = "01111111-1111-4222-8333-444444444444";
const other = "01222222-1111-4222-8333-555555555555";
const issue = "/api/v2/issues/TEST-42";
const document = `/api/v2/artifacts/${artifact}`;
const firstCut = "2026-01-02T00:01:00Z";
const nextCut = "2026-01-02T00:02:00Z";
const session = "01333333-1111-4222-8333-444444444447";
const owner = { email: "owner@example.test", github: "fixture-owner" };
const identity = {
  kind: "agent",
  person: owner.email,
  session,
  service: null,
  project: null,
  project_scope: "person",
  scopes: ["read"],
  cut: null,
  member_kind: "full",
  sign_in_required: false,
  admin: false,
};
const commentId = "01111111-1111-4222-8333-555555555555";
const comment = {
  id: commentId,
  issue_key: "TEST-42",
  artifact_id: artifact,
  ask_id: null,
  reply_to: null,
  body: "Keep the rollback queue.",
  replies: [],
};
const artifactRow = {
  id: artifact,
  issue_key: "TEST-42",
  project: "TEST",
  slug: "spec-md",
  name: "spec.md",
  kind: "doc",
  latest_version: 2,
  version_count: 2,
  unsettled: null,
};
const answerRow = {
  id: "48302",
  type: "answer",
  kind: "person",
  outcome: "answered",
  actor: { kind: "user", id: owner.email },
  by_person: true,
  carried: false,
  created_at: "2026-01-01T00:00:00Z",
  selected: ["Keep it"],
  text: null,
  ask_id: other,
  ask: { kind: "question", state: "answered", current: true },
  artifacts: [],
};
const page = (items: unknown[]) => ({ items, total: items.length, next: null });
const notAllowed = "Use a Dispatch issue, ask, artifact, comment, search or decision history read";
const priorVersion = { number: 1, markdown: "Use the approved queue." };
const draftText = "Use the unapproved queue.";
const configuredSpec = {
  ref: "dispatch://TEST-42/spec",
  artifact,
  version: 1,
  markdown: priorVersion.markdown,
};
const unapprovedSpec = "01333333-1111-4222-8333-555555555555";

type DispatchReply =
  | { body: unknown; wire?: { path: string; stderr: string }; followups?: Record<string, unknown> }
  | { status: number };

async function fixture<T>(
  operation: (options: {
    read: (
      path: string,
      answer: DispatchReply,
      cut?: string,
      expectSourceRead?: boolean
    ) => Promise<{
      value?: unknown;
      error?: string;
      receipt?: { reason: string; unreadable: boolean };
    }>;
    history: string;
  }) => Promise<T>,
  instructions: object = {},
  person: string | null = owner.email
): Promise<T> {
  const directory = await mkdtemp(join(tmpdir(), "owner-proxy-reader-routes-"));
  try {
    const home = join(directory, "state", "legion", "owner-proxy");
    const root = join(home, "judges", session);
    const configPath = join(directory, "owner.json");
    const ledger = join(directory, "ledger.md");
    const receipt = join(root, "decision-read-failure.json");
    const readTrace = join(directory, "path");
    const command = join(directory, "dispatch");
    await mkdir(root, { recursive: true, mode: 0o700 });
    await Promise.all([
      Bun.write(join(root, "instructions.json"), JSON.stringify(instructions)),
      Bun.write(
        configPath,
        JSON.stringify({
          owner,
          model: "fixture/model",
          ledger,
          report_to: "dispatch://REPORTS-1",
          kinds: {
            approvals: "shadow",
            questions: "off",
            code_owner_reviews: "off",
            deployments: "off",
          },
        })
      ),
      Bun.write(
        join(root, "job.json"),
        JSON.stringify({
          work: {
            item: `dispatch://TEST-42/ask/${ask}`,
            project: "TEST",
            kind: "approvals",
            mode: "shadow",
            entry_id: null,
            free_at: null,
            arrived: "2026-01-02T00:00:00Z",
            revision: null,
          },
          session,
          configPath,
          ledger,
          started: new Date().toISOString(),
          checkout: directory,
          standalone: true,
        })
      ),
    ]);
    const quote = (text: string) => `'${text.replaceAll("'", "'\\''")}'`;
    async function read(
      path: string,
      answer: DispatchReply,
      cut = firstCut,
      expectSourceRead = true
    ) {
      await rm(receipt, { force: true });
      await rm(readTrace, { force: true });
      const [route, query] = path.split("?");
      const wire = "body" in answer ? answer.wire : undefined;
      const expected =
        wire?.path ??
        (route === "/api/v2/me"
          ? route
          : `${route}?${query ? `${query}&` : ""}as_of=${encodeURIComponent(cut)}`);
      const stderr = wire?.stderr ?? `Left out at ${cut}: nothing`;
      const ownerHistory =
        route === "/api/v2/answers" &&
        !["ask", "issue", "artifact"].some((key) => new URLSearchParams(query).has(key));
      const historyIdentity = ownerHistory && (expectSourceRead || person !== owner.email);
      const followups = "body" in answer ? Object.entries(answer.followups ?? {}) : [];
      await writeFile(
        command,
        `#!/bin/sh
printf '%s\\n' "$3" >> ${quote(readTrace)}
[ "$1" = api ] && [ "$2" = --path ] || exit 93
${historyIdentity ? `if [ "$3" = /api/v2/me ]; then\nprintf '%s\\n' ${quote(JSON.stringify({ ...identity, person }))}\nexit 0\nfi` : ""}
${followups.map(([path, body]) => `if [ "$3" = ${quote(path)} ]; then\nprintf '%s\\n' ${quote(JSON.stringify(body))}\nprintf '%s\\n' ${quote(stderr)} >&2\nexit 0\nfi`).join("\n")}
[ "$3" = ${quote(expected)} ] || exit 93
${"body" in answer ? `printf '%s\\n' ${quote(JSON.stringify(answer.body))}` : `printf 'dispatch: status: %s\\n' ${answer.status} >&2\nexit 1`}
${route !== "/api/v2/me" ? `printf '%s\\n' ${quote(stderr)} >&2` : ""}
`,
        { mode: 0o700 }
      );
      const outcome = await runInPrivateJudgeWorker<{ value?: unknown; error?: string }>(
        `
import activate from ${JSON.stringify(activate)};
const tools = new Map();
activate({ on() {}, registerTool(tool) { tools.set(tool.name, tool); } });
const result = await tools.get("decision_dispatch_read").execute("fixture", { path: workerData }).then(
  ({ content }) => ({ value: JSON.parse(content[0].text) }),
  (error) => ({ error: String(error.message) })
);
parentPort.postMessage(result);
`,
        privateJudgeEnvironment(directory, {
          OWNER_PROXY_JUDGE_DIRECTORY: root,
          OWNER_PROXY_READER_CUT: cut,
          OWNER_PROXY_READER_CHECKOUT: directory,
          OWNER_PROXY_READER_OWNER: owner.email,
          OWNER_PROXY_READER_JOB_SESSION: session,
          OWNER_PROXY_READER_ASK: ask,
          OWNER_PROXY_READER_REQUIRED: JSON.stringify([
            issue,
            document,
            `/api/v2/comments/${commentId}`,
          ]),
          OWNER_PROXY_READER_INSTRUCTIONS: join(root, "instructions.json"),
        }),
        path
      );
      const trace = Bun.file(readTrace);
      const calls = (await trace.exists()) ? (await trace.text()).trim().split("\n") : [];
      expect(calls, outcome.error).toEqual(
        expectSourceRead
          ? [
              ...(historyIdentity ? ["/api/v2/me", expected] : [expected]),
              ...followups.map(([path]) => path),
            ]
          : historyIdentity
            ? ["/api/v2/me"]
            : []
      );
      const file = Bun.file(receipt);
      return { ...outcome, receipt: (await file.exists()) ? await file.json() : undefined };
    }
    return await operation({ read, history: join(home, "judge-reads") });
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
}

test.each([400, 409, 422])(
  "free HTTP %i is an answer and does not end the verdict",
  async (status) => {
    await fixture(async ({ read, history }) => {
      const result = await read("/api/v2/search?q=prior", { status });
      expect(result).toEqual({ value: { status }, receipt: undefined });
      expect((await readdir(history)).filter((name) => name.endsWith(".json"))).toEqual([]);
    });
  }
);

test.each([400, 409, 422])(
  "required HTTP %i retains failure history across cutoffs",
  async (status) => {
    await fixture(async ({ read, history }) => {
      const path = status === 409 ? "/api/v2/answers?limit=50" : issue;
      const result = await read(path, { status });
      expect(result.error).toContain(path.split("?")[0]);
      expect(result.receipt?.unreadable).toBe(false);
      expect(result.receipt?.reason).toBe(result.error);
      const [saved, ...extra] = (await readdir(history)).filter((name) => name.endsWith(".json"));
      expect(extra).toEqual([]);
      const savedPath = join(history, saved);
      const first = await Bun.file(savedPath).json();
      await Bun.write(
        savedPath,
        JSON.stringify({
          ...first,
          first_failure_at: new Date(Date.parse(first.last_failure_at) - 31 * 60_000).toISOString(),
        })
      );
      const again = await read(path, { status }, nextCut);
      expect(again.receipt?.unreadable).toBe(true);
      expect(again.receipt?.reason).toBe(again.error);
      expect(again.error).toContain(`Dispatch answered ${status}`);
      expect(again.error).toContain(path);
      expect((await readdir(history)).filter((name) => name.endsWith(".json"))).toEqual([saved]);
    });
  }
);

const routes = [
  {
    path: issue,
    broken: { key: "TEST-43", title: "Another issue" },
    good: { key: "TEST-42", title: "Queue policy" },
  },
  {
    path: issue,
    broken: { key: "TEST-42", title: " " },
    good: { key: "TEST-42", title: "Queue policy" },
  },
  { path: "/api/v2/me", broken: { kind: "agent", owner: owner.email }, good: identity },
  { path: document, broken: { ...artifactRow, id: other }, good: artifactRow },
  {
    path: `${document}?include=text`,
    broken: { ...artifactRow, version: 2 },
    good: { ...artifactRow, version: 2, markdown: "The second revision." },
  },
  {
    path: `${document}?version=2&include=text`,
    broken: { ...artifactRow, selected_version: { number: 1 }, markdown: "Other revision" },
    good: { ...artifactRow, selected_version: { number: 2 }, markdown: "Chosen revision" },
  },
  {
    path: `${document}/versions/2`,
    broken: { number: 1, markdown: "Other revision" },
    good: { number: 2, markdown: "Chosen revision" },
  },
  {
    path: "/api/v2/artifacts?issue=TEST-42",
    broken: page([{ ...artifactRow, issue_key: "TEST-43" }]),
    good: page([artifactRow]),
  },
  {
    path: "/api/v2/artifacts?issue=TEST-42&slug=spec-md",
    broken: page([{ ...artifactRow, slug: "other-md" }]),
    good: page([artifactRow]),
  },
  {
    path: "/api/v2/artifacts?project=TEST&issue=none&slug=spec-md",
    broken: page([artifactRow]),
    good: page([{ ...artifactRow, issue_key: null }]),
  },
  {
    path: "/api/v2/comments?issue=TEST-42",
    broken: page([{ ...comment, issue_key: "TEST-43" }]),
    good: page([comment]),
  },
  {
    path: `/api/v2/comments?artifact=${artifact}`,
    broken: page([{ ...comment, artifact_id: other }]),
    good: page([comment]),
  },
  {
    path: `/api/v2/comments/${commentId}`,
    broken: { comment },
    good: comment,
  },
  {
    path: `/api/v2/comments/${commentId}`,
    broken: { ...comment, replies: [{ id: other, body: "No recorded provenance" }] },
    good: {
      ...comment,
      replies: [{ ...comment, id: other, reply_to: commentId, body: "Use the rollback queue." }],
    },
  },
  {
    path: "/api/v2/answers",
    broken: { rows: [answerRow] },
    good: page([answerRow]),
  },
  {
    path: "/api/v2/answers?limit=50",
    broken: page([{ ...answerRow, ask_id: 83 }]),
    good: page([answerRow]),
  },
  {
    path: `/api/v2/answers?ask=${other}`,
    broken: page([{ ...answerRow, ask_id: ask }]),
    good: page([answerRow]),
  },
  {
    path: "/api/v2/search?kind=ask&project=TEST&limit=20&q=queue",
    broken: { results: [], total: 0 },
    good: page([
      {
        id: other,
        kind: "ask",
        owner: { kind: "issue", key: "TEST-42", title: "Queue policy", status: "in_progress" },
        issue: { key: "TEST-42", title: "Queue policy" },
        ask: { state: "answered" },
        href: `/issues/TEST-42/asks/${other}`,
        rank: 1,
        snippet: "Keep the queue.",
      },
    ]),
  },
];

test.each(routes)(
  "$path rejects the wrong wire shape or scope and accepts a matching response",
  async ({ path, broken, good }) => {
    await fixture(async ({ read }) => {
      const invalid = await read(path, { body: broken });
      expect(invalid.error).toContain(path.split("?")[0]);
      if (
        path.startsWith("/api/v2/search") ||
        path.startsWith("/api/v2/answers?ask=") ||
        path.startsWith("/api/v2/artifacts?project=")
      ) {
        expect(invalid.receipt).toBeUndefined();
      } else {
        expect(invalid.receipt?.reason).toBe(invalid.error);
        expect(invalid.receipt?.unreadable).toBe(true);
      }
      expect(await read(path, { body: good })).toEqual({ value: good, receipt: undefined });
    });
  }
);

test.each(["/api/v2/issues/TEST-42/asks", "/api/v2/asks?issue=TEST-42&state=all"])(
  "issue ask history from %s uses the nested source and verifies issue scope",
  async (path) => {
    await fixture(async ({ read }) => {
      const wire = {
        path: "/api/v2/issues/TEST-42/asks?state=all&limit=200&as_of=2026-01-02T00%3A01%3A00Z&offset=0",
        stderr: `Left out at ${firstCut}: nothing`,
      };
      const page = { total: 1, limit: 200, offset: 0 };
      const wrong = { id: other, ref: `dispatch://TEST-43/ask/${other}`, issue_key: "TEST-43" };
      const matching = { id: other, ref: `dispatch://TEST-42/ask/${other}`, issue_key: "TEST-42" };

      expect(await read(path, { body: { ...page, items: [wrong] }, wire })).toEqual({
        value: {
          status: "unknown",
          reason: `Dispatch returned an unreadable or repeated ask at ${wire.path}`,
        },
        receipt: undefined,
      });
      expect(await read(path, { body: { ...page, items: [matching] }, wire })).toEqual({
        value: { items: [matching], total: 1, as_of: firstCut },
        receipt: undefined,
      });
    });
  }
);

test.each([
  "/api/v1/whoami",
  "/api/v1/me/answers",
  "/api/v1/me/reviews",
  "/api/v1/search",
  "/api/v1/search/results",
  "/api/v1/issues",
  "/api/v1/issues/TEST-42",
  "/api/v1/issues/TEST-42/asks",
  "/api/v1/issues/TEST-42/comments",
  "/api/v1/issues/TEST-42/comments?order=activity",
  "/api/v1/issues/TEST-42/artifacts",
  "/api/v1/issues/TEST-42/artifacts/spec-md",
  `/api/v1/comments/${commentId}`,
  `/api/v1/artifacts/${artifact}`,
  `/api/v1/artifacts/${artifact}/comments`,
  `/api/v1/artifacts/${artifact}/versions/2`,
  "/api/v2/search-results",
  "/api/v2/me/answers",
  "/api/v2/me/reviews",
  "/api/v2/answers?person=me",
])("refuses retired or unsupported judge ingress %s before Dispatch", (path) => {
  expect(() => decisionReadPath(path, firstCut)).toThrow(notAllowed);
});

test.each(["", `Left out at ${nextCut}: nothing`])(
  "a dated issue answer with cutoff receipt %j is withheld",
  async (stderr) => {
    await fixture(async ({ read }) => {
      const rejected = await read(issue, {
        body: { key: "TEST-42", title: "Queue policy" },
        wire: { path: `${issue}?as_of=2026-01-02T00%3A01%3A00Z`, stderr },
      });
      expect(rejected.error).toContain(stderr ? "different cut" : "no cutoff receipt");
      expect(rejected.receipt?.reason).toBe(rejected.error);
      expect(rejected.receipt?.unreadable).toBe(true);
    });
  }
);

test("an observer cannot read the unscoped owner's decisions", async () => {
  await fixture(
    async ({ read }) => {
      expect(await read("/api/v2/answers", { body: page([answerRow]) }, firstCut, false)).toEqual({
        value: { withheld: true },
        receipt: undefined,
      });
    },
    {},
    "observer@example.test"
  );
});

test("an explicit answers read for the judged ask is withheld before Dispatch", async () => {
  await fixture(async ({ read }) => {
    expect(
      await read(`/api/v2/answers?ask=${ask}`, { body: page([answerRow]) }, firstCut, false)
    ).toEqual({ value: { withheld: true }, receipt: undefined });
  });
});

test("owner history withholds the judged answer without removing unrelated decisions", async () => {
  await fixture(async ({ read }) => {
    const own = { ...answerRow, id: "48303", ask_id: ask };
    const delegated = {
      ...answerRow,
      id: "48304",
      actor: { ...answerRow.actor, act: { session } },
    };
    expect(await read("/api/v2/answers", { body: page([own, delegated, answerRow]) })).toEqual({
      value: page([{ withheld: true }, { withheld: true }, answerRow]),
      receipt: undefined,
    });
  });
});

test.each([
  [`/api/v2/comments/${commentId}`, ask],
  ["/api/v2/comments?issue=TEST-42", ask],
  [`/api/v2/comments?artifact=${artifact}`, ask],
  ["/api/v2/search?q=queue", ask],
  ["/api/v2/comments?issue=TEST-42", undefined],
  ["/api/v2/comments?issue=TEST-42", null],
] as const)(
  "checks reply ancestry before disclosing evidence from %s (parent ask %j)",
  async (path, parentAsk) => {
    const reply = { ...comment, reply_to: other, body: "Words from a reply" };
    const cut = "2026-01-02T00%3A01%3A00Z";
    const parentPath = `/api/v2/comments/${other}?as_of=${cut}`;
    const followups: Record<string, unknown> = {};
    const isSearch = path.startsWith("/api/v2/search");
    const detail = !path.includes("?");
    if (isSearch) followups[`/api/v2/comments/${commentId}?as_of=${cut}`] = reply;
    followups[parentPath] =
      parentAsk === undefined ? { id: other } : { ...comment, id: other, ask_id: parentAsk };
    const body = detail
      ? reply
      : page([isSearch ? { kind: "comment", id: commentId, snippet: reply.body } : reply]);
    const expected =
      parentAsk === null ? body : detail ? { withheld: true } : page([{ withheld: true }]);
    await fixture(async ({ read }) => {
      expect(await read(path, { body, followups })).toEqual({
        value: expected,
        receipt: undefined,
      });
    });
  }
);

test.each(["TEST-42", "TEST-43"])(
  "binds a document comment to the listed issue (%s)",
  async (key) => {
    const path = "/api/v2/comments?issue=TEST-42";
    const row = { ...comment, issue_key: null };
    const followups = {
      [`${document}?as_of=2026-01-02T00%3A01%3A00Z`]: { ...artifactRow, issue_key: key },
    };
    await fixture(async ({ read }) => {
      expect(await read(path, { body: page([row]), followups })).toEqual({
        value: page([key === "TEST-42" ? row : { withheld: true }]),
        receipt: undefined,
      });
    });
  }
);

test("a continuation keeps the original collection, scope and cutoff", async () => {
  const path = "/api/v2/artifacts?issue=TEST-42&limit=1";
  const next = `${path}&as_of=2026-01-02T00%3A01%3A00Z&page_token=another`;
  const firstPage = { items: [artifactRow], total: 2, next };
  await fixture(async ({ read }) => {
    expect(await read(path, { body: firstPage })).toEqual({ value: firstPage, receipt: undefined });
    const otherScope = { ...firstPage, next: next.replace("TEST-42", "TEST-43") };
    const otherCut = { ...firstPage, next: next.replace("00%3A01", "00%3A02") };
    for (const body of [otherScope, otherCut]) {
      const rejected = await read(path, { body });
      expect(rejected.error).toContain("no matching page");
      expect(rejected.receipt?.unreadable).toBe(true);
    }
  });
});

const savedInstructions = {
  spec_artifacts: [artifact, unapprovedSpec],
  guidance: [configuredSpec],
};

test("the decision reader refuses raw draft Spec versions but reads the pinned approved text", async () => {
  await fixture(async ({ read }) => {
    expect(
      await read(
        `${document}/versions/2?include=blocks`,
        { body: { number: 2, markdown: draftText } },
        firstCut,
        false
      )
    ).toEqual({ value: { withheld: true, approved_version: 1 }, receipt: undefined });
    expect(
      await read(
        `/api/v2/artifacts/${unapprovedSpec}/versions/1`,
        { body: { number: 1, markdown: draftText } },
        firstCut,
        false
      )
    ).toEqual({ value: { withheld: true }, receipt: undefined });
    expect(await read(`${document}/versions/1`, { body: priorVersion })).toEqual({
      value: priorVersion,
      receipt: undefined,
    });
    const ordinary = { number: 2, markdown: "The operating notes have an independent history." };
    expect(await read(`/api/v2/artifacts/${other}/versions/2`, { body: ordinary })).toEqual({
      value: ordinary,
      receipt: undefined,
    });
  }, savedInstructions);
});

test("Spec text selectors serve only the pinned approved text", async () => {
  await fixture(async ({ read }) => {
    for (const path of [
      `${document}?include=text`,
      `${document}?include=blocks,text`,
      `${document}?version=2&include=text`,
      `${document}?version=2`,
    ]) {
      const answer = { body: { ...artifactRow, markdown: draftText } };
      expect(await read(path, answer, firstCut, false)).toEqual({
        value: { withheld: true, approved_version: 1 },
        receipt: undefined,
      });
    }
    expect(
      await read(
        `/api/v2/artifacts/${unapprovedSpec}?version=1&include=text`,
        {
          body: { ...artifactRow, id: unapprovedSpec, markdown: draftText },
        },
        firstCut,
        false
      )
    ).toEqual({ value: { withheld: true }, receipt: undefined });
    expect(
      await read(`${document}?version=1&include=text`, {
        body: { ...artifactRow, selected_version: { number: 1 }, markdown: draftText },
      })
    ).toEqual({ value: priorVersion, receipt: undefined });
  }, savedInstructions);
});

test("the reader cannot follow an unversioned Spec text route around the approval check", async () => {
  await fixture(async ({ read }) => {
    for (const path of [`${document}/text?blocks=true`, `${issue}/artifacts/spec/text`]) {
      expect(
        await read(path, { body: { version: 2, markdown: draftText } }, firstCut, false)
      ).toEqual({ error: notAllowed, receipt: undefined });
    }
  }, savedInstructions);
});

test("the decision reader removes draft Spec text from metadata and search results", async () => {
  await fixture(async ({ read }) => {
    const specMetadata = artifactRow;
    const ordinaryMetadata = {
      ...artifactRow,
      id: other,
      name: "notes.md",
      slug: "notes",
      markdown: "An ordinary source keeps its text.",
    };
    const specWithDraft = {
      ...specMetadata,
      markdown: draftText,
      markdown_tree: [{ text: draftText }],
      blocks: [{ content: draftText }],
    };
    expect(
      await read("/api/v2/artifacts?issue=TEST-42&slug=spec-md", { body: page([specWithDraft]) })
    ).toEqual({
      value: page([specMetadata]),
      receipt: undefined,
    });
    expect(
      await read("/api/v2/artifacts?issue=TEST-42", {
        body: page([specWithDraft, ordinaryMetadata]),
      })
    ).toEqual({
      value: page([specMetadata, ordinaryMetadata]),
      receipt: undefined,
    });
    const specHit = { id: artifact, kind: "document", title: "Queue policy" };
    const ordinaryHit = { id: other, kind: "document" };
    const hits = page([
      { ...specHit, snippet: draftText },
      { ...ordinaryHit, snippet: "Different source." },
    ]);
    expect(await read("/api/v2/search?q=queue", { body: hits })).toEqual({
      value: page([specHit, ordinaryHit]),
      receipt: undefined,
    });
  }, savedInstructions);
});

const architectureOrigins = [
  { name: "an SCP-style SSH origin", origin: "git@github.com:EXAMPLE/Repo.GIT", matches: true },
  {
    name: "a URL-style SSH origin",
    origin: "ssh://git@github.com/Example/Repo.git",
    matches: true,
  },
  {
    name: "a case-variant HTTPS origin",
    origin: "https://GITHUB.com/Example/Repo.git",
    matches: true,
  },
  {
    name: "the same path on another host",
    origin: "https://example.net/example/repo.git",
    matches: false,
  },
];

describe("dated architecture reader", () => {
  const path = "ARCHITECTURE.md";
  const text = "# Architecture\n\nKeep the rollback queue.\n";
  const newerText = "# Architecture\n\nSwitch to the replacement queue.\n";
  const date = "2026-01-01T00:00:00-08:00";
  const baseConfig = "[core]\n\trepositoryformatversion = 0\n\tbare = true\n";
  let directory: string;
  let home: string;
  let revision: string;

  beforeAll(async () => {
    directory = await mkdtemp(join(tmpdir(), "owner-proxy-reader-architecture-"));
    home = join(directory, "home");
    const seed = join(directory, "seed");
    await Promise.all([
      mkdir(home),
      mkdir(join(seed, "objects"), { recursive: true }),
      mkdir(join(seed, "refs"), { recursive: true }),
    ]);
    await Promise.all([
      writeFile(join(seed, "config"), baseConfig),
      writeFile(join(seed, "HEAD"), "ref: refs/heads/main\n"),
    ]);
    const stream = `blob
mark :1
data ${Buffer.byteLength(text)}
${text}
commit refs/heads/main
mark :2
committer Fixture <fixture@example.test> ${Date.parse(date) / 1_000} -0800
data <<MESSAGE
Record the queue design
MESSAGE
M 100644 :1 ${path}

blob
mark :3
data ${Buffer.byteLength(newerText)}
${newerText}
commit refs/heads/main
mark :4
committer Fixture <fixture@example.test> ${Date.parse(date) / 1_000 + 3_600} -0800
data <<MESSAGE
Replace the queue design
MESSAGE
from :2
M 100644 :3 ${path}

get-mark :2
done
`;
    const git = Bun.spawn(["git", "-C", seed, "fast-import", "--quiet"], {
      env: { ...process.env, HOME: home, GIT_CONFIG_NOSYSTEM: "1", GIT_CONFIG_GLOBAL: "/dev/null" },
      stdin: new Blob([stream]),
      stdout: "pipe",
      stderr: "pipe",
    });
    const [exit, stdout, stderr] = await Promise.all([
      git.exited,
      new Response(git.stdout).text(),
      new Response(git.stderr).text(),
    ]);
    expect(exit, stderr).toBe(0);
    revision = stdout.trim();
    expect(revision).toMatch(/^[a-f0-9]{40}$/);
    await Promise.all(
      architectureOrigins.map(async ({ name, origin }) => {
        const checkout = join(directory, name);
        await cp(seed, checkout, { recursive: true });
        await writeFile(
          join(checkout, "config"),
          `${baseConfig}[remote "origin"]\n\turl = ${origin}\n`
        );
      })
    );
  });

  afterAll(async () => {
    if (directory) await rm(directory, { recursive: true, force: true });
  });

  test.each(architectureOrigins)(
    "the architecture reader checks identity for $name at the pinned item revision",
    async ({ name, matches }) => {
      const checkout = join(directory, name);
      const result = await runInPrivateJudgeWorker<{ value?: unknown; error?: string }>(
        `
import activate from ${JSON.stringify(activate)};
const tools = new Map();
activate({ on() {}, registerTool(tool) { tools.set(tool.name, tool); } });
const result = await tools.get("decision_architecture").execute("fixture", workerData).then(
  ({ content }) => ({ value: JSON.parse(content[0].text) }),
  (error) => ({ error: String(error.message) })
);
parentPort.postMessage(result);
`,
        privateJudgeEnvironment(checkout, {
          HOME: home,
          GIT_CONFIG_NOSYSTEM: "1",
          GIT_CONFIG_GLOBAL: "/dev/null",
          OWNER_PROXY_JUDGE_DIRECTORY: checkout,
          OWNER_PROXY_READER_CUT: firstCut,
          OWNER_PROXY_READER_CHECKOUT: checkout,
          OWNER_PROXY_READER_OWNER: owner.email,
          OWNER_PROXY_READER_REVISION: revision,
        }),
        { repository: "example/repo", path }
      );
      expect(result).toEqual(
        matches
          ? {
              value: {
                path,
                revision,
                date,
                source: `https://github.com/example/repo/blob/${revision}/${path}`,
                text,
              },
            }
          : { error: "The requested repository is unavailable in the checkout" }
      );
    }
  );
});
