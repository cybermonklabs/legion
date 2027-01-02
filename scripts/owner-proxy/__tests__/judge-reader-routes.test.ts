import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { cp, mkdir, mkdtemp, readdir, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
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
const issue = "/api/v1/issues/TEST-42";
const document = `/api/v1/artifacts/${artifact}`;
const firstCut = "2026-01-02T00:01:00Z";
const nextCut = "2026-01-02T00:02:00Z";
const session = "01333333-1111-4222-8333-444444444447";
const owner = { email: "owner@example.test", github: "fixture-owner" };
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
  | { body: unknown; wire?: { path: string; stderr: string } }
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
  instructions: object = {}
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
      const cutoff = route.startsWith("/api/v1/me/") ? "until" : "as_of";
      const wire = "body" in answer ? answer.wire : undefined;
      const expected =
        wire?.path ?? `${route}?${query ? `${query}&` : ""}${cutoff}=${encodeURIComponent(cut)}`;
      await writeFile(
        command,
        `#!/bin/sh
printf '%s\\n' "$3" > ${quote(readTrace)}
[ "$1" = api ] && [ "$2" = --path ] && [ "$3" = ${quote(expected)} ] || exit 93
${"body" in answer ? `printf '%s\\n' ${quote(JSON.stringify(answer.body))}` : `printf 'dispatch: status: %s\\n' ${answer.status} >&2\nexit 1`}
${wire ? `printf '%s\\n' ${quote(wire.stderr)} >&2` : ""}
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
          OWNER_PROXY_READER_REQUIRED: JSON.stringify([issue, document]),
          OWNER_PROXY_READER_INSTRUCTIONS: join(root, "instructions.json"),
        }),
        path
      );
      const trace = Bun.file(readTrace);
      if (expectSourceRead) expect((await trace.text()).trim()).toBe(expected);
      else expect(await trace.exists()).toBe(false);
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
      const result = await read("/api/v1/search?q=prior", { status });
      expect(result).toEqual({ value: { status }, receipt: undefined });
      expect((await readdir(history)).filter((name) => name.endsWith(".json"))).toEqual([]);
    });
  }
);

test.each([400, 409, 422])(
  "required HTTP %i retains failure history across cutoffs",
  async (status) => {
    await fixture(async ({ read, history }) => {
      const path = status === 409 ? "/api/v1/me/answers?limit=50" : issue;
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
  { path: document, broken: { id: other }, good: { id: artifact } },
  {
    path: `${document}/versions/2`,
    broken: { number: 1, markdown: "Other revision" },
    good: { number: 2, markdown: "Chosen revision" },
  },
  {
    path: `${issue}/artifacts`,
    broken: [{ id: artifact, issue_key: "TEST-43" }],
    good: [{ id: artifact, issue_key: "TEST-42" }],
  },
  {
    path: `${issue}/artifacts/spec-md`,
    broken: { id: artifact, issue_key: "TEST-42", slug: "other-md" },
    good: { id: artifact, issue_key: "TEST-42", slug: "spec-md" },
  },
  { path: "/api/v1/me/answers", broken: { answers: [] }, good: { rows: [] } },
  { path: "/api/v1/me/reviews", broken: { reviews: [] }, good: { rows: [] } },
];

test.each(routes)(
  "required $path rejects unreadable wording and accepts the matching response",
  async ({ path, broken, good }) => {
    await fixture(async ({ read }) => {
      const invalid = await read(path, { body: broken });
      expect(invalid.receipt?.unreadable).toBe(true);
      expect(invalid.receipt?.reason).toBe(invalid.error);
      expect(invalid.error).toContain(path.split("?")[0]);
      expect(await read(path, { body: good })).toEqual({ value: good, receipt: undefined });
    });
  }
);

test("required issue ask history rejects an ask from another issue and accepts the matching page", async () => {
  await fixture(async ({ read }) => {
    const path = "/api/v2/issues/TEST-42/asks";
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
});

test("the decision reader refuses the retired v1 issue ask path before calling Dispatch", async () => {
  await fixture(async ({ read }) => {
    expect(await read(`${issue}/asks`, { body: [] }, firstCut, false)).toEqual({
      error: "Use a Dispatch issue, ask, artifact, comment, search or decision history read",
      receipt: undefined,
    });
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
        `${document}/versions/2?blocks=true`,
        { body: { number: 2, markdown: draftText } },
        firstCut,
        false
      )
    ).toEqual({ value: { withheld: true, approved_version: 1 }, receipt: undefined });
    expect(
      await read(
        `/api/v1/artifacts/${unapprovedSpec}/versions/1`,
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
    expect(await read(`/api/v1/artifacts/${other}/versions/2`, { body: ordinary })).toEqual({
      value: ordinary,
      receipt: undefined,
    });
  }, savedInstructions);
});

test("the reader cannot follow an unversioned Spec text route around the approval check", async () => {
  await fixture(async ({ read }) => {
    for (const path of [`${document}/text?blocks=true`, `${issue}/artifacts/spec/text`]) {
      expect(
        await read(path, { body: { version: 2, markdown: draftText } }, firstCut, false)
      ).toEqual({
        error: "Use a Dispatch issue, ask, artifact, comment, search or decision history read",
        receipt: undefined,
      });
    }
  }, savedInstructions);
});

test("the decision reader removes draft Spec text from metadata and search results", async () => {
  await fixture(async ({ read }) => {
    const specMetadata = { id: artifact, kind: "doc", issue_key: "TEST-42", slug: "spec" };
    const ordinaryMetadata = {
      id: other,
      kind: "doc",
      issue_key: "TEST-42",
      slug: "notes",
      markdown: "An ordinary source keeps its text.",
    };
    const specWithDraft = {
      ...specMetadata,
      markdown: draftText,
      markdown_tree: [{ text: draftText }],
      blocks: [{ content: draftText }],
    };
    expect(await read(`${issue}/artifacts/spec`, { body: specWithDraft })).toEqual({
      value: specMetadata,
      receipt: undefined,
    });
    expect(await read(`${issue}/artifacts`, { body: [specWithDraft, ordinaryMetadata] })).toEqual({
      value: [specMetadata, ordinaryMetadata],
      receipt: undefined,
    });
    const specHit = { id: artifact, kind: "document", title: "Queue policy" };
    const ordinaryHit = { id: other, kind: "document", snippet: "A different source." };
    const page = { results: [{ ...specHit, snippet: draftText }, ordinaryHit], total: 2 };
    expect(await read("/api/v1/search?q=queue", { body: page })).toEqual({
      value: { ...page, results: [specHit, ordinaryHit] },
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
