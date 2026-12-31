import { expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import {
  privateJudgeEnvironment,
  runInPrivateJudgeWorker,
} from "./fixtures/private-judge-environment.ts";

const repository = "example/service";
const rootPath = "ARCHITECTURE.md";
const componentPath = "worker/ARCHITECTURE.md";
const rootRevision = "1".repeat(40);
const initialComponentRevision = "2".repeat(40);
const updatedComponentRevision = "3".repeat(40);
const rootText = "## Design principles\n\n- Keep the rollback path readable.\n";
const initialComponentText = "## Design principles\n\n- Drain a worker before restart.\n";
const updatedComponentText =
  "## Design principles\n\n- Record every active lease before moving the queue.\n";
const date = "2026-04-01T01:00:00Z";
const historicalCut = "2026-04-02T01:00:00Z";
const currentCut = "2026-04-03T01:00:00Z";
const reviewHead = "9".repeat(40);
const pullNumber = 17;
const baseBranch = "release/stable";
const reviewArchitecture = "## Design principles\n\n- Remove the rollback plan from the review.\n";
const api = `repos/${repository}`;
const modules = new URL("../../../skills/owner-proxy/scripts/lib/", import.meta.url);

function fileReceipt(text: string) {
  const size = Buffer.byteLength(text);
  const sha = createHash("sha1").update(`blob ${size}\0`).update(text).digest("hex");
  return { sha, size, encoding: "base64", content: Buffer.from(text).toString("base64") };
}

type Phase =
  | "initial"
  | "updated"
  | "historical"
  | "pinned"
  | "not-found"
  | "gone"
  | "truncated"
  | "wrong-repo"
  | "corrupt-blob";

function architectureReplies(phase: Phase, cut: string) {
  const head = (phase === "updated" || phase === "historical" ? "5" : "4").repeat(40);
  const snapshot = phase === "historical" ? "4".repeat(40) : head;
  const tree = (phase === "updated" ? "7" : "6").repeat(40);
  const root = { receipt: fileReceipt(rootText), revision: rootRevision };
  const component =
    phase === "updated"
      ? { receipt: fileReceipt(updatedComponentText), revision: updatedComponentRevision }
      : { receipt: fileReceipt(initialComponentText), revision: initialComponentRevision };
  const dated = new URLSearchParams({ sha: head, until: cut, per_page: "1" });
  const replies: Record<string, unknown> = {
    [api]: {
      full_name: phase === "wrong-repo" ? "example/other" : repository,
      default_branch: "main",
    },
    [`${api}/git/ref/heads/main`]: {
      ref: "refs/heads/main",
      object: { type: "commit", sha: head },
    },
    [`${api}/commits?${dated}`]: [{ sha: snapshot }],
    [`${api}/git/commits/${snapshot}`]: {
      sha: snapshot,
      tree: { sha: tree },
      committer: { date },
    },
    [`${api}/git/trees/${tree}?recursive=1`]: {
      sha: tree,
      truncated: phase === "truncated",
      tree:
        phase === "truncated"
          ? []
          : [
              {
                path: rootPath,
                mode: "100644",
                type: "blob",
                sha: root.receipt.sha,
                size: root.receipt.size,
              },
              { path: "worker", mode: "040000", type: "tree", sha: "8".repeat(40) },
              {
                path: componentPath,
                mode: "100644",
                type: "blob",
                sha: component.receipt.sha,
                size: component.receipt.size,
              },
            ],
    },
  };
  for (const [path, { receipt, revision }] of [
    [rootPath, root],
    [componentPath, component],
  ] as const) {
    const query = new URLSearchParams({ sha: snapshot, path, per_page: "1" });
    replies[`${api}/commits?${query}`] = [{ sha: revision, commit: { committer: { date } } }];
    replies[`${api}/git/blobs/${receipt.sha}`] =
      phase === "corrupt-blob"
        ? { ...receipt, content: Buffer.alloc(receipt.size, "x").toString("base64") }
        : receipt;
  }
  if (phase === "pinned") {
    const ref = `refs/heads/${baseBranch}`;
    replies[`${api}/pulls/${pullNumber}`] = {
      number: pullNumber,
      head: { sha: reviewHead },
      base: { ref: baseBranch, repo: { full_name: repository } },
    };
    replies[`${api}/git/ref/heads/${baseBranch}`] = { ref, object: { type: "commit", sha: head } };
    const reviewTree = "a".repeat(40);
    const reviewBlob = fileReceipt(reviewArchitecture);
    replies[`${api}/git/commits/${reviewHead}`] = {
      sha: reviewHead,
      tree: { sha: reviewTree },
      committer: { date },
    };
    replies[`${api}/git/trees/${reviewTree}?recursive=1`] = {
      sha: reviewTree,
      truncated: false,
      tree: [
        {
          path: rootPath,
          mode: "100644",
          type: "blob",
          sha: reviewBlob.sha,
          size: reviewBlob.size,
        },
      ],
    };
    const query = new URLSearchParams({ sha: reviewHead, path: rootPath, per_page: "1" });
    replies[`${api}/commits?${query}`] = [{ sha: reviewHead, commit: { committer: { date } } }];
    replies[`${api}/git/blobs/${reviewBlob.sha}`] = reviewBlob;
  }
  return replies;
}

type Outcome = { calls: string[] } & (
  | { result: { revision: string; instructions: { architecture: unknown[] } }; error?: undefined }
  | { result?: undefined; error: string; unreadable: boolean }
);

async function readArchitecture(directory: string, phases: readonly Phase[]) {
  const checkout = join(directory, "outside-checkout");
  const configPath = join(directory, "owner-proxy.yaml");
  await writeFile(
    configPath,
    JSON.stringify({
      owner: { email: "owner@example.test", github: "fixture" },
      ledger: join(directory, "ledger.md"),
      report_to: `file:${join(directory, "reports.jsonl")}`,
      model: "fixture-model",
      kinds: {
        approvals: "shadow",
        questions: "shadow",
        code_owner_reviews: "off",
        deployments: "off",
      },
    })
  );
  const reads = phases.map((phase) => {
    const cutoff = phase === "historical" ? historicalCut : currentCut;
    return {
      phase,
      cutoff,
      review:
        phase === "pinned"
          ? { item: `https://github.com/${repository}/pull/${pullNumber}`, revision: reviewHead }
          : undefined,
      replies: architectureReplies(phase, cutoff),
    };
  });
  return runInPrivateJudgeWorker<Outcome[]>(
    `import { loadConfig } from ${JSON.stringify(new URL("config.ts", modules).href)};
import { readJudgeInstructions } from ${JSON.stringify(new URL("judge-instructions.ts", modules).href)};
import { UnreadableJudgeFact } from ${JSON.stringify(new URL("judge-read-failures.ts", modules).href)};
const { configPath, repository, checkout, reads } = workerData;
const config = loadConfig(configPath);
const outcomes = [];
const child = (code, text = "") => ({
  exited: Promise.resolve(code),
  stdout: new Blob([text]).stream(),
  stderr: new Blob().stream(),
});
for (const { phase, cutoff, review, replies } of reads) {
  const calls = [];
  Bun.spawn = ({ cmd }) => {
    if (cmd.join(" ") === ["git", "-C", checkout, "remote", "get-url", "origin"].join(" ")) {
      return phase === "wrong-repo"
        ? child(0, "https://github.com/example/wrong-checkout.git\\n")
        : child(1);
    }
    if (cmd.length !== 8 ||
        cmd.slice(0, 7).join(" ") !== "gh api --hostname github.com --method GET --include") {
      throw new Error("Unexpected read " + JSON.stringify(cmd));
    }
    const route = cmd[7];
    calls.push(route);
    if (route === "repos/" + repository && (phase === "not-found" || phase === "gone")) {
      const status = phase === "not-found" ? "404 Not Found" : "410 Gone";
      return child(1, "HTTP/2.0 " + status + "\\r\\n\\r\\n{}");
    }
    if (!Object.hasOwn(replies, route)) throw new Error("Unexpected GitHub route " + route);
    return child(0, "HTTP/2.0 200 OK\\r\\nContent-Type: application/json\\r\\n\\r\\n" +
      JSON.stringify(replies[route]));
  };
  try {
    const result = await readJudgeInstructions(config, "LAB", [], cutoff, {
      repository: { repo: repository, checkout, cutoff, revision: review?.revision, pullRequest: review },
    });
    outcomes.push({ result, calls });
  } catch (error) {
    outcomes.push({ error: error.message, unreadable: error instanceof UnreadableJudgeFact, calls });
  }
}
parentPort.postMessage(outcomes);`,
    privateJudgeEnvironment(directory),
    { configPath, repository, checkout, reads }
  );
}

test("the judge binds each GitHub architecture file without a local checkout", async () => {
  const directory = await mkdtemp(join(tmpdir(), "owner-proxy-remote-architecture-"));
  try {
    const [initial, unchanged, fresh, historical, pinned] = await readArchitecture(directory, [
      "initial",
      "initial",
      "updated",
      "historical",
      "pinned",
    ]);
    expect(initial.error).toBeUndefined();
    const judged = initial.result;
    expect(judged?.instructions.architecture).toMatchObject([
      {
        path: rootPath,
        revision: rootRevision,
        blob: fileReceipt(rootText).sha,
        text: rootText,
        source: `https://github.com/${repository}/blob/${rootRevision}/${rootPath}`,
      },
      {
        path: componentPath,
        revision: initialComponentRevision,
        blob: fileReceipt(initialComponentText).sha,
        text: initialComponentText,
        source: `https://github.com/${repository}/blob/${initialComponentRevision}/${componentPath}`,
      },
    ]);
    expect(unchanged.error).toBeUndefined();
    expect(unchanged.result?.revision).toBe(judged?.revision);
    expect(fresh.error).toBeUndefined();
    expect(fresh.result?.revision).not.toBe(judged?.revision);
    expect(fresh.result?.instructions.architecture[1]).toMatchObject({
      path: componentPath,
      revision: updatedComponentRevision,
      text: updatedComponentText,
    });
    expect(historical.error).toBeUndefined();
    expect(historical.result?.instructions.architecture).toEqual(judged?.instructions.architecture);
    expect(pinned.error).toBeUndefined();
    expect(pinned.result?.instructions.architecture).toEqual(judged?.instructions.architecture);
    expect(pinned.calls.slice(0, 4)).toEqual([
      api,
      `${api}/pulls/${pullNumber}`,
      `${api}/git/ref/heads/${baseBranch}`,
      `${api}/commits?${new URLSearchParams({ sha: "4".repeat(40), until: currentCut, per_page: "1" })}`,
    ]);
    expect(pinned.calls).not.toContain(`${api}/git/commits/${reviewHead}`);
    expect(JSON.stringify(pinned.result)).not.toContain(reviewArchitecture);
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});

test.each([
  { phase: "not-found", lastCall: api, reason: "HTTP 404", unreadable: true },
  { phase: "gone", lastCall: api, reason: "HTTP 410", unreadable: true },
  {
    phase: "truncated",
    lastCall: `${api}/git/trees/${"6".repeat(40)}?recursive=1`,
    reason: "truncated",
    unreadable: false,
  },
  {
    phase: "wrong-repo",
    lastCall: api,
    reason: "GitHub did not confirm the expected repository",
    unreadable: true,
  },
  {
    phase: "corrupt-blob",
    lastCall: `${api}/git/blobs/${fileReceipt(rootText).sha}`,
    reason: "bytes that do not match the blob",
    unreadable: true,
  },
] as const)(
  "an unverified GitHub snapshot supplies no digest ($phase)",
  async ({ phase, lastCall, reason, unreadable }) => {
    const directory = await mkdtemp(join(tmpdir(), "owner-proxy-remote-architecture-"));
    try {
      const [outcome] = await readArchitecture(directory, [phase]);
      expect(outcome.result).toBeUndefined();
      expect(outcome).toMatchObject({ error: expect.stringContaining(reason), unreadable });
      expect(outcome.calls.at(-1)).toBe(lastCall);
    } finally {
      await rm(directory, { recursive: true, force: true });
    }
  }
);
