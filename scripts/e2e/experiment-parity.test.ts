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

async function compare(
  dispatch: object,
  prototype: object,
  recordState: "known" | "unavailable" = "known",
  cutoff?: string
) {
  const path = "/api/v2/projects/SBX/activity/experiments/experiment:week-one";
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch(request) {
      const url = new URL(request.url);
      if (
        url.searchParams.get("from") !== window.from ||
        url.searchParams.get("to") !== window.to ||
        url.searchParams.has("cutoff")
      ) {
        return new Response(null, { status: 400 });
      }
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
        "--label",
        "experiment:week-one",
        "--from",
        window.from,
        "--to",
        window.to,
        ...(cutoff === undefined ? [] : ["--cutoff", cutoff]),
        "--expect",
        "grades=unavailable",
        "--expect",
        `record=${recordState}`,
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
] as const)("parity checks one call publication against cutoff %s", async (cutoff, code, verdict) => {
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
});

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
  expect(result.stdout).toContain("the prototype's sources.calls.version is null with known numbers");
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
    roles: [{ role: "worker", ...explained, top: [explained] }],
    sessions: [explained],
  };
  const prototype = {
    ...answer(window),
    roles: [{ role: "worker", ...unpublished, top: [unpublished] }],
    sessions: [unpublished],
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

test("parity distinguishes one nanosecond from two", async () => {
  const base = answer(window);
  const one = { ...base, total: { ...base.total, open_ms: 0.000001 } };
  const two = { ...base, total: { ...base.total, open_ms: 0.000002 } };
  const result = await compare(one, two);
  expect(result.exitCode).toBe(1);
  expect(result.stdout).toContain("verdict sessions DIFFERENT:");
  expect(result.stdout).toContain("/total/open_ms:");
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
