import { expect, test } from "bun:test";
import { join } from "node:path";

const numberJSON = JSON as typeof JSON & {
  rawJSON(text: string): { readonly rawJSON: string };
};

const window = { from: "2026-06-01T19:09:00Z", to: "2026-06-02T01:09:00Z" };
const clockText = "2026-06-02T02:00:00Z";
const equivalentClockText = "2026-06-02T02:00:00.000Z";
const source = {
  observed_at: clockText,
  published_at: clockText,
  version: clockText,
  reason: null,
};

function answer(bounds: typeof window, fileReason = clockText, runID = clockText) {
  return {
    window: bounds,
    total: { sessions: 0, hours: 0 },
    roles: [],
    others: { hosts: [], sessions: 0 },
    cost: {
      usd: 0,
      usd_unknown: null,
      model_calls: 0,
      unpriced: 0,
      uncosted: 0,
      calls_unknown: null,
    },
    per_proof: {
      proofs: 0,
      work_ms: null,
      work_ms_reason: "no proofs",
      usd: null,
      usd_reason: "no proofs",
    },
    delivered: {
      merges: 1,
      proofs: 0,
      proof_changes: 0,
      unknown: 1,
      reason: "a file was unread",
      repositories: ["example/demo"],
      days: [],
      pulls: [
        {
          repo: "example/demo",
          number: 1,
          sha: "commit-one",
          merged_at: bounds.from,
          kind: "unknown",
          changed_paths: [{ path: "Proof.lean", reason: fileReason }],
        },
      ],
      commits: [],
    },
    grades: { measures: [], reason: "no grade listing" },
    record: { run_id: runID, readings: [{ at: bounds.from, step: 1, values: {} }], reason: null },
    sources: {
      sessions: source,
      calls: source,
      merges: { ...source, version: "publication-one" },
      grades: { observed_at: null, version: null, published_at: null, reason: "no grade listing" },
      record: { ...source, published_at: bounds.from, version: bounds.from },
    },
  };
}

function compare(
  dispatch: object,
  prototype: object,
  recordState: "known" | "unavailable" = "known",
  cutoff?: string,
  membership: "proved" | null = "proved",
  gradeState: "known" | "unavailable" = "unavailable"
) {
  const label = "experiment:week-one";
  const include = "sessions" in dispatch || "sessions" in prototype ? "sessions" : null;
  const query = { label, include: include === null ? "numbers" : `numbers,${include}` };
  return replay(labelAnswer(label, dispatch), labelAnswer(label, prototype), query, [
    "--label",
    "experiment:week-one",
    ...(cutoff === undefined ? [] : ["--cutoff", cutoff]),
    ...(include === null ? [] : ["--include", include]),
    "--expect",
    `grades=${gradeState}`,
    "--expect",
    `record=${recordState}`,
    ...(membership === null ? [] : ["--expect", `membership=${membership}`]),
  ]);
}

/** The answer to the read of one label, whose one row holds an item's numbers and its sessions. */
function labelAnswer(label: string, item: object) {
  const { sessions, ...numbers } = item as Record<string, unknown>;
  return {
    items: [
      {
        label,
        experiment: label.slice("experiment:".length),
        issues: 1,
        session_count: 0,
        session_count_unknown: null,
        cache: { state: "live", generation: null, cutoff: null },
        numbers,
        ...(sessions === undefined ? {} : { sessions }),
      },
    ],
    total: 1,
    limit: 50,
    offset: 0,
    window,
  };
}

const path = "/api/v2/activity";

async function replay(
  dispatch: object,
  prototype: object,
  query: Record<string, string>,
  flags: string[]
) {
  const expected = new URLSearchParams({ project: "SBX", by: "experiment", ...window, ...query });
  expected.sort();
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch(request) {
      const url = new URL(request.url);
      url.searchParams.sort();
      if (request.method !== "GET" || url.searchParams.toString() !== expected.toString())
        return new Response(null, { status: 400 });
      if (url.pathname === `/dispatch${path}`) return Response.json(dispatch);
      if (url.pathname === `/prototype${path}`) return Response.json(prototype);
      return new Response(null, { status: 404 });
    },
  });
  try {
    const run = Bun.spawn(
      [
        process.execPath,
        join(import.meta.dir, "experiment-parity.ts"),
        "--dispatch",
        `${server.url}dispatch`,
        "--prototype",
        `${server.url}prototype`,
        "--project",
        "SBX",
        "--from",
        window.from,
        "--to",
        window.to,
        ...flags,
      ],
      { stdout: "pipe", stderr: "pipe" }
    );
    const [exitCode, stdout, stderr] = await Promise.all([
      run.exited,
      new Response(run.stdout).text(),
      new Response(run.stderr).text(),
    ]);
    return { exitCode, stdout, stderr };
  } finally {
    server.stop(true);
  }
}

test("parity rejects two answers that agree on a rounded window", async () => {
  const rounded = answer({ from: "2026-06-01T19:00:00Z", to: "2026-06-02T01:00:00Z" });
  const result = await compare(rounded, rounded);
  expect(result.exitCode).toBe(1);
  expect(result.stdout).toContain("Dispatch's /window/from");
  expect(result.stdout).toContain("the prototype's /window/to");
});

test("parity reads offset timestamps as the requested instants", async () => {
  const dispatch = answer(window);
  const prototype = answer({ from: "2026-06-01T14:09:00-05:00", to: "2026-06-02T02:09:00+01:00" });
  prototype.sources.calls = {
    ...prototype.sources.calls,
    version: "2026-06-01t21:00:00.0000000000-05:00",
    published_at: "2026-06-02t02:00:00z",
  };
  const result = await compare(dispatch, prototype);
  expect(result.exitCode).toBe(0);
  expect(result.stderr).toBe("");
});

test("parity compares no item when an answer holds no row for the label", async () => {
  const label = "experiment:week-one";
  const query = { label, include: "numbers" };
  const flags = [
    "--label",
    label,
    ...["grades=unavailable", "record=known", "membership=proved"].flatMap((state) => [
      "--expect",
      state,
    ]),
  ];
  const listed = labelAnswer(label, answer(window));
  const matched = await replay(listed, listed, query, flags);
  expect(matched.exitCode).toBe(0);

  const otherLabel = labelAnswer("experiment:week-two", answer(window));
  for (const dispatch of [{ ...listed, items: [], total: 0 }, otherLabel]) {
    const result = await replay(dispatch, listed, query, flags);
    expect(result.exitCode).toBe(2);
    expect(result.stdout).toContain(`Dispatch's /items holds ${dispatch.items.length} rows`);
    expect(result.stderr).toContain("an answer holds no row for the label");
  }
});

test("parity compares payload under independently published session and call versions", async () => {
  const dispatch = answer(window);
  const prototype = answer(window);
  prototype.sources.sessions = {
    ...source,
    version: "2026-06-02T03:00:00Z",
    published_at: "2026-06-02T03:00:00Z",
  };
  prototype.sources.calls = {
    ...source,
    version: "2026-06-02T01:30:00Z",
    published_at: "2026-06-02T01:30:00Z",
  };
  const result = await compare(dispatch, prototype);
  expect(result.exitCode).toBe(0);
  expect(result.stdout).toContain("verdict sessions EQUAL:");
  expect(result.stdout).toContain("verdict calls EQUAL:");

  prototype.cost.model_calls = 1;
  const changed = await compare(dispatch, prototype);
  expect(changed.exitCode).toBe(1);
  expect(changed.stdout).toContain("/cost/model_calls: Dispatch 0, prototype 1");
});

test.each([
  ["2026-06-01T22:00:00.000000001-04:00", 0, "verdict calls EQUAL:"],
  ["2026-06-01T22:00:00-04:00", 2, "verdict calls UNKNOWN:"],
] as const)(
  "parity checks one call publication against cutoff %s",
  async (cutoff, code, verdict) => {
    const prototype = answer(window);
    prototype.sources.calls = {
      ...source,
      version: "2026-06-02T02:00:00.000000001Z",
      published_at: "2026-06-02T02:00:00.000000001Z",
    };
    const result = await compare(answer(window), prototype, "known", cutoff);
    expect(result.exitCode).toBe(code);
    expect(result.stdout).toContain(verdict);
    expect(result.stdout).toContain("verdict sessions EQUAL:");
    if (code === 2) {
      expect(result.stdout).toContain("the prototype's sources.calls.version");
      expect(result.stdout).toContain("after cutoff");
      expect(result.stdout).toContain("verdict per_proof UNKNOWN:");
    }
  }
);

test("parity rejects a future session publication even when both answers name it", async () => {
  const later = {
    ...source,
    version: "9999-01-01T00:00:00Z",
    published_at: "9999-01-01T00:00:00Z",
  };
  const reply = answer(window);
  reply.sources.sessions = later;
  const result = await compare(reply, reply);
  expect(result.exitCode).toBe(2);
  expect(result.stdout).toContain("verdict sessions UNKNOWN:");
  expect(result.stdout).toContain("after cutoff");
  expect(result.stdout).toContain("verdict calls EQUAL:");
});

test("parity requires a call publication when a call count is zero", async () => {
  const known = answer(window);
  const prototype = {
    ...known,
    sources: { ...known.sources, calls: { ...source, version: null, published_at: null } },
  };
  const result = await compare(known, prototype);
  expect(result.exitCode).toBe(2);
  expect(result.stdout).toContain("verdict calls UNKNOWN:");
  expect(result.stdout).toContain(
    "the prototype's sources.calls.version is null with known numbers"
  );
  expect(result.stdout).toContain("verdict sessions EQUAL:");
});

test("parity accepts a null call marker for unavailable numbers and reports the refusal", async () => {
  const base = answer(window);
  const unavailable = {
    ...base,
    cost: {
      usd: null,
      usd_unknown: "store refused the calls read",
      model_calls: null,
      unpriced: null,
      uncosted: null,
      calls_unknown: "store refused the calls read",
    },
    sources: {
      ...base.sources,
      calls: {
        ...source,
        version: null,
        published_at: null,
        reason: "store refused the calls read",
      },
    },
  };
  const result = await compare(base, unavailable);
  expect(result.exitCode).toBe(2);
  expect(result.stdout).toContain("verdict calls UNKNOWN:");
  expect(result.stdout).toContain("store refused the calls read");
  expect(result.stdout).not.toContain("sources.calls.version");
  expect(result.stdout).not.toContain("sources.calls.published_at");
  expect(result.stdout).toContain("verdict sessions EQUAL:");
});

test("parity compares changed-path reasons and run IDs as text even when they look like times", async () => {
  const result = await compare(
    answer(window),
    answer(window, equivalentClockText, equivalentClockText)
  );
  expect(result.exitCode).toBe(1);
  expect(result.stdout).toContain("/delivered/pulls/0/changed_paths/0/reason");
  expect(result.stdout).toContain("/record/run_id");
});

test.each(["without publication times", "with publication times"])(
  "parity reports shared payload omission %s as unknown",
  async (publication) => {
    function metadataOnly() {
      const { window: bounds, grades, record, sources } = answer(window);
      if (publication === "without publication times") {
        const { published_at: _publishedAt, ...cutoff } = source;
        return {
          window: bounds,
          grades,
          record,
          sources: {
            ...sources,
            sessions: cutoff,
            calls: cutoff,
            merges: { ...cutoff, version: "publication-one" },
          },
        };
      }
      return { window: bounds, grades, record, sources };
    }

    const result = await compare(metadataOnly(), metadataOnly());
    expect(result.exitCode).toBe(2);
    for (const verdict of ["sessions", "calls", "merges", "per_proof"]) {
      expect(result.stdout).toContain(`verdict ${verdict} UNKNOWN:`);
    }
  }
);

test("parity reports empty objects and bare lists as unknown payloads", async () => {
  function emptyPayload() {
    return {
      ...answer(window),
      total: {},
      roles: [],
      others: {},
      cost: {},
      delivered: {},
      per_proof: {},
    };
  }
  const result = await compare(emptyPayload(), emptyPayload());
  expect(result.exitCode).toBe(2);
  for (const verdict of ["sessions", "calls", "merges", "per_proof"]) {
    expect(result.stdout).toContain(`verdict ${verdict} UNKNOWN:`);
  }
});

test("parity reports a payload omitted by one server as different", async () => {
  const { delivered: _delivered, ...prototype } = answer(window);
  const result = await compare(answer(window), prototype);
  expect(result.exitCode).toBe(1);
  expect(result.stdout).toContain("verdict merges DIFFERENT:");
  expect(result.stdout).toContain("/delivered/merges: Dispatch 1, prototype <absent>");
});

test("parity reports missing role and session call reasons under calls", async () => {
  const unpublished = { model_calls: null, unpriced: null };
  const explained = { ...unpublished, calls_unknown: "no published hour" };
  const dispatch = {
    ...answer(window),
    roles: [{ role: "builder", ...explained, top: [{ ...earlySession, ...explained }] }],
    sessions: [{ ...earlySession, ...explained }],
    others: { hosts: ["box-z"], sessions: 0 },
  };
  const prototype = {
    ...answer(window),
    roles: [{ role: "builder", ...unpublished, top: [{ ...earlySession, ...unpublished }] }],
    sessions: [{ ...earlySession, ...unpublished }],
    others: { hosts: ["box-z"], sessions: 0 },
  };
  const result = await compare(dispatch, prototype);
  expect(result.exitCode).toBe(1);
  expect(result.stdout).toContain("verdict sessions EQUAL:");
  expect(result.stdout).toContain("verdict calls DIFFERENT:");
  for (const path of ["/roles/0", "/roles/0/top/0", "/sessions/0"]) {
    expect(result.stdout).toContain(
      `${path}/calls_unknown: Dispatch "no published hour", prototype <absent>`
    );
  }
});

test("parity reports omitted per-proof payload as unknown with the three sources equal", async () => {
  const { per_proof: _dispatch, ...dispatch } = answer(window);
  const { per_proof: _prototype, ...prototype } = answer(window);
  const result = await compare(dispatch, prototype);
  expect(result.exitCode).toBe(2);
  expect(result.stdout).toContain("verdict per_proof UNKNOWN:");
  for (const verdict of ["sessions", "calls", "merges"]) {
    expect(result.stdout).toContain(`verdict ${verdict} EQUAL:`);
  }
});

test("parity compares zero values and empty lists in populated payloads", async () => {
  function zeroAnswer() {
    return {
      ...answer(window),
      delivered: {
        merges: 0,
        proofs: 0,
        proof_changes: 0,
        unknown: 0,
        reason: null,
        repositories: [],
        days: [],
        pulls: [],
        commits: [],
      },
    };
  }
  const result = await compare(zeroAnswer(), zeroAnswer());
  expect(result.exitCode).toBe(0);
  expect(result.stdout).toContain("PASS experiment-parity: 7 verdicts EQUAL");
});

test.each([
  ["missing publication", "calls", { published_at: undefined }, "published_at"],
  ["invalid publication", "calls", { published_at: "not-a-time" }, "published_at"],
  ["contradictory publication", "calls", { published_at: window.to }, "published_at"],
  ["invalid timed version", "sessions", { version: "not-a-time" }, "version"],
  ["lossy timed version", "sessions", { version: "2026-06-02T02:00:00.0000000001Z" }, "version"],
  [
    "normalized invalid clock",
    "calls",
    { version: "2026-06-01T24:00:00Z", published_at: "2026-06-02T00:00:00Z" },
    "version",
  ],
  [
    "normalized invalid calendar date",
    "calls",
    { version: "2026-02-30T02:00:00Z", published_at: "2026-03-02T02:00:00Z" },
    "version",
  ],
  ["empty opaque version", "merges", { version: "" }, "version"],
] as const)("parity withholds %s even when both payloads agree", async (_, name, bad, member) => {
  const base = answer(window);
  const malformed = {
    ...base,
    sources: { ...base.sources, [name]: { ...base.sources[name], ...bad } },
  };
  const result = await compare(malformed, malformed);
  expect(result.exitCode).toBe(2);
  expect(result.stdout).toContain(`verdict ${name} UNKNOWN:`);
  expect(result.stdout).toContain(`sources.${name}.${member}`);
  expect(result.stdout).toContain("verdict per_proof UNKNOWN: needs sessions, calls and merges");
  for (const other of ["sessions", "calls", "merges"].filter((source) => source !== name)) {
    expect(result.stdout).toContain(`verdict ${other} EQUAL:`);
  }
});

test("parity keeps mismatched cutoffs unknown with both payloads populated", async () => {
  const prototype = answer(window);
  prototype.sources.merges.version = "publication-two";
  const result = await compare(answer(window), prototype);
  expect(result.exitCode).toBe(2);
  expect(result.stdout).toContain("verdict merges UNKNOWN: sources.merges.version differs");
  expect(result.stdout).toContain("verdict per_proof UNKNOWN: needs sessions, calls and merges");
});

test("parity keeps calls comparable when the held view cannot establish duration", async () => {
  const base = answer(window);
  const held = {
    ...base,
    sources: {
      ...base.sources,
      sessions: { ...base.sources.sessions, reason: "source_precision" },
    },
    total: { ...base.total, open_ms: null, open_ms_unknown: "source_precision" },
  };
  const exact = { ...base, total: { ...base.total, open_ms: 0.000001, open_ms_unknown: null } };
  const unavailable = await compare(held, exact);
  expect(unavailable.exitCode).toBe(2);
  expect(unavailable.stdout).toContain("verdict sessions UNKNOWN:");
  expect(unavailable.stdout).toContain("source_precision");
  expect(unavailable.stdout).toContain("verdict calls EQUAL:");

  const changed = await compare(held, { ...exact, cost: { ...exact.cost, model_calls: 1 } });
  expect(changed.exitCode).toBe(1);
  expect(changed.stdout).toContain("verdict calls DIFFERENT:");
  expect(changed.stdout).toContain("/cost/model_calls: Dispatch 0, prototype 1");
});

test("parity checks the overlap notice beside known time even when the source is unknown", async () => {
  const reason = "time also tied to an issue not proved to be in the project is left out";
  const base = answer(window);
  const held = {
    ...base,
    total: { ...base.total, open_ms: 1500, open_ms_unknown: reason },
    sources: {
      ...base.sources,
      sessions: { ...base.sources.sessions, reason: "the read was incomplete" },
    },
  };
  expect((await compare(held, held)).exitCode).toBe(2);
  const leaked = {
    ...held,
    total: { ...held.total, open_ms_unknown: `${reason} (HIDDEN-1)` },
  };
  const changed = await compare(leaked, leaked);
  expect(changed.exitCode).toBe(1);
  expect(changed.stdout).toContain("verdict sessions DIFFERENT:");
  expect(changed.stdout).toContain("/total/open_ms_unknown");
  const absent = { ...held, total: { ...held.total, open_ms_unknown: undefined } };
  const missing = await compare(absent, absent);
  expect(missing.exitCode).toBe(1);
  expect(missing.stdout).toContain("/total/open_ms_unknown");
});

const membershipReason =
  "the store does not yet show whether its records of which sessions belong to the experiment are complete, so a sum over its sessions could leave some out";

function withheldAnswer(side: "dispatch" | "prototype", reason = membershipReason) {
  const partsUnknown = [
    "work",
    "model_work",
    "failed_request_in_model",
    "waiting",
    "stalled",
    "interrupted",
    "outside_classifier",
    "residual_gap",
    "unknown",
    "build_wait",
    "ci_wait",
    "merge_queue_wait",
    "person_wait",
    "refused_model_call",
    "failed_model_request",
    "agent_wait",
    "command_wait",
    "idle",
    "interrupted_other",
    "cause_unknown",
  ].map((part) => ({
    part,
    reason:
      part === "build_wait"
        ? "the source has no build wait records"
        : side === "dispatch" && (part === "model_work" || part === "failed_request_in_model")
          ? "session hours give no model time net of failed requests"
          : reason,
  }));
  const tools = {
    tools: [],
    tools_unknown: reason,
    tools_work_unknown: side === "dispatch" ? "session hours give no tool work by class" : null,
  };
  const scope = {
    sessions: null,
    sessions_unknown: reason,
    hours: null,
    hours_unknown: reason,
    unmeasured: null,
    parts: Object.fromEntries(partsUnknown.map(({ part }) => [part, null])),
    parts_unknown: partsUnknown,
    parts_may_include: [],
    ...tools,
  };
  const cost = {
    usd: null,
    usd_unknown: reason,
    model_calls: null,
    unpriced: null,
    calls_unknown: reason,
  };
  return {
    ...answer(window),
    total: { ...scope, open_ms: null, open_ms_unknown: reason },
    roles: [
      {
        ...scope,
        ...cost,
        role: "builder",
        sessions_unknown: { reason: "membership_not_proved", detail: reason },
        states: {},
        top: [],
        top_unknown: reason,
      },
    ],
    sessions: [
      { host: "box-1", session_id: "session-one", role: "builder", issue_key: "SBX-1", hours: 1 },
    ],
    cost: { ...cost, uncosted: null },
    others: {
      hosts: ["box-1"],
      sessions: null,
      sessions_unknown: reason,
      usd: null,
      usd_unknown: reason,
      ...tools,
    },
  };
}

function compareWithholding(
  dispatch: object,
  prototype: object,
  recordState: "known" | "unavailable" = "known"
) {
  return compare(dispatch, prototype, recordState, undefined, null);
}

test("parity rejects the same membership-dependent count on both servers without a reason signal", async () => {
  const base = withheldAnswer("dispatch", "the session publication could not be read");
  const leaked = {
    ...base,
    roles: [],
    total: { ...base.total, sessions: 3, sessions_unknown: null },
  };
  const result = await compareWithholding(leaked, leaked);
  expect(result.exitCode).toBe(1);
  expect(result.stdout).toContain("verdict sessions DIFFERENT:");
  expect(result.stdout).toContain("Dispatch's /total/sessions is 3");
  expect(result.stdout).toContain("the prototype's /total/sessions is 3");
});

test.each(["Dispatch", "the prototype"] as const)(
  "parity applies the membership reason from %s to both answers",
  async (side) => {
    const known = answer(window);
    const result =
      side === "Dispatch"
        ? await compare(withheldAnswer("dispatch"), known)
        : await compare(known, withheldAnswer("prototype"));
    const leaker = side === "Dispatch" ? "the prototype" : "Dispatch";
    expect(result.exitCode).toBe(1);
    expect(result.stdout).toContain(`verdict sessions DIFFERENT: ${leaker}'s /total/sessions is 0`);
  }
);

test("parity reports membership leaks even when the sources fail cutoff checks", async () => {
  const dispatch = withheldAnswer("dispatch");
  const prototype = withheldAnswer("prototype");
  const held = { ...source, reason: "the publication cutoff is not established" };
  const result = await compareWithholding(
    { ...dispatch, sources: { ...dispatch.sources, calls: held, sessions: held } },
    {
      ...prototype,
      total: { ...prototype.total, open_ms: 500 },
      cost: { ...prototype.cost, usd: 20 },
      sources: { ...prototype.sources, calls: held, sessions: held },
    }
  );
  expect(result.exitCode).toBe(1);
  expect(result.stdout).toMatch(
    /verdict sessions DIFFERENT:.*the prototype's \/total\/open_ms is 500/
  );
  expect(result.stdout).toMatch(/verdict calls DIFFERENT:.*the prototype's \/cost\/usd is 20/);
});

test("parity rejects a membership-dependent quotient while merges are unknown", async () => {
  const dispatch = withheldAnswer("dispatch");
  const prototype = withheldAnswer("prototype");
  const perProof = {
    proofs: 2,
    work_ms: null,
    work_ms_reason: membershipReason,
    usd: null,
    usd_reason: membershipReason,
  };
  const result = await compareWithholding(
    { ...dispatch, delivered: { ...dispatch.delivered, proofs: 2 }, per_proof: perProof },
    {
      ...prototype,
      delivered: { ...prototype.delivered, proofs: 2 },
      per_proof: { ...perProof, work_ms: 10, work_ms_reason: null },
      sources: {
        ...prototype.sources,
        merges: { ...prototype.sources.merges, reason: "no common merge publication" },
      },
    }
  );
  expect(result.exitCode).toBe(1);
  expect(result.stdout).toContain("verdict merges UNKNOWN:");
  expect(result.stdout).toMatch(
    /verdict per_proof DIFFERENT:.*the prototype's \/per_proof\/work_ms is 10/
  );
});

test("parity reports missing withholding reasons on both servers even without any numbers", async () => {
  function withoutNumbers(side: "dispatch" | "prototype") {
    const base = withheldAnswer(side);
    return {
      ...base,
      roles: base.roles.map((role) => ({ ...role, top_unknown: null })),
      sessions: [],
      delivered: {
        ...base.delivered,
        merges: null,
        proofs: null,
        proof_changes: null,
        unknown: null,
        pulls: [],
      },
      per_proof: {
        proofs: null,
        work_ms: null,
        work_ms_reason: "the merge read failed",
        usd: null,
        usd_reason: "the merge read failed",
      },
      record: null,
      sources: {
        ...base.sources,
        record: { ...source, version: null, published_at: null, reason: "no record" },
      },
    };
  }
  const result = await compareWithholding(
    withoutNumbers("dispatch"),
    withoutNumbers("prototype"),
    "unavailable"
  );
  expect(result.exitCode).toBe(1);
  expect(result.stdout).toContain("verdict sessions DIFFERENT:");
  expect(result.stdout).toContain("Dispatch's /roles/0/top_unknown");
  expect(result.stdout).toContain("the prototype's /roles/0/top_unknown");
});

test("parity rejects a malformed role session reason even when both sides send it", async () => {
  function malformedDetail(side: "dispatch" | "prototype") {
    const base = withheldAnswer(side);
    return {
      ...base,
      roles: base.roles.map((role) => ({
        ...role,
        sessions_unknown: { ...role.sessions_unknown, detail: 1 },
      })),
    };
  }
  const result = await compareWithholding(
    malformedDetail("dispatch"),
    malformedDetail("prototype")
  );
  expect(result.exitCode).toBe(1);
  expect(result.stdout).toMatch(
    /verdict sessions DIFFERENT:.*\/roles\/0\/sessions_unknown\/detail/
  );
});

test("parity accepts membership withholding with different prose and independent proof reasons", async () => {
  const result = await compareWithholding(
    withheldAnswer("dispatch"),
    withheldAnswer("prototype", `${membershipReason}. box-1 has no committed load.`)
  );
  expect(result.exitCode).toBe(2);
  expect(result.stdout).toContain("verdict sessions UNKNOWN:");
  expect(result.stdout).toContain("verdict calls EQUAL:");
  expect(result.stdout).toContain("verdict merges EQUAL:");
  expect(result.stdout).toContain("verdict per_proof UNKNOWN:");
  expect(result.stdout).not.toContain("DIFFERENT:");
});

const earlySession = {
  host: "box-z",
  session_id: "session-a",
  issue_key: "SBX-1",
  role: "builder",
};
const lateSession = { host: "box-a", session_id: "session-z", issue_key: "SBX-2", role: "builder" };
const repeatedId = { ...lateSession, host: "box-z", issue_key: "SBX-3" };

function sessionsAnswer(sessions = [earlySession, lateSession, repeatedId]) {
  const base = answer(window);
  return { ...base, sessions, others: { ...base.others, hosts: ["box-a", "box-z"] } };
}

function withUnknownSessions(base: ReturnType<typeof sessionsAnswer>) {
  return {
    ...base,
    sources: { ...base.sources, sessions: { ...source, reason: "a session page was unavailable" } },
  };
}

test("parity compares unranked sessions by host and session ID across different row orders", async () => {
  const dispatch = sessionsAnswer();
  const prototype = sessionsAnswer([lateSession, repeatedId, earlySession]);
  const result = await compare(dispatch, prototype, "known", clockText);
  expect(result.exitCode).toBe(0);
  expect(result.stdout).toContain("verdict sessions EQUAL:");
});

test.each([
  ["removed session", [earlySession, lateSession]],
  ["changed host", [{ ...earlySession, host: "box-a" }, lateSession, repeatedId]],
] as const)("parity detects a one-sided %s at a matching cutoff", async (_name, sessions) => {
  const result = await compare(sessionsAnswer(), sessionsAnswer([...sessions]), "known", clockText);
  expect(result.exitCode).toBe(1);
  expect(result.stdout).toContain("verdict sessions DIFFERENT:");
  expect(result.stdout).toMatch(/\/sessions\/\d+\/(host|session_id):/);
});

test("parity keeps rank order significant", async () => {
  const base = sessionsAnswer();
  const dispatch = { ...base, roles: [{ role: "builder", top: [earlySession, lateSession] }] };
  const prototype = { ...base, roles: [{ role: "builder", top: [lateSession, earlySession] }] };
  const result = await compare(dispatch, prototype, "known", clockText);
  expect(result.exitCode).toBe(1);
  expect(result.stdout).toContain("/roles/0/top/0/host:");
});

test("parity rejects duplicate session identities even when both sources are unknown", async () => {
  const duplicate = withUnknownSessions(
    sessionsAnswer([earlySession, { ...earlySession, issue_key: "SBX-2" }])
  );
  const result = await compare(duplicate, duplicate, "known", clockText);
  expect(result.exitCode).toBe(1);
  expect(result.stdout).toMatch(/verdict sessions DIFFERENT:.*duplicate.*box-z.*session-a/);
});

test.each(["issue_key", "role"] as const)(
  "parity rejects an omitted session %s even when the source is unknown",
  async (field) => {
    const base = withUnknownSessions(sessionsAnswer());
    const prototype = {
      ...base,
      sessions: [{ ...earlySession, [field]: undefined }, lateSession, repeatedId],
    };
    const result = await compare(base, prototype, "known", clockText);
    expect(result.exitCode).toBe(1);
    expect(result.stdout).toMatch(
      new RegExp(`verdict sessions DIFFERENT:.*the prototype.*\\/sessions\\/0\\/${field}`)
    );
  }
);

test("parity rejects a published session host absent from its own other-issue host list", async () => {
  const base = withUnknownSessions(sessionsAnswer());
  const prototype = { ...base, others: { ...base.others, hosts: ["box-a"] } };
  const result = await compare(base, prototype, "known", clockText);
  expect(result.exitCode).toBe(1);
  expect(result.stdout).toMatch(
    /verdict sessions DIFFERENT:.*the prototype.*\/others\/hosts.*box-z/
  );
});

test.each([null, 3])(
  "parity rejects a per-proof divisor of %j when two proofs are known",
  async (proofs) => {
    const base = answer(window);
    const dispatch = {
      ...base,
      delivered: { ...base.delivered, proofs: 2 },
      per_proof: { ...base.per_proof, proofs: 2 },
      sources: {
        ...base.sources,
        merges: { ...base.sources.merges, reason: "no common merge publication" },
      },
    };
    const result = await compare(
      dispatch,
      { ...dispatch, per_proof: { ...dispatch.per_proof, proofs } },
      "known",
      clockText
    );
    expect(result.exitCode).toBe(1);
    expect(result.stdout).toContain("verdict merges UNKNOWN:");
    expect(result.stdout).toMatch(
      /verdict per_proof DIFFERENT:.*the prototype.*\/per_proof\/proofs.*\/delivered\/proofs/
    );
  }
);

test.each([undefined, null, " "])(
  "parity rejects a missing open-time reason of %j even when the source is unknown",
  async (reason) => {
    const base = withUnknownSessions(sessionsAnswer());
    const held = {
      ...base,
      sessions: [
        {
          ...earlySession,
          open_ms: null,
          open_ms_unknown: "the held measurements were unavailable",
        },
        lateSession,
        repeatedId,
      ],
    };
    const prototype = {
      ...held,
      sessions: [{ ...held.sessions[0], open_ms_unknown: reason }, lateSession, repeatedId],
    };
    const result = await compare(held, prototype, "known", clockText);
    expect(result.exitCode).toBe(1);
    expect(result.stdout).toMatch(
      /verdict sessions DIFFERENT:.*the prototype.*\/sessions\/0\/open_ms_unknown/
    );
  }
);

test("parity distinguishes one nanosecond from two", async () => {
  const base = answer(window);
  const one = { ...base, total: { ...base.total, open_ms: 0.000001, open_ms_unknown: null } };
  const two = { ...base, total: { ...base.total, open_ms: 0.000002, open_ms_unknown: null } };
  const result = await compare(one, two);
  expect(result.exitCode).toBe(1);
  expect(result.stdout).toContain("verdict sessions DIFFERENT:");
  expect(result.stdout).toContain("/total/open_ms:");
});

test("parity distinguishes a half micro-dollar rounded away from zero from one rounded down", async () => {
  const base = answer(window);
  const away = { ...base, cost: { ...base.cost, usd: 0.000003 } };
  const down = { ...base, cost: { ...base.cost, usd: 0.000002 } };
  const different = await compare(away, down);
  expect(different.exitCode).toBe(1);
  expect(different.stdout).toContain("verdict calls DIFFERENT:");
  expect(different.stdout).toContain("/cost/usd: Dispatch 0.000003, prototype 0.000002");
  const same = await compare(away, { ...base, cost: { ...base.cost, usd: 0.000003 } });
  expect(same.exitCode).toBe(0);
  expect(same.stdout).toContain("verdict calls EQUAL:");
});

/** A role of equal work as each side sends it: Dispatch's model parts are null beside their reason. */
function roleOfWork(side: "dispatch" | "prototype", role: string) {
  const reason = "session hours give no model time net of failed requests";
  const modelParts = ["model_work", "failed_request_in_model"];
  return side === "dispatch"
    ? {
        role,
        parts: { work: 5, model_work: null, failed_request_in_model: null },
        parts_unknown: modelParts.map((part) => ({ part, reason })),
        parts_may_include: [],
      }
    : {
        role,
        parts: { work: 5, model_work: 5, failed_request_in_model: 0 },
        parts_unknown: [],
        parts_may_include: [],
      };
}

test("parity keeps the order of roles with equal work significant", async () => {
  const base = answer(window);
  const byName = (side: "dispatch" | "prototype") => [
    roleOfWork(side, "alpha"),
    roleOfWork(side, "beta"),
  ];
  const dispatch = { ...base, roles: byName("dispatch") };
  const same = await compare(dispatch, { ...base, roles: byName("prototype") });
  expect(same.exitCode).toBe(0);
  expect(same.stdout).toContain("verdict sessions EQUAL:");
  const reversed = await compare(dispatch, { ...base, roles: byName("prototype").reverse() });
  expect(reversed.exitCode).toBe(1);
  expect(reversed.stdout).toContain("verdict sessions DIFFERENT:");
  expect(reversed.stdout).toContain('/roles/0/role: Dispatch "alpha", prototype "beta"');
});

test.each([0, null])("parity checks a prototype tool work value of %j", async (workMS) => {
  const dispatch = answer(window);
  const prototype = answer(window);
  const tool = { class: "edit", ms: 0, starts: 0 };
  const result = await compare(
    {
      ...dispatch,
      total: {
        ...dispatch.total,
        tools: [{ ...tool, work_ms: null }],
        tools_work_unknown: "session hours give no tool work by class",
      },
    },
    {
      ...prototype,
      total: {
        ...prototype.total,
        tools: [{ ...tool, work_ms: workMS }],
        tools_work_unknown: workMS === null ? "no allocation" : null,
      },
    }
  );
  if (workMS === null) {
    expect(result.exitCode).toBe(2);
    expect(result.stdout).toContain("verdict sessions UNKNOWN:");
    expect(result.stdout).toContain("no allocation");
    expect(result.stdout).toContain("verdict per_proof UNKNOWN:");
  } else {
    expect(result.exitCode).toBe(0);
    expect(result.stdout).toContain("verdict sessions EQUAL:");
  }
});

function answerWithStep(step: string) {
  const response = answer(window);
  return {
    ...response,
    record: {
      ...response.record,
      readings: [{ at: window.from, step: numberJSON.rawJSON(step), values: {} }],
    },
  };
}

test.each(["9007199254740993", "9007199254740994"])(
  "parity distinguishes an int64 step of 9007199254740992 from %s",
  async (step) => {
    const result = await compare(answerWithStep("9007199254740992"), answerWithStep(step));
    expect(result.exitCode).toBe(1);
    expect(result.stdout).toContain(
      `/record/readings/0/step: Dispatch 9007199254740992, prototype ${step}`
    );
  }
);

test("parity compares equivalent spellings of a JSON number exactly", async () => {
  const result = await compare(
    answerWithStep("9007199254740993"),
    answerWithStep("9.007199254740993e15")
  );
  expect(result.exitCode).toBe(0);
  expect(result.stdout).toContain("verdict record EQUAL:");
});

function answerWithUnavailableMeasures(secondReason: string | null) {
  return {
    ...answer(window),
    grades: {
      measures: [
        {
          measure: "first",
          coverage: [],
          before: null,
          runs: null,
          added: null,
          reason: "missing listing",
        },
        {
          measure: "second",
          coverage: [],
          before: null,
          runs: null,
          added: null,
          reason: secondReason,
        },
      ],
      reason: null,
    },
  };
}

test("parity accepts a reason on each unavailable grade measure", async () => {
  const result = await compare(
    answerWithUnavailableMeasures("missing baseline and listing"),
    answerWithUnavailableMeasures("no grade listing")
  );
  expect(result.exitCode).toBe(0);
  expect(result.stdout).toContain("verdict grades EQUAL: unavailable on both servers");
});

test.each([null, "  "])(
  "parity rejects an unavailable grade measure with reason %j",
  async (reason) => {
    const result = await compare(
      answerWithUnavailableMeasures(reason),
      answerWithUnavailableMeasures(reason)
    );
    expect(result.exitCode).toBe(1);
    expect(result.stdout).toContain("verdict grades DIFFERENT:");
    expect(result.stdout).toContain("/grades/measures/1/reason");
  }
);

test("parity rejects a blank reason beside a null grade count", async () => {
  const withMeasures = answerWithUnavailableMeasures("no grade listing");
  const response = {
    ...withMeasures,
    grades: {
      ...withMeasures.grades,
      measures: [
        {
          ...withMeasures.grades.measures[0],
          before: {
            build_functions: null,
            build_proofs: null,
            build_links: null,
            points: null,
            reason: "  ",
          },
        },
      ],
    },
  };
  const result = await compare(response, response);
  expect(result.exitCode).toBe(1);
  expect(result.stdout).toContain("verdict grades DIFFERENT:");
  expect(result.stdout).toContain("/grades/measures/0/before/reason");
});

function answerWithUnavailableRecord(reason: string | null) {
  const response = answer(window);
  return {
    ...response,
    record: null,
    sources: {
      ...response.sources,
      record: { observed_at: null, published_at: null, version: null, reason },
    },
  };
}

test.each([null, "", "  "])(
  "parity rejects an unavailable record with reason %j",
  async (reason) => {
    const response = answerWithUnavailableRecord(reason);
    const result = await compare(response, response, "unavailable");
    expect(result.exitCode).toBe(1);
    expect(result.stdout).toContain("verdict record DIFFERENT:");
    expect(result.stdout).toContain("sources.record.reason");
  }
);

test("parity accepts unavailable records that each give a reason", async () => {
  const result = await compare(
    answerWithUnavailableRecord("the experiment has no measurements"),
    answerWithUnavailableRecord("no readings in the window"),
    "unavailable"
  );
  expect(result.exitCode).toBe(0);
  expect(result.stdout).toContain("verdict record EQUAL: unavailable on both servers");
});

test.each(["sessions_unknown", "usd_unknown", "tools_unknown"] as const)(
  "parity rejects the no-host claim in others.%s while membership is unproved",
  async (field) => {
    const dispatch = withheldAnswer("dispatch");
    const prototype = withheldAnswer("prototype");
    dispatch.sessions = [];
    prototype.sessions = [];
    dispatch.others = {
      ...dispatch.others,
      hosts: [],
      [field]: "the experiment has no tied session in the window, so it has no known host",
    };
    prototype.others.hosts = [];
    const result = await compareWithholding(dispatch, prototype);
    expect(result.exitCode).toBe(1);
    expect(result.stdout).toContain(
      `verdict ${field === "usd_unknown" ? "calls" : "sessions"} DIFFERENT:`
    );
    expect(result.stdout).toContain(`Dispatch's /others/${field}`);
  }
);

test("parity preserves a prior other-issue refusal while membership is unproved", async () => {
  const dispatch = withheldAnswer("dispatch");
  const prototype = withheldAnswer("prototype");
  const prior = "the other-session read was refused";
  dispatch.others = {
    ...dispatch.others,
    sessions_unknown: prior,
    usd_unknown: prior,
    tools_unknown: prior,
  };
  const result = await compareWithholding(dispatch, prototype);
  expect(result.exitCode).toBe(2);
  expect(result.stdout).not.toContain("DIFFERENT:");
});

function savedAnswer({
  dropFirstReading = false,
  deliveredMerges = 2,
  gradedFunctions = 4,
  workPerProof = 10,
} = {}) {
  const base = answer(window, "fixture path evidence", "fixture-run");
  const run = { build_functions: 2, build_proofs: 2, build_links: 1, points: 8, reason: null };
  const later = "2026-06-01T20:00:00Z";
  const readings = [
    { at: window.from, step: 1, values: { "checked.points": 2 } },
    { at: later, step: 2, values: { "checked.points": 3 } },
  ];
  return {
    ...base,
    cost: { ...base.cost, usd: 4, model_calls: 3 },
    delivered: { ...base.delivered, merges: deliveredMerges, proofs: 2 },
    per_proof: { proofs: 2, work_ms: workPerProof, work_ms_reason: null, usd: 2, usd_reason: null },
    grades: {
      measures: [
        {
          measure: "fixture-count",
          coverage: [],
          before: run,
          runs: [{ ...run, build_functions: gradedFunctions, points: 16 }],
          added: {
            build_functions: 2,
            points: 8,
            from: window.from,
            through: window.to,
            covers_window: true,
          },
          reason: null,
        },
      ],
      reason: null,
    },
    record: {
      ...base.record,
      metrics: ["checked.points"],
      run_name: "fixture",
      repository: "example/demo",
      readings: dropFirstReading ? readings.slice(1) : readings,
    },
    sources: {
      ...base.sources,
      grades: { ...source, published_at: later, version: later },
      record: { ...base.sources.record, published_at: later, version: later },
    },
  };
}

test.each([
  ["record", "/record/readings/0/step", { dropFirstReading: true }],
  ["merges", "/delivered/merges", { deliveredMerges: 3 }],
  ["grades", "/grades/measures/0/runs/0/build_functions", { gradedFunctions: 5 }],
  ["per_proof", "/per_proof/work_ms", { workPerProof: 11 }],
] as const)("parity detects a one-sided saved-pair mutation in %s", async (name, at, mutation) => {
  const dispatch = savedAnswer();
  const baseline = await compare(dispatch, savedAnswer(), "known", clockText, "proved", "known");
  expect(baseline.exitCode).toBe(0);
  expect(baseline.stdout).toContain("7 verdicts EQUAL");

  const changed = await compare(
    dispatch,
    savedAnswer(mutation),
    "known",
    clockText,
    "proved",
    "known"
  );
  expect(changed.exitCode).toBe(1);
  expect(changed.stdout).toContain(`verdict ${name} DIFFERENT:`);
  expect(changed.stdout).toContain(at);
  for (const other of ["item", "sessions", "calls", "merges", "per_proof", "grades", "record"]) {
    if (other !== name) expect(changed.stdout).toContain(`verdict ${other} EQUAL:`);
  }
});

function collectionItem(experiment: string, sessions = 4) {
  return {
    label: `experiment:${experiment}`,
    experiment,
    session_count: sessions,
    session_count_unknown: null,
    cache: null,
  };
}

function collection(items = [collectionItem("alpha"), collectionItem("beta")]) {
  return { items, total: items.length, total_unknown: null, limit: 50, offset: 0, window };
}

function compareCollection(dispatch: object, prototype: object, page: Record<string, string> = {}) {
  return replay(dispatch, prototype, page, [
    "--collection",
    ...Object.entries(page).flatMap(([name, value]) => [`--${name}`, value]),
  ]);
}

test("parity compares the selected collection page and keeps the total before pagination", async () => {
  const answer = { ...collection([collectionItem("beta")]), total: 2, limit: 1, offset: 1 };
  const result = await compareCollection(
    {
      ...answer,
      items: [{ ...collectionItem("beta"), issues: 1 }],
      pages: { read: 2, session_ids: [""] },
      telemetry: { state: "configured", note: null },
    },
    {
      ...answer,
      window: { from: "2026-06-01T14:09:00-05:00", to: "2026-06-02T02:09:00+01:00" },
    },
    { limit: "1", offset: "1" }
  );
  expect(result.exitCode).toBe(0);
  expect(result.stdout).toContain("verdict collection EQUAL:");
});

test("parity checks exact collection offsets above the safe integer range", async () => {
  const answer = { ...collection([]), total: 2, offset: numberJSON.rawJSON("9007199254740993") };
  const page = { offset: "9007199254740993" };
  const matched = await compareCollection(answer, answer, page);
  expect(matched.exitCode).toBe(0);

  const rounded = await compareCollection(answer, { ...answer, offset: 9007199254740992 }, page);
  expect(rounded.exitCode).toBe(1);
  expect(rounded.stdout).toContain("the prototype's /offset is 9007199254740992");
});

test("parity accepts a confirmed empty collection", async () => {
  const answer = collection([]);
  expect((await compareCollection(answer, answer)).exitCode).toBe(0);
});

test("parity allows only a prototype proved zero for a label Dispatch cannot confirm", async () => {
  const dispatch = {
    ...collection([collectionItem("alpha"), collectionItem("gamma")]),
    total: null,
    total_unknown: {
      reason: "unverified_candidate",
      detail: "1 linked experiment candidate has no confirmed session in this window",
    },
    pages: { read: 1, session_ids: [""] },
    telemetry: { state: "configured", note: null },
  };
  const proved = collection([
    collectionItem("alpha"),
    collectionItem("beta", 0),
    collectionItem("gamma"),
  ]);
  const result = await compareCollection(dispatch, proved);
  expect(result.exitCode).toBe(0);
  expect(result.stdout).toContain("1 prototype-only proved zero");

  const noProof = {
    ...proved,
    items: [
      collectionItem("alpha"),
      {
        ...collectionItem("beta", 0),
        session_count: null,
        session_count_unknown: "the source may be short",
      },
      collectionItem("gamma"),
    ],
  };
  const otherCount = {
    ...proved,
    items: [collectionItem("alpha"), collectionItem("beta", 1), collectionItem("gamma")],
  };
  const wrongSharedCount = {
    ...proved,
    items: [collectionItem("alpha", 1), collectionItem("beta", 0), collectionItem("gamma")],
  };
  const storeUnavailable = {
    ...dispatch,
    pages: { read: 0, session_ids: [] },
    telemetry: { state: "not_configured", note: "the Store was not queried" },
  };
  for (const changed of [noProof, otherCount, wrongSharedCount]) {
    expect((await compareCollection(dispatch, changed)).exitCode).toBe(1);
  }
  expect((await compareCollection(storeUnavailable, proved)).exitCode).toBe(1);
  const partial = await compareCollection(
    { ...dispatch, limit: 3 },
    { ...proved, total: 4, limit: 3 },
    { limit: "3" }
  );
  expect(partial.exitCode).toBe(1);
});

const oneCandidate = "1 linked experiment candidate has no confirmed session in this window";
const twoCandidates = "2 linked experiment candidates have no confirmed session in this window";

function unconfirmed(detail: string) {
  return {
    ...collection([collectionItem("alpha"), collectionItem("gamma")]),
    total: null,
    total_unknown: { reason: "unverified_candidate", detail },
    pages: { read: 1, session_ids: [""] },
    telemetry: { state: "configured", note: null },
  };
}

function provedZeros(...zeros: string[]) {
  return collection([
    collectionItem("alpha"),
    ...zeros.map((id) => collectionItem(id, 0)),
    collectionItem("gamma"),
  ]);
}

test.each([
  ["1", oneCandidate, ["beta"]],
  ["2", twoCandidates, ["beta", "delta"]],
] as const)(
  "parity accepts a Dispatch candidate count of %s that equals the omitted labels",
  async (count, detail, zeros) => {
    const result = await compareCollection(unconfirmed(detail), provedZeros(...zeros));
    expect(result.exitCode).toBe(0);
    expect(result.stdout).toContain(`${count} prototype-only proved zero session counts`);

    const fewer = await compareCollection(unconfirmed(detail), provedZeros("beta", "delta", "eta"));
    expect(fewer.exitCode).toBe(1);
    expect(fewer.stdout).toContain(
      `/total_unknown/detail: Dispatch candidate count ${count}, prototype 3 omitted proved zero labels`
    );
  }
);

test("parity rejects one Dispatch candidate beside two omitted proved zero labels", async () => {
  const result = await compareCollection(unconfirmed(oneCandidate), provedZeros("beta", "delta"));
  expect(result.exitCode).toBe(1);
  expect(result.stdout).toContain("verdict collection DIFFERENT:");
  expect(result.stdout).toContain(
    "/total_unknown/detail: Dispatch candidate count 1, prototype 2 omitted proved zero labels"
  );

  const more = await compareCollection(unconfirmed(twoCandidates), provedZeros("beta"));
  expect(more.exitCode).toBe(1);
  expect(more.stdout).toContain("Dispatch candidate count 2, prototype 1 omitted");
});

test.each([
  "the label has no confirmed session",
  "1 linked experiment candidates have no confirmed session in this window",
  "2 linked experiment candidate has no confirmed session in this window",
  "0 linked experiment candidates have no confirmed session in this window",
])("parity rejects an omitted label beside the detail %p", async (detail) => {
  const result = await compareCollection(unconfirmed(detail), provedZeros("beta"));
  expect(result.exitCode).toBe(1);
  expect(result.stdout).toContain(
    `/total_unknown/detail: Dispatch ${JSON.stringify(detail)} with no candidate count`
  );
});

test("parity rejects Dispatch's definite zero or total when the prototype cannot verify the label", async () => {
  const prototype = {
    ...collection([]),
    total: null,
    total_unknown: { reason: "unverified_candidate", detail: "the label has no confirmed session" },
  };
  for (const dispatch of [collection([]), collection([collectionItem("alpha", 0)])]) {
    const result = await compareCollection(dispatch, prototype);
    expect(result.exitCode).toBe(1);
    expect(result.stdout).toContain("verdict collection DIFFERENT:");
  }
});

test("parity compares the order of collection labels", async () => {
  const result = await compareCollection(
    collection(),
    collection([collectionItem("beta"), collectionItem("alpha")])
  );
  expect(result.exitCode).toBe(1);
  expect(result.stdout).toContain("/items/0/label");
});

test("parity compares collection session counts without rounding", async () => {
  const left = {
    ...collectionItem("alpha"),
    session_count: numberJSON.rawJSON("9007199254740993"),
  };
  const right = { ...left, session_count: numberJSON.rawJSON("9007199254740992") };
  const result = await compareCollection(
    { ...collection(), items: [left, collectionItem("beta")] },
    {
      ...collection(),
      items: [right, collectionItem("beta")],
    }
  );
  expect(result.exitCode).toBe(1);
  expect(result.stdout).toContain(
    "/items/0/session_count: Dispatch 9007199254740993, prototype 9007199254740992"
  );
});

test.each([
  ["page size", { ...collection([]), total: 1 }, "/items"],
  ["window bounds", { ...collection(), window: { ...window, to: clockText } }, "/window/to"],
  ["a zero session count", collection([collectionItem("alpha", 0)]), "/items/0/session_count"],
  [
    "a duplicate label",
    collection([collectionItem("alpha"), collectionItem("alpha")]),
    "/items/1/label",
  ],
  ["a total without its reason", { ...collection(), total: null }, "/total_unknown"],
  [
    "a mismatched label key",
    {
      ...collection(),
      items: [{ ...collectionItem("alpha"), experiment: "wrong" }, collectionItem("beta")],
    },
    "/items/0/experiment",
  ],
  [
    "an issue key outside the shape",
    {
      ...collection(),
      items: [{ ...collectionItem("alpha"), issue_key: "SBX-2" }, collectionItem("beta")],
    },
    "/items/0/issue_key",
  ],
] as const)("parity rejects %s even when both collection answers agree", async (_, body, at) => {
  const result = await compareCollection(body, body);
  expect(result.exitCode).toBe(1);
  expect(result.stdout).toContain(`Dispatch's ${at}`);
});

test("parity keeps Dispatch-only collection members out of the prototype shape", async () => {
  const answer = {
    ...collection(),
    items: [{ ...collectionItem("alpha"), issues: 1 }, collectionItem("beta")],
  };
  const result = await compareCollection(answer, answer);
  expect(result.exitCode).toBe(1);
  expect(result.stdout).toContain("the prototype's /items/0/issues");
});

test("parity checks unproved membership even behind an earlier collection reason", async () => {
  const earlier = {
    reason: "unverified_candidate",
    detail: "one linked label has no confirmed tie",
  };
  const withheld = {
    ...collectionItem("alpha"),
    session_count: null,
    session_count_unknown: membershipReason,
  };
  const answer = { ...collection(), items: [withheld], total: null, total_unknown: earlier };
  expect((await compareCollection(answer, answer)).exitCode).toBe(0);

  const leaked = { ...answer, items: [withheld, collectionItem("beta")] };
  const result = await compareCollection(leaked, leaked);
  expect(result.exitCode).toBe(1);
  expect(result.stdout).toContain("Dispatch's /items/1/session_count");
});

test("parity rejects a shared collection reorder while membership is unproved", async () => {
  const withheld = ["beta", "alpha"].map((id) => ({
    ...collectionItem(id),
    session_count: null,
    session_count_unknown: membershipReason,
  }));
  const answer = {
    ...collection(),
    items: withheld,
    total: null,
    total_unknown: { reason: "membership_not_proved", detail: membershipReason },
  };
  const result = await compareCollection(answer, answer);
  expect(result.exitCode).toBe(1);
  expect(result.stdout).toContain("Dispatch's /items/1/label is out of label order");
});

test("parity compares earlier collection reason codes without comparing their prose", async () => {
  const dispatch = {
    ...collection([]),
    total: null,
    total_unknown: {
      reason: "unverified_candidate",
      detail: "one linked label has no confirmed tie",
    },
  };
  const matched = {
    ...dispatch,
    total_unknown: {
      ...dispatch.total_unknown,
      detail: "a linked label is still unverified",
    },
  };
  expect((await compareCollection(dispatch, matched)).exitCode).toBe(0);
  const changed = {
    ...matched,
    total_unknown: { ...matched.total_unknown, reason: "membership_refused" },
  };
  const result = await compareCollection(dispatch, changed);
  expect(result.exitCode).toBe(1);
  expect(result.stdout).toContain("/total_unknown/reason");
});

const modelFrom = "2026-06-01T20:00:00Z";
const clippedDetail = `The available window is ${modelFrom} to ${window.to}.`;
const disjointDetail = `The read model covers ${window.to} to ${clockText}.`;

test.each([
  ["partly", [collectionItem("beta")], { ...window, from: modelFrom }, clippedDetail],
  ["wholly", [], window, disjointDetail],
] as const)(
  "parity reports a %s uncovered prototype collection as unknown",
  async (_, items, bounds, detail) => {
    const result = await compareCollection(collection(), {
      ...collection(),
      items,
      window: bounds,
      total: null,
      total_unknown: { reason: "window_not_covered", detail },
    });
    expect(result.exitCode).toBe(2);
    expect(result.stdout).toContain("verdict collection UNKNOWN:");
    expect(result.stdout).toContain(detail);
  }
);

test("parity retains the earlier refusal when the prototype's admitted window is clipped", async () => {
  const detail = "the membership snapshot could not be read";
  const result = await compareCollection(collection(), {
    ...collection([]),
    window: { ...window, from: modelFrom },
    total: null,
    total_unknown: { reason: "membership_refused", detail },
  });
  expect(result.exitCode).toBe(2);
  expect(result.stdout).toContain("verdict collection UNKNOWN:");
  expect(result.stdout).toContain(`membership_refused: ${detail}`);
});

test.each([
  ["does not name model bounds", { items: [], window, detail: "the model is incomplete" }],
  [
    "claims a larger available window",
    { items: [], window: { ...window, from: modelFrom }, detail: disjointDetail },
  ],
  [
    "carries rows for a disjoint window",
    { items: [collectionItem("beta")], window, detail: disjointDetail },
  ],
] as const)(
  "parity rejects a prototype coverage reason that %s",
  async (_, { items, window, detail }) => {
    const result = await compareCollection(collection(), {
      ...collection(),
      items,
      window,
      total: null,
      total_unknown: { reason: "window_not_covered", detail },
    });
    expect(result.exitCode).toBe(1);
    expect(result.stdout).toContain("verdict collection DIFFERENT:");
  }
);

test("parity rejects a Dispatch-only field on an uncovered prototype response", async () => {
  const result = await compareCollection(collection(), {
    ...collection(),
    items: [],
    total: null,
    total_unknown: { reason: "window_not_covered", detail: disjointDetail },
    telemetry: { state: "configured", note: null },
  });
  expect(result.exitCode).toBe(1);
  expect(result.stdout).toContain("the prototype's /telemetry");
});
