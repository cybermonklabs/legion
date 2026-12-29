import { expect, test } from "bun:test";
import type { Mode, ProxyConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import { effectiveModeResult } from "../../../skills/owner-proxy/scripts/lib/config-mode.ts";
import { newEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import {
  deliverFailure,
  type ReportDelivery,
} from "../../../skills/owner-proxy/scripts/lib/failure-report.ts";
import {
  requestGrant,
  requestGrants,
} from "../../../skills/owner-proxy/scripts/lib/lifecycle-grants.ts";

const baseConfig: ProxyConfig = {
  path: "/example/owner-proxy.yaml",
  changed_at: "2026-01-01T00:00:00.000Z",
  owner: { email: "owner@example.com", github: "example-owner" },
  ledger: "dispatch://RECORDS",
  model: "example-model",
  kinds: {
    approvals: "shadow",
    questions: "decide",
    code_owner_reviews: "shadow",
    deployments: "off",
  },
  github: { orgs: ["review-org"], teams: [], deploy_repositories: ["release-org/service"] },
  credentials: {
    dispatch: "DISPATCH_APPROVER",
    github: {
      "review-org": "REVIEW_CREDENTIAL",
      "release-org": { read: "RELEASE_READER", write: "RELEASE_WRITER" },
    },
    grant_ttl: 5_400_000,
  },
  projects: { SANDBOX: { kinds: { deployments: "decide" } } },
  always_ask: [],
  sample: 0,
  shadow_minimum_answers: { approvals: 20, questions: 20, code_owner_reviews: 10, deployments: 10 },
  review_at: "03:00Z",
  due: {
    approval: 14_400_000,
    answer: 14_400_000,
    code_owner_review: 21_600_000,
    deployment: 7_200_000,
  },
  graph: {
    mode: "off",
    declared: false,
    person: "",
    server: "",
    repository: "",
    recordsProject: "RECORDS",
    ownerEmail: "owner@example.com",
    ownerGithub: "example-owner",
    verdictDueMs: 86_400_000,
    metricsProject: "",
  },
};

const failure = {
  type: "config_error",
  at: "2026-01-01T00:00:00.000Z",
  message: "Config line 4 could not be parsed",
  session: "reporting-worker",
};
const parent = "saved-parent-session";

test("a checked grant for another secret does not authorize a project approval", () => {
  const config: ProxyConfig = {
    ...baseConfig,
    projects: { ...baseConfig.projects, LOCAL: { kinds: { approvals: "decide" } } },
  };
  const actor = { actor: "fixture", session: "fixture" };
  const history = newEntry({
    ...actor,
    type: "round",
    measurement: "historical",
    kind: "approvals",
    state: "met",
    at: "2025-12-29T00:00:00.000Z",
  });
  const round = newEntry({
    ...actor,
    type: "round",
    measurement: "shadow",
    kind: "approvals",
    project: "LOCAL",
    state: "met",
    at: "2025-12-30T00:00:00.000Z",
    owner_answers: 20,
  });
  const report = newEntry({
    ...actor,
    type: "shadow_report",
    kind: round.kind,
    project: round.project,
    round_id: round.id,
    at: "2025-12-30T00:00:01.000Z",
    answered_at: "2025-12-31T00:00:00.000Z",
  });
  const start = newEntry({ ...actor, type: "start", kind: "proxy", at: config.changed_at });
  const status = newEntry({
    ...actor,
    type: "grant_status",
    kind: "proxy",
    at: config.changed_at,
    start_id: start.id,
    config_at: config.changed_at,
    write_holds: {},
    write_grants: { RELEASE_WRITER: "another-grant" },
  });
  const scope = (grantStatus: typeof status) =>
    effectiveModeResult(config, [history, round, report, start, grantStatus], "approvals", "LOCAL");

  expect(scope(status).mode).toBe("shadow");
  const checked = {
    ...status,
    write_grants: { DISPATCH_APPROVER: "dispatch-grant" },
    write_grant_expiries: { DISPATCH_APPROVER: new Date(Date.now() + 60_000).toISOString() },
  };
  expect(scope(checked)).toEqual({ mode: "decide", scope: "project" });
  expect(
    effectiveModeResult(config, [history, round, report, checked], "approvals", "LOCAL").mode
  ).toBe("shadow");
  expect(
    scope({ ...checked, write_grant_expiries: { DISPATCH_APPROVER: config.changed_at } }).mode
  ).toBe("shadow");
  expect(scope({ ...checked, write_grant_expiries: undefined }).mode).toBe("shadow");
  expect(scope({ ...checked, write_grant_expiries: { DISPATCH_APPROVER: null } }).mode).toBe(
    "decide"
  );
});

test("start requests each live secret and permission once across kinds and repository organizations", async () => {
  const requested: string[][] = [];
  const mode = (kind: keyof typeof baseConfig.kinds, project?: string): Mode => {
    if (kind === "deployments" && project === "SANDBOX") return "decide";
    return baseConfig.kinds[kind];
  };
  const grants = await requestGrants(
    baseConfig,
    mode,
    async (command) => {
      requested.push(command);
      return {
        code: 75,
        stdout: JSON.stringify({ request_id: `request-${requested.length}`, state: "pending" }),
        stderr: "",
        timedOut: false,
      };
    },
    { SANDBOX: "release-org/service" },
    []
  );
  expect(grants).toEqual([
    { secret: "DISPATCH_APPROVER", permission: "read", request_id: "request-1", state: "pending" },
    { secret: "DISPATCH_APPROVER", permission: "write", request_id: "request-1", state: "pending" },
    { secret: "REVIEW_CREDENTIAL", permission: "read", request_id: "request-2", state: "pending" },
    { secret: "RELEASE_READER", permission: "read", request_id: "request-3", state: "pending" },
    { secret: "RELEASE_WRITER", permission: "write", request_id: "request-4", state: "pending" },
  ]);
  expect(
    requested.map(([binary, verb, name, ...flags]) => ({
      binary,
      verb,
      name,
      ttl: flags[flags.indexOf("--ttl") + 1],
      reason: flags[flags.indexOf("--reason") + 1],
    }))
  ).toEqual([
    {
      binary: "agent-secrets",
      verb: "request",
      name: "DISPATCH_APPROVER",
      ttl: "5400s",
      reason: expect.stringMatching(/\bread\b.*\bwrite\b/),
    },
    {
      binary: "agent-secrets",
      verb: "request",
      name: "REVIEW_CREDENTIAL",
      ttl: "5400s",
      reason: expect.stringMatching(/\bread\b/),
    },
    {
      binary: "agent-secrets",
      verb: "request",
      name: "RELEASE_READER",
      ttl: "5400s",
      reason: expect.stringMatching(/\bread\b/),
    },
    {
      binary: "agent-secrets",
      verb: "request",
      name: "RELEASE_WRITER",
      ttl: "5400s",
      reason: expect.stringMatching(/\bwrite\b/),
    },
  ]);
  expect(requested.every((command) => !command.includes("--"))).toBe(true);
});

test.each([
  [
    "an off alias excludes the repository",
    "shadow",
    [
      ["ONE", "off"],
      ["TWO", "shadow"],
    ],
    [],
  ],
  ["the only configured alias wins", "decide", [["ONE", "shadow"]], ["RELEASE_READER"]],
  [
    "the least permissive of several live aliases wins",
    "decide",
    [
      ["ONE", "shadow"],
      ["TWO", "decide"],
    ],
    ["RELEASE_READER"],
  ],
  [
    "both explicit live aliases can opt a repository in when the owner mode is off",
    "off",
    [
      ["ONE", "shadow"],
      ["TWO", "shadow"],
    ],
    ["RELEASE_READER"],
  ],
] as const)(
  "deployment grants match the repository source when %s",
  async (_, owner, aliases, expected) => {
    const config: ProxyConfig = {
      ...baseConfig,
      kinds: { approvals: "off", questions: "off", code_owner_reviews: "off", deployments: owner },
      projects: Object.fromEntries(
        aliases.map(([project, deployments]) => [project, { kinds: { deployments } }])
      ),
    };
    const seen: string[] = [];
    await requestGrants(
      config,
      (kind, project) => config.projects[project ?? ""]?.kinds?.[kind] ?? config.kinds[kind],
      async (command) => {
        seen.push(command[2] ?? "");
        return {
          code: 75,
          stdout: '{"state":"pending","request_id":"test-grant"}',
          stderr: "",
          timedOut: false,
        };
      },
      { ONE: "release-org/service", TWO: "Release-Org/Service" },
      []
    );
    expect(seen).toEqual([...expected]);
  }
);

test("an excluded review repository requests neither GitHub nor linked Dispatch evidence", async () => {
  const config: ProxyConfig = {
    ...baseConfig,
    kinds: { approvals: "off", questions: "off", code_owner_reviews: "off", deployments: "off" },
    github: { orgs: ["release-org"], teams: [], deploy_repositories: [] },
    projects: {
      ONE: { kinds: { code_owner_reviews: "shadow" } },
      TWO: { kinds: { code_owner_reviews: "off" } },
    },
  };
  const seen: string[] = [];
  await requestGrants(
    config,
    (kind, project) => config.projects[project ?? ""]?.kinds?.[kind] ?? config.kinds[kind],
    async (command) => {
      seen.push(command[2] ?? "");
      return {
        code: 75,
        stdout: '{"state":"pending","request_id":"test-grant"}',
        stderr: "",
        timedOut: false,
      };
    },
    { ONE: "release-org/service", TWO: "release-org/service" },
    []
  );
  expect(seen).toEqual([]);
});

test.each([
  ["a definitively missing grant", 78, false, ["replace", "ordinary"], "pending"],
  ["a broker failure", 1, false, ["replace"], "unavailable"],
  ["a timeout", 78, true, ["replace"], "unavailable"],
] as const)(
  "only requests an ordinary grant after %s",
  async (_, code, timedOut, expected, state) => {
    const calls: string[] = [];
    const grant = await requestGrant(
      baseConfig,
      "DISPATCH_APPROVER",
      new Set(["write"]),
      async (command) => {
        const replacement = command.includes("--replaces");
        calls.push(replacement ? "replace" : "ordinary");
        return replacement
          ? { code, timedOut, stderr: "", stdout: "" }
          : {
              code: 75,
              timedOut: false,
              stderr: "",
              stdout: '{"state":"pending","request_id":"new-request"}',
            };
      },
      "ended-grant"
    );
    expect(calls).toEqual([...expected]);
    expect(grant).toMatchObject([
      { state, ...(state === "pending" && { request_id: "new-request" }) },
    ]);
  }
);

test("an explicit report issue receives the comment and the saved parent receives the message", async () => {
  const deliveries: ReportDelivery[] = [];
  await deliverFailure(
    { ...baseConfig, report_to: "dispatch://ALERTS-91" },
    failure,
    parent,
    async (delivery) => {
      deliveries.push(delivery);
      return undefined;
    }
  );
  expect(deliveries).toEqual([
    expect.objectContaining({
      channel: "comment",
      issue: "dispatch://ALERTS-91",
      body: expect.stringContaining(failure.message),
    }),
    expect.objectContaining({
      channel: "session",
      session: parent,
      body: expect.stringContaining(failure.message),
    }),
  ]);
});

test.each([
  ["dispatch://RECORDS", "OTHER", "dispatch://RECORDS", "RECORDS"],
  [
    "dispatch://RECORDS/artifact/owner-log-md",
    "OTHER",
    "dispatch://RECORDS/artifact/owner-log-md",
    "RECORDS",
  ],
  ["/var/lib/owner-proxy/ledger.md", "ALERTS", undefined, "ALERTS"],
] as const)(
  "without a report issue, %s routes the ask to the named owner",
  async (ledger, report_project, document, project) => {
    const deliveries: ReportDelivery[] = [];
    await deliverFailure(
      { ...baseConfig, ledger, report_project },
      failure,
      parent,
      async (delivery) => {
        deliveries.push(delivery);
        return undefined;
      }
    );
    expect(deliveries).toEqual([
      expect.objectContaining({ channel: "ask", document, project, asked_of: "owner@example.com" }),
      expect.objectContaining({ channel: "session", session: parent }),
      expect.objectContaining({ channel: "role", role: "owner-proxy-example-owner" }),
    ]);
  }
);

test("returns the owner's Inbox ask receipt even when sending to a session also returns text", async () => {
  const askId = "843b4aec-2804-42a5-9459-c60603000003";
  const delivered = await deliverFailure(baseConfig, failure, parent, async (delivery) =>
    delivery.channel === "ask" ? askId : "different-receipt"
  );
  expect(delivered).toMatchObject({ ownerDelivered: true, askId });
});

test("an interrupted session delivery retries only the session and keeps the native ask receipt", async () => {
  const askId = "843b4aec-2804-42a5-9459-c60603000003";
  const completed: ReportDelivery["channel"][] = [];
  const first = await deliverFailure(baseConfig, failure, parent, async ({ channel }) => {
    if (channel === "session") throw new Error("session unavailable");
    completed.push(channel);
    return channel === "ask" ? askId : undefined;
  });
  expect(first).toMatchObject({ ownerDelivered: true, askId, pending: ["session"] });
  const second = await deliverFailure(
    baseConfig,
    failure,
    parent,
    async ({ channel }) => {
      completed.push(channel);
      return undefined;
    },
    first
  );
  expect(second).toMatchObject({ ownerDelivered: true, askId, pending: [], errors: [] });
  expect(completed).toEqual(["ask", "role", "session"]);
});
