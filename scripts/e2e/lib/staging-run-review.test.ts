import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { chmod, mkdir, mkdtemp, readFile, writeFile } from "node:fs/promises";
import { join } from "node:path";

const repo = "example/widget-staging-sandbox";
const issue = "FIXTURE-1";
const base = "review-fixture/base";
const branch = `legion/${issue}.work`;
const head = "a".repeat(40);
const merger = "fixture-merger";
const wait = {
  id: "fixture-wait",
  task_key: "merger",
  attempt: "fixture-attempt",
  launch: 1,
  session: merger,
};
const repository = { full_name: repo, id: 21, default_branch: "main" };
const pull = {
  number: 7,
  id: 84,
  node_id: "PR_fixture",
  state: "open",
  merged: false,
  base: { ref: base, repo: repository },
  head: { ref: branch, sha: head, repo: repository },
  user: { id: 22, login: "fixture-implementer[bot]", type: "Bot" },
};
const rules = [
  { type: "pull_request", ruleset_id: 77, parameters: { required_approving_review_count: 1 } },
  {
    type: "required_status_checks",
    ruleset_id: 77,
    parameters: { required_status_checks: [{ context: "gate", integration_id: 42 }] },
  },
];
const actor = (login: string, id: number, appId: number) => ({
  viewer: { login, id },
  app: { id: appId, slug: login.replace("[bot]", "") },
  installation: { id: appId + 100, app_id: appId, repository_id: 21, suspended_at: null },
  grant: {
    repository_id: 21,
    contents: "write",
    pull_requests: "write",
    repository_permission: "WRITE",
  },
});

function response(service: string, args: string[]) {
  const stage = process.env.STUB_STAGE;
  const mutation = process.env.STUB_MUTATION;
  const reviewed = stage === "end";
  const person = process.env.STUB_REVIEWER === "person";
  const reviewerLogin = person ? "fixture-reviewer" : "fixture-reviewer[bot]";
  if (service === "controller") {
    if (mutation === "missing-receipts") return { daemon: {} };
    const delivery = {
      delivery_id: "delivery-1",
      delivery_key: "review-55",
      received_at: "2026-12-01T00:00:01Z",
    };
    return reviewed
      ? {
          github_reviews: [
            {
              repository: repo,
              repository_id: 21,
              number: 7,
              pull_id: 84,
              head,
              review_id: 55,
              action: "submitted",
              state: "approved",
              launcher_message_id: "launcher-message-55",
              ...delivery,
            },
          ],
          merger_mailbox: {
            ...wait,
            issue,
            wait_id: wait.id,
            complete: true,
            converted: true,
            covered_from: "2026-12-01T00:00:00Z",
            covered_through: "2026-12-01T00:00:05Z",
            news: [delivery],
            turns_complete: true,
            turns: [
              {
                id: "fixture-resumed-turn",
                conversation: merger,
                started: "2026-12-01T00:00:02Z",
                kind: "work",
                message: "launcher-message-55",
              },
            ],
            messages: {
              "launcher-message-55": {
                conversation: merger,
                proof: "turn",
                proof_turn: "fixture-resumed-turn",
              },
            },
            resumed_turn: {
              id: "fixture-resumed-turn",
              session: mutation === "wrong-turn-session" ? "foreign-session" : merger,
              started_at: "2026-12-01T00:00:02Z",
              message_id: "launcher-message-55",
              conversation: merger,
              delivery_ids: [delivery.delivery_id],
            },
          },
        }
      : { github_reviews: [] };
  }
  if (service === "transcript") {
    const entries: object[] = [
      { type: "session", id: merger },
      { type: "message", message: { role: "user", content: "fixture prompt" } },
    ];
    if (reviewed)
      entries.push(
        {
          type: "message",
          message: {
            role: "custom",
            customType: "envoy-message",
            details: { dedupe_key: "review-55" },
          },
        },
        {
          type: "custom",
          customType: "legion-phase-stall",
          data: { unsentNews: [{ waitId: wait.id, deliveryKey: "review-55" }] },
        }
      );
    return { entries, composed_prompt: "fixture prompt" };
  }
  if (service === "identity") {
    const implementer = actor("fixture-implementer[bot]", 22, 41);
    const bot = actor(reviewerLogin, 23, 42);
    const reviewer = person ? { viewer: bot.viewer, grant: bot.grant } : bot;
    if (mutation === "reviewer-grant") reviewer.grant.pull_requests = "read";
    if (mutation === "reviewer-swap") reviewer.viewer.id = implementer.viewer.id;
    if (mutation === "author-swap") implementer.viewer.id = 99;
    return { implementer, reviewer };
  }
  const request =
    args[args.indexOf(service === "gh" ? "--method" : "--path") + (service === "gh" ? 2 : 1)];
  if (service === "dispatch") {
    if (args[0] === "issue") return `Created ${issue}: fixture\n`;
    if (args[0] === "artifact" || args[0] === "issue-update") return "OK\n";
    if (args[0] === "doc-read" || args[0] === "results") return "fixture\n";
    if (request?.includes(`/api/v2/issues/${issue}?`) || request === `/api/v2/issues/${issue}`) {
      const manifest = JSON.parse(
        readFileSync(join(process.env.STUB_RUN_DIR as string, "manifest.json"), "utf8")
      );
      return {
        key: issue,
        title: manifest.title,
        project: "FIXTURE",
        repo,
        last_seq: 1,
        status: "triage",
      };
    }
    if (request?.includes("/artifacts?") || request?.includes(`/issues/${issue}/artifacts?`)) {
      const docs = ["plan", "verification"].map((kind) => ({
        id: `${kind}-id`,
        issue_key: issue,
        slug: `${kind}-md`,
        name: `${kind}.md`,
        kind: "doc",
        latest_version: 1,
      }));
      const slug = new URL(`https://fixture.invalid${request}`).searchParams.get("slug");
      const items = docs.filter((d) => !slug || d.slug === slug);
      return { items, total: items.length };
    }
    if (request?.endsWith("/plan-id/versions/1"))
      return { number: 1, markdown: `# Plan ${issue}\n` };
    if (request?.endsWith("/verification-id/versions/1"))
      return {
        number: 1,
        markdown: mutation === "version-bytes" ? "changed" : `# Verification ${issue}\n`,
      };
    if (request?.endsWith("/workflow"))
      return {
        issue,
        attempts: [
          {
            id: wait.attempt,
            task_key: wait.task_key,
            definition: { role: "merger" },
            launches: [
              {
                session: merger,
                number: 1,
                placement: {
                  repository: repo,
                  repository_id: 21,
                  pull_request: 7,
                  pull_id: mutation === "launch-pull" ? 85 : 84,
                  revision: head,
                },
              },
            ],
          },
        ],
        people: {
          waits: [
            {
              task_wait: {
                ...wait,
                current: !reviewed,
                ...(reviewed ? { ended_at: "2026-12-01T00:00:04Z" } : {}),
              },
            },
          ],
        },
      };
    if (request?.startsWith(`/api/v2/issues/${issue}/comments?`))
      return { items: [{ id: "comment-1", issue_key: issue, body: "fixture" }], total: 1 };
    if (request?.includes("/step-tasks?")) return { items: [], total: 0 };
    if (request?.includes("/role-holder-set")) return { holders: [] };
    if (request?.includes("?")) return { items: [], total: 0 };
    return {};
  }
  if (request === "graphql") {
    const query = args.join(" ");
    if (query.includes("reviewDecision"))
      return {
        data: {
          node: {
            id: mutation === "decision-pull" ? "PR_foreign" : pull.node_id,
            headRefOid: head,
            reviewDecision: reviewed ? "APPROVED" : "REVIEW_REQUIRED",
            mergeable: "MERGEABLE",
          },
        },
      };
    return { data: { viewer: { login: "fixture-driver", databaseId: 24 } } };
  }
  const root = `repos/${repo}`;
  if (request === root) return { ...repository, id: mutation === "repository" ? 98 : 21 };
  if (request?.startsWith(`${root}/rules/branches/`)) {
    return mutation === "last-push-self"
      ? rules.map((rule) =>
          rule.type === "pull_request"
            ? { ...rule, parameters: { ...rule.parameters, require_last_push_approval: true } }
            : rule
        )
      : rules;
  }
  if (request?.startsWith(`${root}/rulesets/`))
    return { id: mutation === "ruleset" ? 78 : 77, enforcement: "active", target: "branch", rules };
  if (request?.includes("/reviews?")) {
    if (process.env.STUB_PAGES && request.endsWith("&page=1")) {
      return Array.from({ length: 100 }, (_, index) => ({
        id: index + 100,
        commit_id: head,
        state: "COMMENTED",
      }));
    }
    return reviewed
      ? [
          {
            id: 55,
            user: { id: 23, login: reviewerLogin },
            commit_id: head,
            state: "APPROVED",
          },
        ]
      : [];
  }
  if (request?.includes("/check-runs?")) {
    if (!request.includes("filter=all")) throw new Error("review capture must read all check runs");
    const check = {
      id: 54,
      name: "gate",
      head_sha: head,
      status: "completed",
      conclusion: "success",
      app: { id: 42 },
    };
    if (!process.env.STUB_PAGES || mutation === "short-checks") {
      return { total_count: mutation === "short-checks" ? 2 : 1, check_runs: [check] };
    }
    return {
      total_count: 101,
      check_runs: request.endsWith("&page=1")
        ? [
            check,
            ...Array.from({ length: 99 }, (_, index) => ({
              ...check,
              name: `job-${index}`,
              id: index + 100,
            })),
          ]
        : [{ ...check, name: "last-job", id: 199 }],
    };
  }
  if (request?.includes("/activity?") && mutation === "last-push-self") {
    return [{ ref: `refs/heads/${branch}`, after: head, activity_type: "push", actor: { id: 23 } }];
  }
  if (request === `${root}/pulls/7`) {
    const result = structuredClone(pull);
    if (mutation === "base") result.base.ref = "foreign";
    if (mutation === "foreign-pull") result.head.repo.id = 88;
    if (mutation === "head") result.head.sha = "b".repeat(40);
    if (mutation === "pull-id") result.id = 89;
    return result;
  }
  if (
    request?.includes("/activity?") ||
    request?.includes("/matching-refs/") ||
    request?.includes("/pulls?")
  )
    return [];
  throw new Error(`unexpected ${service} request: ${args.join(" ")}`);
}

if (process.argv[2] === "--stub") {
  const [service, ...args] = process.argv.slice(3);
  const reply = response(service ?? "", args);
  await Bun.write(Bun.stdout, typeof reply === "string" ? reply : JSON.stringify(reply));
  process.exit(0);
}

async function fixture() {
  const scratch = join(import.meta.dir, ".cache");
  await mkdir(scratch, { recursive: true });
  const dir = await mkdtemp(join(scratch, "staging-review-"));
  console.error(`staging review fixture ${dir}`);
  const bin = join(dir, "bin");
  await mkdir(bin);
  for (const service of ["gh", "dispatch", "identity", "controller", "transcript"]) {
    const path = join(bin, service);
    await writeFile(
      path,
      `#!/bin/sh\nexec "${process.execPath}" "${import.meta.path}" --stub "${service}" "$@"\n`
    );
    await chmod(path, 0o755);
  }
  for (const name of ["Spec", "Plan", "Verification"]) {
    await writeFile(join(dir, `${name.toLowerCase()}.md`), `# ${name} {{ISSUE}}\n`);
  }
  const runDir = join(dir, "run");
  const run = async (args: string[], overrides: Record<string, string | undefined> = {}) => {
    const child = Bun.spawn(
      [process.execPath, join(import.meta.dir, "../staging-run.ts"), ...args, "--run-dir", runDir],
      {
        env: {
          PATH: `${bin}:${process.env.PATH}`,
          STAGING_RUN_TARGET: "staging",
          STAGING_RUN_CASE: "review-wait",
          STAGING_RUN_PROJECT: "FIXTURE",
          STAGING_RUN_DISPATCH_URL: "https://staging.example.invalid",
          STAGING_RUN_BROKER_URL: "https://broker.staging.example.invalid",
          STAGING_RUN_REPOSITORY: repo,
          STAGING_RUN_BASE_BRANCH: base,
          STAGING_RUN_REPOSITORY_ID: "21",
          STAGING_RUN_RULESET_ID: "77",
          STAGING_RUN_DISPATCH_BIN: join(bin, "dispatch"),
          STAGING_RUN_REVIEW_IDENTITY_READER: join(bin, "identity"),
          STAGING_RUN_CONTROLLER_READER: join(bin, "controller"),
          STAGING_RUN_TRANSCRIPT_READER: join(bin, "transcript"),
          STUB_RUN_DIR: runDir,
          ...overrides,
        },
        stdout: "pipe",
        stderr: "pipe",
      }
    );
    const [code, stdout, stderr] = await Promise.all([
      child.exited,
      new Response(child.stdout).text(),
      new Response(child.stderr).text(),
    ]);
    return { code, stdout, stderr };
  };
  const create = () =>
    run([
      "create",
      "--case",
      "review-wait",
      "--spec-file",
      join(dir, "spec.md"),
      "--plan-file",
      join(dir, "plan.md"),
      "--verification-file",
      join(dir, "verification.md"),
    ]);
  const read = async (name: string) => JSON.parse(await readFile(join(runDir, name), "utf8"));
  const capture = (label: string, overrides?: Record<string, string | undefined>) =>
    run(["capture", "--label", label, "--session", merger], overrides);
  return { run, create, read, capture };
}

test("staging review requires explicit target and case, and ordinary staging rejects a branch override", async () => {
  const { run } = await fixture();
  expect((await run(["qualify-review"], { STAGING_RUN_TARGET: undefined })).stderr).toContain(
    "explicit STAGING_RUN_TARGET=staging"
  );
  expect((await run(["qualify-review"], { STAGING_RUN_CASE: undefined })).stderr).toContain(
    "STAGING_RUN_BASE_BRANCH"
  );
  expect((await run(["qualify-review"], { STAGING_RUN_RULESET_ID: "7.7" })).stderr).toContain(
    "numeric STAGING_RUN_RULESET_ID"
  );
});

test("staging review refuses a changed repository, ruleset, foreign pull and wrong base", async () => {
  const { run, create, read } = await fixture();
  expect(await create()).toMatchObject({ code: 0 });
  const track = (change: string) => run(["track-pr", "--number", "7"], { STUB_MUTATION: change });
  expect((await track("repository")).stderr).toContain("repository identity");
  expect((await track("foreign-pull")).stderr).toContain("foreign pull request");
  expect((await track("base")).stderr).toContain("different base");
  expect((await run(["start"], { STUB_MUTATION: "ruleset" })).stderr).toContain("ruleset identity");
  expect(await read("manifest.json")).toMatchObject({ pulls: [] });
  expect(await run(["track-pr", "--number", "7"])).toMatchObject({ code: 0 });
  expect((await run(["cleanup", "--abort"], { STUB_MUTATION: "head" })).stderr).toContain(
    "moved from the manifest head"
  );
});

test("staging review requires exact document readback and current independent reviewer authority", async () => {
  const { run, create } = await fixture();
  expect(await create()).toMatchObject({ code: 0 });
  expect((await run(["start"], { STUB_MUTATION: "version-bytes" })).stderr).toContain(
    "Verification version 1 bytes"
  );
  expect(
    (await run(["start"], { STAGING_RUN_REVIEW_IDENTITY_READER: undefined })).stderr
  ).toContain("STAGING_RUN_REVIEW_IDENTITY_READER");
  expect((await run(["start"], { STUB_MUTATION: "reviewer-grant" })).stderr).toContain(
    "effective pull_requests: write"
  );
  expect(await run(["track-pr", "--number", "7"])).toMatchObject({ code: 0 });
  expect((await run(["qualify-review"], { STUB_MUTATION: "reviewer-swap" })).stderr).toContain(
    "three distinct"
  );
  expect((await run(["qualify-review"], { STUB_MUTATION: "author-swap" })).stderr).toContain(
    "actual pull request author"
  );
  expect((await run(["qualify-review"], { STUB_MUTATION: "last-push-self" })).stderr).toContain(
    "reviewer made the latest push"
  );
});

test("staging review captures three qualified principals and an unchanged head before and after approval", async () => {
  const { run, create, read, capture } = await fixture();
  expect(await create()).toMatchObject({ code: 0 });
  expect(await run(["start"])).toMatchObject({ code: 0 });
  expect(await run(["track-pr", "--number", "7"])).toMatchObject({ code: 0 });
  expect(await capture("before-review", { STUB_PAGES: "true" })).toMatchObject({ code: 0 });
  const before = "snapshots/before-review";
  expect(await read(`${before}/review-principals.json`)).toMatchObject({
    repository: repo,
    repository_id: 21,
    number: 7,
    pull_id: 84,
    base,
    head,
    ruleset: 77,
    driver: "fixture-driver",
    author: "fixture-implementer[bot]",
    reviewer: "fixture-reviewer[bot]",
  });
  expect(await read(`${before}/comments.json`)).toMatchObject([{ issue_key: issue }]);
  expect(await read(`${before}/workflow.json`)).toMatchObject({ issue });
  expect(await read(`${before}/fixture-base-rules.json`)).toEqual(rules);
  const checks = await read(`${before}/pr-7-checks.json`);
  expect(checks).toMatchObject({ total_count: 101 });
  expect(checks.check_runs).toHaveLength(101);
  expect(checks.check_runs.at(-1)).toMatchObject({ name: "last-job", id: 199 });
  expect(await read(`${before}/pr-7-reviews.json`)).toHaveLength(100);
  expect(await read(`${before}/pr-7-decision.json`)).toMatchObject({
    headRefOid: head,
    reviewDecision: "REVIEW_REQUIRED",
  });
  expect((await run(["track-pr", "--number", "7"], { STUB_MUTATION: "head" })).stderr).toContain(
    "captured head"
  );
  expect((await run(["cleanup", "--abort"], { STUB_MUTATION: "head" })).stderr).toContain(
    "captured head"
  );
  expect((await run(["qualify-review"], { STUB_MUTATION: "pull-id" })).stderr).toContain(
    "pull request identity"
  );
  const qualification = await run(["qualify-review"]);
  expect(qualification.code, qualification.stderr).toBe(0);
  expect(JSON.parse(qualification.stdout)).toEqual(await read(`${before}/review-principals.json`));
  expect(await capture("end", { STUB_STAGE: "end" })).toMatchObject({ code: 0 });
  expect(await read("snapshots/end/pr-7-decision.json")).toMatchObject({
    reviewDecision: "APPROVED",
    headRefOid: head,
  });
  expect(await read("snapshots/end/pr-7-reviews.json")).toMatchObject([
    { id: 55, commit_id: head },
  ]);
  expect(await read("snapshots/end/controller-receipts.json")).toMatchObject({
    github_reviews: [{ review_id: 55, head }],
  });
});

test("staging review rejects a foreign decision without pinning a before snapshot", async () => {
  const { run, create, read, capture } = await fixture();
  expect(await create()).toMatchObject({ code: 0 });
  expect(await run(["track-pr", "--number", "7"])).toMatchObject({ code: 0 });
  expect(await capture("before-review", { STUB_MUTATION: "decision-pull" })).toMatchObject({
    code: 1,
  });
  const index = await read("snapshots/before-review/index.json");
  expect(index.errors["pr-7-decision.json"]).toContain("different pull request or head");
  expect(index.files).not.toContain(`sessions/${merger}.json`);
  expect((await run(["capture", "--label", "end", "--session", merger])).stderr).toContain(
    "complete before-review capture"
  );
});

test("staging review refuses to read a merger journal for a different immutable pull ID in launch placement", async () => {
  const { run, create, read, capture } = await fixture();
  expect(await create()).toMatchObject({ code: 0 });
  expect(await run(["track-pr", "--number", "7"])).toMatchObject({ code: 0 });
  expect(await capture("before-review", { STUB_MUTATION: "launch-pull" })).toMatchObject({
    code: 1,
  });
  const index = await read("snapshots/before-review/index.json");
  expect(index.errors["review-scope"]).toContain("native merger launch placement");
  expect(index.files).not.toContain(`sessions/${merger}.json`);
});

test("staging review rejects a partial check inventory and missing controller delivery projection", async () => {
  const partial = await fixture();
  expect(await partial.create()).toMatchObject({ code: 0 });
  expect(await partial.run(["track-pr", "--number", "7"])).toMatchObject({ code: 0 });
  expect(await partial.capture("before-review", { STUB_MUTATION: "short-checks" })).toMatchObject({
    code: 1,
  });
  const partialIndex = await partial.read("snapshots/before-review/index.json");
  expect(partialIndex.errors["pr-7-checks.json"]).toContain("incomplete");

  const missing = await fixture();
  expect(await missing.create()).toMatchObject({ code: 0 });
  expect(await missing.run(["track-pr", "--number", "7"])).toMatchObject({ code: 0 });
  expect(await missing.capture("before-review", { STUB_REVIEWER: "person" })).toMatchObject({
    code: 0,
  });
  expect(await missing.run(["qualify-review"], { STUB_REVIEWER: "person" })).toMatchObject({
    code: 0,
  });
  expect(
    await missing.capture("end", {
      STUB_STAGE: "end",
      STUB_MUTATION: "missing-receipts",
      STUB_REVIEWER: "person",
    })
  ).toMatchObject({ code: 1 });
  const endIndex = await missing.read("snapshots/end/index.json");
  expect(endIndex.errors["controller-receipts.json"]).toContain(
    "github_reviews delivery projection"
  );
});

test("staging review refuses a mailbox resume attributed to a different journal session", async () => {
  const { run, create, read, capture } = await fixture();
  expect(await create()).toMatchObject({ code: 0 });
  expect(await run(["track-pr", "--number", "7"])).toMatchObject({ code: 0 });
  expect(await capture("before-review")).toMatchObject({ code: 0 });
  expect(
    await capture("end", { STUB_STAGE: "end", STUB_MUTATION: "wrong-turn-session" })
  ).toMatchObject({ code: 1 });
  const index = await read("snapshots/end/index.json");
  expect(index.errors["controller-receipts.json"]).toContain("resumed_turn");
});
