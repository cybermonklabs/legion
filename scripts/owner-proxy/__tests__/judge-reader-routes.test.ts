import { expect, test } from "bun:test";
import { mkdir, mkdtemp, readdir, rm, writeFile } from "node:fs/promises";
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

async function fixture<T>(
  operation: (options: {
    read: (
      path: string,
      answer: { body: unknown } | { status: number },
      cut?: string
    ) => Promise<{
      value?: unknown;
      error?: string;
      receipt?: { reason: string; unreadable: boolean };
    }>;
    history: string;
  }) => Promise<T>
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
      answer: { body: unknown } | { status: number },
      cut = firstCut
    ) {
      await rm(receipt, { force: true });
      const [route, query] = path.split("?");
      const cutoff = route.startsWith("/api/v1/me/") ? "until" : "as_of";
      const expected = `${route}?${query ? `${query}&` : ""}${cutoff}=${encodeURIComponent(cut)}`;
      await writeFile(
        command,
        `#!/bin/sh
printf '%s\\n' "$3" > ${quote(readTrace)}
[ "$1" = api ] && [ "$2" = --path ] && [ "$3" = ${quote(expected)} ] || exit 93
${"body" in answer ? `printf '%s\\n' ${quote(JSON.stringify(answer.body))}` : `printf 'dispatch: status: %s\\n' ${answer.status} >&2\nexit 1`}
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
        }),
        path
      );
      expect((await Bun.file(readTrace).text()).trim()).toBe(expected);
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
  {
    path: `${issue}/asks`,
    broken: [{ id: ask, issue_key: "TEST-43" }],
    good: [{ id: ask, issue_key: "TEST-42" }],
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
