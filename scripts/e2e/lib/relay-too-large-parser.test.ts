import { describe, expect, test } from "bun:test";
import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import {
  type Answered,
  type ClientFacts,
  checkDiscoveryAgreement,
  type Discovered,
  type IndependentDiscovery,
  type ProbeFacts,
  probeAnswerFailures,
  probeLadderFailures,
  sharedLogFailures,
  transcriptFailures,
} from "./relay-too-large-criteria";
import { loadFixtureSet } from "./relay-too-large-fixtures";
import {
  answerFacts,
  type HealthzKind,
  healthzHealthy,
  type Label,
  LEGACY_WARN,
  NOTICE_SUMMARY,
  NOTICE_WARN,
  parseConsumerInfo,
  parseHealthz,
  parseHttpResponse,
  parseNatsdLog,
  parseNatsdVarz,
  parsePortFile,
  parseServeBanner,
  parseSessions,
  parseSharedListenerLog,
  parseStoredPublish,
  parseStreamGet,
  parseTranscript,
  type TranscriptReading,
  type TranscriptTargets,
} from "./relay-too-large-formats";
import { judgeRun } from "./relay-too-large-judge";
import { mutationExpect, mutationOutcome } from "./relay-too-large-mutation";
import { MUTATIONS } from "./relay-too-large-mutations";
import { checkFixtures } from "./relay-too-large-parser";

// The proof parser of relay-too-large-sessions.sh over the committed fixtures of every output it
// reads (scripts/e2e/testdata/relay-too-large/, whose manifest.json names each one's source and
// expected value): the fixture check as the driver's --check-fixtures runs it, each reader on its
// fixtures and on faults of its own, the criteria, each mutation, the judge of a run directory
// and the command lines.

const fixtures = join(import.meta.dir, "..", "testdata", "relay-too-large");
const parser = join(import.meta.dir, "relay-too-large-parser.ts");
const driver = join(import.meta.dir, "..", "relay-too-large-sessions.sh");
const scratch = temporaryDirectory("relay-too-large-parser-test");
const files = loadFixtureSet(fixtures);

function fixture(name: string): string {
  const text = files.get(name);
  if (text === undefined) throw new Error(`the fixtures hold no ${name}`);
  return text;
}

const manifest = JSON.parse(fixture("manifest.json"));
const expected = (key: string): unknown => manifest.expected[key];
const head = manifest.sides.head;

function targets(side: "head" | "baseline", label: Label): TranscriptTargets {
  const facts = manifest.sides[side].clients[label];
  return {
    eventId: facts.injectEventId,
    topic: facts.subject,
    size: facts.injectBytes,
    laterText: facts.laterText,
    calibrationLine: facts.calibrationLine,
    probeLine: facts.probeLine,
  };
}

function facts(side: "head" | "baseline", label: Label): ClientFacts {
  return { label, ...manifest.sides[side].clients[label] };
}

describe("the fixture check", () => {
  test("accepts the head's fixtures, rejects the baseline's and catches every mutation", () => {
    const check = checkFixtures(fixtures);
    expect(check.failures).toEqual([]);
    const caught = check.lines.filter((line) => line.startsWith("caught "));
    expect(caught).toHaveLength(MUTATIONS.length);
    const rejection = check.lines.filter((line) => line.startsWith("baseline rejected: "));
    for (const reason of [
      "pi transcript holds 0 notice records",
      "cc transcript holds 0 notice records",
      "0 notice WARN lines for session pi",
      "silent-acknowledgement WARN lines",
      "pi/probe-08 (1048417 bytes) was answered 200, not 413",
    ]) {
      expect(rejection.some((line) => line.includes(reason))).toBe(true);
    }
  }, 60000);
});

describe("each reader reads its fixtures as manifest.json expects", () => {
  test("the serve banners, port files, natsd logs and GET /v1/sessions", () => {
    for (const name of ["serve-banner-head.txt", "serve-banner-baseline.txt"]) {
      expect<unknown>(parseServeBanner(fixture(name))).toEqual(expected(name));
    }
    for (const side of ["head", "baseline"]) {
      for (const label of ["keep-listener-shared", "keep-dispatch"]) {
        const name = `ports/${label}-${side}.port`;
        expect<unknown>(parsePortFile(fixture(name))).toBe(expected(name));
      }
      const log = `natsd-ports-${side}.log`;
      expect<unknown>(parseNatsdLog(fixture(log))).toEqual(expected(log));
      const sessions = `sessions-${side}.body`;
      expect<unknown>(parseSessions(fixture(sessions))).toEqual(expected(sessions));
    }
  });

  test("natsd's /varz and the three /healthz bodies", () => {
    expect<unknown>(parseNatsdVarz(fixture("natsd-varz.body"))).toEqual(
      expected("natsd-varz.body")
    );
    const bodies: [string, HealthzKind][] = [
      ["listener-healthz.body", "listener"],
      ["dispatch-healthz.body", "dispatch"],
      ["natsd-healthz.body", "natsd"],
    ];
    for (const [name, kind] of bodies) {
      const health = parseHealthz(kind, fixture(name));
      expect<unknown>(health).toEqual(expected(name));
      expect(healthzHealthy(health)).toBe(true);
    }
  });

  test("natscli's acknowledgement, on stderr or on stdout", () => {
    const stderr = fixture("stored-publish.stderr");
    expect(fixture("stored-publish.stdout")).toBe("");
    expect<unknown>(parseStoredPublish("", stderr)).toEqual(expected("stored-publish"));
    expect<unknown>(parseStoredPublish(stderr, "")).toEqual(expected("stored-publish"));
  });

  test("the HTTP answers", () => {
    const stems = [
      "physical-413",
      "relay-413",
      "later-send",
      "baseline-physical-413",
      "baseline-admitted",
    ];
    for (const stem of stems) {
      const answer = parseHttpResponse(fixture(`${stem}.headers`), fixture(`${stem}.body`));
      expect<unknown>(answerFacts(answer)).toEqual(expected(stem));
    }
  });

  test("the consumer infos and the stream's copy of the later message", () => {
    for (const name of ["consumer-before.json", "consumer-after.json"]) {
      expect<unknown>(parseConsumerInfo(fixture(name))).toEqual(expected(name));
    }
    const stored = parseStreamGet(fixture("later-stored.json"));
    expect<unknown>(stored).toEqual(expected("later-stored.json"));
  });

  test("both clients' transcripts, which hold records the check does not count", () => {
    const transcripts: [string, "head" | "baseline", Label][] = [
      ["pi-notice.jsonl", "head", "pi"],
      ["claude-notice.jsonl", "head", "cc"],
      ["pi-baseline.jsonl", "baseline", "pi"],
      ["claude-baseline.jsonl", "baseline", "cc"],
    ];
    for (const [name, side, label] of transcripts) {
      const reading = parseTranscript(label, fixture(name), targets(side, label));
      expect<unknown>(reading).toEqual(expected(name));
    }
    // The Claude Code record that is no conversation entry quotes the notice's first words.
    expect(fixture("claude-notice.jsonl").split("\n")[1]).toContain(NOTICE_SUMMARY);
  });

  test("listener shared's logs", () => {
    for (const name of ["shared-head.log", "shared-baseline.log"]) {
      expect<unknown>(parseSharedListenerLog(fixture(name))).toEqual(expected(name));
    }
  });
});

describe("each reader refuses what is not its format", () => {
  const portFiles: [string | undefined, string][] = [
    [undefined, "the port file is missing"],
    ["", "the port file is empty"],
    ["59829", "the port file '59829' does not end its line"],
    ["59829\n1\n", "the port file holds 2 lines, not one"],
    ["0\n", "the port file holds '0', not one decimal port in 1..65535"],
    ["65536\n", "the port file holds 65536, past 65535"],
    ["port\n", "the port file holds 'port', not one decimal port"],
    ["059829\n", "the port file holds '059829', not one decimal port"],
  ];
  test.each(portFiles)("the port file %p", (text, message) => {
    expect(() => parsePortFile(text)).toThrow(message);
  });

  test("the port file at the ends of its range", () => {
    expect(parsePortFile("1\n")).toBe(1);
    expect(parsePortFile("65535\n")).toBe(65535);
  });

  test("the serve banner", () => {
    const banner = fixture("serve-banner-head.txt");
    const unserved = banner.split("\n").slice(0, -2).join("\n");
    expect(() => parseServeBanner("")).toThrow("holds 0 lines '== serve', not one");
    expect(() => parseServeBanner(unserved)).toThrow("has no serving line");
    expect(() => parseServeBanner(`${banner}${banner}`)).toThrow("holds 2 lines '== serve'");
  });

  test("natsd's log", () => {
    expect(() => parseNatsdLog("")).toThrow("natsd's log reports no client port");
    const client = "[1] [INF] Listening for client connections on 127.0.0.1:4222\n";
    expect(() => parseNatsdLog(client)).toThrow("natsd's log reports no monitor port");
  });

  test("an HTTP answer", () => {
    const ok = "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\n\r\n";
    const short = "HTTP/1.1 200 OK\r\nContent-Length: 3\r\n\r\n";
    expect(parseHttpResponse(ok, "{}")).toEqual({ status: 200, body: {}, refusal: null });
    expect(() => parseHttpResponse("HTTP/1.1 200 OK\r\n", "{}")).toThrow("empty line");
    expect(() => parseHttpResponse("200 OK\r\n\r\n", "{}")).toThrow("no HTTP status line");
    expect(() => parseHttpResponse(short, "{}")).toThrow("Content-Length says 3");
    expect(() => parseHttpResponse(ok, "{")).toThrow("the body is not JSON");
    expect(() => parseHttpResponse(ok, "[]")).toThrow("the body is not a JSON object");
    expect(() => parseHttpResponse(ok, '{"error":1}')).toThrow("error is not a string");
    const other = parseHttpResponse(ok, '{"error":"refused"}');
    expect(other.refusal).toEqual({ kind: "other", text: "refused" });
  });

  test("natscli's acknowledgement", () => {
    const line = "03:15:27 Stored in Stream: ENVOY_NOTIFICATIONS Sequence: 6\n";
    expect(() => parseStoredPublish("", "")).toThrow("printed no 'Stored in Stream");
    expect(() => parseStoredPublish(line, line)).toThrow("printed 2 'Stored in Stream'");
    const bad = "Stored in Stream: ENVOY.NOTIFICATIONS Sequence: 6";
    expect(() => parseStoredPublish(bad, "")).toThrow("is no stream name");
    expect(parseStoredPublish(line.replace("\n", "\r\n"), "").seq).toBe(6);
  });

  test("consumer info, the stream's copy, GET /v1/sessions and the /healthz bodies", () => {
    expect(() => parseConsumerInfo("{}")).toThrow("the consumer info's ack_floor");
    expect(() => parseStreamGet('{"data":"%%"}')).toThrow("data is not base64");
    expect(() => parseSessions("{}")).toThrow("GET /v1/sessions is not a JSON array");
    expect(() => parseSessions('[{"delivery":"consumer"}]')).toThrow("has no session_id");
    const dispatch = '{"ok":true}';
    expect(() => parseHealthz("dispatch", dispatch)).toThrow("has no nats");
    expect(healthzHealthy({ kind: "listener", status: "starting" })).toBe(false);
  });

  test("a transcript: a line that is not JSON, a line not yet ended, and what it counts", () => {
    const target = targets("head", "cc");
    const queued = JSON.stringify({
      type: "attachment",
      attachment: { type: "queued_command", prompt: target.laterText },
    });
    const meta = JSON.stringify({
      type: "user",
      isMeta: true,
      message: { role: "user", content: target.probeLine },
    });
    const reading = parseTranscript("cc", `${queued}\n${meta}\n{"type":`, target);
    expect(reading).toEqual({
      lines: 2,
      conversation: 1,
      notice: [],
      noticeLike: [],
      later: [1],
      calibration: [],
      probe: [],
    });
    const malformed = "line 2 of the pi transcript is not JSON";
    expect(() => parseTranscript("pi", "{}\nnot json\n", target)).toThrow(malformed);
  });

  test("listener shared's log", () => {
    const line = fixture("shared-head.log").split("\n")[1];
    const quiet = `${line.replace('"level":"WARN"', '"level":"INFO"')}\n`;
    expect(() => parseSharedListenerLog(quiet)).toThrow("at level INFO");
    const nameless = `${line.replace('"session_id"', '"session"')}\n`;
    expect(() => parseSharedListenerLog(nameless)).toThrow("has no session_id");
    expect(NOTICE_WARN).not.toBe(LEGACY_WARN);
  });
});

describe("the criteria", () => {
  const physical: Answered = {
    status: 413,
    refusal: { kind: "physical", bytes: 1048736, maxPayload: 1048576 },
  };
  const relayed: Answered = {
    status: 413,
    refusal: { kind: "relay", bytes: 1048417, frame: 1048737, maxPayload: 1048576 },
  };
  const first: ProbeFacts = head.probes.first;
  const second: ProbeFacts = { ...head.probes.last, index: 1 };
  const ladder = (answers: Answered[]) => {
    return probeLadderFailures("pi", [first, second], answers, 1048576, 160);
  };

  test("a probe ladder from a 413 with no relay frame to one that names it passes", () => {
    expect(ladder([physical, relayed])).toEqual([]);
  });

  test("a probe ladder that stops at a 200, ends without a relay frame, or goes on fails", () => {
    const admitted: Answered = { status: 200, refusal: null };
    const stopped = ladder([physical, admitted]).join("\n");
    expect(stopped).toContain("pi/probe-08 (1048417 bytes) was answered 200, not 413");
    const short = ladder([physical, physical]).join("\n");
    expect(short).toContain("is the last probe, and its 413 names no relay frame");
    const on = probeAnswerFailures(first, relayed, "middle", 1048576).join("\n");
    expect(on).toContain("naming a relay frame, and more probes followed it");
    const none = probeLadderFailures("pi", [], [], 1048576, 20);
    expect(none).toEqual(["pi: no probe of step 3 was sent"]);
    const skipped = probeLadderFailures("pi", [first, head.probes.last], [], 1048576, 160);
    expect(skipped).toEqual([
      "pi/probe-08 is probe 8, where the ladder's probe 1 stands",
      "pi/probe-08 is 1048417 bytes, where 8 steps of 160 below pi/probe-00's 1048577 make 1047297",
    ]);
  });

  const transcripts: [Label, string][] = [
    ["pi", "pi-notice.jsonl"],
    ["cc", "claude-notice.jsonl"],
  ];
  test.each(transcripts)("%s: the notice and later message in one record fail", (label, file) => {
    const target = targets("head", label);
    const lines = fixture(file).trimEnd().split("\n");
    lines[0] = lines[0].replace(NOTICE_SUMMARY, `${target.laterText} ${NOTICE_SUMMARY}`);
    lines.splice(2, 1);
    const reading = parseTranscript(label, `${lines.join("\n")}\n`, target);
    expect(transcriptFailures(facts("head", label), reading)).toEqual([
      `${label} transcript's notice (line 1) does not come before its later message (line 1)`,
    ]);
  });

  // The captured notice record with the injection's event id, topic or size made the start of a
  // longer one wherever the record names it: its summary still begins as a notice's does, and it
  // is no notice of the injection.
  type RunOn = (target: TranscriptTargets) => [string, string];
  const longer: [string, RunOn][] = [
    ["event id", (target) => [target.eventId, `${target.eventId}0`]],
    ["topic", (target) => [target.topic, `${target.topic}.0`]],
    ["size", (target) => [String(target.size), `${target.size}0`]],
  ];
  const runOn: [Label, string, string, RunOn][] = [];
  for (const [label, file] of transcripts) {
    for (const [what, values] of longer) runOn.push([label, what, file, values]);
  }
  test.each(runOn)("%s: a summary whose %s runs on is no notice", (label, _, file, values) => {
    const target = targets("head", label);
    const [value, runsOn] = values(target);
    const injection = `${target.eventId} on ${target.topic}, ${target.size} bytes`;
    const lines = fixture(file).trimEnd().split("\n");
    expect(lines[0]).toContain(`${NOTICE_SUMMARY} ${injection}`);
    lines[0] = lines[0].split(value).join(runsOn);
    const reading = parseTranscript(label, `${lines.join("\n")}\n`, target);
    const whole = expected(file) as TranscriptReading;
    expect(whole.notice).toEqual([1]);
    expect(reading).toEqual({ ...whole, notice: [] });
    const who = `${label} transcript`;
    const named = `${target.eventId} on ${target.topic} of ${target.size} bytes`;
    expect(transcriptFailures(facts("head", label), reading)).toEqual([
      `${who} holds 0 notice records naming ${target.eventId}, not one`,
      `${who} holds 1 records reading "${NOTICE_SUMMARY}" that name no ${named}`,
    ]);
  });

  test.each(transcripts)("%s: later message and calibration in one record fail", (label, file) => {
    const target = targets("head", label);
    const lines = fixture(file).trimEnd().split("\n");
    lines[2] = lines[2].replace(target.laterText, `${target.laterText} ${target.calibrationLine}`);
    lines.splice(3, 1);
    const reading = parseTranscript(label, `${lines.join("\n")}\n`, target);
    expect(transcriptFailures(facts("head", label), reading)).toEqual([
      `${label} transcript's calibration (line 3) does not come after its later message (line 3)`,
    ]);
  });

  test("a transcript or a log with what main writes fails, naming it", () => {
    const pi = facts("baseline", "pi");
    const transcript = fixture("pi-baseline.jsonl");
    const reading = parseTranscript("pi", transcript, targets("baseline", "pi"));
    const failures = transcriptFailures(pi, reading);
    const missing = `pi transcript holds 0 notice records naming ${pi.injectEventId}, not one`;
    expect(failures).toEqual([missing]);
    const legacy = parseSharedListenerLog(fixture("shared-head.log"));
    legacy.legacy.push({ ...legacy.notices[0], line: 7 });
    const clients = [facts("head", "pi"), facts("head", "cc")];
    const sid = clients[0].sessionId;
    const lines = `holds 1 silent-acknowledgement WARN lines ("${LEGACY_WARN}")`;
    const want = `listener shared's log after the probes ${lines} for session pi (${sid}), not 0`;
    expect(sharedLogFailures(legacy, clients, "after the probes")).toEqual([want]);
  });

  test("discovered values that disagree with the independent record fail", () => {
    const found: Discovered = {
      banner: parseServeBanner(fixture("serve-banner-head.txt")),
      listenerPort: parsePortFile(fixture("ports/keep-listener-shared-head.port")),
      dispatchPort: parsePortFile(fixture("ports/keep-dispatch-head.port")),
      natsd: parseNatsdLog(fixture("natsd-ports-head.log")),
      sessions: parseSessions(fixture("sessions-head.body")),
      varz: parseNatsdVarz(fixture("natsd-varz.body")),
    };
    const want: IndependentDiscovery = head.independent;
    expect(checkDiscoveryAgreement(found, want)).toEqual([]);
    const port = want.listenerPort + 1;
    const moved = checkDiscoveryAgreement({ ...found, listenerPort: port }, want);
    const record = `and the independent record is ${want.listenerPort}`;
    expect(moved).toEqual([`the listener shared port file names ${port}, ${record}`]);
  });
});

describe("each mutation of the fixtures fails the check with its own diagnostic", () => {
  const mutations = MUTATIONS.map((mutation) => [mutation.name, mutation] as const);
  test.each(mutations)("%s", (_, mutation) => {
    expect(mutationOutcome(files, mutation)).toEqual({
      caught: true,
      diagnostic: expect.stringContaining(mutationExpect(files, mutation)),
    });
  });
});

describe("the judge of a run directory", () => {
  /** A run directory in the driver's layout, its pi session's outputs the head's fixtures and its
   *  cc session's outputs missing but for its transcript, with a ladder of two probes 160 bytes
   *  apart (probe 0 and probe 8 of the capture). */
  function runDirectory(name: string): string {
    const dir = join(scratch, name);
    const copies: [string, string][] = [
      ["serve.stdout", "serve-banner-head.txt"],
      ["discovery/ports/keep-listener-shared.port", "ports/keep-listener-shared-head.port"],
      ["discovery/ports/keep-dispatch.port", "ports/keep-dispatch-head.port"],
      ["discovery/natsd.log", "natsd-ports-head.log"],
      ["discovery/sessions.body", "sessions-head.body"],
      ["discovery/natsd-varz.body", "natsd-varz.body"],
      ["discovery/listener-shared-healthz.body", "listener-healthz.body"],
      ["discovery/dispatch-healthz.body", "dispatch-healthz.body"],
      ["discovery/natsd-healthz.body", "natsd-healthz.body"],
      ["snapshots/listener-shared.after-later.log", "shared-head.log"],
      ["snapshots/listener-shared.after-probes.log", "shared-head.log"],
      ["snapshots/pi.after-probes.jsonl", "pi-notice.jsonl"],
      ["snapshots/cc.after-probes.jsonl", "claude-notice.jsonl"],
      ["pi/stored-publish.stdout", "stored-publish.stdout"],
      ["pi/stored-publish.stderr", "stored-publish.stderr"],
      ["pi/later-send.headers", "later-send.headers"],
      ["pi/later-send.body", "later-send.body"],
      ["pi/later-stored.json", "later-stored.json"],
      ["pi/consumer-before.json", "consumer-before.json"],
      ["pi/consumer-after-later.json", "consumer-after.json"],
      ["pi/consumer-after-probes.json", "consumer-after.json"],
      ["pi/probe-00.headers", "physical-413.headers"],
      ["pi/probe-00.body", "physical-413.body"],
      ["pi/probe-01.headers", "relay-413.headers"],
      ["pi/probe-01.body", "relay-413.body"],
    ];
    for (const [to, from] of copies) {
      mkdirSync(dirname(join(dir, to)), { recursive: true });
      writeFileSync(join(dir, to), fixture(from));
    }
    const independent = head.independent;
    const client = (label: Label) => {
      const known = head.clients[label];
      const transcript = label === "pi" ? independent.piTranscript : independent.ccTranscript;
      const probes = [head.probes.first, head.probes.last];
      return {
        session_id: known.sessionId,
        subject: known.subject,
        consumer: known.consumer,
        stream: known.stream,
        transcript,
        inject: { event_id: known.injectEventId, bytes: known.injectBytes },
        stored: {
          "inject-stored": { seq: known.injectSeq },
          "later-stored": { seq: known.laterSeq },
        },
        later: { text: known.laterText, delivered: { event_id: known.laterEventId } },
        calibration: { first_line: known.calibrationLine },
        probe_first_line: known.probeLine,
        probes: probes.map((probe: ProbeFacts, index: number) => ({
          index,
          data_bytes: probe.dataBytes,
          physical_bytes: probe.physicalBytes,
          relay_frame_bytes: probe.relayFrameBytes,
          answer_prefix: `${label}/probe-0${index}`,
        })),
      };
    };
    const run = {
      schema: "relay-too-large-capture/1",
      mode: "live",
      complete: true,
      constants: { max_payload: 1048576, inject_bytes: 1048476, ladder_step: 160 },
      command: { harness: { env: { SESSION_DELIVERY_EVIDENCE_DIR: independent.evidenceDir } } },
      harness: { pid: independent.harnessPid },
      discovery: {
        ports: [
          { label: "keep-listener-shared", port: independent.listenerPort, producer: { pid: 1 } },
          { label: "keep-dispatch", port: independent.dispatchPort, producer: { pid: 2 } },
        ],
        natsd: {
          client_port: independent.natsdClientPort,
          monitor_port: independent.natsdMonitorPort,
          launch_matches: true,
        },
      },
      clients: { pi: client("pi"), cc: client("cc") },
    };
    writeFileSync(join(dir, "manifest.json"), `${JSON.stringify(run, null, 2)}\n`);
    return dir;
  }

  test("holds each session to every criterion, and names each output it misses", () => {
    const verdict = judgeRun(runDirectory("run"));
    expect(verdict.failures).toEqual([
      "cc/stored-publish: cc/stored-publish.stdout is missing",
      "cc/later-send: cc/later-send.headers is missing",
      "cc/later-stored.json: cc/later-stored.json is missing",
      "cc/consumer-before.json: cc/consumer-before.json is missing",
      "cc/consumer-after-later.json: cc/consumer-after-later.json is missing",
      "cc/consumer-after-probes.json: cc/consumer-after-probes.json is missing",
      "cc/probe-00: cc/probe-00.headers is missing",
      "cc/probe-01: cc/probe-01.headers is missing",
    ]);
    expect(verdict.pass).toBe(false);
    const sessions = verdict.summary.sessions as Record<string, { probes: unknown[] }>;
    expect(sessions.pi.probes).toEqual([
      {
        probe: "pi/probe-00",
        data_bytes: 1048577,
        status: 413,
        refusal: { kind: "physical", bytes: 1048736, maxPayload: 1048576 },
      },
      {
        probe: "pi/probe-01",
        data_bytes: 1048417,
        status: 413,
        refusal: { kind: "relay", bytes: 1048417, frame: 1048737, maxPayload: 1048576 },
      },
    ]);
  });

  test("fails a run that stopped at a 200, and a run that did not complete", () => {
    const dir = runDirectory("admitted");
    writeFileSync(join(dir, "pi/probe-01.headers"), fixture("baseline-admitted.headers"));
    writeFileSync(join(dir, "pi/probe-01.body"), fixture("baseline-admitted.body"));
    const path = join(dir, "manifest.json");
    const run = JSON.parse(readFileSync(path, "utf8"));
    run.complete = false;
    run.failure = { step: "probes", reason: "stopped" };
    writeFileSync(path, JSON.stringify(run));
    const failures = judgeRun(dir).failures.join("\n");
    expect(failures).toContain("pi/probe-01 (1048417 bytes) was answered 200, not 413");
    expect(failures).toContain('the run did not complete: {"step":"probes","reason":"stopped"}');
  });
});

describe("the command lines", () => {
  const env = {
    PATH: `${dirname(process.execPath)}:${process.env.PATH ?? ""}`,
    ...bunCacheOff,
    HOME: scratch,
  };

  test("relay-too-large-sessions.sh --check-fixtures runs the fixture check alone", () => {
    const run = Bun.spawnSync(["bash", driver, "--check-fixtures", fixtures], {
      env,
      stdout: "pipe",
      stderr: "pipe",
    });
    expect(run.exitCode).toBe(0);
    expect(run.stdout.toString()).toContain("PASS: the head's fixtures pass");
  }, 60000);

  // Each command line the driver refuses, exit 2, before it runs anything. An option whose value
  // is empty is refused, and not read as no option: beside a valid --check-fixtures, such an
  // option would leave the fixture check to run alone and pass.
  const refusals: [string[]][] = [
    [["--check-fixtures"]],
    [["--check-fixtures", join(scratch, "none")]],
    [["--check-fixtures", fixtures, "--build-from", "0".repeat(40)]],
    [["--check-fixtures", fixtures, "--evidence", scratch]],
    [["--check-fixtures", "", "--check-fixtures", fixtures]],
    [["--check-fixtures", fixtures, "--evidence", ""]],
    [["--check-fixtures", fixtures, "--capture-fixtures", ""]],
    [["--check-fixtures", fixtures, "--build-from", ""]],
    [["--check-fixtures", fixtures, "--plugins-from", ""]],
  ];
  test.each(refusals)("relay-too-large-sessions.sh %p is refused", (args) => {
    const run = Bun.spawnSync(["bash", driver, ...args], { env, stdout: "pipe", stderr: "pipe" });
    expect(run.exitCode).toBe(2);
  });

  test("the parser's --check-fixtures fails a directory that misses a fixture", () => {
    const dir = join(scratch, "fixtures");
    for (const [name, text] of files) {
      if (name === "relay-413.body") continue;
      mkdirSync(dirname(join(dir, name)), { recursive: true });
      writeFileSync(join(dir, name), text);
    }
    const run = Bun.spawnSync([process.execPath, parser, "--check-fixtures", dir], {
      env,
      stdout: "pipe",
      stderr: "pipe",
    });
    expect(run.exitCode).toBe(1);
    const row = "listener physical-limit 413 and relay-room 413";
    expect(run.stdout.toString()).toContain(`FAIL fixture relay-413.body (${row}) is missing`);
  }, 60000);

  test("the parser's --judge writes its verdict, and fails a directory that holds no run", () => {
    const dir = join(scratch, "empty");
    mkdirSync(dir);
    const run = Bun.spawnSync([process.execPath, parser, "--judge", dir], {
      env,
      stdout: "pipe",
      stderr: "pipe",
    });
    expect(run.exitCode).toBe(1);
    const verdict = JSON.parse(readFileSync(join(dir, "verdict.json"), "utf8"));
    expect(verdict).toEqual({
      pass: false,
      failures: ["manifest.json: manifest.json is missing"],
      summary: { run: dir },
    });
  });

  test("the parser refuses a wrong command line", () => {
    for (const args of [[], ["--judge"], ["--other", fixtures], ["--judge", join(scratch, "no")]]) {
      const run = Bun.spawnSync([process.execPath, parser, ...args], {
        env,
        stdout: "pipe",
        stderr: "pipe",
      });
      expect(run.exitCode).toBe(2);
      expect(run.stderr.toString()).toContain("usage: relay-too-large-parser.ts");
    }
  });
});
