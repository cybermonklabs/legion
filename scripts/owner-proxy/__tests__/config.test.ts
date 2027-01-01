import { afterAll, expect, test } from "bun:test";
import { mkdtempSync, rmSync, utimesSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import {
  ConfigError,
  effectiveMode,
  effectiveModeResult,
  loadConfig,
} from "../../../skills/owner-proxy/scripts/lib/config.ts";
import { newEntry, type ProxyEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";

const folder = mkdtempSync(join(tmpdir(), "owner-proxy-config-"));
afterAll(() => rmSync(folder, { recursive: true }));

const editedAt = "2026-06-04T00:00:00.000Z";
const roundAt = "2026-06-01T00:00:00.000Z";
const answeredAt = "2026-06-02T00:00:00.000Z";
const base = `owner:
  email: owner@example.org
  github: example-owner
model: provider/model
ledger: dispatch://RECORDS
report_to: dispatch://REPORTS-1
kinds:
  approvals: decide
  questions: shadow
  code_owner_reviews: off
  deployments: off
`;
let fixture = 0;

function writeConfig(text: string, at = editedAt, path = join(folder, `${++fixture}.yaml`)) {
  writeFileSync(path, text);
  utimesSync(path, new Date(at), new Date(at));
  return path;
}

function config(text = base) {
  return loadConfig(writeConfig(text));
}

function round(fields: Partial<ProxyEntry> = {}) {
  return newEntry({
    type: "round",
    measurement: "shadow",
    kind: "approvals",
    at: roundAt,
    state: "met",
    owner_answers: 20,
    report: "dispatch://EXAMPLE/artifact/live-shadow-report@v1",
    session: "eval-session",
    actor: "eval-agent",
    ...fields,
  });
}

function historicalRound(fields: Partial<ProxyEntry> = {}) {
  return round({ measurement: "historical", at: "2026-05-31T00:00:00.000Z", ...fields });
}

function report(measured: ProxyEntry, fields: Partial<ProxyEntry> = {}) {
  return newEntry({
    type: "shadow_report",
    kind: measured.kind,
    project: measured.project,
    at: answeredAt,
    round_id: measured.id,
    report: measured.report,
    answered_at: answeredAt,
    session: "eval-session",
    actor: "eval-agent",
    ...fields,
  });
}

function hold(type: "mode_hold" | "mode_hold_cleared", at: string, project?: string) {
  return newEntry({
    type,
    kind: "approvals",
    at,
    project,
    session: "review-session",
    actor: "review-agent",
  });
}

const projects = `projects:
  LOCAL:
    kinds: { approvals: decide }
  CLOSED:
    kinds: { approvals: off }
  INHERITED:
    kinds: { questions: decide }
`;

const liveGraph =
  base.replace("  deployments: off\n", "  deployments: off\n  graph_items: shadow\n") +
  `graph:
  person: Example Owner
  server: https://graph.example.org
  repository: example/graph
  metrics_project: example-metrics
due:
  graph_item: 24h
`;

test("reads the file and its modification time with per-kind timing defaults", () => {
  const path = writeConfig(base);
  expect(loadConfig(path)).toMatchObject({
    path,
    changed_at: editedAt,
    owner: { email: "owner@example.org", github: "example-owner" },
    model: "provider/model",
    ledger: "dispatch://RECORDS",
    report_to: "dispatch://REPORTS-1",
    kinds: {
      approvals: "decide",
      questions: "shadow",
      code_owner_reviews: "off",
      deployments: "off",
    },
    github: { orgs: [], teams: [], deploy_repositories: [] },
    always_ask: [],
    credentials: { grant_ttl: 604_800_000 },
    sample: 0.1,
    shadow_minimum_answers: {
      approvals: 20,
      questions: 20,
      code_owner_reviews: 10,
      deployments: 10,
    },
    review_at: "03:00Z",
    due: {
      approval: 14_400_000,
      answer: 14_400_000,
      code_owner_review: 21_600_000,
      deployment: 7_200_000,
    },
    projects: {},
  });
});

test("normalizes owner and project YAML settings without losing instructions or principles", () => {
  expect(
    config(
      base +
        `instructions: |-
  Preserve the recorded option.
  Link the evidence.
principles: { path: /var/owner/principles.md }
github:
  orgs: [example]
  teams: [example/reviewers]
  deploy_repositories:
    - example/service
    - repository: example/worker
      preview_artifact: worker-preview
credentials:
  dispatch: OWNER_READ
  github: { example: EXAMPLE_OWNER }
  grant_ttl: 2d
always_ask: ["kind:questions", "a change to a permission boundary"]
sample: 0
shadow_minimum_answers: { questions: 25 }
review_at: "21:15Z"
due: { approval: 90m }
projects:
  LOCAL:
    instructions: Only judge changes already reviewed.
    principles: { document: "dispatch://LOCAL-1/spec" }
    kinds: { questions: decide }
  TEXT:
    instructions: ""
    principles: { text: Keep the service available. }
`
    )
  ).toMatchObject({
    report_to: "dispatch://REPORTS-1",
    instructions: "Preserve the recorded option.\nLink the evidence.",
    principles: { path: "/var/owner/principles.md" },
    github: {
      orgs: ["example"],
      teams: ["example/reviewers"],
      deploy_repositories: [
        "example/service",
        { repository: "example/worker", preview_artifact: "worker-preview" },
      ],
    },
    credentials: {
      dispatch: "OWNER_READ",
      github: { example: "EXAMPLE_OWNER" },
      grant_ttl: 172_800_000,
    },
    always_ask: ["kind:questions", "a change to a permission boundary"],
    sample: 0,
    shadow_minimum_answers: { questions: 25, deployments: 10 },
    review_at: "21:15Z",
    due: { approval: 5_400_000, answer: 14_400_000 },
    projects: {
      LOCAL: {
        instructions: "Only judge changes already reviewed.",
        principles: { document: "dispatch://LOCAL-1/spec" },
        kinds: { questions: "decide" },
      },
      TEXT: { instructions: "", principles: { text: "Keep the service available." } },
    },
  });
  expect(config(base + "credentials: { github: ALL_ORGS }\n").credentials.github).toBe("ALL_ORGS");
});

test.each(["approvals", "questions", "code_owner_reviews", "deployments"])(
  "rejects missing kinds.%s without defaulting its mode",
  (kind) => {
    expect(() => config(base.replace(new RegExp(`^  ${kind}:.*\\n`, "m"), ""))).toThrow(
      `kinds.${kind}`
    );
  }
);

test.each([
  "principles: Keep documentation current.\n",
  "principles: { path: /principles.md, text: Keep documentation current. }\n",
  "projects: { LOCAL: { principles: Keep documentation current. } }\n",
  "principles: { unknown: /principles.md }\n",
])("refuses principles without exactly one source in %j", (line) => {
  expect(() => config(base + line)).toThrow(/principles/);
});

test("reports the YAML syntax error and its line for the file it read", () => {
  const path = writeConfig(base + "github: {\n");
  expect(() => loadConfig(path)).toThrow(ConfigError);
  expect(() => loadConfig(path)).toThrow(path);
  expect(() => loadConfig(path)).toThrow(/line\s+\d+/i);
});

test.each([
  ["sample: 1.1\n", "sample"],
  ["shadow_minimum_answers: { deployments: 1.5 }\n", "shadow_minimum_answers.deployments"],
  ["due: { approval: four hours }\n", "due.approval"],
  ["credentials: { grant_ttl: 0s }\n", "credentials.grant_ttl"],
  ["review_at: 25:00Z\n", "review_at"],
  ["projects: { LOCAL: { kinds: { approvals: on } } }\n", "projects.LOCAL.kinds.approvals"],
])("reports which YAML setting is invalid in %j", (line, field) => {
  expect(() => config(base + line)).toThrow(field);
});

test("the graph reader uses the project ledger only when records is absent", () => {
  expect(config(liveGraph).graph).toMatchObject({
    mode: "shadow",
    declared: true,
    person: "Example Owner",
    ownerEmail: "owner@example.org",
    ownerGithub: "example-owner",
    repository: "example/graph",
    server: "https://graph.example.org",
    recordsProject: "RECORDS",
    verdictDueMs: 86_400_000,
    metricsProject: "example-metrics",
  });
  expect(config(liveGraph + "records: dispatch://GRAPH\n").graph.recordsProject).toBe("GRAPH");
  expect(() => config(liveGraph.replace("dispatch://RECORDS", "/var/owner/records.md"))).toThrow(
    /records/
  );
});

test.each(["/var/owner/records.md", "dispatch://RECORDS-2/artifact/history-md"])(
  "allows the non-project ledger %s with graph mode off",
  (ledger) => {
    const loaded = config(base.replace("dispatch://RECORDS", ledger));
    expect(loaded.ledger).toBe(ledger);
    expect(loaded.graph).toMatchObject({ mode: "off", recordsProject: "" });
  }
);

test("surfaces a graph parser error through the config loader", () => {
  expect(() => config(liveGraph.replace("graph_items: shadow", "graph_items: on"))).toThrow(
    /kinds\.graph_items/
  );
});

const dispatchWriteCredential = "credentials: { dispatch: FIXTURE_WRITER }\n";

function dispatchModeConfig(text = base) {
  return config(text + dispatchWriteCredential);
}

function withWriteGrant(
  records: ProxyEntry[],
  configAt = editedAt,
  grant: Partial<ProxyEntry> = {}
): ProxyEntry[] {
  const session = "proxy-fixture";
  const start = newEntry({ type: "start", kind: "proxy", at: roundAt, session, actor: session });
  const status = newEntry({
    type: "grant_status",
    kind: "proxy",
    at: configAt,
    session,
    actor: session,
    start_id: start.id,
    config_at: configAt,
    write_holds: {},
    write_grants: { FIXTURE_WRITER: "fixture-grant" },
    write_grant_expiries: { FIXTURE_WRITER: null },
    ...grant,
  });
  return [...records, start, status];
}

test("requires a met round and the report answered before the same file was edited", () => {
  const measured = round();
  const receipt = report(measured);
  const history = historicalRound();
  const path = writeConfig(base + dispatchWriteCredential, roundAt);
  const first = loadConfig(path);
  expect(
    effectiveMode(first, withWriteGrant([history, measured, receipt], roundAt), "approvals")
  ).toBe("shadow");
  writeConfig(base + dispatchWriteCredential, editedAt, first.path);
  const loaded = loadConfig(first.path);
  expect(effectiveMode(loaded, withWriteGrant([receipt, history, measured]), "approvals")).toBe(
    "decide"
  );
  expect(effectiveMode(loaded, withWriteGrant([history, measured]), "approvals")).toBe("shadow");
  expect(effectiveMode(loaded, withWriteGrant([history, receipt]), "approvals")).toBe("shadow");
  const sameTime = report(measured, { answered_at: roundAt });
  expect(effectiveMode(loaded, withWriteGrant([history, measured, sameTime]), "approvals")).toBe(
    "decide"
  );
  for (const at of ["2026-05-31T23:00:00.000Z", editedAt, "2026-06-05T00:00:00.000Z"]) {
    const records = [history, measured, report(measured, { answered_at: at })];
    expect(effectiveMode(loaded, withWriteGrant(records), "approvals")).toBe("shadow");
  }
});

test("a qualifying historical round and its own receipt cannot replace a shadow round", () => {
  const history = historicalRound();
  expect(
    effectiveMode(dispatchModeConfig(), withWriteGrant([history, report(history)]), "approvals")
  ).toBe("shadow");
});

test("a met round without a measurement type cannot qualify as shadow", () => {
  const measured = round({ measurement: undefined });
  const records = [historicalRound(), measured, report(measured)];
  expect(effectiveMode(dispatchModeConfig(), withWriteGrant(records), "approvals")).toBe("shadow");
});

test("a shadow round and receipt for the wrong kind cannot qualify", () => {
  const measured = round({ kind: "questions" });
  const records = [historicalRound(), measured, report(measured)];
  expect(effectiveMode(dispatchModeConfig(), withWriteGrant(records), "approvals")).toBe("shadow");
});

test.each(["approvals", "questions"] as const)(
  "%s requires a separate met historical round at owner scope",
  (kind) => {
    const loaded = dispatchModeConfig(base.replace("questions: shadow", "questions: decide"));
    const measured = round({ kind });
    const records = withWriteGrant([measured, report(measured)]);
    expect(effectiveMode(loaded, records, kind)).toBe("shadow");
    for (const history of [
      historicalRound({ kind: kind === "approvals" ? "questions" : "approvals" }),
      historicalRound({ kind, project: "LOCAL" }),
      historicalRound({ kind, state: "unmet" }),
    ]) {
      expect(effectiveMode(loaded, [...records, history], kind)).toBe("shadow");
    }
    const history = historicalRound({ kind, at: "2026-06-03T00:00:00.000Z" });
    expect(effectiveMode(loaded, [...records, history], kind)).toBe("decide");
  }
);

test.each([
  ["approvals", "unmet"],
  ["approvals", "unmeasured"],
  ["questions", "unmet"],
  ["questions", "unmeasured"],
] as const)("%s stays in shadow when the latest historical round is %s", (kind, state) => {
  const loaded = dispatchModeConfig(base.replace("questions: shadow", "questions: decide"));
  const measured = round({ kind });
  const older = historicalRound({ kind });
  const newer = historicalRound({ kind, state, at: "2026-06-03T00:00:00.000Z" });
  expect(
    effectiveMode(loaded, withWriteGrant([newer, measured, older, report(measured)]), kind)
  ).toBe("shadow");
});

test.each([
  ["code_owner_reviews", "review-org", "REVIEW_READER", "REVIEW_WRITER", "DEPLOY_WRITER"],
  ["deployments", "deploy-org", "DEPLOY_READER", "DEPLOY_WRITER", "REVIEW_WRITER"],
] as const)(
  "%s needs current read and write grants for its GitHub scope",
  (kind, org, reader, writer, other) => {
    const loaded = config(
      base.replace(`${kind}: off`, `${kind}: decide`) +
        `github:
  orgs: [review-org]
  deploy_repositories: [deploy-org/service]
credentials:
  github:
    Review-Org: { read: REVIEW_READER, write: REVIEW_WRITER }
    deploy-org: { read: DEPLOY_READER, write: DEPLOY_WRITER }
`
    );
    const measured = round({ kind, owner_answers: 10 });
    const records = [measured, report(measured)];
    const [start, prior] = withWriteGrant([]);
    const checked = {
      ...prior,
      github_project_repositories: { LOCAL: `${org}/service` },
      read_grants: { [reader]: "read-grant" },
      read_grant_expiries: { [reader]: null },
      write_grants: { [writer]: "write-grant" },
      write_grant_expiries: { [writer]: null },
    };
    const stop = newEntry({
      type: "stop",
      kind: "proxy",
      session: start.session,
      actor: start.actor,
      at: editedAt,
    });
    const scope = (status: ProxyEntry) =>
      effectiveMode(loaded, [...records, start, status], kind, "LOCAL");
    expect([
      effectiveMode(loaded, records, kind),
      scope({ ...checked, write_grants: { [other]: "outside-grant" } }),
      scope({ ...checked, write_grant_expiries: { [writer]: roundAt } }),
      scope({ ...checked, read_grants: {} }),
      scope({ ...checked, read_grant_expiries: { [reader]: roundAt } }),
      scope({ ...checked, start_id: "previous-start" }),
      scope({ ...checked, write_holds: { [kind]: "The kind has a write hold" } }),
      scope(checked),
    ]).toEqual(["shadow", "shadow", "shadow", "shadow", "shadow", "shadow", "shadow", "decide"]);
    expect(
      effectiveMode(loaded, [...records, start, checked], kind, "github:outside/service")
    ).toBe("shadow");
    expect(effectiveMode(loaded, [...records, start, checked, stop], kind, "LOCAL")).toBe("shadow");
  }
);

test.each([{ state: "unmet" }, { state: "unmeasured" }, { owner_answers: 19 }])(
  "a newer invalid round %j supersedes the earlier met round",
  (fields) => {
    const earlier = round();
    const later = round({ at: "2026-06-01T12:00:00.000Z", ...fields });
    const result = effectiveModeResult(
      dispatchModeConfig(),
      withWriteGrant([later, report(later), historicalRound(), earlier, report(earlier)]),
      "approvals"
    );
    expect(result.mode).toBe("shadow");
    expect(result.reason).toBeTruthy();
    expect(result).not.toHaveProperty("scope");
  }
);

test("rejects a report about another round, project or kind", () => {
  const measured = round();
  const other = round();
  const history = historicalRound();
  const loaded = dispatchModeConfig();
  for (const receipt of [
    report(other),
    report(measured, { project: "LOCAL" }),
    report(measured, { kind: "questions" }),
  ]) {
    expect(effectiveMode(loaded, withWriteGrant([history, measured, receipt]), "approvals")).toBe(
      "shadow"
    );
  }
});

test("an acknowledgement for a different report cannot qualify the mode key's round", () => {
  const read = "dispatch://LOCAL/artifact/live-deployment-report@v1";
  const loaded = config(
    base +
      `projects: { LOCAL: { kinds: { deployments: decide } } }
github: { deploy_repositories: [example/release] }
credentials: { github: FIXTURE_WRITER }
`
  );
  const measured = round({
    kind: "deployments",
    project: "LOCAL",
    owner_answers: 10,
    report: read,
  });
  const wrongReport = report(measured, {
    report: "dispatch://LOCAL/artifact/previous-deployment-report@v1",
  });
  const grant = {
    github_project_repositories: { LOCAL: "example/release" },
    read_grants: { FIXTURE_WRITER: "fixture-grant" },
    read_grant_expiries: { FIXTURE_WRITER: null },
  };
  expect(
    effectiveMode(
      loaded,
      withWriteGrant([measured, wrongReport], editedAt, grant),
      "deployments",
      "LOCAL"
    )
  ).toBe("shadow");
  expect(
    effectiveMode(
      loaded,
      withWriteGrant([measured, report(measured, { report: read })], editedAt, grant),
      "deployments",
      "LOCAL"
    )
  ).toBe("decide");
});

test("a shadow round and its acknowledgement must identify the report", () => {
  const measured = round({ report: undefined });
  expect(
    effectiveMode(
      dispatchModeConfig(),
      withWriteGrant([historicalRound(), measured, report(measured)]),
      "approvals"
    )
  ).toBe("shadow");
});

test("an explicit decide uses the owner round until a project round exists", () => {
  const owner = round();
  const local = round({ project: "LOCAL", state: "unmet" });
  const loaded = dispatchModeConfig(base + projects);
  const ownerRecords = withWriteGrant([historicalRound(), owner, report(owner)]);
  expect(effectiveModeResult(loaded, ownerRecords, "approvals", "LOCAL")).toStrictEqual({
    mode: "decide",
    scope: "owner",
  });
  expect(effectiveMode(loaded, [...ownerRecords, local, report(local)], "approvals", "LOCAL")).toBe(
    "shadow"
  );
  const localMet = round({ project: "LOCAL" });
  const qualified = [...ownerRecords, localMet, report(localMet)];
  expect(effectiveModeResult(loaded, qualified, "approvals", "LOCAL")).toStrictEqual({
    mode: "decide",
    scope: "project",
  });
  expect(effectiveMode(loaded, ownerRecords, "approvals", "CLOSED")).toBe("off");
});

test("a project round overrides the owner round even when the mode is inherited", () => {
  const owner = round();
  const local = round({ project: "INHERITED", state: "unmet" });
  const loaded = dispatchModeConfig(base + projects);
  const records = withWriteGrant([historicalRound(), local, report(local), owner, report(owner)]);
  expect(effectiveModeResult(loaded, records, "approvals", "INHERITED")).toMatchObject({
    mode: "shadow",
    reason: "Latest shadow round is unmet",
  });
  const localOnly = round({ project: "INHERITED" });
  expect(
    effectiveModeResult(
      loaded,
      withWriteGrant([historicalRound(), localOnly, report(localOnly)]),
      "approvals",
      "INHERITED"
    )
  ).toStrictEqual({ mode: "decide", scope: "project" });
});

test("a met project round can enable its own decide override while the owner is in shadow", () => {
  const local = round({ project: "LOCAL" });
  const loaded = dispatchModeConfig(
    base.replace("approvals: decide", "approvals: shadow") + projects
  );
  const records = withWriteGrant([historicalRound(), local, report(local)]);
  expect(effectiveMode(loaded, records, "approvals", "LOCAL")).toBe("decide");
  expect(effectiveMode(loaded, records, "approvals", "OTHER")).toBe("shadow");
});

test("a project hold caps only that project until its own clear", () => {
  const measured = round();
  const local = round({ project: "LOCAL" });
  const localHold = hold("mode_hold", "2026-06-03T00:00:00.000Z", "LOCAL");
  const loaded = dispatchModeConfig(base + projects);
  const records = withWriteGrant([
    localHold,
    historicalRound(),
    measured,
    report(measured),
    local,
    report(local),
  ]);
  expect(effectiveMode(loaded, records, "approvals", "LOCAL")).toBe("shadow");
  expect(effectiveMode(loaded, records, "approvals", "OTHER")).toBe("decide");
  const localClear = hold("mode_hold_cleared", editedAt, "LOCAL");
  expect(effectiveMode(loaded, [localClear, ...records], "approvals", "LOCAL")).toBe("decide");
});

test("an owner hold caps every decide override and leaves off overrides off", () => {
  const measured = round();
  const local = round({ project: "LOCAL" });
  const ownerHold = hold("mode_hold", "2026-06-03T00:00:00.000Z");
  const localClear = hold("mode_hold_cleared", editedAt, "LOCAL");
  const loaded = dispatchModeConfig(base + projects);
  const records = withWriteGrant([
    historicalRound(),
    measured,
    report(measured),
    local,
    report(local),
    ownerHold,
  ]);
  expect(effectiveMode(loaded, [...records, localClear], "approvals", "LOCAL")).toBe("shadow");
  expect(effectiveMode(loaded, records, "approvals", "OTHER")).toBe("shadow");
  expect(effectiveMode(loaded, records, "approvals", "CLOSED")).toBe("off");
  const ownerClear = hold("mode_hold_cleared", editedAt);
  expect(effectiveMode(loaded, [ownerClear, ...records], "approvals", "LOCAL")).toBe("decide");
});

test("the Dispatch answer time controls the gate when the local receipt clock differs", () => {
  const loaded = dispatchModeConfig();
  const shadow = round();
  const records = withWriteGrant([historicalRound(), shadow]);
  const ask = "dispatch://EXAMPLE-1/ask/01ARZ3NDEKTSV4RRFFQ69G5FAV";
  const lateAnswer = "2026-06-05T00:00:00.000Z";
  const lateReceipt = report(shadow, {
    ask,
    opened_at: roundAt,
    answered_at: answeredAt,
    at: lateAnswer,
  });
  const earlyReceipt = report(shadow, {
    ask,
    opened_at: roundAt,
    answered_at: lateAnswer,
    at: answeredAt,
  });
  const answeredBeforeOpening = report(shadow, {
    ask,
    opened_at: editedAt,
    answered_at: answeredAt,
  });
  expect(effectiveMode(loaded, [...records, lateReceipt], "approvals")).toBe("decide");
  expect(effectiveMode(loaded, [...records, earlyReceipt], "approvals")).toBe("shadow");
  expect(effectiveMode(loaded, [...records, answeredBeforeOpening], "approvals")).toBe("shadow");
  expect(effectiveMode(loaded, records, "approvals")).toBe("shadow");
  expect(effectiveMode(loaded, [...records, lateReceipt, earlyReceipt], "approvals")).toBe(
    "decide"
  );
  expect(effectiveMode(loaded, [...records, earlyReceipt, lateReceipt], "approvals")).toBe(
    "decide"
  );
});

test("a late receipt for an older historical measurement cannot restore decide", () => {
  const loaded = dispatchModeConfig();
  const shadow = round();
  const records = withWriteGrant([shadow, report(shadow)]);
  const older = historicalRound({
    at: "2026-06-07T03:00:00Z",
    measured_at: "2026-06-05T03:00:00.000001Z",
  });
  const newer = historicalRound({
    state: "unmet",
    at: "2026-06-06T03:00:00Z",
    measured_at: "2026-06-05T03:00:00.000002Z",
  });
  expect(effectiveMode(loaded, [...records, older], "approvals")).toBe("decide");
  expect(effectiveMode(loaded, [...records, newer, older], "approvals")).toBe("shadow");
  expect(effectiveMode(loaded, [...records, older, newer], "approvals")).toBe("shadow");
});
