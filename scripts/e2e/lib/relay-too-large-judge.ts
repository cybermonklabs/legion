import {
  type ClientFacts,
  consumerAfterFailures,
  consumerBeforeFailures,
  type IndependentDiscovery,
  laterSendFailures,
  laterStoredFailures,
  type ProbeFacts,
  probeLadderFailures,
  sharedLogFailures,
  storedPublishFailures,
  transcriptFailures,
} from "./relay-too-large-criteria";
import {
  type DiscoveryFiles,
  discoveryFailures,
  fileIn,
  healthzFailures,
  httpOf,
  MANIFEST,
  makeReader,
  type Reader,
  transcriptOf,
} from "./relay-too-large-files";
import {
  answerFacts,
  asObject,
  type BannerSession,
  at,
  fault,
  type HealthzKind,
  type Label,
  labelOf,
  objectOf,
  type Path,
  parseConsumerInfo,
  parseJson,
  parseSharedListenerLog,
  parseStoredPublish,
  parseStreamGet,
} from "./relay-too-large-formats";

// The judge of a run directory relay-too-large-sessions.sh wrote: its manifest.json and the raw
// outputs beside it, every session the run requested (sessions.requested) held to every criterion
// of relay-too-large-criteria.ts. A requested session whose record or outputs are missing fails
// the run; a session the run did not request is no participant.

const RUN_SCHEMA = "relay-too-large-capture/1";

export interface Verdict {
  pass: boolean;
  failures: string[];
  summary: Record<string, unknown>;
}

function textAt(root: unknown, path: Path): string {
  const value = at(root, path);
  if (typeof value !== "string" || value === "") fault(`it has no ${path.join(".")}`);
  return value;
}

function countAt(root: unknown, path: Path): number {
  const value = at(root, path);
  if (typeof value !== "number" || !Number.isSafeInteger(value) || value < 0) {
    fault(`it has no count at ${path.join(".")}`);
  }
  return value;
}

/** The run manifest's record of the port file LABEL: its port, and whether a held-port.py keeper
 *  of that file held its socket. */
function keptPort(root: unknown, label: string): { port: number; kept: boolean } {
  const entries = at(root, ["discovery", "ports"]);
  const list: unknown[] = Array.isArray(entries) ? entries : [];
  const index = list.findIndex((entry) => asObject(entry)?.label === label);
  if (index < 0) fault(`it has no discovery.ports entry ${label}`);
  const producer = at(root, ["discovery", "ports", index, "producer"]);
  return {
    port: countAt(root, ["discovery", "ports", index, "port"]),
    kept: producer !== undefined && producer !== null,
  };
}

interface RunFacts {
  maxPayload: number;
  ladderStep: number;
  requested: Label[];
  independent: IndependentDiscovery;
  keepers: { listener: boolean; dispatch: boolean };
  natsdLaunched: boolean;
}

/** Where the harness keeps the transcript of a Claude Code and of a Codex session, below its
 *  evidence directory: the directory the banner prints under the session's line. */
const SESSION_HOMES: Partial<Record<Label, string>> = {
  cc: "sessions/cc/config",
  codex: "sessions/codex/codex-home",
};

/** The sessions the run requested (sessions.requested): each one the harness can start, named
 *  once; and no clients record of a session outside them. */
function requestedOf(root: unknown): Label[] {
  const list = at(root, ["sessions", "requested"]);
  if (!Array.isArray(list) || list.length === 0) {
    fault("it has no sessions.requested that names a session");
  }
  const requested: Label[] = [];
  for (const value of list) {
    const label = labelOf(value);
    if (label === null) {
      fault(`its sessions.requested names ${JSON.stringify(value)}, no session the harness starts`);
    }
    if (requested.includes(label)) fault(`its sessions.requested names ${label} twice`);
    requested.push(label);
  }
  for (const key of Object.keys(asObject(at(root, ["clients"])) ?? {})) {
    const label = labelOf(key);
    if (label === null || !requested.includes(label)) {
      fault(`it records clients.${key}, a session the run did not request`);
    }
  }
  return requested;
}

/** What the run's manifest records of its discovery by reads other than the banner, the port files
 *  and natsd's log. */
function runFactsOf(root: unknown): RunFacts {
  if (at(root, ["schema"]) !== RUN_SCHEMA) fault(`it is no ${RUN_SCHEMA} manifest`);
  const evidenceDir = textAt(root, ["command", "harness", "env", "SESSION_DELIVERY_EVIDENCE_DIR"]);
  const requested = requestedOf(root);
  const sessions: Partial<Record<Label, BannerSession>> = {};
  for (const label of requested) {
    const id = textAt(root, ["clients", label, "session_id"]);
    const transcript = textAt(root, ["clients", label, "transcript"]);
    const home = SESSION_HOMES[label];
    sessions[label] =
      home === undefined ? { id, transcript } : { id, home: `${evidenceDir}/${home}`, transcript };
  }
  const listener = keptPort(root, "keep-listener-shared");
  const dispatch = keptPort(root, "keep-dispatch");
  const maxPayload = countAt(root, ["constants", "max_payload"]);
  return {
    maxPayload,
    ladderStep: countAt(root, ["constants", "ladder_step"]),
    requested,
    independent: {
      sessions,
      evidenceDir,
      harnessPid: countAt(root, ["harness", "pid"]),
      listenerPort: listener.port,
      dispatchPort: dispatch.port,
      natsdClientPort: countAt(root, ["discovery", "natsd", "client_port"]),
      natsdMonitorPort: countAt(root, ["discovery", "natsd", "monitor_port"]),
      maxPayload,
    },
    keepers: { listener: listener.kept, dispatch: dispatch.kept },
    natsdLaunched: at(root, ["discovery", "natsd", "launch_matches"]) === true,
  };
}

/** What the run's manifest records of LABEL's session from its inputs and its stream reads. */
function runClientOf(root: unknown, label: Label): ClientFacts {
  const path = (...rest: string[]): Path => ["clients", label, ...rest];
  return {
    label,
    sessionId: textAt(root, path("session_id")),
    subject: textAt(root, path("subject")),
    consumer: textAt(root, path("consumer")),
    stream: textAt(root, path("stream")),
    injectEventId: textAt(root, path("inject", "event_id")),
    injectSeq: countAt(root, path("stored", "inject-stored", "seq")),
    injectBytes: countAt(root, path("inject", "bytes")),
    laterText: textAt(root, path("later", "text")),
    laterSeq: countAt(root, path("stored", "later-stored", "seq")),
    laterEventId: textAt(root, path("later", "delivered", "event_id")),
    calibrationLine: textAt(root, path("calibration", "first_line")),
    probeLine: textAt(root, path("probe_first_line")),
  };
}

/** The probes the run sent LABEL's session, in the order it sent them. */
function runProbesOf(root: unknown, label: Label): ProbeFacts[] {
  const list = at(root, ["clients", label, "probes"]);
  if (!Array.isArray(list)) fault(`it has no clients.${label}.probes`);
  return list.map((_: unknown, index: number) => {
    const path = (key: string): Path => ["clients", label, "probes", index, key];
    return {
      name: textAt(root, path("answer_prefix")),
      index: countAt(root, path("index")),
      dataBytes: countAt(root, path("data_bytes")),
      physicalBytes: countAt(root, path("physical_bytes")),
      relayFrameBytes: countAt(root, path("relay_frame_bytes")),
    };
  });
}

/** Every criterion of one session; returns what the verdict's summary keeps of it. For a Codex
 *  session that is also the route of each occurrence of the notice, the later message and the
 *  calibration (routes: the line of its record, its offset there, and queue or hook). */
function judgeClient(
  r: Reader,
  root: unknown,
  facts: ClientFacts,
  run: RunFacts,
  failures: string[]
): Record<string, unknown> {
  const label = facts.label;
  const stem = `${label}/stored-publish`;
  const publish = r.read(stem, () => {
    return parseStoredPublish(r.text(`${stem}.stdout`), r.text(`${stem}.stderr`));
  });
  if (publish !== null) failures.push(...storedPublishFailures(publish, facts));
  const later = r.read(`${label}/later-send`, () => httpOf(r, `${label}/later-send`));
  if (later !== null) failures.push(...laterSendFailures(answerFacts(later), facts));
  const stored = r.parsed(`${label}/later-stored.json`, parseStreamGet);
  if (stored !== null) failures.push(...laterStoredFailures(stored, facts));
  const consumers: [string, "before" | "injection" | "later message"][] = [
    ["consumer-before", "before"],
    ["consumer-after-later", "injection"],
    ["consumer-after-probes", "later message"],
  ];
  const floors: Record<string, number | null> = {};
  for (const [phase, passes] of consumers) {
    const name = `${label}/${phase}.json`;
    const info = r.parsed(name, parseConsumerInfo);
    floors[phase] = info?.ackFloorStreamSeq ?? null;
    if (info === null) continue;
    if (passes === "before") {
      failures.push(...consumerBeforeFailures(name, info, facts));
    } else {
      failures.push(...consumerAfterFailures(name, info, facts, passes));
    }
  }
  const transcript = transcriptOf(r, `snapshots/${label}.after-probes.jsonl`, facts);
  if (transcript !== null) failures.push(...transcriptFailures(facts, transcript));
  const probes = r.read(`${MANIFEST} (${label}'s probes)`, () => runProbesOf(root, label)) ?? [];
  const answers = probes.map((probe) => r.read(probe.name, () => httpOf(r, probe.name)));
  failures.push(...probeLadderFailures(label, probes, answers, run.maxPayload, run.ladderStep));
  const places = transcript?.places;
  const routes =
    places === undefined
      ? {}
      : { routes: { notice: places.notice, later: places.later, calibration: places.calibration } };
  return {
    session_id: facts.sessionId,
    transcript,
    ...routes,
    ack_floors: floors,
    probes: probes.map((probe, index) => ({
      probe: probe.name,
      data_bytes: probe.dataBytes,
      status: answers[index]?.status ?? null,
      refusal: answers[index]?.refusal ?? null,
    })),
  };
}

function verdictOf(failures: string[], summary: Record<string, unknown>): Verdict {
  const unique = [...new Set(failures)];
  return { pass: unique.length === 0, failures: unique, summary };
}

const RUN_DISCOVERY: DiscoveryFiles = {
  banner: "serve.stdout",
  listener: "discovery/ports/keep-listener-shared.port",
  dispatch: "discovery/ports/keep-dispatch.port",
  natsd: "discovery/natsd.log",
  sessions: "discovery/sessions.body",
  varz: "discovery/natsd-varz.body",
};

const RUN_HEALTHZ: readonly [string, HealthzKind][] = [
  ["discovery/listener-shared-healthz.body", "listener"],
  ["discovery/dispatch-healthz.body", "dispatch"],
  ["discovery/natsd-healthz.body", "natsd"],
];

/** The verdict of the run that DIR holds, against every criterion of the live check. */
export function judgeRun(dir: string): Verdict {
  const failures: string[] = [];
  const summary: Record<string, unknown> = { run: dir };
  const r = makeReader((name) => fileIn(dir, name), {}, failures);
  const root = r.parsed(MANIFEST, (text) => objectOf(parseJson(text, MANIFEST), MANIFEST));
  if (root === null) return verdictOf(failures, summary);
  summary.mode = at(root, ["mode"]) ?? null;
  summary.sources = at(root, ["sources"]) ?? null;
  summary.requested = at(root, ["sessions", "requested"]) ?? null;
  if (at(root, ["complete"]) !== true) {
    failures.push(`the run did not complete: ${JSON.stringify(at(root, ["failure"]) ?? null)}`);
  }
  const run = r.read(MANIFEST, () => runFactsOf(root));
  if (run === null) return verdictOf(failures, summary);
  if (!run.keepers.listener) failures.push("no held-port.py keeper held listener shared's port");
  if (!run.keepers.dispatch) failures.push("no held-port.py keeper held Dispatch's port");
  if (!run.natsdLaunched) {
    failures.push("natsd's two ports were not held by the one natsd the harness launches");
  }
  failures.push(...discoveryFailures(r, RUN_DISCOVERY, run.independent));
  healthzFailures(r, RUN_HEALTHZ, failures);
  const clients: ClientFacts[] = [];
  for (const label of run.requested) {
    const facts = r.read(`${MANIFEST} (${label})`, () => runClientOf(root, label));
    if (facts !== null) clients.push(facts);
  }
  const phases: [string, string][] = [
    ["snapshots/listener-shared.after-later.log", "after the later message"],
    ["snapshots/listener-shared.after-probes.log", "after the probes"],
  ];
  for (const [name, phase] of phases) {
    const shared = r.parsed(name, parseSharedListenerLog);
    if (shared !== null) failures.push(...sharedLogFailures(shared, clients, phase));
  }
  const sessions: Record<string, unknown> = {};
  for (const facts of clients) sessions[facts.label] = judgeClient(r, root, facts, run, failures);
  summary.sessions = sessions;
  return verdictOf(failures, summary);
}
