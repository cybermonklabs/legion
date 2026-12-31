import { expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { mkdir, mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";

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
const api = `repos/${repository}`;

function fileReceipt(text: string) {
  const size = Buffer.byteLength(text);
  const sha = createHash("sha1").update(`blob ${size}\0`).update(text).digest("hex");
  return { sha, size, encoding: "base64", content: Buffer.from(text).toString("base64") };
}

function architectureReplies(
  phase: "initial" | "updated" | "historical" | "truncated" | "wrong-repo" | "corrupt-blob"
) {
  const head = (phase === "updated" || phase === "historical" ? "5" : "4").repeat(40);
  const snapshot = phase === "historical" ? "4".repeat(40) : head;
  const tree = (phase === "updated" ? "7" : "6").repeat(40);
  const review = (text: string, revision: string) => ({
    receipt: fileReceipt(text),
    revision,
  });
  const root = review(rootText, rootRevision);
  const component =
    phase === "updated"
      ? review(updatedComponentText, updatedComponentRevision)
      : review(initialComponentText, initialComponentRevision);
  const replies: Record<string, unknown> = {
    [api]: {
      full_name: phase === "wrong-repo" ? "example/other" : repository,
      default_branch: "main",
    },
    [`${api}/git/ref/heads/main`]: {
      ref: "refs/heads/main",
      object: { type: "commit", sha: head },
    },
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
  if (phase === "historical") {
    const query = new URLSearchParams({ sha: head, until: historicalCut, per_page: "1" });
    replies[`${api}/commits?${query}`] = [{ sha: snapshot }];
  }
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
  return replies;
}

async function fixture(directory: string, wrongCheckout = false) {
  const bin = join(directory, "bin");
  const checkout = join(directory, "outside-checkout");
  await mkdir(bin);
  await mkdir(checkout);
  if (wrongCheckout) {
    for (const args of [
      ["init", "--quiet"],
      ["remote", "add", "origin", "https://github.com/example/wrong-checkout.git"],
    ]) {
      const result = Bun.spawnSync(["git", "-C", checkout, ...args]);
      expect(result.exitCode, result.stderr.toString()).toBe(0);
    }
  }
  const configPath = join(directory, "owner-proxy.yaml");
  const repliesPath = join(directory, "replies.json");
  const calls = join(directory, "calls.jsonl");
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
  await writeFile(
    join(bin, "gh"),
    `#!${process.execPath}
import { appendFileSync } from "node:fs";
const args = Bun.argv.slice(2);
const names = ["api", "--hostname", "github.com", "--method", "GET", "--include"];
if (args.length !== 7 || !names.every((name, index) => args[index] === name)) {
  throw new Error("Expected an explicit GET to the GitHub API: " + JSON.stringify(args));
}
const route = args[6];
appendFileSync(${JSON.stringify(calls)}, JSON.stringify(route) + "\\n");
const replies = await Bun.file(${JSON.stringify(repliesPath)}).json();
if (!Object.hasOwn(replies, route)) throw new Error("Unexpected GitHub route " + route);
console.log("HTTP/2.0 200 OK\\nContent-Type: application/json\\n\\n" + JSON.stringify(replies[route]));
`,
    { mode: 0o700 }
  );
  const module = new URL(
    "../../../skills/owner-proxy/scripts/lib/judge-instructions.ts",
    import.meta.url
  );
  const config = new URL("../../../skills/owner-proxy/scripts/lib/config.ts", import.meta.url);
  const read = async (phase: Parameters<typeof architectureReplies>[0]) => {
    await writeFile(repliesPath, JSON.stringify(architectureReplies(phase)));
    return Bun.spawnSync(
      [
        process.execPath,
        "--eval",
        `
      import { readJudgeInstructions } from ${JSON.stringify(module.href)};
      import { loadConfig } from ${JSON.stringify(config.href)};
      const result = await readJudgeInstructions(
        loadConfig(${JSON.stringify(configPath)}), "LAB", [],
        ${JSON.stringify(phase === "historical" ? historicalCut : undefined)},
        { checkout: process.cwd(), repository: ${JSON.stringify(repository)} }
      );
      console.log(JSON.stringify(result));
    `,
      ],
      {
        cwd: checkout,
        env: { ...process.env, PATH: [bin, process.env.PATH ?? ""].join(":") },
        stdout: "pipe",
        stderr: "pipe",
      }
    );
  };
  return { read, calls };
}

test("the shared policy reader binds GitHub architecture without a local checkout", async () => {
  const directory = await mkdtemp(join(tmpdir(), "owner-proxy-remote-architecture-"));
  try {
    const { read } = await fixture(directory);
    const initial = await read("initial");
    expect(initial.exitCode, initial.stderr.toString()).toBe(0);
    const judged = JSON.parse(initial.stdout.toString());
    expect(judged.instructions.repository_principles).toMatchObject({
      repository,
      root_missing: false,
      files: [
        { path: rootPath, revision: rootRevision, blob: fileReceipt(rootText).sha, text: rootText },
        {
          path: componentPath,
          revision: initialComponentRevision,
          blob: fileReceipt(initialComponentText).sha,
          text: initialComponentText,
        },
      ],
    });
    const unchanged = await read("initial");
    expect(unchanged.exitCode, unchanged.stderr.toString()).toBe(0);
    expect(JSON.parse(unchanged.stdout.toString()).revision).toBe(judged.revision);
    const fresh = await read("updated");
    expect(fresh.exitCode, fresh.stderr.toString()).toBe(0);
    const current = JSON.parse(fresh.stdout.toString());
    expect(current.revision).not.toBe(judged.revision);
    expect(current.instructions.repository_principles.files[1]).toMatchObject({
      path: componentPath,
      revision: updatedComponentRevision,
      text: updatedComponentText,
    });
    const historical = await read("historical");
    expect(historical.exitCode, historical.stderr.toString()).toBe(0);
    expect(JSON.parse(historical.stdout.toString()).instructions.repository_principles).toEqual(
      judged.instructions.repository_principles
    );
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});

test.each([
  {
    phase: "truncated",
    lastCall: `${api}/git/trees/${"6".repeat(40)}?recursive=1`,
    reason: "truncated",
  },
  { phase: "wrong-repo", lastCall: api, reason: "expected repository" },
  {
    phase: "corrupt-blob",
    lastCall: `${api}/git/blobs/${fileReceipt(rootText).sha}`,
    reason: "bytes that do not match the blob",
  },
] as const)(
  "an unverified GitHub snapshot supplies no digest ($phase)",
  async ({ phase, lastCall, reason }) => {
    const directory = await mkdtemp(join(tmpdir(), "owner-proxy-remote-architecture-"));
    try {
      const { read, calls } = await fixture(directory, phase === "wrong-repo");
      const result = await read(phase);
      expect(result.exitCode).not.toBe(0);
      expect(result.stdout.toString()).toBe("");
      expect(result.stderr.toString()).toContain(reason);
      const trace = (await Bun.file(calls).text())
        .trim()
        .split("\n")
        .map((line) => JSON.parse(line));
      expect(trace.at(-1)).toBe(lastCall);
    } finally {
      await rm(directory, { recursive: true, force: true });
    }
  }
);
