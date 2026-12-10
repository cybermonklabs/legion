import {
  type ClientFacts,
  checkDiscoveryAgreement,
  consumerAfterFailures,
  consumerBeforeFailures,
  type Discovered,
  type IndependentDiscovery,
  laterSendFailures,
  laterStoredFailures,
  type ProbeFacts,
  probeAnswerFailures,
  probeStepFailures,
  sharedLogFailures,
  storedPublishFailures,
  transcriptFailures,
} from "./relay-too-large-criteria";
import {
  fileIn,
  httpOf,
  MANIFEST,
  makeReader,
  type Reader,
  transcriptOf,
} from "./relay-too-large-files";
import {
  answerFacts,
  asObject,
  countOf,
  fault,
  type HealthzKind,
  healthzHealthy,
  type Label,
  type NatsdVarz,
  objectOf,
  parseConsumerInfo,
  parseHealthz,
  parseJson,
  parseNatsdLog,
  parseNatsdVarz,
  parsePortFile,
  parseServeBanner,
  parseSessions,
  parseSharedListenerLog,
  parseStoredPublish,
  parseStreamGet,
  reasonOf,
  textOf,
} from "./relay-too-large-formats";

// The committed fixtures of the live check (scripts/e2e/testdata/relay-too-large/): the fixtures
// that hold each output shape the check reads, the manifest.json that names each one's source and
// expected value, and the judgment of a set of them. The head's fixtures must read as manifest.json
// expects and pass every criterion of relay-too-large-criteria.ts; the baseline's must read as it
// expects and fail those criteria for the reasons main's code gives them.

const FIXTURE_SCHEMA = "relay-too-large-fixtures/1";

/** Each output shape the check reads, under the name a missing fixture's diagnostic gives it (the
 *  outputs of the live check's steps, then the last five: the further formats its discovery and
 *  its baseline read), and the fixtures that hold it. */
export const FIXTURE_ROWS: readonly { row: string; files: readonly string[] }[] = [
  {
    row: "nats consumer info --json before and after settlement",
    files: ["consumer-before.json", "consumer-after.json"],
  },
  {
    row: "listener physical-limit 413 and relay-room 413",
    files: ["physical-413.headers", "physical-413.body", "relay-413.headers", "relay-413.body"],
  },
  {
    row: "Oh My Pi and Claude Code notice then later-message transcript records",
    files: ["pi-notice.jsonl", "claude-notice.jsonl"],
  },
  {
    row: "main's no-notice transcript and first admissible non-413 probe answer",
    files: [
      "pi-baseline.jsonl",
      "claude-baseline.jsonl",
      "baseline-admitted.headers",
      "baseline-admitted.body",
    ],
  },
  {
    row: "head and baseline listener shared WARN logs",
    files: ["shared-head.log", "shared-baseline.log"],
  },
  {
    row: "stored-publish acknowledgement from natscli",
    files: ["stored-publish.stdout", "stored-publish.stderr"],
  },
  {
    row: "successful later-message send response",
    files: ["later-send.headers", "later-send.body"],
  },
  {
    row: "harness --serve startup banner, head and baseline",
    files: ["serve-banner-head.txt", "serve-banner-baseline.txt"],
  },
  {
    row: "harness listener port files read through port-file.sh",
    files: [
      "ports/keep-listener-shared-head.port",
      "ports/keep-dispatch-head.port",
      "ports/keep-listener-shared-baseline.port",
      "ports/keep-dispatch-baseline.port",
    ],
  },
  {
    row: "natsd startup log reporting client and monitor ports",
    files: ["natsd-ports-head.log", "natsd-ports-baseline.log"],
  },
  {
    row: "GET /v1/sessions",
    files: ["sessions-head.body", "sessions-baseline.body"],
  },
  {
    row: "natsd /varz",
    files: ["natsd-varz.body"],
  },
  {
    row: "/healthz of listener shared, Dispatch and natsd",
    files: ["listener-healthz.body", "dispatch-healthz.body", "natsd-healthz.body"],
  },
  {
    row: "nats stream get --last-for --json",
    files: ["later-stored.json"],
  },
  {
    row: "main's physical-limit 413",
    files: ["baseline-physical-413.headers", "baseline-physical-413.body"],
  },
];

/** The keys of manifest.json's `expected`: a fixture's name, or the stem of a pair of them. */
export const EXPECTED_KEYS: readonly string[] = [
  "serve-banner-head.txt",
  "serve-banner-baseline.txt",
  "ports/keep-listener-shared-head.port",
  "ports/keep-dispatch-head.port",
  "ports/keep-listener-shared-baseline.port",
  "ports/keep-dispatch-baseline.port",
  "natsd-ports-head.log",
  "natsd-ports-baseline.log",
  "sessions-head.body",
  "sessions-baseline.body",
  "natsd-varz.body",
  "listener-healthz.body",
  "dispatch-healthz.body",
  "natsd-healthz.body",
  "stored-publish",
  "later-send",
  "later-stored.json",
  "consumer-before.json",
  "consumer-after.json",
  "pi-notice.jsonl",
  "claude-notice.jsonl",
  "pi-baseline.jsonl",
  "claude-baseline.jsonl",
  "shared-head.log",
  "shared-baseline.log",
  "physical-413",
  "relay-413",
  "baseline-physical-413",
  "baseline-admitted",
];

/** What the head's rejection of the baseline must name: main's behaviour, each in its words. */
const BASELINE_REASONS: readonly string[] = [
  "pi transcript holds 0 notice records",
  "cc transcript holds 0 notice records",
  "0 notice WARN lines for session pi",
  "0 notice WARN lines for session cc",
  "silent-acknowledgement WARN lines",
  "was answered 200, not 413",
];

interface SideFacts {
  independent: IndependentDiscovery;
  clients: Record<Label, ClientFacts>;
  probes: { first: ProbeFacts; last: ProbeFacts };
  sharedAfterLaterLines: number;
  admittedBandProbes: Record<Label, number>;
}

export interface FixtureManifest {
  maxPayload: number;
  ladderStep: number;
  files: Record<string, unknown>;
  expected: Record<string, unknown>;
  head: SideFacts;
  baseline: SideFacts;
}

function readIndependent(value: unknown, where: string): IndependentDiscovery {
  const record = objectOf(value, where);
  const text = (key: string) => textOf(record, key, where);
  const count = (key: string) => countOf(record, key, where);
  return {
    piSession: text("piSession"),
    ccSession: text("ccSession"),
    piTranscript: text("piTranscript"),
    ccConfigDir: text("ccConfigDir"),
    ccTranscript: text("ccTranscript"),
    evidenceDir: text("evidenceDir"),
    harnessPid: count("harnessPid"),
    listenerPort: count("listenerPort"),
    dispatchPort: count("dispatchPort"),
    natsdClientPort: count("natsdClientPort"),
    natsdMonitorPort: count("natsdMonitorPort"),
    maxPayload: count("maxPayload"),
  };
}

function readClient(value: unknown, label: Label, where: string): ClientFacts {
  const record = objectOf(value, where);
  const text = (key: string) => textOf(record, key, where);
  const count = (key: string) => countOf(record, key, where);
  return {
    label,
    sessionId: text("sessionId"),
    subject: text("subject"),
    consumer: text("consumer"),
    stream: text("stream"),
    injectEventId: text("injectEventId"),
    injectSeq: count("injectSeq"),
    injectBytes: count("injectBytes"),
    laterText: text("laterText"),
    laterSeq: count("laterSeq"),
    laterEventId: text("laterEventId"),
    calibrationLine: text("calibrationLine"),
    probeLine: text("probeLine"),
  };
}

function readProbe(value: unknown, where: string): ProbeFacts {
  const record = objectOf(value, where);
  return {
    name: textOf(record, "name", where),
    index: countOf(record, "index", where),
    dataBytes: countOf(record, "dataBytes", where),
    physicalBytes: countOf(record, "physicalBytes", where),
    relayFrameBytes: countOf(record, "relayFrameBytes", where),
  };
}

function readSide(value: unknown, where: string): SideFacts {
  const side = objectOf(value, where);
  const clients = objectOf(side.clients, `${where}.clients`);
  const probes = objectOf(side.probes, `${where}.probes`);
  const admitted = objectOf(side.admitted_band_probes, `${where}.admitted_band_probes`);
  return {
    independent: readIndependent(side.independent, `${where}.independent`),
    clients: {
      pi: readClient(clients.pi, "pi", `${where}.clients.pi`),
      cc: readClient(clients.cc, "cc", `${where}.clients.cc`),
    },
    probes: {
      first: readProbe(probes.first, `${where}.probes.first`),
      last: readProbe(probes.last, `${where}.probes.last`),
    },
    sharedAfterLaterLines: countOf(side, "shared_log_after_later_lines", where),
    admittedBandProbes: {
      pi: countOf(admitted, "pi", `${where}.admitted_band_probes`),
      cc: countOf(admitted, "cc", `${where}.admitted_band_probes`),
    },
  };
}

export function readFixtureManifest(value: unknown): FixtureManifest {
  const root = objectOf(value, MANIFEST);
  if (root.schema !== FIXTURE_SCHEMA) fault(`its schema is not ${FIXTURE_SCHEMA}`);
  const constants = objectOf(root.constants, "its constants");
  const sides = objectOf(root.sides, "its sides");
  return {
    maxPayload: countOf(constants, "max_payload", "its constants"),
    ladderStep: countOf(constants, "ladder_step", "its constants"),
    files: objectOf(root.files, "its files"),
    expected: objectOf(root.expected, "its expected"),
    head: readSide(sides.head, "sides.head"),
    baseline: readSide(sides.baseline, "sides.baseline"),
  };
}

/** The discovery fixtures of one side. */
interface DiscoveryFiles {
  banner: string;
  listener: string;
  dispatch: string;
  natsd: string;
  sessions: string;
  varz: string | null;
}

const HEAD_DISCOVERY: DiscoveryFiles = {
  banner: "serve-banner-head.txt",
  listener: "ports/keep-listener-shared-head.port",
  dispatch: "ports/keep-dispatch-head.port",
  natsd: "natsd-ports-head.log",
  sessions: "sessions-head.body",
  varz: "natsd-varz.body",
};

const BASELINE_DISCOVERY: DiscoveryFiles = {
  banner: "serve-banner-baseline.txt",
  listener: "ports/keep-listener-shared-baseline.port",
  dispatch: "ports/keep-dispatch-baseline.port",
  natsd: "natsd-ports-baseline.log",
  sessions: "sessions-baseline.body",
  varz: null,
};

const HEALTHZ: readonly [string, HealthzKind][] = [
  ["listener-healthz.body", "listener"],
  ["dispatch-healthz.body", "dispatch"],
  ["natsd-healthz.body", "natsd"],
];

function fixtureDiscovery(r: Reader, names: DiscoveryFiles, want: IndependentDiscovery): string[] {
  let varz: NatsdVarz | null = null;
  if (names.varz !== null) varz = r.parsed(names.varz, parseNatsdVarz);
  const found: Discovered = {
    banner: r.parsed(names.banner, parseServeBanner),
    listenerPort: r.read(names.listener, () => parsePortFile(r.file(names.listener))),
    dispatchPort: r.read(names.dispatch, () => parsePortFile(r.file(names.dispatch))),
    natsd: r.parsed(names.natsd, parseNatsdLog),
    sessions: r.parsed(names.sessions, parseSessions),
    varz,
  };
  return checkDiscoveryAgreement(found, want);
}

/** The head's fixtures against their expected values and every criterion of the check. */
function headFixtureFailures(r: Reader, m: FixtureManifest, failures: string[]): void {
  const side = m.head;
  const { pi, cc } = side.clients;
  failures.push(...fixtureDiscovery(r, HEAD_DISCOVERY, side.independent));
  for (const [name, kind] of HEALTHZ) {
    const health = r.parsed(name, (text) => parseHealthz(kind, text));
    if (health !== null && !healthzHealthy(health)) {
      failures.push(`${name}: ${kind} answered /healthz ${JSON.stringify(health)}, not healthy`);
    }
  }
  const publish = r.read("stored-publish", () => {
    return parseStoredPublish(r.text("stored-publish.stdout"), r.text("stored-publish.stderr"));
  });
  if (publish !== null) failures.push(...storedPublishFailures(publish, pi));
  const later = r.read("later-send", () => httpOf(r, "later-send"), answerFacts);
  if (later !== null) failures.push(...laterSendFailures(answerFacts(later), pi));
  const stored = r.parsed("later-stored.json", parseStreamGet);
  if (stored !== null) failures.push(...laterStoredFailures(stored, pi));
  const before = r.parsed("consumer-before.json", parseConsumerInfo);
  if (before !== null) failures.push(...consumerBeforeFailures("consumer-before.json", before, pi));
  const after = r.parsed("consumer-after.json", parseConsumerInfo);
  if (after !== null) {
    failures.push(...consumerAfterFailures("consumer-after.json", after, pi, "injection"));
  }
  const transcripts: [string, ClientFacts][] = [
    ["pi-notice.jsonl", pi],
    ["claude-notice.jsonl", cc],
  ];
  for (const [name, facts] of transcripts) {
    const reading = transcriptOf(r, name, facts);
    if (reading !== null) failures.push(...transcriptFailures(facts, reading));
  }
  const shared = r.parsed("shared-head.log", parseSharedListenerLog);
  if (shared !== null) {
    const early = side.sharedAfterLaterLines;
    failures.push(...sharedLogFailures(shared, [pi, cc], "after the later message", early));
    failures.push(...sharedLogFailures(shared, [pi, cc], "after the probes"));
  }
  const { first, last } = side.probes;
  failures.push(...probeStepFailures(first, last, m.ladderStep));
  const physical = r.read("physical-413", () => httpOf(r, "physical-413"), answerFacts);
  if (physical !== null) {
    failures.push(...probeAnswerFailures(first, physical, "first", m.maxPayload));
  }
  const relay = r.read("relay-413", () => httpOf(r, "relay-413"), answerFacts);
  if (relay !== null) failures.push(...probeAnswerFailures(last, relay, "last", m.maxPayload));
}

/** The baseline's fixtures against their expected values; returns what the head's criteria say of
 *  them, which must name each of BASELINE_REASONS, and holds main's WARN lines to 1, then 1 + k. */
function baselineFixtureFailures(r: Reader, m: FixtureManifest, failures: string[]): string[] {
  const side = m.baseline;
  const { pi, cc } = side.clients;
  for (const failure of fixtureDiscovery(r, BASELINE_DISCOVERY, side.independent)) {
    failures.push(`baseline: ${failure}`);
  }
  const rejection: string[] = [];
  const transcripts: [string, ClientFacts][] = [
    ["pi-baseline.jsonl", pi],
    ["claude-baseline.jsonl", cc],
  ];
  for (const [name, facts] of transcripts) {
    const reading = transcriptOf(r, name, facts);
    if (reading !== null) rejection.push(...transcriptFailures(facts, reading));
  }
  const shared = r.parsed("shared-baseline.log", parseSharedListenerLog);
  if (shared !== null) {
    const early = side.sharedAfterLaterLines;
    rejection.push(...sharedLogFailures(shared, [pi, cc], "after the later message", early));
    rejection.push(...sharedLogFailures(shared, [pi, cc], "after the probes"));
    for (const facts of [pi, cc]) {
      const own = shared.legacy.filter((warn) => warn.sessionId === facts.sessionId);
      const afterLater = own.filter((warn) => warn.line <= early).length;
      const k = side.admittedBandProbes[facts.label];
      const who = `shared-baseline.log: session ${facts.label} has`;
      if (afterLater !== 1) {
        failures.push(
          `${who} ${afterLater} silent-acknowledgement WARN lines after the later message, where main writes 1`
        );
      }
      if (own.length !== 1 + k) {
        failures.push(
          `${who} ${own.length} silent-acknowledgement WARN lines after the probes, where main writes 1 + k = ${1 + k}`
        );
      }
    }
  }
  const { first, last } = side.probes;
  const refused = "baseline-physical-413";
  const physical = r.read(refused, () => httpOf(r, refused), answerFacts);
  if (physical !== null) {
    rejection.push(...probeAnswerFailures(first, physical, "first", m.maxPayload));
  }
  const admitted = r.read("baseline-admitted", () => httpOf(r, "baseline-admitted"), answerFacts);
  if (admitted !== null) {
    rejection.push(...probeAnswerFailures(last, admitted, "last", m.maxPayload));
  }
  if (rejection.length === 0) {
    failures.push("the head's criteria accept the baseline fixtures: they would not tell main");
  }
  for (const reason of BASELINE_REASONS) {
    if (!rejection.some((line) => line.includes(reason))) {
      failures.push(`the head's criteria reject the baseline without "${reason}"`);
    }
  }
  return [...new Set(rejection)];
}

interface FixtureJudgment {
  failures: string[];
  rejection: string[];
}

/** Every failure of a set of fixtures (none when the head passes and the baseline is rejected for
 *  main's reasons), and the baseline's rejection. */
export function judgeFixtures(files: ReadonlyMap<string, string>): FixtureJudgment {
  const text = files.get(MANIFEST);
  if (text === undefined) return { failures: [`fixture ${MANIFEST} is missing`], rejection: [] };
  let manifest: FixtureManifest;
  try {
    manifest = readFixtureManifest(parseJson(text, MANIFEST));
  } catch (error) {
    return { failures: [`${MANIFEST}: ${reasonOf(error)}`], rejection: [] };
  }
  const failures: string[] = [];
  for (const { row, files: names } of FIXTURE_ROWS) {
    for (const name of names) {
      if (!files.has(name)) failures.push(`fixture ${name} (${row}) is missing`);
      if (typeof asObject(manifest.files[name])?.source !== "string") {
        failures.push(`manifest.json names no source for fixture ${name}`);
      }
    }
  }
  for (const key of EXPECTED_KEYS) {
    if (manifest.expected[key] === undefined) {
      failures.push(`manifest.json holds no expected value for ${key}`);
    }
  }
  const r = makeReader((name) => files.get(name), manifest.expected, failures);
  headFixtureFailures(r, manifest, failures);
  const rejection = baselineFixtureFailures(r, manifest, failures);
  return { failures: [...new Set(failures)], rejection };
}

/** manifest.json and every fixture of FIXTURE_ROWS that DIR holds, by name. */
export function loadFixtureSet(dir: string): Map<string, string> {
  const files = new Map<string, string>();
  for (const name of [MANIFEST, ...FIXTURE_ROWS.flatMap((row) => row.files)]) {
    const text = fileIn(dir, name);
    if (text !== undefined) files.set(name, text);
  }
  return files;
}
