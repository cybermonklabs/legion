import { describe, expect, test } from "bun:test";
import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import {
  accountReading,
  collectLogging,
  type Entry,
  loggingRequest,
  parseArguments,
  type ReadingOptions,
  readLoggingPages,
  readRigEvidence,
  runCLI,
  type Source,
} from "./daemon-wait-reading";

const scratch = temporaryDirectories("daemon-wait-reading");
const data = join(import.meta.dir, "testdata", "daemon-wait-reading");
const fixture = (file: string) => readFileSync(join(data, file), "utf8").trim().split("\n");
const options = {
  logProject: "example-project",
  namespace: "example",
  deployment: "legion-acme-daemon",
  from: "2026-01-08T00:00:00Z",
  to: "2026-01-15T00:00:00Z",
  baselineFrom: "2026-01-01T00:00:00Z",
  baselineTo: "2026-01-08T00:00:00Z",
  evidence: "unused",
} satisfies ReadingOptions;
const now = Date.parse("2026-01-16T00:00:00Z");
const at = (seconds: number) => Date.parse(options.from) + seconds * 1000;
const iso = (seconds: number) => new Date(at(seconds)).toISOString();
const daemon = "legion-acme-daemon-abc-one";
const worker = "legion-acme-acme-1";
const claim = "legion-acme-acme-1-tester";
function entry(payload: unknown, seconds: number, pod = worker, id?: string): Entry {
  return {
    insertId: id,
    logName: "projects/example-project/logs/stderr",
    timestamp: iso(seconds),
    resource: {
      type: "k8s_container",
      labels: {
        project_id: "example-project",
        namespace_name: "example",
        pod_name: pod,
        container_name: pod === worker ? "roles" : "legion",
      },
    },
    ...(typeof payload === "string" ? { textPayload: payload } : { jsonPayload: payload }),
  };
}
function boot(seconds = 0, id = 1, pod = daemon): Entry {
  return entry({ msg: "legion daemon started", project: "ACME", boot: id }, seconds, pod);
}
function registered(seconds = 10, generation = 4, session = "controlled-ts-success"): Entry {
  return entry({ msg: "api: claim registered", claim, generation, session }, seconds, daemon);
}
function pair(row = 0, producer: "ts" | "go" = "ts", seconds = 20): Entry[] {
  const lines = fixture(producer === "ts" ? "ts-waits.jsonl" : "go-waits.jsonl");
  const records = lines
    .slice(row * 2, row * 2 + 2)
    .map((line) => JSON.parse(line.slice(line.indexOf("{"))));
  const shift = at(seconds) - records[0].atMs;
  return records.map((record, index) => {
    record.atMs += shift;
    const text = JSON.stringify(record);
    return entry(
      producer === "go" ? `2026/01/08 00:00:20 ${text}` : text,
      (record.atMs - at(0)) / 1000,
      worker,
      `${producer}-${row}-${index}`
    );
  });
}
function entryPayload(entry: Entry) {
  if (typeof entry.textPayload !== "string") throw new Error("A wait fixture has no text payload");
  return JSON.parse(entry.textPayload);
}
function source(entries: Entry[], complete = true): Source {
  return {
    kind: "logging-api",
    entries,
    pages: [],
    files: [],
    problems: [],
    coverage: [{ from: options.baselineFrom, to: options.to, complete, fullNamespace: true }],
  };
}
function reading(entries = pair(), changes: Partial<ReadingOptions> = {}) {
  const wait = entries.find((item) => item.textPayload?.includes('"event":"daemon_wait"'));
  let identity: { readonly generation?: number; readonly sessionId?: string } | undefined;
  if (wait?.textPayload !== undefined) {
    try {
      identity = JSON.parse(wait.textPayload.slice(wait.textPayload.indexOf("{")));
    } catch {
      identity = undefined;
    }
  }
  return accountReading(
    { ...options, ...changes },
    source([
      boot(-7 * 86400),
      boot(),
      registered(10, identity?.generation ?? 4, identity?.sessionId ?? "controlled-ts-success"),
      ...entries,
    ]),
    now
  );
}
function manifest(dir: string, pages: unknown[], request = loggingRequest(options)) {
  const names = pages.map((page, index) => {
    const file = `page-${index}.json`;
    writeFileSync(join(dir, file), JSON.stringify(page));
    return { file };
  });
  const file = join(dir, "pages.json");
  writeFileSync(file, JSON.stringify({ queries: [{ request, pages: names }] }));
  return file;
}
function capturedPages() {
  return JSON.parse(readFileSync(join(data, "logging-pages.json"), "utf8"));
}

describe("daemon wait accounting", () => {
  test("success retains the correlated identity and daemon time, not worker phase success", () => {
    const result = reading();
    expect(result.observation.counts.success).toBe(1);
    expect(result.observation.waits[0]).toMatchObject({
      producer: "ts-retry",
      producerId: "sample-ts",
      waitId: "1",
      claimToken: claim,
      sessionId: "controlled-ts-success",
      generation: 4,
      outcome: "success",
      elapsedDaemonWaitMs: 503,
      chargeStatus: "NONE_OBSERVED",
    });
    expect(result.observation.behavior).toBe("SUCCESS_WITHOUT_OBSERVED_CHARGE");
    expect(result.observation.completeness).toBe("COMPLETE");
  });

  test("Go prefix parses and report delivery does not invent a successful worker phase", () => {
    const result = reading(pair(0, "go"));
    expect(result.observation.counts.success).toBe(1);
    expect(result.observation.waits[0].operation).toBe("claims/turn-outcome");
    expect(result.observation.waits[0].workerPhaseOutcome).toBe("NOT_RECORDED");
  });

  test("baseline ten-minute notices and failures stay uncorrelated", () => {
    const records = [
      entry(
        "[legion] The Legion daemon is unreachable, most likely restarting (connection refused); handoff_complete is being retried for up to 10 minutes.",
        -600
      ),
      entry(
        "handoff_complete: the Legion daemon was unreachable (connection refused) and stayed so for 10 minutes; call it again once the daemon is back",
        -1
      ),
    ];
    const result = reading(records);
    const baseline = result.baseline;
    if (baseline === null) throw new Error("The requested baseline was not returned");
    expect(baseline.legacy).toEqual({ notices: 1, failures: 1, identity: "UNAVAILABLE" });
    expect(baseline.waits).toEqual([]);
    expect(baseline.completeness).toBe("UNKNOWN");
    expect(result.productionWeek).toBe("UNKNOWN");
  });

  test.each([
    [1, "refused"],
    [2, "cancelled"],
    [3, "expired"],
  ] as const)("terminal row %s keeps outcome %s instead of reporting success", (row, outcome) => {
    const result = reading(pair(row));
    expect(result.observation.counts[outcome]).toBe(1);
    expect(result.observation.counts.success).toBe(0);
    expect(result.observation.behavior).toBe("NON_SUCCESS_OBSERVED");
    expect(result.observation.completeness).toBe("COMPLETE");
  });

  test("failed end is not expiry or refusal", () => {
    const entries = pair();
    const end = entryPayload(entries[1]);
    end.outcome = "failed";
    entries[1].textPayload = JSON.stringify(end);
    expect(reading(entries).observation.counts.failed).toBe(1);
  });

  test("charged launch is retained across a later boot and a final zero", () => {
    const charge = entry(
      { msg: "supervise: waiting before the next launch", claim, launchFailures: 1 },
      21,
      daemon
    );
    const zero = entry(
      { msg: "supervise: claim failed", claim, launchFailures: 0, deaths: 0 },
      100,
      daemon
    );
    const result = reading([...pair(), charge, boot(80, 2), zero]);
    expect(result.observation.charges.some((record) => record.data.launchFailures === 1)).toBe(
      true
    );
    expect(result.observation.waits[0].chargeStatus).toBe("CHARGE_OBSERVED");
    expect(result.observation.behavior).toBe("CHARGES_OBSERVED");
    expect(result.observation.boots.map((record) => record.data.boot)).toEqual([1, 2]);
  });

  test("a death joins by launch incarnation without charging a different session", () => {
    const result = reading([
      entry(
        { msg: "supervise: launched", claim, generation: 4, incarnation: "100:200" },
        5,
        daemon
      ),
      ...pair(),
      entry(
        {
          msg: "supervise: process died",
          claim,
          incarnation: "100:200",
          observed: "gone",
          chargedBefore: false,
        },
        30,
        daemon
      ),
      entry(
        { msg: "supervise: the agent died with work outstanding", claim, deaths: 1 },
        31,
        daemon
      ),
      registered(40, 5, "replacement"),
    ]);
    expect(result.observation.charges.find((record) => record.data.deaths === 1)).toMatchObject({
      sessionId: "controlled-ts-success",
      generation: 4,
      incarnation: "100:200",
    });
    expect(result.observation.waits[0].chargeStatus).toBe("CHARGE_OBSERVED");
  });

  test("a missing end is censored, not a successful or failed call", () => {
    const result = reading(pair().slice(0, 1));
    expect(result.observation.counts.success).toBe(0);
    expect(result.observation.counts.missingEnd).toBe(1);
    expect(result.observation.completeness).toBe("UNKNOWN");
    expect(result.observation.waits[0].outcome).toBe("UNKNOWN");
  });

  test("a replacement producer cannot close another producer's wait", () => {
    const entries = pair();
    const end = entryPayload(entries[1]);
    end.producerId = "replacement";
    entries[1].textPayload = JSON.stringify(end);
    const result = reading(entries);
    expect(result.observation.counts.success).toBe(0);
    expect(result.observation.counts.missingEnd).toBe(1);
    expect(result.observation.completeness).toBe("UNKNOWN");
  });

  test.each(["sessionId", "generation", "operation"])(
    "mismatched %s never closes a wait",
    (field) => {
      const entries = pair();
      const end = entryPayload(entries[1]);
      end[field] = field === "generation" ? 5 : "replacement";
      entries[1].textPayload = JSON.stringify(end);
      const result = reading(entries);
      expect(result.observation.counts.success).toBe(0);
      expect(result.observation.completeness).toBe("UNKNOWN");
    }
  );

  test("a stale session cannot borrow the current generation's no-charge evidence", () => {
    const result = accountReading(
      options,
      source([boot(-7 * 86400), boot(), registered(10, 5, "replacement"), ...pair()]),
      now
    );
    expect(result.observation.waits[0].chargeStatus).toBe("UNKNOWN");
    expect(result.observation.completeness).toBe("UNKNOWN");
  });

  test("duplicate entry and duplicate pair records count once but another producer remains separate", () => {
    const entries = pair();
    const copied = { ...entries[0], insertId: "copied-start" };
    const other = pair().map((item) => {
      const record = entryPayload(item);
      record.producerId = "another-process";
      return { ...item, insertId: `other-${item.insertId}`, textPayload: JSON.stringify(record) };
    });
    const result = reading([...entries, entries[0], copied, ...other]);
    expect(result.observation.counts.success).toBe(2);
    expect(result.duplicates.entries).toBe(1);
    expect(result.duplicates.records).toBe(1);
  });

  test("a daemon pod seen without its boot prevents a complete zero", () => {
    const result = reading([entry({ msg: "admission: pass" }, 60, "legion-acme-daemon-def-two")]);
    expect(result.observation.completeness).toBe("UNKNOWN");
    expect(result.observation.behavior).toBe("UNKNOWN");
    expect(result.observation.unknown.some((reason) => reason.code === "MISSING_BOOT")).toBe(true);
  });

  test("a complete week with boots and no waits supports only a no-observed-outage reading", () => {
    const result = reading([]);
    expect(result.observation.completeness).toBe("COMPLETE");
    expect(result.observation.behavior).toBe("NO_OUTAGE_OBSERVED");
    expect(result.productionWeek).toBe("OBSERVED");
  });

  test("a confirmed contact episode with no phase calls is not called no outage", () => {
    const result = reading([
      entry(
        {
          msg: "daemon contact episode",
          action: "start",
          episode: 1,
          witness: 2,
          reporterPods: 0,
          start: iso(20),
        },
        110,
        daemon
      ),
      entry(
        {
          msg: "daemon contact episode",
          action: "end",
          episode: 1,
          witness: 2,
          reporterPods: 0,
          start: iso(20),
          end: iso(120),
        },
        120,
        daemon
      ),
    ]);
    expect(result.observation.completeness).toBe("COMPLETE");
    expect(result.observation.behavior).toBe("OUTAGE_WITHOUT_WAIT_CALLS");
    expect(result.observation.waits).toEqual([]);
  });

  test("an incomplete week and absent baseline remain explicit UNKNOWN", () => {
    const result = reading([], {
      to: "2026-01-09T00:00:00Z",
      baselineFrom: undefined,
      baselineTo: undefined,
    });
    expect(result.observation.completeness).toBe("COMPLETE");
    expect(result.productionWeek).toBe("UNKNOWN");
    expect(result.unknown.map((reason) => reason.code)).toContain("INCOMPLETE_WEEK");
    expect(result.unknown.map((reason) => reason.code)).toContain("MISSING_BASELINE");
  });

  test("contact evidence keeps logical fields but never treats a lapse or stop as a charge", () => {
    const result = reading([
      entry(
        'time=2026-01-08T00:00:25Z level=INFO msg="daemon contact deadline" claim=legion-acme-acme-1-tester action=calculate timer=registration session=controlled-ts-success generation=4 incarnation=100:200 window=1 credit=55m0s due=2026-01-08T02:01:00Z armed=true armedFor=2026-01-08T01:06:00Z',
        25,
        daemon
      ),
      entry(
        {
          msg: "daemon contact stop",
          claim,
          session: "controlled-ts-success",
          generation: 4,
          outcome: "refused",
          window: 1,
        },
        30,
        daemon
      ),
    ]);
    expect(
      result.observation.contact.find((record) => record.data.action === "calculate")?.data
    ).toMatchObject({
      credit: "55m0s",
      due: "2026-01-08T02:01:00Z",
      armedFor: "2026-01-08T01:06:00Z",
    });
    expect(result.observation.charges).toEqual([]);
  });

  test("a malformed wait and a missing start cannot turn into no outage", () => {
    const missing = reading(pair().slice(1));
    expect(missing.observation.counts.missingStart).toBe(1);
    expect(missing.observation.completeness).toBe("UNKNOWN");
    const malformed = reading([entry('{"event":"daemon_wait","phase":"start"', 20)]);
    expect(malformed.observation.behavior).toBe("UNKNOWN");
    expect(malformed.observation.unknown.map((reason) => reason.code)).toContain(
      "INVALID_WAIT_RECORD"
    );
  });

  test("a referenced but absent boot is unknown even when another boot of that pod was read", () => {
    const result = reading([
      entry({ msg: "legion daemon stopped", project: "ACME", boot: 2 }, 60, daemon),
    ]);
    expect(result.observation.completeness).toBe("UNKNOWN");
    expect(result.observation.unknown.map((reason) => reason.code)).toContain("MISSING_BOOT");
  });

  test("old registration cannot establish the identity after a newer registration", () => {
    const result = reading([registered(15, 5, "replacement"), ...pair()]);
    expect(result.observation.waits[0].chargeStatus).toBe("UNKNOWN");
    expect(result.observation.completeness).toBe("UNKNOWN");
  });

  test("another launch's charge is not attached to the completed call", () => {
    const result = reading([
      ...pair(),
      registered(30, 5, "replacement"),
      entry(
        { msg: "supervise: waiting before the next launch", claim, launchFailures: 1 },
        35,
        daemon
      ),
    ]);
    expect(result.observation.waits[0].chargeStatus).toBe("NONE_OBSERVED");
    expect(result.observation.behavior).toBe("CHARGES_OBSERVED");
  });

  test("a pre-serving contact calculation belongs to the boot whose run opened it", () => {
    const result = reading([
      entry({ msg: "legion daemon state events on", project: "ACME", run: "new-run" }, 40, daemon),
      entry(
        {
          msg: "daemon contact lease",
          claim,
          session: "controlled-ts-success",
          generation: 4,
          action: "boot",
        },
        41,
        daemon
      ),
      boot(45, 2),
    ]);
    expect(result.observation.contact[0].boot).toBe(result.observation.boots[1].boot);
  });

  test("the deployment project-key form selects the boot's actual controller and all its pods", () => {
    const first = boot();
    first.labels = { "logging.gke.io/top_level_controller_name": options.deployment };
    const second = entry({ msg: "admission: pass" }, 60, "legion-acme-daemon-def-two");
    second.labels = { "logging.gke.io/top_level_controller_name": options.deployment };
    const result = reading([first, second], { deployment: "ACME" });
    expect(result.observation.boots).toHaveLength(1);
    expect(result.observation.completeness).toBe("UNKNOWN");
    expect(result.observation.unknown.map((reason) => reason.code)).toContain("MISSING_BOOT");
  });
});

describe("Logging pagination and offline sources", () => {
  test("reads through an empty page with a next token and retains every envelope", async () => {
    const pages = [
      { entries: [boot(), ...pair()], nextPageToken: "one" },
      { nextPageToken: "two" },
      { entries: [registered()], nextPageToken: "three" },
      {},
    ];
    const tokens: (string | undefined)[] = [];
    const result = await collectLogging(loggingRequest(options), async (request) => {
      tokens.push(request.pageToken);
      return pages[tokens.length - 1];
    });
    expect(tokens).toEqual([undefined, "one", "two", "three"]);
    expect(result.coverage[0].complete).toBe(true);
    expect(result.entries[1].textPayload).toContain('"producerId":"sample-ts"');
    expect(result.pages[1].response).toEqual({ nextPageToken: "two" });
  });

  test("cyclic tokens and failed pages keep partial entries but mark the read unknown", async () => {
    const cyclic = await collectLogging(loggingRequest(options), async () => ({
      entries: [boot()],
      nextPageToken: "again",
    }));
    expect(cyclic.coverage[0].complete).toBe(false);
    expect(cyclic.problems.some((reason) => reason.code === "CYCLIC_PAGINATION")).toBe(true);
    let calls = 0;
    const failed = await collectLogging(loggingRequest(options), async () => {
      if (++calls === 2) throw new Error("secret must not be printed");
      return { entries: [boot()], nextPageToken: "next" };
    });
    expect(failed.entries).toHaveLength(1);
    expect(failed.coverage[0].complete).toBe(false);
    expect(JSON.stringify(failed)).not.toContain("secret must not be printed");
    expect(failed.coverage[0].request?.resourceNames).toEqual(["projects/example-project"]);
  });

  test("the actual captured empty-with-next shape is truncated, not EOF", async () => {
    const dir = scratch();
    const pages = capturedPages();
    const file = manifest(
      dir,
      pages.map((page: unknown) => page)
    );
    const result = await readLoggingPages(file, options);
    expect(result.pages).toHaveLength(3);
    expect(result.coverage.every((coverage) => !coverage.complete)).toBe(true);
    expect(result.problems.some((reason) => reason.code === "TRUNCATED_PAGINATION")).toBe(true);
  });

  test("a complete two-entry filtered capture cannot stand for a requested week", async () => {
    const dir = scratch();
    const request = {
      ...loggingRequest(options),
      filter: `${loggingRequest(options).filter} AND insertId="only-this"`,
    };
    const file = manifest(dir, [{ entries: [boot()] }], request);
    const bundle = await readLoggingPages(file, options);
    const result = accountReading(options, bundle, now);
    expect(bundle.coverage[0].complete).toBe(true);
    expect(bundle.coverage[0].fullNamespace).toBe(false);
    expect(result.observation.completeness).toBe("UNKNOWN");
    expect(result.productionWeek).toBe("UNKNOWN");
  });

  test("a changed query or wrong continuation token cannot complete a captured read", async () => {
    const dir = scratch();
    const request = loggingRequest(options);
    const file = manifest(dir, [
      { request, response: { entries: [boot()], nextPageToken: "expected" } },
      { request: { ...request, pageToken: "wrong" }, response: {} },
    ]);
    const result = await readLoggingPages(file, options);
    expect(result.coverage[0].complete).toBe(false);
    expect(result.problems.some((reason) => reason.code === "PAGE_REQUEST_MISMATCH")).toBe(true);
  });

  test("rig text and JSON logs share accounting, retain two boots and the earlier charge", async () => {
    const dir = scratch();
    writeFileSync(join(dir, "daemon.log"), fixture("rig-daemon.txt").join("\n") + "\n");
    mkdirSync(join(dir, "panes"));
    writeFileSync(
      join(dir, "panes", "worker.log"),
      fixture("ts-waits.jsonl").slice(0, 2).join("\n") + "\n"
    );
    const bundle = await readRigEvidence(dir);
    const result = accountReading(
      { ...options, from: "2026-12-12T00:00:00Z", to: "2026-12-14T00:00:00Z" },
      bundle,
      Date.parse("2026-12-20T00:00:00Z")
    );
    expect(result.source.kind).toBe("rig-evidence");
    expect(result.observation.boots).toHaveLength(2);
    expect(result.observation.charges.some((record) => record.data.launchFailures === 1)).toBe(
      true
    );
    expect(result.productionWeek).toBe("UNKNOWN");
    expect(result.observation.completeness).toBe("UNKNOWN");
  });
});

describe("CLI", () => {
  const args = (dir: string) => [
    "--log-project",
    options.logProject,
    "--namespace",
    options.namespace,
    "--deployment",
    options.deployment,
    "--from",
    options.from,
    "--to",
    options.to,
    "--baseline-from",
    options.baselineFrom,
    "--baseline-to",
    options.baselineTo,
    "--evidence",
    join(dir, "evidence"),
  ];

  test("own identity fetch uses fixed Logging endpoint, no impersonation, and no persisted access token", async () => {
    const dir = scratch();
    const urls: string[] = [];
    let authorization = "";
    const output: string[] = [];
    const accessToken = fixtureSecret("logread");
    const code = await runCLI(args(dir), {
      now: () => now,
      fetch: (async (input: string | URL | Request, init?: RequestInit) => {
        const url = String(input);
        urls.push(url);
        if (url.endsWith("/default/token")) {
          expect(new Headers(init?.headers).get("Metadata-Flavor")).toBe("Google");
          return Response.json({ access_token: accessToken, expires_in: 3600 });
        }
        const header = new Headers(init?.headers).get("Authorization");
        if (header === null) throw new Error("The Logging request has no authorization header");
        authorization = header;
        return Response.json({ entries: [boot(-7 * 86400), boot()] });
      }) as typeof fetch,
      stdout: (text) => output.push(text),
      stderr: () => {},
      metadataHost: "metadata.google.internal",
    });
    expect(code).toBe(0);
    expect(urls).toEqual([
      "http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/token",
      "https://logging.googleapis.com/v2/entries:list",
    ]);
    expect(authorization).toBe(`Bearer ${accessToken}`);
    expect(output.join("")).not.toContain(accessToken);
    expect(readFileSync(join(dir, "evidence", "pages.json"), "utf8")).not.toContain(accessToken);
  });

  test("complete negative behavior exits 1 without treating a parsed refusal as success", async () => {
    const dir = scratch();
    const output: string[] = [];
    const code = await runCLI(args(dir), {
      now: () => now,
      fetch: (async (input: string | URL | Request) =>
        String(input).endsWith("/default/token")
          ? Response.json({ access_token: fixtureSecret("logneg"), expires_in: 3600 })
          : Response.json({
              entries: [
                boot(-7 * 86400),
                boot(),
                registered(10, 4, "controlled-ts-refused"),
                ...pair(1),
              ],
            })) as typeof fetch,
      stdout: (text) => output.push(text),
      stderr: () => {},
    });
    expect(code).toBe(1);
    const result = JSON.parse(output.join(""));
    expect(result.productionWeek).toBe("OBSERVED");
    expect(result.observation.counts.refused).toBe(1);
    expect(result.observation.counts.success).toBe(0);
  });

  test("failed authentication reports UNKNOWN without copying the error or credential", async () => {
    const dir = scratch();
    const output: string[] = [];
    const code = await runCLI(args(dir), {
      now: () => now,
      fetch: (async () => {
        throw new Error("credential-that-must-not-escape");
      }) as unknown as typeof fetch,
      stdout: (text) => output.push(text),
      stderr: () => {},
    });
    expect(code).toBe(2);
    expect(output.join("")).not.toContain("credential-that-must-not-escape");
    expect(JSON.parse(output.join("")).observation.completeness).toBe("UNKNOWN");
  });

  test("offline CLI writes UNKNOWN evidence and exits 2 without touching the network", async () => {
    const dir = scratch();
    const file = manifest(dir, capturedPages());
    const output: string[] = [];
    const code = await runCLI([...args(dir), "--logging-pages", file], {
      now: () => now,
      fetch: (() => {
        throw new Error("offline network access");
      }) as unknown as typeof fetch,
      stdout: (text) => output.push(text),
      stderr: () => {},
    });
    expect(code).toBe(2);
    const result = JSON.parse(output.join(""));
    expect(result.productionWeek).toBe("UNKNOWN");
    expect(
      JSON.parse(readFileSync(join(dir, "evidence", "reading.json"), "utf8")).source.kind
    ).toBe("logging-pages");
  });

  test.each([
    [["--logging-pages", "one", "--rig-evidence", "two"]],
    [["--from", "not-a-time"]],
    [["--unexpected", "value"]],
    [["--namespace"]],
  ])("wrong input %j exits 2 before any file or network read", async (wrong) => {
    const output: string[] = [];
    const code = await runCLI(wrong, {
      fetch: (() => {
        throw new Error("must not fetch");
      }) as unknown as typeof fetch,
      stdout: (text) => output.push(text),
      stderr: (text) => output.push(text),
    });
    expect(code).toBe(2);
    expect(output.join("")).not.toContain("must not fetch");
  });

  test("parser accepts only the named source flags and ordered windows", () => {
    const dir = scratch();
    expect(parseArguments([...args(dir), "--rig-evidence", dir]).rigEvidence).toBe(dir);
    expect(() => parseArguments([...args(dir), "--to", "2026-01-01T00:00:00Z"])).toThrow();
  });
});
