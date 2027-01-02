import { expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { mkdir, mkdtemp, readdir, rm, writeFile } from "node:fs/promises";
import { createServer } from "node:net";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import { deflateSync } from "node:zlib";
import { loadConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import { newEntry, type ProxyEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import {
  type DispatchItem,
  dispatchFacts,
} from "../../../skills/owner-proxy/scripts/lib/judge-packet.ts";
import {
  type JudgeJob,
  judgeFields,
  readWork,
} from "../../../skills/owner-proxy/scripts/lib/judge-work.ts";
import { openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";
import {
  privateJudgeEnvironment,
  runInPrivateJudgeWorker,
  stageFixtureProcess,
} from "./fixtures/private-judge-environment.ts";

const cutoff = "2026-05-15T12:00:00.000Z";
const caseCutoff = "2026-05-15T11:15:00.000Z";
const approvedAt = "2026-05-14T12:00:00.000Z";
const serviceId = "11111111-1111-4111-8111-111111111111";
const loggingId = "22222222-2222-4222-8222-222222222222";
const service = "dispatch://SHARED/artifact/spec-service-md";
const logging = "dispatch://PILOT/artifact/spec-logging-md";
const approvedText = "## Deployments\n\nKeep the staged queue until the capacity review.";
const replayText = "## Deployments\n\nMove the staged queue after the capacity review.";
const principlesText = "Use the rollout configuration kept by the project.";
const owner = "owner@example.test";
const modules = new URL("../../../skills/owner-proxy/scripts/lib/", import.meta.url);

const legacyOwner = { kind: "user", id: owner, act: null };
const provenOwner = { ...legacyOwner, proven: true };
const unprovenOwner = { ...legacyOwner, proven: false };

test("approval facts bind the requested version and read owner comments from all scoped pages", async () => {
  const issue = "PILOT-21";
  const requestId = "33333333-3333-4333-8333-333333333333";
  const item: DispatchItem = {
    kind: "approvals",
    project: "PILOT",
    issue,
    id: requestId,
    item: `dispatch://${issue}/ask/${requestId}`,
    arrived: cutoff,
    evidence_at: cutoff,
    revision: null,
    documents: [{ artifact_id: serviceId, name: "spec.md", version: 2 }],
  };
  const comment = {
    id: loggingId,
    issue_key: issue,
    author: provenOwner,
    body: "Use the audited queue.",
  };
  const askReply = { ...comment, id: "44444444-4444-4444-8444-444444444444", reply_to: serviceId };
  const answerToReply = {
    ...comment,
    id: "55555555-5555-4555-8555-555555555555",
    reply_to: askReply.id,
  };
  const comments = `/api/v2/comments?issue=${issue}`;
  const evidenceAt = "2026-05-15T11:59:59.999999Z";
  const next = `${comments}&as_of=${encodeURIComponent(evidenceAt)}&page_token=second`;
  const version = `/api/v2/artifacts/${serviceId}/versions/2`;
  let deliveredVersion = 2;
  let deliveredIssue = issue;
  const read = async (path: string, cut?: string) => {
    expect(cut).toBe(path === version || path.startsWith("/api/v2/asks/") ? cutoff : evidenceAt);
    if (path === `/api/v2/asks/${requestId}`) return { id: requestId, issue_key: issue };
    if (path === `/api/v2/issues/${issue}`) return { key: issue, title: "Staged rollout" };
    if (path === version) return { number: deliveredVersion, markdown: approvedText };
    if (path === comments)
      return {
        items: [{ ...comment, id: serviceId, ask_id: requestId }],
        total: 4,
        next,
      };
    if (path === `${comments}&page_token=second`)
      return {
        items: [askReply, answerToReply, { ...comment, issue_key: deliveredIssue }],
        total: 4,
        next: null,
      };
    throw new Error(`Unexpected packet read ${path}`);
  };
  const accepted = await dispatchFacts(item, owner, read);
  expect(accepted.cannotRead).toBeUndefined();
  expect(accepted.evidence.slice(1)).toEqual([
    { link: `dispatch://${issue}/artifact/${serviceId}@v2`, text: approvedText },
    { link: `dispatch://${issue}/comment/${loggingId}`, text: comment.body },
  ]);
  deliveredIssue = "PILOT-22";
  expect((await dispatchFacts(item, owner, read)).cannotRead).toContain(
    "outside the requested scope"
  );
  deliveredVersion = 3;
  expect((await dispatchFacts(item, owner, read)).cannotRead).toContain("at version 2");
});

function eventPage<T extends { seq: number; payload: { artifact_id: string } }>(
  items: readonly T[]
) {
  return {
    items: items.map((row) => ({
      ...row,
      id: row.seq,
      issue_key: null,
      artifact_id: row.payload.artifact_id,
    })),
    next: null,
  };
}

function artifactPage(row: unknown) {
  return { items: [row], total: 1, next: null };
}

function disqualifiedApprovals(artifact: string) {
  return [
    [unprovenOwner, provenOwner],
    [provenOwner, unprovenOwner],
    [provenOwner, { ...provenOwner, act: { session: "fixture-cover", session_proven: true } }],
  ].map(([actor, invocation], index) => ({
    seq: 8 - index,
    type: "artifact.approved",
    created_at: "2026-05-15T11:05:00.000Z",
    actor: invocation,
    payload: { artifact_id: artifact, version: 3, actor, kind: "person", carries_version: null },
  }));
}

const cases: {
  name: string;
  approved: boolean;
  blankApproved?: boolean;
  checkProvenance?: boolean;
  fail: boolean;
  noSpecs?: boolean;
  replay?: "verified" | "stale";
  badProjection?: "missing receipt" | "wrong version";
}[] = [
  {
    name: "uses only native owner-approved text in a mixed Spec set",
    approved: true,
    checkProvenance: true,
    fail: false,
  },
  {
    name: "uses configured principles when the document has no native approval",
    approved: false,
    fail: false,
  },
  {
    name: "records a project with no configured Specs",
    approved: false,
    fail: false,
    noSpecs: true,
  },
  { name: "retries when a configured Spec's approval history fails", approved: true, fail: true },
  { name: "rejects a blank approved version", approved: true, blankApproved: true, fail: false },
  {
    name: "rejects approved text without a cutoff receipt",
    approved: true,
    fail: false,
    badProjection: "missing receipt",
  },
  {
    name: "rejects approved text that belongs to a different selected version",
    approved: true,
    fail: false,
    badProjection: "wrong version",
  },
  {
    name: "reads the selected immutable version from a verified replay pin",
    approved: true,
    fail: false,
    replay: "verified",
  },
  {
    name: "refuses a replay pin with a different native baseline",
    approved: true,
    fail: false,
    replay: "stale",
  },
];

test.each(cases)("approved Spec guidance $name", async (fixture) => {
  const { approved, blankApproved, checkProvenance, fail, noSpecs, replay } = fixture;
  const directory = await mkdtemp(join(tmpdir(), "owner-proxy-spec-guidance-"));
  try {
    const configPath = join(directory, "config.json");
    const refs = noSpecs ? [] : approved ? [service, logging] : [logging];
    const calls = join(directory, "reads");
    const artifact = (id: string, project: string, slug: string, name: string) => ({
      id,
      project,
      slug,
      name,
      issue_key: null,
      kind: "doc",
      session_id: null,
      created_at: "2026-05-10T12:00:00.000Z",
      latest_version: 3,
      latest_version_at: "2026-05-15T10:00:00.000Z",
      version_count: 3,
    });
    const path = (route: string, at: string) =>
      `${route}${route.includes("?") ? "&" : "?"}as_of=${encodeURIComponent(at)}`;
    const serviceEvents = `/api/v2/events?artifact=${serviceId}&sort=-id&limit=100`;
    const loggingEvents = `/api/v2/events?artifact=${loggingId}&sort=-id&limit=100`;
    const approvedVersion = `/api/v2/artifacts/${serviceId}?version=2&include=text,blocks`;
    const specRoutes = [
      [
        "/api/v2/artifacts?project=SHARED&issue=none&slug=spec-service-md",
        artifactPage(artifact(serviceId, "SHARED", "spec-service-md", "spec-service.md")),
      ],
      [
        "/api/v2/artifacts?project=PILOT&issue=none&slug=spec-logging-md",
        artifactPage(artifact(loggingId, "PILOT", "spec-logging-md", "spec-logging.md")),
      ],
      [
        serviceEvents,
        eventPage([
          ...(checkProvenance ? disqualifiedApprovals(serviceId) : []),
          {
            seq: 5,
            type: "artifact.approved",
            created_at: "2026-05-15T11:05:00.000Z",
            payload: {
              artifact_id: serviceId,
              version: 3,
              actor: { kind: "user", id: owner, act: { token_id: "fixture-proxy" } },
              kind: "person",
              carries_version: null,
            },
          },
          {
            seq: 4,
            type: "artifact.approved",
            created_at: "2026-05-15T11:00:00.000Z",
            payload: {
              artifact_id: serviceId,
              version: 3,
              actor: { kind: "user", id: "someone-else@example.test" },
              kind: "person",
              carries_version: null,
            },
          },
          {
            seq: 3,
            type: "artifact.approved",
            created_at: approvedAt,
            actor: legacyOwner,
            payload: {
              artifact_id: serviceId,
              version: 2,
              actor: legacyOwner,
              kind: "person",
              carries_version: null,
            },
          },
        ]),
      ],
      [loggingEvents, eventPage([])],
      [
        approvedVersion,
        {
          id: serviceId,
          kind: "doc",
          version: 2,
          selected_version: {
            number: fixture.badProjection === "wrong version" ? 3 : 2,
            created_at: "2026-05-13T12:00:00.000Z",
          },
          markdown: blankApproved ? "" : approvedText,
          blocks: [],
        },
      ],
      [
        `/api/v2/artifacts/${serviceId}?version=3&include=text,blocks`,
        {
          id: serviceId,
          kind: "doc",
          version: 3,
          selected_version: { number: 3, created_at: "2026-05-15T10:00:00.000Z" },
          markdown: replayText,
          blocks: [],
        },
      ],
    ] as const;
    const routes = Object.fromEntries(
      specRoutes.flatMap(([route, response]) =>
        [cutoff, caseCutoff].map((at) => {
          const failed = fail && route === serviceEvents;
          const omitReceipt =
            fixture.badProjection === "missing receipt" && route === approvedVersion;
          const receipt = omitReceipt ? "" : `Left out at ${at}: nothing\n`;
          return [
            path(route, at),
            {
              code: failed ? 1 : 0,
              stdout: failed ? "" : `${JSON.stringify(response)}\n`,
              stderr: receipt + (failed ? "dispatch: status: 503\n" : ""),
            },
          ];
        })
      )
    );
    await Bun.write(
      configPath,
      JSON.stringify({
        owner: { email: owner, github: "fixture-owner" },
        model: "fixture/model",
        ledger: "./ledger.md",
        report_to: "file:./notices.jsonl",
        kinds: {
          approvals: "off",
          questions: "shadow",
          code_owner_reviews: "off",
          deployments: "off",
        },
        instructions: "Quote the exact provision governing the outcome.",
        principles: { text: principlesText },
        specs: noSpecs ? {} : { PILOT: refs },
      })
    );
    const work = readWork({
      kind: "questions",
      project: "PILOT",
      revision: null,
      item: "dispatch://PILOT-1/ask/33333333-3333-4333-8333-333333333333",
      entry_id: null,
      free_at: null,
      mode: "shadow",
      arrived: "2026-05-15T10:00:00.000Z",
    });
    const replayGuidance = replay
      ? {
          guidanceAt: cutoff,
          replayPins: [
            {
              ref: service,
              artifact: serviceId,
              nativeVersion: replay === "verified" ? 2 : 1,
              version: 3,
              approvedAt: "2026-05-15T11:30:00.000Z",
            },
          ],
        }
      : undefined;
    const decision = runInPrivateJudgeWorker<{
      missing_approved_specs?: string[];
      no_configured_specs?: boolean;
      guidanceRevision: string;
      copiedRevision?: string;
    }>(
      `import { appendFileSync } from "node:fs";
import { loadConfig } from ${JSON.stringify(new URL("config.ts", modules).href)};
import { readJudgeInstructions, writeJudgeInstructions } from ${JSON.stringify(new URL("judge-instructions.ts", modules).href)};
const { directory, configPath, calls, routes, work, at, replay, noSpecs } = workerData;
const spawn = Bun.spawn.bind(Bun);
Bun.spawn = (input, options) => {
  const cmd = Array.isArray(input) ? input : input.cmd;
  if (cmd[0] !== "dispatch") return spawn(input, options);
  if (cmd.length !== 4 || cmd[1] !== "api" || cmd[2] !== "--path")
    throw new Error("Unexpected Dispatch fixture command: " + cmd.join(" "));
  const path = cmd[3];
  appendFileSync(calls, path + "\\n");
  const answer = routes[path] ?? { code: 2, stdout: "", stderr: "unexpected read: " + path + "\\n" };
  return {
    exited: Promise.resolve(answer.code),
    stdout: new Blob([answer.stdout]).stream(),
    stderr: new Blob([answer.stderr]).stream(),
  };
};
const config = loadConfig(configPath);
const receipt = await writeJudgeInstructions(directory, config, work.project, [], at, work, replay);
const copiedRevision = noSpecs
  ? (await readJudgeInstructions(
      { ...config, path: configPath + ".copy", changed_at: "2026-05-15T12:01:00.000Z" },
      work.project, [], at
    )).revision
  : undefined;
parentPort.postMessage({ ...receipt, copiedRevision });`,
      privateJudgeEnvironment(directory),
      {
        directory,
        configPath,
        calls,
        routes,
        work,
        at: replay ? caseCutoff : cutoff,
        replay: replayGuidance,
        noSpecs,
      }
    );
    const packet = Bun.file(join(directory, "instructions.json"));
    if (fixture.badProjection) {
      await expect(decision).rejects.toThrow(
        fixture.badProjection === "missing receipt" ? "cutoff receipt" : "no matching Spec version"
      );
      expect(await packet.exists()).toBe(false);
      return;
    }
    if (fail) {
      await expect(decision).rejects.toThrow("/events");
      expect(await packet.exists()).toBe(false);
      return;
    }
    if (blankApproved) {
      await expect(decision).rejects.toThrow("?version=2&include=text,blocks");
      expect(await packet.exists()).toBe(false);
      return;
    }
    if (replay === "stale") {
      await expect(decision).rejects.toThrow("native approval");
      expect(await packet.exists()).toBe(false);
      return;
    }
    const receipt = await decision;
    const decoded = await packet.json();
    if (noSpecs) expect(receipt.copiedRevision).toBe(receipt.guidanceRevision);
    expect(receipt.no_configured_specs).toBe(noSpecs ? true : undefined);
    expect(receipt.missing_approved_specs).toEqual(noSpecs ? undefined : [logging]);
    expect(Object.keys(decoded).indexOf("guidance")).toBeLessThan(
      Object.keys(decoded).indexOf("instructions")
    );
    expect(decoded.instructions).toBe("Quote the exact provision governing the outcome.");
    expect(decoded.missing_approved_specs).toEqual(noSpecs ? [] : [logging]);
    if (approved) {
      expect(decoded.guidance).toEqual([
        {
          artifact: serviceId,
          ref: service,
          version: replay ? 3 : 2,
          markdown: replay ? replayText : approvedText,
        },
      ]);
      expect(decoded.principles).toBeUndefined();
      const called = await Bun.file(calls).text();
      if (replay) {
        expect(called).toContain(`as_of=${encodeURIComponent(cutoff)}`);
        expect(called).not.toContain(`as_of=${encodeURIComponent(caseCutoff)}`);
        expect(called).toContain("?version=3&include=text,blocks");
        expect(called).not.toContain("?version=2&include=text,blocks");
      } else {
        expect(called).not.toContain("?version=3&include=text,blocks");
      }
    } else {
      expect(decoded.guidance).toEqual([]);
      expect(decoded.principles?.text).toBe(principlesText);
      if (noSpecs) expect(await Bun.file(calls).exists()).toBe(false);
      else expect(await Bun.file(calls).text()).not.toContain("?version=");
    }
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});

const eventsPath = `/api/v2/events?artifact=${serviceId}&sort=-id&limit=100`;
const finalRead = `Final Spec guidance ${eventsPath}`;
const initialRead = `Spec guidance ${eventsPath}`;
const priorDecision = "dispatch://PILOT-2/ask/44444444-4444-4444-8444-444444444444";
const precedent = {
  link: "https://github.com/example/repo/blob/aaa/ARCHITECTURE.md#L19",
  quote: "Prefer the legacy queue during incidents.",
};
const decision = { link: priorDecision, quote: "Use the replacement queue for this rollout." };
const principlesId = "33333333-3333-4333-8333-333333333333";
const linkedAsk = "55555555-5555-4555-8555-555555555555";
const linkedItem = `dispatch://PILOT-21/ask/${linkedAsk}`;
const rolloutSubject = "Rollout with audited logging";
const principlesRef = "dispatch://PILOT/artifact/owner-principles-md";
const principlesPage = `- [Deployments](${service})\n- [Logging](${logging})\n`;
const governingLine = "Rollouts with audited logging must keep the audit feed active.";
const governingSource = `dispatch://PILOT/artifact/${loggingId}@v2`;
const draftSource = `dispatch://PILOT/artifact/${loggingId}@v3`;
const draftMarkdown =
  "# Logging\n\nRollouts with audited logging must keep the audit feed active through sign-off.";
const blankDraftText = "\n ";
const missingReviews = "repos/example/repo/pulls/21/reviews?per_page=100&page=1";

type JudgeScenario =
  | "final failure"
  | "initial failure"
  | "new instructions"
  | "new decision"
  | "new Spec version"
  | "linked principles"
  | "linked versions"
  | "omitted linked read"
  | "linked draft"
  | "cover draft"
  | "blank drafts"
  | "pinned Dispatch architecture"
  | "remote Dispatch architecture"
  | "failed main read"
  | "GitHub review 404";

async function guidanceJudge(
  directory: string,
  scenario: JudgeScenario,
  options: {
    approvalTarget?: { artifact_id: string; name: string; version: number };
    architectureRevision?: string;
    brokenMainRef?: boolean;
  } = {}
) {
  const { approvalTarget, architectureRevision, brokenMainRef } = options;
  const rejudges =
    scenario === "new instructions" ||
    scenario === "new decision" ||
    scenario === "new Spec version";
  const githubCredential = "FIXTURE_GITHUB";
  const draft = scenario === "linked draft" || scenario === "cover draft";
  const omitLinkedRead = scenario === "omitted linked read";
  const dualLink = scenario === "linked versions";
  const legacyApproval = scenario === "linked principles";
  const blankDrafts = scenario === "blank drafts";
  const linked = legacyApproval || dualLink || omitLinkedRead || draft || blankDrafts;
  const remoteArchitecture = scenario === "remote Dispatch architecture";
  const architecture = scenario === "pinned Dispatch architecture" || remoteArchitecture;
  const architectureRepository = architecture || scenario === "failed main read";
  const dispatchItem = linked || architectureRepository;
  const linkedPage = blankDrafts
    ? `- [Exact](${logging}@v2)\n- [Current](${logging})\n`
    : dualLink
      ? `- [Approved](${logging}@v2)\n- [Draft](${logging}@v3)\n`
      : principlesPage;
  const loggingActor = {
    ...(legacyApproval ? legacyOwner : provenOwner),
    ...(scenario === "linked draft" && { act: { token_id: "fixture-proxy" } }),
    ...(scenario === "cover draft" && { act: { session: "fixture-cover", session_proven: true } }),
  };
  const loggingApprovals = blankDrafts
    ? []
    : [
        ...(legacyApproval ? disqualifiedApprovals(loggingId) : []),
        {
          seq: 1,
          type: "artifact.approved",
          created_at: approvedAt,
          actor: loggingActor,
          payload: { artifact_id: loggingId, version: 2, actor: loggingActor, kind: "person" },
        },
      ];
  const missingReview = scenario === "GitHub review 404";
  const configPath = join(directory, "config.json");
  const ledgerPath = join(directory, "ledger.md");
  const packetDir = join(directory, "packet");
  const preload = join(directory, "judge-transports.js");
  const model = join(directory, "fixture-model");
  const env = privateJudgeEnvironment(directory, {
    FIXTURE_DIRECTORY: directory,
    OWNER_PROXY_OMP: model,
    OWNER_PROXY_REPLAY_SOCKET: undefined,
  });
  const architectureGitCommands = architectureRevision
    ? [
        ["remote", "get-url", "origin"],
        ["log", "-1", "--no-show-signature", "--format=%H %cI", architectureRevision, "--"],
        ["show", `${architectureRevision}:ARCHITECTURE.md`],
      ].map((args) => ["git", "-C", directory, ...args])
    : [];
  const config = {
    owner: { email: owner, github: "fixture-owner" },
    model: "fixture/model",
    ledger: ledgerPath,
    report_to: "file:./notices.jsonl",
    kinds: {
      approvals: dispatchItem ? "decide" : "off",
      questions: "off",
      code_owner_reviews: "decide",
      deployments: "off",
    },
    instructions: "Apply the rollout exception.",
    specs: { PILOT: dispatchItem && !architectureRepository ? [] : [service] },
    ...(linked && { principles: { document: principlesRef } }),
    ...(rejudges && { github: { orgs: ["example"] }, credentials: { github: githubCredential } }),
  };
  const binding = {
    kind: dispatchItem ? ("approvals" as const) : ("code_owner_reviews" as const),
    item: dispatchItem ? linkedItem : "https://github.com/example/repo/pull/21",
    revision: dispatchItem ? null : "a".repeat(40),
    project: "PILOT",
    arrived: caseCutoff,
  };
  const round = newEntry({
    type: "round",
    kind: binding.kind,
    measurement: "shadow",
    state: "met",
    at: approvedAt,
    report: "fixture-round",
    owner_answers: 10_000,
    session: "fixture",
    actor: "fixture",
  });
  const ledger = openLedger(ledgerPath);
  await ledger.append(round);
  await ledger.append(
    newEntry({
      type: "shadow_report",
      kind: binding.kind,
      round_id: round.id,
      at: approvedAt,
      report: round.report,
      answered_at: approvedAt,
      session: "fixture",
      actor: "fixture",
    })
  );
  await mkdir(packetDir);
  await Promise.all([
    Bun.write(configPath, JSON.stringify(config)),
    Bun.write(
      join(packetDir, "facts.json"),
      JSON.stringify({
        item: {
          ...binding,
          ...(dispatchItem
            ? {
                id: linkedAsk,
                issue: "PILOT-21",
                documents: approvalTarget ? [approvalTarget] : [],
              }
            : { repository: "example/repo" }),
          evidence_at: caseCutoff,
        },
        facts: {
          subject: rolloutSubject,
          evidence: [
            ...(approvalTarget?.name === "spec.md"
              ? [
                  {
                    link: `dispatch://PILOT-21/artifact/${approvalTarget.artifact_id}@v${approvalTarget.version}`,
                    text: `# Issue Spec\n\n[Logging guidance](${logging})`,
                  },
                ]
              : dispatchItem
                ? [{ link: linkedItem, text: rolloutSubject }]
                : []),
            ...(architectureRepository
              ? [{ link: "dispatch://PILOT-21", text: '{"resolved_repo":"example/repo"}' }]
              : []),
          ],
        },
        withheld: [],
      })
    ),
    Bun.write(
      join(packetDir, "argument.json"),
      JSON.stringify({ binding, argument: "", entries: [] })
    ),
    Bun.write(
      preload,
      `import { appendFileSync, existsSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { tryFixtureLedgerLocationLock } from ${JSON.stringify(
        new URL("./fixtures/fixture-ledger-location-lock.ts", import.meta.url).href
      )};
if (${architecture}) {
  const originMain = readFileSync(join(process.env.FIXTURE_DIRECTORY, ".git/refs/remotes/origin/main"), "utf8");
  appendFileSync(join(process.env.FIXTURE_DIRECTORY, "fixture-origin-main"), originMain);
}

const root = process.env.FIXTURE_DIRECTORY;
const changed = join(root, "changed");
const encoder = new TextEncoder();
const dispatchResponse = (code, stdout = "", stderr = "") => ({
  exited: Promise.resolve(code),
  stdout: new Blob([stdout]).stream(),
  stderr: new Blob([stderr]).stream(),
});
const jsonResponse = (value, stderr = "") => dispatchResponse(0, JSON.stringify(value) + "\\n", stderr);

function remoteArchitecture(cmd) {
  const route = cmd.at(-1);
  const base = "repos/example/repo";
  const text = "Keep the original GitHub queue.";
  const blob = ${JSON.stringify(createHash("sha1").update("blob 31\0Keep the original GitHub queue.").digest("hex"))};
  const revision = "1".repeat(40);
  const head = (existsSync(changed) ? "6" : "5").repeat(40);
  const tree = "2".repeat(40);
  const date = "2026-05-14T12:00:00Z";
  let body;
  if (route === base) body = { full_name: "example/repo", default_branch: "main" };
  else if (route === base + "/git/ref/heads/main")
    body = { ref: "refs/heads/main", object: { sha: head, type: "commit" } };
  else if (route.startsWith(base + "/commits?")) {
    const query = new URLSearchParams(route.split("?")[1]);
    const cut = query.get("until");
    if (cut && query.get("sha") === head) {
      appendFileSync(join(root, "remote-cuts.jsonl"), JSON.stringify({ cut, head }) + "\\n");
      body = [{ sha: revision }];
    } else if (query.get("sha") === revision && query.get("path") === "ARCHITECTURE.md") {
      body = [{ sha: revision, commit: { committer: { date } } }];
    }
  } else if (route === base + "/git/commits/" + revision)
    body = { sha: revision, tree: { sha: tree }, committer: { date } };
  else if (route === base + "/git/trees/" + tree + "?recursive=1")
    body = { sha: tree, truncated: false, tree: [
      { path: "ARCHITECTURE.md", mode: "100644", type: "blob", sha: blob, size: text.length },
    ] };
  else if (route === base + "/git/blobs/" + blob)
    body = { sha: blob, size: text.length, encoding: "base64", content: Buffer.from(text).toString("base64") };
  if (!body) throw new Error("Unexpected GitHub architecture read: " + route);
  return dispatchResponse(0, "HTTP/2 200\\r\\n\\r\\n" + JSON.stringify(body));
}

function dispatch(cmd) {
  if (cmd.length !== 4 || cmd[1] !== "api" || cmd[2] !== "--path")
    throw new Error("Unexpected Dispatch fixture command: " + cmd.join(" "));
  const path = cmd[3].replace(/[?&]as_of=[^&]+$/, "");
  const cut = new URL(cmd[3], "http://localhost").searchParams.get("as_of");
  const askNotice = cut ? "Left out at " + cut + ": nothing\\n" : "";
  const moved = existsSync(changed);
  const version = ${scenario === "new Spec version"} && moved ? 3 : 2;
  const historical = (value) => jsonResponse(value, askNotice);
  const listedArtifact = (row) => historical({ items: [row], total: 1, next: null });
  const snapshot = (id, number, created_at, markdown) => historical({
    id, kind: "doc", version: number, selected_version: { number, created_at }, markdown, blocks: [],
  });
  const text = (id, version, markdown) => historical({ id, kind: "doc", version, markdown, blocks: [] });
  switch (path) {
    case "/api/v2/artifacts?project=SHARED&issue=none&slug=spec-service-md":
      return listedArtifact({
        id: ${JSON.stringify(serviceId)}, project: "SHARED", slug: "spec-service-md",
        name: "spec-service.md", issue_key: null, kind: "doc",
      });
    case ${JSON.stringify(eventsPath)}:
      if (${scenario === "initial failure"} || (${scenario === "final failure"} && moved))
        return dispatchResponse(1, "", "dispatch: status: 503\\n");
      return historical({ items: [{
        id: 1, seq: 1, issue_key: null, artifact_id: ${JSON.stringify(serviceId)},
        type: "artifact.approved", created_at: ${JSON.stringify(approvedAt)},
        ...${JSON.stringify(linked ? { actor: provenOwner } : {})},
        payload: { artifact_id: ${JSON.stringify(serviceId)}, version,
          actor: ${JSON.stringify(linked ? provenOwner : legacyOwner)}, kind: "person" },
      }], next: null });
    case ${JSON.stringify(`/api/v2/artifacts/${serviceId}?version=`)} + version + "&include=text,blocks":
      return snapshot(${JSON.stringify(serviceId)}, version, "2026-05-13T12:00:00.000Z", ${JSON.stringify(
        linked
          ? `${approvedText}\n\n[Nested reference](dispatch://PILOT/artifact/nested-md)`
          : approvedText
      )});
    case "/api/v2/artifacts?project=PILOT&issue=none&slug=owner-principles-md":
      return listedArtifact({ id: ${JSON.stringify(principlesId)}, project: "PILOT",
        slug: "owner-principles-md", issue_key: null, kind: "doc" });
    case ${JSON.stringify(`/api/v2/artifacts/${principlesId}?include=text,blocks`)}:
      return text(${JSON.stringify(principlesId)}, 1, ${JSON.stringify(linkedPage)});
    case "/api/v2/artifacts?project=PILOT&issue=none&slug=spec-logging-md":
      return listedArtifact({ id: ${JSON.stringify(loggingId)}, project: "PILOT",
        slug: "spec-logging-md", issue_key: null, kind: "doc" });
    case ${JSON.stringify(`/api/v2/artifacts/${approvalTarget?.artifact_id}`)}:
      return historical(${JSON.stringify(
        approvalTarget && {
          id: approvalTarget.artifact_id,
          project: "PILOT",
          name: approvalTarget.name,
          slug: approvalTarget.name.replace(".", "-"),
          issue_key: approvalTarget.name === "spec.md" ? "PILOT-21" : null,
          kind: "doc",
        }
      )});
    case ${JSON.stringify(`/api/v2/events?artifact=${loggingId}&sort=-id&limit=100`)}:
      return historical(${JSON.stringify(eventPage(loggingApprovals))});
    case ${JSON.stringify(`/api/v2/artifacts/${loggingId}?version=2&include=text,blocks`)}:
      return snapshot(${JSON.stringify(loggingId)}, 2, "2026-05-13T12:00:00.000Z",
        ${JSON.stringify(blankDrafts ? "" : `# Logging\n\n${governingLine}`)});
    case ${JSON.stringify(`/api/v2/artifacts/${loggingId}?version=3&include=text,blocks`)}:
      return snapshot(${JSON.stringify(loggingId)}, 3, "2026-05-14T12:00:00.000Z", ${JSON.stringify(draftMarkdown)});
    case ${JSON.stringify(`/api/v2/artifacts/${loggingId}/versions/2`)}:
      return historical({ number: 2, created_at: "2026-05-13T12:00:00.000Z",
        markdown: ${JSON.stringify(`# Logging\n\n${governingLine}`)} });
    case ${JSON.stringify(`/api/v2/artifacts/${loggingId}/versions/3`)}:
      return historical({ number: 3, created_at: "2026-05-14T12:00:00.000Z",
        markdown: ${JSON.stringify(draftMarkdown)} });
    case ${JSON.stringify(`/api/v2/artifacts/${loggingId}?include=text,blocks`)}:
      if (!${draft || legacyApproval || blankDrafts})
        throw new Error("The directly approved version must be read by its version");
      return text(${JSON.stringify(loggingId)}, 3, ${JSON.stringify(blankDrafts ? blankDraftText : draftMarkdown)});
    case ${JSON.stringify(`/api/v2/asks/${linkedAsk}?include=thread`)}:
      return jsonResponse({ id: ${JSON.stringify(linkedAsk)}, ref: ${JSON.stringify(linkedItem)},
        issue_key: "PILOT-21", created_at: ${JSON.stringify(caseCutoff)}, thread: { replies: [] } }, askNotice);
    case "/api/v2/asks/44444444-4444-4444-8444-444444444444":
      return jsonResponse({
        id: "44444444-4444-4444-8444-444444444444", ref: ${JSON.stringify(priorDecision)},
        issue_key: "PILOT-2", artifact_id: null,
        question: "Which queue applies?", options: [], state: "answered", asked_of: ${JSON.stringify(owner)},
        answer: { user: ${JSON.stringify(owner)}, at: ${JSON.stringify(approvedAt)}, selected: [], text:
          ${JSON.stringify(decision.quote)} + (${scenario === "new decision"} && moved ? " Keep this as a permanent exception." : "") },
      }, askNotice);
    default:
      throw new Error("Unexpected Dispatch fixture read: " + path);
  }
}

function modelReply(directory, { id }) {
  const first = id === "judgement-1";
  const instructions = JSON.parse(readFileSync(join(directory, "instructions.json"), "utf8"));
  if (instructions.guidance[0]?.markdown !== ${JSON.stringify(approvedText)})
    throw new Error("The fixture model did not receive the approved Spec");
  const records = ${JSON.stringify([
    {
      ...decision,
      kind: "answer",
      context: "Rollout exception",
      date: approvedAt,
      same_question: true,
      quotes: [decision.quote],
    },
    {
      ...precedent,
      kind: "principle",
      context: "Earlier architecture",
      date: approvedAt,
      same_question: false,
      quotes: [precedent.quote],
    },
  ])};
  const read = {
    name: "dispatch_decision_support",
    value: { records, as_of: new Date().toISOString(), session: id },
  };
  const reads = first ? [
    { name: "owner_proxy_facts" }, { name: "owner_proxy_instructions" }, read,
    { name: "owner_proxy_thread" },
  ] : [read];
  appendFileSync(join(directory, "reads.jsonl"), reads.map((row) => JSON.stringify(row) + "\\n").join(""));
  if (!first && !existsSync(changed)) {
    writeFileSync(changed, "");
    if (${scenario === "new instructions"})
      writeFileSync(join(root, "config.json"), ${JSON.stringify(
        JSON.stringify({ ...config, instructions: "Require the rollback drill." })
      )});
  }
  const update = instructions.instructions === "Require the rollback drill.";
  const verdict = {
    verdict: "act", action: update ? "request_changes" : "approve",
    act_text: update ? "Run the rollback drill." : "Approve the rollout on the replacement queue.",
    evidence: ${JSON.stringify([decision, precedent])},
  };
  return [
    { type: "message_end", message: {
      role: "assistant", content: [{ type: "text", text: JSON.stringify(verdict) }],
    } },
    { type: "prompt_result", id, status: "completed" },
  ];
}

async function dispatchModelReply(tools, { id, message }) {
  const read = async (name, input = {}) => {
    const result = await tools.get(name).execute("fixture", input);
    return result.details ?? JSON.parse(result.content[0].text);
  };
  let result;
  if (tools.has("decision_read_skill")) {
    for (const name of ["dispatch-decision-support", "using-dispatch"])
      await tools.get("decision_read_skill").execute("fixture", { uri: "skill://" + name });
    result = [];
    if (${architecture}) {
      const document = await read("decision_architecture", {
        repository: "example/repo", path: "ARCHITECTURE.md",
      });
      appendFileSync(join(root, "architecture-reads.jsonl"), JSON.stringify(document) + "\\n");
      result.push({
        kind: "principle", link: document.source, date: document.date,
        same_question: false, context: "Architecture of the rollout.", quotes: [document.text.trim()],
      });
    }
    const sources = ${omitLinkedRead} ? [] : (JSON.parse(message).linked_principles ?? []);
    for (const { source } of sources) {
      const document = await read("decision_linked_principle", { source });
      if (${dualLink || blankDrafts})
        appendFileSync(join(root, "dual-link-reads.jsonl"), JSON.stringify(document) + "\\n");
      if (${draft} && document.artifact === ${JSON.stringify(loggingId)})
        writeFileSync(join(root, "linked-draft.json"), JSON.stringify(document));
      const quote = document.markdown.split("\\n").find((line) => line.startsWith("Rollouts with audited logging"));
      if (!quote) continue;
      const evidence = {
        kind: "principle", link: document.source, date: document.approved_at ?? ${JSON.stringify(approvedAt)},
        same_question: false, context: "Audited logging during a rollout.", quotes: [quote],
      };
      if (${dualLink} && document.source === ${JSON.stringify(draftSource)}) {
        result.unshift(
          evidence,
          { ...evidence, link: ${JSON.stringify(`${logging}@v3#b-logging`)} },
          { ...evidence, link: ${JSON.stringify(governingSource)} },
        );
      } else {
        result.push(evidence);
      }
    }
    if (${dualLink}) {
      const versions = ${JSON.stringify(`/api/v2/artifacts/${loggingId}/versions/`)};
      const approved = await read("decision_dispatch_read", { path: versions + "2" });
      const draft = await read("decision_dispatch_read", { path: versions + "3" });
      writeFileSync(join(root, "dual-link-version-reads.json"), JSON.stringify({ approved, draft }));
    }
    if (${scenario === "linked draft"}) {
      const versions = ${JSON.stringify(`/api/v2/artifacts/${loggingId}/versions/`)};
      const previous = await read("decision_dispatch_read", { path: versions + "2" });
      const current = await read("decision_dispatch_read", { path: versions + "3" });
      writeFileSync(join(root, "draft-only-version-reads.json"), JSON.stringify({ previous, current }));
    }
  } else {
    const first = id === "judgement-1";
    if (${architecture} && !first && !existsSync(changed)) process.exit(42);
    if (first) {
      await read("owner_proxy_facts");
      await read("owner_proxy_instructions");
    }
    const { records } = await read("dispatch_decision_support");
    if (${dualLink}) writeFileSync(join(root, "dual-link-evidence.json"), JSON.stringify(records));
    if (first) {
      try {
        await read("owner_proxy_thread");
      } catch (error) {
        if (${missingReview}) writeFileSync(join(root, "github-read-error.json"), JSON.stringify({
          kind: error.constructor.name, status: error.status, read: error.read, source: error.source,
        }));
        throw error;
      }
    }
    const governing = records.find(({ kind }) => kind === "principle");
    result = governing
      ? { verdict: "act", action: "approve", act_text: "Keep the audit feed active.",
          evidence: [{ link: governing.link, quote: governing.quotes[0] }] }
      : { verdict: "act", action: "request_changes", act_text: "Identify the applicable guidance.",
          evidence: [{ link: ${JSON.stringify(binding.item)}, quote: ${JSON.stringify(rolloutSubject)} }] };
  }
  return [
    { type: "message_end", message: {
      role: "assistant", content: [{ type: "text", text: JSON.stringify(result) }],
    } },
    { type: "prompt_result", id, status: "completed" },
  ];
}

async function fixtureTools(extension, env) {
  const { default: activate } = await import(extension);
  const previous = process.env;
  process.env = env;
  try {
    const tools = new Map();
    activate({ on() {}, registerTool(tool) { tools.set(tool.name, tool); } });
    return tools;
  } finally {
    process.env = previous;
  }
}

function modelProcess(options, extension) {
  const tools = ${dispatchItem || missingReview} ? fixtureTools(extension, options.env) : undefined;
  const { promise: exited, resolve: finish } = Promise.withResolvers();
  let output;
  const stdout = new ReadableStream({ start(controller) { output = controller; } });
  const end = () => {
    output.close();
    finish(0);
  };
  return {
    pid: process.pid, exited, stdout, kill: end,
    stdin: {
      write(input) {
        const request = JSON.parse(input);
        const send = (frames) => {
          for (const frame of frames) output.enqueue(encoder.encode(JSON.stringify(frame) + "\\n"));
        };
        if (!tools) send(modelReply(options.cwd, request));
        else tools.then((value) => dispatchModelReply(value, request)).then(send, (error) => send([
          { type: "response", id: request.id, success: false, error: error.message },
        ]));
      },
      flush() {},
      end,
    },
  };
}

const spawn = Bun.spawn.bind(Bun);
const architectureGitCommands = ${JSON.stringify(architectureGitCommands)};
function prepareArchitectureGitRead(cmd, { saved, cwd, stdin } = {}) {
  if (saved && existsSync(saved)) {
    const receipt = JSON.parse(readFileSync(saved, "utf8"));
    if (receipt.stdin === stdin) return { result: Promise.resolve(receipt.result), kill() {} };
  }
  const child = spawn({
    cmd, cwd,
    env: { ...process.env, LC_ALL: "C", GIT_NO_LAZY_FETCH: "1", GIT_NO_REPLACE_OBJECTS: "1" },
    stdin: stdin === undefined ? "ignore" : new Blob([stdin]),
    stdout: "pipe",
    stderr: "pipe",
  });
  const result = Promise.all([
    child.exited, new Response(child.stdout).text(), new Response(child.stderr).text(),
  ]).then(([code, stdout, stderr]) => {
    const result = { code, stdout, stderr };
    if (saved && (code === 0 || (stdin !== undefined && code === 128)))
      writeFileSync(saved, JSON.stringify({ stdin, result }));
    return result;
  });
  return { result, kill: child.kill.bind(child) };
}
const architectureGitReads = new Map(architectureGitCommands.map((cmd) => [
  JSON.stringify(cmd), prepareArchitectureGitRead(cmd, { saved: join(root, "architecture-git-" + cmd[3]) }),
]));
const originConfigCommand = ["git", "config", "--file", "-", "--no-includes", "--null", "--get-all", "remote.origin.url"];
const originConfigKey = JSON.stringify(originConfigCommand);
const gitConfig = ${architectureRepository} ? readFileSync(join(root, ".git", "config"), "utf8") : undefined;
if (gitConfig !== undefined) {
  architectureGitReads.set(originConfigKey, prepareArchitectureGitRead(originConfigCommand, {
    saved: join(root, "architecture-git-config"), cwd: "/", stdin: gitConfig,
  }));
}
if (${Boolean(brokenMainRef || architectureRevision)}) {
  const jobDir = join(root, "state", "legion", "owner-proxy", "judges", Bun.argv[2]);
  if (!existsSync(join(jobDir, "decision-main-revision.json"))) {
    const { started } = JSON.parse(readFileSync(join(jobDir, "job.json"), "utf8"));
    const main = "refs/remotes/origin/main";
    const log = ["git", "-C", root, "log", "-1", "--first-parent", "--no-show-signature", "--format=%H", "--before=" + started, main, "--"];
    architectureGitReads.set(JSON.stringify(log), prepareArchitectureGitRead(log));
    if (${Boolean(brokenMainRef)}) {
      const exists = ["git", "-C", root, "show-ref", "--exists", main];
      architectureGitReads.set(JSON.stringify(exists), prepareArchitectureGitRead(exists, {
        saved: join(root, "architecture-git-broken-ref"),
      }));
    }
  }
}

function architectureGitRead(cmd, input) {
  const key = JSON.stringify(cmd);
  const revision = cmd.at(-2);
  const log = ["git", "-C", root, "log", "-1", "--no-show-signature", "--format=%H %cI", revision, "--"];
  if (architectureGitCommands.length && !architectureGitReads.has(key) && /^[a-f0-9]{40}$/.test(revision) && key === JSON.stringify(log)) {
    // A fresh pin still needs two native reads. They can start together.
    const show = ["git", "-C", root, "show", revision + ":ARCHITECTURE.md"];
    architectureGitReads.set(key, prepareArchitectureGitRead(cmd));
    architectureGitReads.set(JSON.stringify(show), prepareArchitectureGitRead(show));
  }
  const read = architectureGitReads.get(key);
  if (!read) return;
  const { kill } = read;
  const result = key === originConfigKey
    ? new Response(input.stdin).text().then((text) => {
      if (input.cwd !== "/" || text !== gitConfig) throw new Error("Unexpected Git config fixture input");
      return read.result;
    })
    : read.result;
  const stream = (field) => new ReadableStream({
    async start(controller) {
      controller.enqueue(encoder.encode((await result)[field]));
      controller.close();
    },
  });
  return { exited: result.then(({ code }) => code), stdout: stream("stdout"), stderr: stream("stderr"), kill };
}

Bun.spawn = (input, options) => {
  const cmd = Array.isArray(input) ? input : input.cmd;
  if (cmd[0] === "dispatch") return dispatch(cmd);
  if (${remoteArchitecture} && cmd[0] === "gh") return remoteArchitecture(cmd);
  if (${Boolean(approvalTarget)} && cmd.some((arg) => arg.endsWith("/judge-run.ts"))) {
    appendFileSync(join(root, "worker-launches.jsonl"), JSON.stringify(cmd) + "\\n");
    return { pid: 31337, exited: Promise.resolve(0), unref() {} };
  }
  if (${missingReview} && cmd[0] === "gh") {
    if (cmd.join(" ") !== ${JSON.stringify(`gh api --include ${missingReviews}`)})
      throw new Error("Unexpected GitHub fixture command: " + cmd.join(" "));
    return dispatchResponse(1, 'HTTP/2.0 404 Not Found\\n\\n{"message":"Not Found"}\\n',
      "gh: Not Found (HTTP 404)\\n");
  }
  if (cmd[0] === "timeout" && cmd[3] === ${JSON.stringify(model)})
    return modelProcess(options, cmd.at(-1));
  if (cmd[0] === "git") {
    if (${remoteArchitecture} && !(cmd[1] === "config" && input.cwd === "/"))
      throw new Error("Git used the unrelated checkout: " + cmd.join(" "));
    const read = architectureGitRead(cmd, input);
    if (read) return read;
  }
  if (Array.isArray(input) && !options?.signal) {
    const lock = tryFixtureLedgerLocationLock(cmd, ${JSON.stringify(`${configPath}.ledger-location.lock`)});
    if (lock) return lock;
  }
  return spawn(input, options);
};
`
    ),
  ]);

  const lifecycle = { kind: "proxy" as const, actor: "fixture", session: "fixture" };
  const start = rejudges
    ? await ledger.append(newEntry({ ...lifecycle, type: "start", at: approvedAt }))
    : undefined;

  const work = readWork({ ...binding, mode: "decide", entry_id: null, free_at: null, packetDir });
  let stagedResume: ReturnType<typeof stageFixtureProcess> | undefined;
  const worker = fileURLToPath(new URL("judge-run.ts", modules));
  const workerCommand = (session: string) => [
    process.execPath,
    "--preload",
    preload,
    worker,
    session,
  ];
  async function judge(
    session = crypto.randomUUID(),
    staged?: ReturnType<typeof stageFixtureProcess>
  ) {
    if (start) {
      // Each new judgement has a grant for the config it will read, including after an edit.
      const { changed_at } = loadConfig(configPath);
      const grants = { [githubCredential]: "fixture-grant" };
      const expiries = { [githubCredential]: null };
      await ledger.append(
        newEntry({
          ...lifecycle,
          type: "grant_status",
          at: changed_at,
          start_id: start.id,
          config_at: changed_at,
          github_project_repositories: { PILOT: "example/repo" },
          read_grants: grants,
          read_grant_expiries: expiries,
          write_grants: grants,
          write_grant_expiries: expiries,
        })
      );
    }
    const job: JudgeJob = {
      work,
      session,
      configPath,
      ledger: ledgerPath,
      checkout: directory,
      started: new Date().toISOString(),
      standalone: true,
    };
    const jobDir = join(directory, "state", "legion", "owner-proxy", "judges", session);
    await mkdir(jobDir, { recursive: true });
    await Bun.write(join(jobDir, "job.json"), JSON.stringify(job));
    const latest = (await ledger.readDays()).findLast((row) => row.item === work.item);
    await ledger.append(newEntry({ ...judgeFields(job), type: "judging", state: "judging" }), {
      ifLatest: latest?.id ?? null,
    });
    const command = workerCommand(session);
    if (architecture) stagedResume = stageFixtureProcess(command, { env });
    async function receipt(status: number, stderr: string) {
      const rows = (await ledger.readDays()).filter((row) => row.judge_session === session);
      return { status, stderr, rows, jobDir };
    }
    if (staged) {
      const [status, , stderr] = await staged.start();
      return { ...(await receipt(status, new TextDecoder().decode(stderr))), run: resume };
    }
    const child = Bun.spawn(command, { env, stderr: "pipe" });
    const [status, stderr] = await Promise.all([child.exited, new Response(child.stderr).text()]);
    return { ...(await receipt(status, stderr)), run: resume };

    async function resume() {
      if (!stagedResume) throw new Error("No staged judge to resume");
      const [status, , stderr] = await stagedResume.start();
      return receipt(status, new TextDecoder().decode(stderr));
    }
  }
  async function launch() {
    const cli = fileURLToPath(new URL("../owner-proxy.ts", modules));
    const child = Bun.spawn(
      [
        process.execPath,
        "--preload",
        preload,
        cli,
        "judge",
        "--config",
        configPath,
        "--work-json",
        "-",
      ],
      { env, stdin: new Blob([JSON.stringify(work)]), stdout: "pipe", stderr: "pipe" }
    );
    const [status, stdout, stderr] = await Promise.all([
      child.exited,
      new Response(child.stdout).text(),
      new Response(child.stderr).text(),
    ]);
    const rows = (await ledger.readDays()).filter((row) => row.item === work.item);
    return {
      status,
      stdout,
      stderr,
      rows,
      launched: await Bun.file(join(directory, "worker-launches.jsonl")).exists(),
    };
  }
  async function ageFailure(read: string, firstFailureAt: string) {
    const history = join(directory, "state", "legion", "owner-proxy", "judge-reads");
    for (const name of await readdir(history)) {
      if (!name.endsWith(".json")) continue;
      const path = join(history, name);
      const failure = await Bun.file(path).json();
      if (failure.read === read) {
        await Bun.write(path, JSON.stringify({ ...failure, first_failure_at: firstFailureAt }));
        return;
      }
    }
    throw new Error(`The first failure did not record ${read}`);
  }
  function stageNextJudgement() {
    const session = crypto.randomUUID();
    const staged = stageFixtureProcess(workerCommand(session), { env });
    return { start: () => judge(session, staged), stop: staged.stop };
  }
  return { judge, ageFailure, launch, stageNextJudgement, stopResume: () => stagedResume?.stop() };
}

test("a links-only principles document lets the verdict cite its second Spec", async () => {
  const directory = await mkdtemp(join(tmpdir(), "guidance-linked-principles-"));
  try {
    const { judge } = await guidanceJudge(directory, "linked principles");
    const { status, stderr, rows, jobDir } = await judge();
    expect(status, stderr).toBe(0);
    expect(rows.at(-1)).toMatchObject({
      type: "verdict",
      verdict: "act",
      action: "approve",
      no_configured_specs: true,
      evidence: [{ link: governingSource, quote: governingLine }],
    });
    const modelLog = await Bun.file(join(jobDir, "omp.jsonl")).text();
    expect(
      modelLog
        .trimEnd()
        .split("\n")
        .map((line) => JSON.parse(line))
        .filter((frame) => frame.type === "prompt_result")
    ).toEqual([
      { type: "prompt_result", id: "judgement-1", status: "completed" },
      { type: "prompt_result", id: "judgement-2", status: "completed" },
    ]);
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});

test("approved and explicitly linked draft versions of one document remain distinct", async () => {
  const directory = await mkdtemp(join(tmpdir(), "two-versions-of-guidance-"));
  try {
    const { judge } = await guidanceJudge(directory, "linked versions");
    const { status, stderr, rows, jobDir } = await judge();
    expect(status, stderr).toBe(0);
    const approved = {
      ref: logging,
      artifact: loggingId,
      source: governingSource,
      version: 2,
      markdown: `# Logging\n\n${governingLine}`,
      approval: "approved",
      approved_at: approvedAt,
    };
    const draft = {
      ref: logging,
      artifact: loggingId,
      source: draftSource,
      version: 3,
      markdown: draftMarkdown,
      approval: "draft",
      approved_at: null,
    };
    const reads = (await Bun.file(join(directory, "dual-link-reads.jsonl")).text())
      .trim()
      .split("\n")
      .map((line) => JSON.parse(line));
    expect(reads).toContainEqual(approved);
    expect(reads).toContainEqual(draft);
    const packet = await Bun.file(join(jobDir, "instructions.json")).json();
    expect(packet.linked_principles).toEqual([approved, draft]);
    expect(await Bun.file(join(directory, "dual-link-version-reads.json")).json()).toEqual({
      approved: { number: 2, markdown: approved.markdown },
      draft: { withheld: true, approved_version: 2 },
    });
    expect(await Bun.file(join(directory, "dual-link-evidence.json")).json()).toEqual([
      {
        kind: "principle",
        link: governingSource,
        date: approvedAt,
        same_question: false,
        context: "Audited logging during a rollout.",
        quotes: [governingLine],
      },
    ]);
    expect(rows.at(-1)).toMatchObject({
      type: "verdict",
      verdict: "act",
      action: "approve",
      evidence: [{ link: governingSource, quote: governingLine }],
    });
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});

test("a judge retries when the decision reader skips linked principles", async () => {
  const directory = await mkdtemp(join(tmpdir(), "guidance-omitted-linked-read-"));
  try {
    const { judge } = await guidanceJudge(directory, "omitted linked read");
    const { status, stderr, rows } = await judge();
    expect(
      rows.map(({ type }) => type),
      stderr
    ).toEqual(["judging", "retry"]);
    expect(rows.at(-1)?.reason).toBe("Could not complete the decision support reader");
    expect(status, stderr).toBe(1);
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});

test.each([
  { name: "proxy token", scenario: "linked draft" },
  { name: "manual cover session", scenario: "cover draft" },
] as const)(
  "a linked Spec approved only through a $name stays a draft and cannot guide the verdict",
  async ({ scenario }) => {
    const directory = await mkdtemp(join(tmpdir(), "guidance-linked-draft-"));
    try {
      const { judge } = await guidanceJudge(directory, scenario);
      const { status, stderr, rows, jobDir } = await judge();
      expect(status, stderr).toBe(0);
      const expectedDraft = {
        ref: logging,
        artifact: loggingId,
        version: 3,
        source: draftSource,
        markdown: draftMarkdown,
        approval: "draft",
        approved_at: null,
      };
      const instructions: { linked_principles: { artifact: string }[] } = await Bun.file(
        join(jobDir, "instructions.json")
      ).json();
      expect(instructions.linked_principles.find(({ artifact }) => artifact === loggingId)).toEqual(
        expectedDraft
      );
      expect(await Bun.file(join(directory, "linked-draft.json")).json()).toEqual(expectedDraft);
      if (scenario === "linked draft") {
        expect(await Bun.file(join(directory, "draft-only-version-reads.json")).json()).toEqual({
          previous: { withheld: true },
          current: { withheld: true },
        });
      }
      expect(rows.at(-1)).toMatchObject({
        type: "verdict",
        verdict: "act",
        action: "request_changes",
        evidence: [{ link: linkedItem, quote: rolloutSubject }],
      });
    } finally {
      await rm(directory, { recursive: true, force: true });
    }
  }
);

test("a judge reads blank pinned and unpinned linked drafts as context", async () => {
  const directory = await mkdtemp(join(tmpdir(), "guidance-blank-linked-drafts-"));
  try {
    const { judge } = await guidanceJudge(directory, "blank drafts");
    const { status, stderr, rows, jobDir } = await judge();
    expect(status, stderr).toBe(0);
    expect(rows.at(-1)).toMatchObject({
      type: "verdict",
      verdict: "act",
      action: "request_changes",
      evidence: [{ link: linkedItem, quote: rolloutSubject }],
    });
    const expected = [
      { version: 2, source: governingSource, markdown: "" },
      { version: 3, source: draftSource, markdown: blankDraftText },
    ].map((snapshot) => ({
      ref: logging,
      artifact: loggingId,
      ...snapshot,
      approval: "draft",
      approved_at: null,
    }));
    const packet = await Bun.file(join(jobDir, "instructions.json")).json();
    expect(packet.linked_principles).toEqual(expected);
    const reads = (await Bun.file(join(directory, "dual-link-reads.jsonl")).text())
      .trim()
      .split("\n")
      .map((line) => JSON.parse(line));
    for (const draft of expected) expect(reads).toContainEqual(draft);
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});

async function seedArchitectureCheckout(
  gitDir: string,
  branches: ReadonlyArray<readonly [ref: string, text: string]>
) {
  // Seed loose Git objects without starting a process. The judge uses Git to read them.
  async function writeObject(type: "blob" | "tree" | "commit", content: Buffer) {
    const object = Buffer.concat([Buffer.from(`${type} ${content.length}\0`), content]);
    const id = createHash("sha1").update(object).digest("hex");
    const path = join(gitDir, "objects", id.slice(0, 2), id.slice(2));
    await mkdir(dirname(path), { recursive: true });
    await writeFile(path, deflateSync(object));
    return id;
  }
  await mkdir(gitDir);
  const identity = `Fixture <fixture@example.test> ${Date.parse(approvedAt) / 1_000} +0000`;
  const [revisions] = await Promise.all([
    Promise.all(
      branches.map(async ([ref, text]) => {
        const blob = await writeObject("blob", Buffer.from(text));
        const tree = await writeObject(
          "tree",
          Buffer.concat([Buffer.from("100644 ARCHITECTURE.md\0"), Buffer.from(blob, "hex")])
        );
        const commit = await writeObject(
          "commit",
          Buffer.from(`tree ${tree}\nauthor ${identity}\ncommitter ${identity}\n\nseed`)
        );
        const path = join(gitDir, ref);
        await mkdir(dirname(path), { recursive: true });
        await writeFile(path, `${commit}\n`);
        return commit;
      })
    ),
    writeFile(join(gitDir, "HEAD"), "ref: refs/heads/feature\n"),
    writeFile(
      join(gitDir, "config"),
      '[remote "origin"]\n\turl = https://github.com/example/repo\n'
    ),
  ]);
  return revisions;
}

test("a Dispatch judge resumes with the main architecture pinned before its first verdict", async () => {
  const directory = await mkdtemp(join(tmpdir(), "guidance-pinned-main-"));
  let stopResume: (() => Promise<void> | undefined) | undefined;
  try {
    const gitDir = join(directory, ".git");
    const originMain = join(gitDir, "refs", "remotes", "origin", "main");
    const quote = "Keep the queue until the owner approves a replacement.";
    const branches = [
      ["refs/remotes/origin/main", quote],
      ["refs/heads/feature", "Use the experimental queue."],
      ["refs/heads/next-main", "Adopt the replacement queue."],
    ] as const;
    const [main] = await seedArchitectureCheckout(gitDir, branches);
    const revision = (await Bun.file(originMain).text()).trim();
    expect(revision).toBe(main);
    const expected = {
      source: `https://github.com/example/repo/blob/${revision}/ARCHITECTURE.md`,
      revision,
      text: quote,
    };
    const fixture = await guidanceJudge(directory, "pinned Dispatch architecture", {
      architectureRevision: revision,
    });
    stopResume = fixture.stopResume;
    const first = await fixture.judge();
    expect(first.status, first.stderr).toBe(42);
    expect(first.rows.map(({ type }) => type)).toEqual(["judging", "verdict_before"]);
    expect(first.rows.at(-1)?.evidence).toEqual([{ link: expected.source, quote }]);

    const nextMain = await Bun.file(join(gitDir, "refs", "heads", "next-main")).text();
    expect(nextMain.trim()).not.toBe(revision);
    await Promise.all([writeFile(originMain, nextMain), Bun.write(join(directory, "changed"), "")]);
    const resumed = await first.run();
    expect(resumed.status, resumed.stderr).toBe(0);
    expect(resumed.rows.at(-1)).toMatchObject({
      type: "verdict",
      verdict: "act",
      evidence: [{ link: expected.source, quote }],
    });
    expect(await Bun.file(join(resumed.jobDir, "decision-request.json")).json()).toMatchObject({
      main_revision: revision,
    });
    const snapshots = (await Bun.file(join(directory, "architecture-reads.jsonl")).text())
      .trim()
      .split("\n")
      .map((line) => JSON.parse(line));
    expect(snapshots).toMatchObject([expected, expected]);
    const seenRefs = (await Bun.file(join(directory, "fixture-origin-main")).text())
      .trim()
      .split("\n");
    expect(seenRefs).toEqual([revision, nextMain.trim()]);
  } finally {
    await stopResume?.();
    await rm(directory, { recursive: true, force: true });
  }
});

test("an unrelated checkout uses the saved cutoff for GitHub architecture on resume", async () => {
  const directory = await mkdtemp(join(tmpdir(), "guidance-remote-main-"));
  let stopResume: (() => Promise<void> | undefined) | undefined;
  try {
    const gitDir = join(directory, ".git");
    await seedArchitectureCheckout(gitDir, [
      ["refs/remotes/origin/main", "An unrelated checkout's architecture."],
    ]);
    await writeFile(
      join(gitDir, "config"),
      '[remote "origin"]\n\turl = https://github.com/unrelated/repo\n'
    );
    const fixture = await guidanceJudge(directory, "remote Dispatch architecture");
    stopResume = fixture.stopResume;
    const first = await fixture.judge();
    expect(first.status, first.stderr).toBe(42);
    const expected = {
      link: `https://github.com/example/repo/blob/${"1".repeat(40)}/ARCHITECTURE.md`,
      quote: "Keep the original GitHub queue.",
    };
    expect(first.rows.at(-1)?.evidence).toEqual([expected]);
    await Bun.write(join(directory, "changed"), "");
    const resumed = await first.run();
    expect(resumed.status, resumed.stderr).toBe(0);
    expect(resumed.rows.at(-1)).toMatchObject({
      type: "verdict",
      verdict: "act",
      evidence: [expected],
    });
    const { started } = await Bun.file(join(first.jobDir, "job.json")).json();
    const cuts = (await Bun.file(join(directory, "remote-cuts.jsonl")).text())
      .trim()
      .split("\n")
      .map((line) => JSON.parse(line));
    expect(cuts).toEqual([
      { cut: started, head: "5".repeat(40) },
      { cut: started, head: "6".repeat(40) },
    ]);
  } finally {
    await stopResume?.();
    await rm(directory, { recursive: true, force: true });
  }
});

test.each([
  {
    failure: "failed main revision read",
    file: "refs/remotes/origin/main",
    text: `${"7".repeat(40)}\n`,
    reason: "refs/remotes/origin/main",
  },
  {
    failure: "malformed Git config",
    file: "config",
    text: "[core\nrepositoryformatversion = 0\n",
    reason: "bad config line 1",
  },
])(
  "a $failure retries and becomes cannot-judge after thirty minutes",
  async ({ file, text, reason: expectedReason }) => {
    const directory = await mkdtemp(join(tmpdir(), "guidance-main-read-failure-"));
    try {
      const gitDir = join(directory, ".git");
      await seedArchitectureCheckout(gitDir, [
        ["refs/remotes/origin/main", "Read the original architecture."],
        ["refs/heads/main", "This local ref cannot replace a failed read."],
      ]);
      await writeFile(join(gitDir, file), text);
      const { judge, ageFailure } = await guidanceJudge(directory, "failed main read", {
        brokenMainRef: file === "refs/remotes/origin/main",
      });
      const first = await judge();
      expect(
        first.rows.map(({ type }) => type),
        first.stderr
      ).toEqual(["judging", "retry"]);
      expect(first.rows.at(-1)?.reason).toContain(expectedReason);
      expect(await Bun.file(join(first.jobDir, "decision-main-revision.json")).exists()).toBe(
        false
      );

      const failedAt = new Date(Date.now() - 31 * 60_000).toISOString();
      await ageFailure("Git main revision for decision architecture", failedAt);
      const later = await judge();
      expect(later.status, later.stderr).toBe(0);
      expect(later.rows.at(-1)).toMatchObject({
        type: "verdict",
        verdict: "cannot_judge",
        evidence: [],
      });
      const reason = later.rows.at(-1)?.cannot_judge_reason;
      expect(reason).toBeString();
      expect(reason).toContain("Git main revision");
      expect(reason).toContain(failedAt);
      expect(await Bun.file(join(later.jobDir, "decision-main-revision.json")).exists()).toBe(
        false
      );
    } finally {
      await rm(directory, { recursive: true, force: true });
    }
  }
);

test.each([
  {
    name: "the configured principles document",
    id: principlesId,
    filename: "owner-principles.md",
    held: true,
  },
  { name: "a linked project Spec", id: loggingId, filename: "spec-logging.md", held: true },
  {
    name: "an unlinked project Spec",
    id: "66666666-6666-4666-8666-666666666666",
    filename: "spec-other.md",
    held: false,
  },
  {
    name: "an issue’s own Spec that links to guidance",
    id: "77777777-7777-4777-8777-777777777777",
    filename: "spec.md",
    held: false,
  },
])("the principles approval guard routes $name before launch", async ({ id, filename, held }) => {
  const directory = await mkdtemp(join(tmpdir(), "guidance-approval-hold-"));
  try {
    const { launch } = await guidanceJudge(directory, "linked principles", {
      approvalTarget: { artifact_id: id, name: filename, version: 2 },
    });
    const { status, stdout, stderr, rows, launched } = await launch();
    expect(status, `${stdout}\n${stderr}`).toBe(0);
    expect(launched).toBe(!held);
    if (held) {
      expect(rows.map(({ type }) => type)).toEqual(["owner_wait"]);
      expect(rows.at(-1)).toMatchObject({
        state: "owner_wait",
        reason: expect.stringContaining("changes-these-skills"),
      });
    } else {
      expect(rows.map(({ type }) => type)).toEqual(["judging"]);
      expect(JSON.parse(stdout).pid).toBe(31337);
    }
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});

test("an answered GitHub review 404 uses the shared read classification", async () => {
  const directory = await mkdtemp(join(tmpdir(), "guidance-github-review-404-"));
  try {
    const { judge } = await guidanceJudge(directory, "GitHub review 404");
    const { status, stderr, rows } = await judge();
    expect(status, stderr).toBe(0);
    expect(rows.at(-1)).toMatchObject({
      type: "verdict",
      verdict: "cannot_judge",
      cannot_judge_reason: expect.stringContaining("404"),
    });
    expect(await Bun.file(join(directory, "github-read-error.json")).json()).toMatchObject({
      kind: "JudgeReadHttpAnswer",
      status: 404,
      read: missingReviews,
      source: "GitHub",
    });
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});

test.each(["new instructions", "new decision", "new Spec version"] as const)(
  "a judge releases the first verdict and seals the next judgement after %s",
  async (scenario) => {
    const directory = await mkdtemp(join(tmpdir(), "guidance-rejudge-"));
    let stopNext: (() => Promise<void>) | undefined;
    try {
      const { judge, stageNextJudgement } = await guidanceJudge(directory, scenario);
      const nextJudge = stageNextJudgement();
      stopNext = nextJudge.stop;
      const first = await judge();
      expect(
        first.rows.map(({ type }) => type),
        first.stderr
      ).toEqual(["judging", "verdict_before", "retry"]);
      expect(first.rows.at(-1)?.verdict).toBeUndefined();
      expect(first.status, first.stderr).toBe(0);
      const next = await nextJudge.start();
      expect(next.status, next.stderr).toBe(0);
      const verdict = next.rows.at(-1);
      expect(verdict).toMatchObject({
        type: "verdict",
        mode: "decide",
        verdict: "act",
        action: scenario === "new instructions" ? "request_changes" : "approve",
        act_text:
          (scenario === "new instructions"
            ? "Run the rollback drill."
            : "Approve the rollout on the replacement queue.") +
          "\n\nWritten by the owner's proxy, an agent that acts for the owner.",
        evidence: [decision, precedent],
        cited_decisions: [
          { source: decision.link, revision: expect.stringMatching(/^[a-f0-9]{64}$/) },
        ],
      });
      expect(verdict?.instructions_revision).not.toEqual(first.rows[1]?.instructions_revision);
      expect(verdict?.judge_session).not.toEqual(first.rows[1]?.judge_session);
      expect(verdict?.guidance_revision === first.rows[1]?.guidance_revision).toBe(
        scenario === "new decision"
      );
    } finally {
      await stopNext?.();
      await rm(directory, { recursive: true, force: true });
    }
  }
);

test.each(["final failure", "initial failure"] as const)(
  "a Spec %s retries and becomes cannot_judge after thirty minutes",
  async (scenario) => {
    const directory = await mkdtemp(join(tmpdir(), "guidance-failure-"));
    try {
      const { judge, ageFailure } = await guidanceJudge(directory, scenario);
      const first = await judge();
      expect(first.status, first.stderr).toBe(1);
      expect(first.rows.at(-1)).toMatchObject({
        type: "retry",
        reason: expect.stringContaining("503"),
      });
      expect(first.rows.some((row) => row.type === "verdict")).toBe(false);
      await rm(join(directory, "changed"), { force: true });
      const read = scenario === "final failure" ? finalRead : initialRead;
      const firstFailureAt = new Date(Date.now() - 30 * 60_000).toISOString();
      await ageFailure(read, firstFailureAt);
      const second = await judge();
      expect(second.status, second.stderr).toBe(0);
      const final: ProxyEntry | undefined = second.rows.at(-1);
      expect(final).toMatchObject({ type: "verdict", verdict: "cannot_judge", evidence: [] });
      expect(final?.cannot_judge_reason).toMatch(
        `The required read ${read} has failed since ${firstFailureAt}, most recently at `
      );
      expect(final?.cannot_judge_reason).toMatch(/\. Dispatch answered 503\.$/);
    } finally {
      await rm(directory, { recursive: true, force: true });
    }
  }
);

test.each(["shadow", "decide", "different project"] as const)(
  "the standalone replay command binds its guidance for %s",
  async (scope) => {
    const directory = await mkdtemp(join(tmpdir(), "spec-replay-"));
    const socket = join(directory, "read.sock");
    const server = createServer();
    try {
      await new Promise<void>((resolve, reject) => {
        server.once("error", reject);
        server.listen(socket, resolve);
      });
      const config = join(directory, "config.json");
      const pinsFile = join(directory, "pins.json");
      const packetDir = join(directory, "packet");
      const binding = {
        kind: "code_owner_reviews",
        item: "https://github.com/example/repo/pull/21",
        revision: "a".repeat(40),
        project: "PILOT",
        arrived: "2026-05-15T11:30:00.000Z",
      };
      const work = {
        ...binding,
        mode: scope === "decide" ? "decide" : "shadow",
        entry_id: null,
        free_at: null,
        packetDir,
      };
      const documents = [
        { ref: service, artifact: serviceId, nativeVersion: 2, version: 2, approvedAt },
      ];
      await mkdir(packetDir);
      await Promise.all([
        Bun.write(
          config,
          JSON.stringify({
            owner: { email: owner, github: "fixture-owner" },
            model: "fixture/model",
            ledger: "./ledger.md",
            report_to: "file:./notices.jsonl",
            kinds: {
              approvals: "off",
              questions: "off",
              code_owner_reviews: "shadow",
              deployments: "off",
            },
          })
        ),
        writeFile(
          pinsFile,
          JSON.stringify({
            project: scope === "different project" ? "OTHER" : binding.project,
            at: cutoff,
            documents,
          }),
          { mode: 0o600 }
        ),
        Bun.write(
          join(packetDir, "facts.json"),
          JSON.stringify({
            item: { ...binding, repository: "example/repo", evidence_at: caseCutoff },
            facts: { subject: "Review", evidence: [], cannotRead: "No patch in fixture" },
            withheld: [],
          })
        ),
        Bun.write(
          join(packetDir, "argument.json"),
          JSON.stringify({ binding, argument: "", entries: [] })
        ),
      ]);
      const cli = fileURLToPath(new URL("../owner-proxy.ts", modules));
      const child = Bun.spawn(
        [process.execPath, cli, "judge", "--config", config, "--work-json", "-"],
        {
          env: privateJudgeEnvironment(directory, {
            OWNER_PROXY_REPLAY_SOCKET: socket,
            OWNER_PROXY_REPLAY_GUIDANCE_AT: cutoff,
            OWNER_PROXY_REPLAY_SPEC_PINS: pinsFile,
          }),
          stdin: new Blob([JSON.stringify(work)]),
          stdout: "pipe",
          stderr: "pipe",
        }
      );
      const [status, output, error] = await Promise.all([
        child.exited,
        new Response(child.stdout).text(),
        new Response(child.stderr).text(),
      ]);
      if (scope === "different project") {
        expect(status).not.toBe(0);
        expect(JSON.parse(output).error).toContain("replay pin project or cutoff");
        return;
      }
      if (status !== 0) throw new Error(`${output}\n${error}`);
      const { session } = JSON.parse(output);
      const job = await Bun.file(
        join(directory, "state", "legion", "owner-proxy", "judges", session, "job.json")
      ).json();
      expect(job.work.mode).toBe("shadow");
      expect(job.replayGuidance).toEqual(
        scope === "shadow" ? { guidanceAt: cutoff, replayPins: documents } : undefined
      );
    } finally {
      server.close();
      await rm(directory, { recursive: true, force: true });
    }
  }
);
