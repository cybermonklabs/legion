import { expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { mkdir, mkdtemp, rm, symlink, writeFile } from "node:fs/promises";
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
const currentCut = "2026-04-03T01:00:00.000000Z";
const reviewHead = "9".repeat(40);
const reviewAncestor = "a".repeat(40);
const baseHead = "4".repeat(40);
const laterBaseHead = "5".repeat(40);
const followingBaseHead = "0".repeat(40);
const rewrittenAncestor = "e".repeat(40);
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

const mergeForms = ["merge commit", "fast-forward", "squash", "rewritten fast-forward"] as const;
type MergeForm = (typeof mergeForms)[number];

type Phase =
  | "initial"
  | "updated"
  | "historical"
  | "open review"
  | "advanced open review"
  | MergeForm
  | "review head in base history"
  | "PR-only ancestry in base history"
  | "missing merge facts"
  | "not-found"
  | "gone"
  | "unavailable"
  | "no content"
  | "invalid JSON"
  | "missing file revision"
  | "truncated"
  | "wrong-repo"
  | "corrupt-blob";

const isReview = (phase: Phase) =>
  phase === "open review" ||
  phase === "advanced open review" ||
  phase === "review head in base history" ||
  phase === "PR-only ancestry in base history" ||
  phase === "missing merge facts" ||
  mergeForms.some((form) => form === phase);

function architectureReplies(phase: Phase, cut: string) {
  const advanced = phase === "advanced open review";
  const updated = phase === "updated" || advanced;
  const head = updated || phase === "historical" ? laterBaseHead : baseHead;
  const snapshot = phase === "historical" ? "4".repeat(40) : head;
  const tree = (updated ? "7" : "6").repeat(40);
  const root = { receipt: fileReceipt(rootText), revision: rootRevision };
  const component = updated
    ? { receipt: fileReceipt(updatedComponentText), revision: updatedComponentRevision }
    : { receipt: fileReceipt(initialComponentText), revision: initialComponentRevision };
  const dated = new URLSearchParams({ sha: head, until: cut, per_page: "1" });
  const replies: Record<string, unknown> = {
    ...(advanced ? architectureReplies("initial", cut) : {}),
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
    replies[`${api}/commits?${query}`] =
      phase === "missing file revision" ? [] : [{ sha: revision, commit: { committer: { date } } }];
    replies[`${api}/git/blobs/${receipt.sha}`] =
      phase === "corrupt-blob"
        ? { ...receipt, content: Buffer.alloc(receipt.size, "x").toString("base64") }
        : receipt;
  }
  if (isReview(phase)) addReviewReplies(replies, phase, cut);
  return replies;
}

function addReviewReplies(replies: Record<string, unknown>, phase: Phase, cut: string) {
  const ref = `refs/heads/${baseBranch}`;
  const integrationByForm: Record<MergeForm, string> = {
    "merge commit": "b".repeat(40),
    "fast-forward": reviewHead,
    squash: "c".repeat(40),
    "rewritten fast-forward": "f".repeat(40),
  };
  const integration = integrationByForm[phase as MergeForm] ?? integrationByForm["merge commit"];
  const merged = phase === "missing merge facts" || mergeForms.some((form) => form === phase);
  const advanced = phase === "advanced open review";
  const currentHead = advanced
    ? followingBaseHead
    : merged
      ? integration
      : phase === "open review"
        ? laterBaseHead
        : baseHead;
  const mergedParent = phase === "rewritten fast-forward" ? rewrittenAncestor : laterBaseHead;
  replies[`${api}/pulls/${pullNumber}`] = {
    number: pullNumber,
    head: { sha: reviewHead },
    base: {
      ref: baseBranch,
      sha: advanced ? baseHead : currentHead,
      repo: { full_name: repository },
    },
    state: merged ? "closed" : "open",
    merged,
    merge_commit_sha: merged && phase !== "missing merge facts" ? integration : null,
    commits: 2,
  };
  replies[`${api}/git/ref/heads/${baseBranch}`] = {
    ref,
    object: { type: "commit", sha: currentHead },
  };
  const history = (sha: string) =>
    `${api}/commits?${new URLSearchParams({ sha, until: cut, per_page: "1" })}`;
  const poisoned =
    phase === "merge commit" ? reviewAncestor : phase === "fast-forward" ? reviewHead : integration;
  replies[history(currentHead)] = [
    { sha: advanced ? laterBaseHead : merged ? poisoned : baseHead },
  ];
  replies[history(laterBaseHead)] = [{ sha: baseHead }];
  replies[`${api}/compare/${laterBaseHead}...${baseHead}?per_page=1`] = {
    base_commit: { sha: laterBaseHead },
    merge_base_commit: { sha: baseHead },
    status: "behind",
  };
  if (advanced) {
    replies[`${api}/compare/${currentHead}...${laterBaseHead}?per_page=1`] = {
      base_commit: { sha: currentHead },
      merge_base_commit: { sha: laterBaseHead },
      status: "behind",
    };
  }
  if (phase === "rewritten fast-forward")
    replies[history(rewrittenAncestor)] = [{ sha: rewrittenAncestor }];
  if (phase === "review head in base history") replies[history(baseHead)] = [{ sha: reviewHead }];
  if (phase === "PR-only ancestry in base history") {
    replies[history(baseHead)] = [{ sha: reviewAncestor }];
    replies[`${api}/compare/${baseHead}...${reviewAncestor}?per_page=1`] = {
      base_commit: { sha: baseHead },
      merge_base_commit: { sha: baseHead },
      status: "ahead",
    };
  }
  if (phase === "squash" || phase === "rewritten fast-forward") {
    replies[`${api}/compare/${mergedParent}...${reviewHead}?per_page=1`] = {
      base_commit: { sha: mergedParent },
      merge_base_commit: { sha: baseHead },
      status: "diverged",
    };
  }

  const reviewTree = "d".repeat(40);
  const reviewBlob = fileReceipt(reviewArchitecture);
  const commit = (sha: string, parents: string[]) => ({
    sha,
    tree: { sha: reviewTree },
    committer: { date },
    parents: parents.map((sha) => ({ sha })),
  });
  replies[`${api}/git/commits/${integration}`] = commit(
    integration,
    phase === "merge commit"
      ? [laterBaseHead, reviewHead]
      : phase === "fast-forward"
        ? [reviewAncestor]
        : [mergedParent]
  );
  const reviewCommits = [
    commit(reviewAncestor, [phase === "fast-forward" ? laterBaseHead : baseHead]),
    commit(reviewHead, [reviewAncestor]),
  ];
  replies[`${api}/pulls/${pullNumber}/commits?per_page=100&page=1`] = reviewCommits;
  for (const row of reviewCommits) replies[`${api}/git/commits/${row.sha}`] = row;
  if (phase === "rewritten fast-forward") {
    replies[`${api}/git/commits/${rewrittenAncestor}`] = commit(rewrittenAncestor, [laterBaseHead]);
  }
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
  for (const sha of [reviewAncestor, reviewHead, rewrittenAncestor, integration]) {
    const query = new URLSearchParams({ sha, path: rootPath, per_page: "1" });
    replies[`${api}/commits?${query}`] = [{ sha, commit: { committer: { date } } }];
  }
  replies[`${api}/git/blobs/${reviewBlob.sha}`] = reviewBlob;

  replies[`${api}/git/ref/heads/main`] = {
    ref: "refs/heads/main",
    object: { type: "commit", sha: reviewHead },
  };
  replies[history(reviewHead)] = [{ sha: reviewHead }];
}

type Outcome = { calls: string[] } & (
  | { result: { revision: string; instructions: { architecture: unknown[] } }; error?: undefined }
  | { result?: undefined; error: string; unreadable: boolean }
);

async function readArchitecture(
  directory: string,
  phases: readonly Phase[],
  existingCheckout?: "empty directory" | "dangling symlink" | "different repository" | "no origin"
) {
  const checkout = join(directory, "outside-checkout");
  if (existingCheckout === "dangling symlink") {
    await symlink(join(directory, "missing-target"), checkout);
  } else if (existingCheckout) {
    await mkdir(checkout);
  }
  const gitCheckout =
    existingCheckout === "different repository" || existingCheckout === "no origin";
  const env = privateJudgeEnvironment(directory, {
    GIT_CONFIG_NOSYSTEM: "1",
    GIT_CONFIG_GLOBAL: "/dev/null",
  });
  if (gitCheckout) {
    const init = Bun.spawnSync(["git", "-C", checkout, "init", "--quiet"], { env });
    if (init.exitCode !== 0) throw new Error(init.stderr.toString());
    if (existingCheckout === "different repository") {
      const remote = Bun.spawnSync(
        [
          "git",
          "-C",
          checkout,
          "remote",
          "add",
          "origin",
          "https://github.com/example/wrong-checkout.git",
        ],
        { env }
      );
      if (remote.exitCode !== 0) throw new Error(remote.stderr.toString());
    }
  }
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
      review: isReview(phase)
        ? { item: `https://github.com/${repository}/pull/${pullNumber}`, revision: reviewHead }
        : undefined,
      replies: architectureReplies(phase, cutoff),
    };
  });
  return runInPrivateJudgeWorker<Outcome[]>(
    `import { mkdir } from "node:fs/promises";
import { join } from "node:path";
import { loadConfig } from ${JSON.stringify(new URL("config.ts", modules).href)};
import { prepareJudgeInputs } from ${JSON.stringify(new URL("judge-files.ts", modules).href)};
import { readJudgeInstructions } from ${JSON.stringify(new URL("judge-instructions.ts", modules).href)};
import { UnreadableJudgeFact } from ${JSON.stringify(new URL("judge-read-failures.ts", modules).href)};
const { directory, configPath, repository, checkout, gitCheckout, reads } = workerData;
const config = loadConfig(configPath);
const outcomes = [];
const spawn = Bun.spawn.bind(Bun);
const child = (code, text = "") => ({
  exited: Promise.resolve(code),
  stdout: new Blob([text]).stream(),
  stderr: new Blob().stream(),
});
for (const { phase, cutoff, review, replies } of reads) {
  const calls = [];
  Bun.spawn = (options) => {
    const { cmd } = options;
    if (gitCheckout && cmd[0] === "git") return spawn(options);
    if (!review &&
        cmd.join(" ") === ["git", "-C", checkout, "remote", "get-url", "origin"].join(" ")) {
      return child(1);
    }
    if (cmd.length !== 8 ||
        cmd.slice(0, 7).join(" ") !== "gh api --hostname github.com --method GET --include") {
      throw new Error("Unexpected read " + JSON.stringify(cmd));
    }
    const route = cmd[7];
    calls.push(route);
    if (route === "repos/" + repository) {
      if (phase === "not-found") return child(1, "HTTP/2.0 404 Not Found\\r\\n\\r\\n{}");
      if (phase === "gone") return child(1, "HTTP/2.0 410 Gone\\r\\n\\r\\n{}");
      if (phase === "unavailable") return child(1, "HTTP/2.0 503 Unavailable\\r\\n\\r\\n{}");
      if (phase === "no content") return child(0, "HTTP/2.0 204 No Content\\r\\n\\r\\n");
      if (phase === "invalid JSON") return child(0, "HTTP/2.0 200 OK\\r\\n\\r\\n{\\"full_name\\":");
    }
    if (!Object.hasOwn(replies, route)) throw new Error("Unexpected GitHub route " + route);
    return child(0, "HTTP/2.0 200 OK\\r\\nContent-Type: application/json\\r\\n\\r\\n" +
      JSON.stringify(replies[route]));
  };
  try {
    if (review) {
      const inputDir = join(directory, phase);
      const packetDir = join(inputDir, "packet");
      await mkdir(packetDir, { recursive: true });
      const item = { ...review, kind: "code_owner_reviews", project: "LAB", repository,
        arrived: "2026-04-03T02:00:00Z", evidence_at: cutoff };
      await Bun.write(join(packetDir, "facts.json"), JSON.stringify({
        item, facts: { subject: "Review the change", evidence: [] }, withheld: [],
      }));
      const job = { work: { ...item, mode: "shadow", entry_id: null, free_at: null, packetDir },
        configPath, checkout, ledger: config.ledger, started: item.arrived, replayGuidance: {} };
      const inputs = await prepareJudgeInputs(inputDir, job, config, []);
      if (inputs.facts.cannotRead) {
        outcomes.push({ error: inputs.facts.cannotRead, unreadable: true, calls });
        continue;
      }
      const instructions = await Bun.file(join(inputDir, "instructions.json")).json();
      outcomes.push({ result: { revision: inputs.guidanceReceipt.guidanceRevision, instructions }, calls });
      continue;
    }
    const result = await readJudgeInstructions(config, "LAB", [], cutoff, {
      repository: { repo: repository, checkout, cutoff },
    });
    outcomes.push({ result, calls });
  } catch (error) {
    outcomes.push({ error: error.message, unreadable: error instanceof UnreadableJudgeFact, calls });
  }
}
parentPort.postMessage(outcomes);`,
    env,
    { directory, configPath, repository, checkout, gitCheckout, reads }
  );
}

test("the judge binds each GitHub architecture file without a local checkout", async () => {
  const directory = await mkdtemp(join(tmpdir(), "owner-proxy-remote-architecture-"));
  try {
    const [initial, unchanged, fresh, historical, reviewed] = await readArchitecture(directory, [
      "initial",
      "initial",
      "updated",
      "historical",
      "open review",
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
    expect(reviewed.error).toBeUndefined();
    expect(reviewed.calls).toEqual(
      expect.arrayContaining([
        `${api}/pulls/${pullNumber}`,
        `${api}/commits?${new URLSearchParams({
          sha: laterBaseHead,
          until: currentCut,
          per_page: "1",
        })}`,
        `${api}/compare/${laterBaseHead}...${baseHead}?per_page=1`,
        `${api}/git/commits/${baseHead}`,
      ])
    );
    expect(reviewed.result?.instructions.architecture).toEqual(judged?.instructions.architecture);

    const [foreignCheckout] = await readArchitecture(
      directory,
      ["initial"],
      "different repository"
    );
    expect(foreignCheckout.calls).toEqual(initial.calls);
    expect(foreignCheckout.result?.instructions.architecture).toEqual(
      judged?.instructions.architecture
    );
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});

test("an open pull request uses base guidance added after it opened", async () => {
  const directory = await mkdtemp(join(tmpdir(), "owner-proxy-remote-architecture-"));
  try {
    const [outcome] = await readArchitecture(directory, ["advanced open review"]);
    expect(outcome.error).toBeUndefined();
    expect(outcome.calls).toEqual(
      expect.arrayContaining([
        `${api}/git/ref/heads/${baseBranch}`,
        `${api}/commits?${new URLSearchParams({
          sha: followingBaseHead,
          until: currentCut,
          per_page: "1",
        })}`,
      ])
    );
    expect(outcome.result?.instructions.architecture[1]).toMatchObject({
      path: componentPath,
      revision: updatedComponentRevision,
      text: updatedComponentText,
    });
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});

test("a Git checkout without an origin uses the item repository on GitHub", async () => {
  const directory = await mkdtemp(join(tmpdir(), "owner-proxy-remote-architecture-"));
  try {
    const [outcome] = await readArchitecture(directory, ["initial"], "no origin");
    expect(outcome.error).toBeUndefined();
    expect(outcome.calls[0]).toBe(api);
    expect(outcome.result?.instructions.architecture[0]).toMatchObject({
      path: rootPath,
      revision: rootRevision,
      text: rootText,
    });
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});

test.each(["empty directory", "dangling symlink"] as const)(
  "a failed Git origin read from an existing %s does not switch to GitHub",
  async (checkout) => {
    const directory = await mkdtemp(join(tmpdir(), "owner-proxy-remote-architecture-"));
    try {
      const [outcome] = await readArchitecture(directory, ["initial"], checkout);
      expect(outcome).toEqual({
        error: `Git could not read remote get-url origin in ${repository}`,
        unreadable: false,
        calls: [],
      });
    } finally {
      await rm(directory, { recursive: true, force: true });
    }
  }
);

test.each([...mergeForms])("a replay keeps pre-PR guidance after a %s", async (form) => {
  const directory = await mkdtemp(join(tmpdir(), "owner-proxy-remote-architecture-"));
  try {
    const [open, merged] = await readArchitecture(directory, ["open review", form]);
    expect(open.error).toBeUndefined();
    expect(merged.error).toBeUndefined();
    expect(open.result?.instructions.architecture).toMatchObject([
      { path: rootPath, text: rootText, revision: rootRevision },
      { path: componentPath, text: initialComponentText, revision: initialComponentRevision },
    ]);
    expect(merged.result?.instructions.architecture).toEqual(
      open.result?.instructions.architecture
    );
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});

test.each([
  "review head in base history",
  "PR-only ancestry in base history",
  "missing merge facts",
] as const)("a replay refuses an unconfirmed base snapshot (%s)", async (phase) => {
  const directory = await mkdtemp(join(tmpdir(), "owner-proxy-remote-architecture-"));
  try {
    const [outcome] = await readArchitecture(directory, [phase]);
    expect(outcome.result).toBeUndefined();
    expect(outcome).toMatchObject({
      error: expect.stringContaining("architecture"),
      unreadable: true,
    });
    expect(outcome.calls).not.toContain(`${api}/git/blobs/${fileReceipt(reviewArchitecture).sha}`);
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});

test.each([
  { phase: "not-found", lastCall: api, reason: "GitHub answered 404", unreadable: true },
  { phase: "gone", lastCall: api, reason: "GitHub answered 410", unreadable: true },
  { phase: "unavailable", lastCall: api, reason: "GitHub answered 503", unreadable: false },
  {
    phase: "no content",
    lastCall: api,
    reason: "GitHub did not confirm the expected repository",
    unreadable: true,
  },
  { phase: "invalid JSON", lastCall: api, reason: "unparseable response", unreadable: false },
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
    phase: "missing file revision",
    lastCall: `${api}/commits?${new URLSearchParams({
      sha: baseHead,
      path: rootPath,
      per_page: "1",
    })}`,
    reason: "revision for ARCHITECTURE.md",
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
