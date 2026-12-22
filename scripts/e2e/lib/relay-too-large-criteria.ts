import {
  type AnswerFacts,
  type BannerSession,
  type ConsumerInfo,
  LABELS,
  type Label,
  LEGACY_WARN,
  type NatsdPorts,
  type NatsdVarz,
  NOTICE_SUMMARY,
  type ServeBanner,
  type SessionRow,
  type SharedLogReading,
  type StoredMessage,
  type StoredPublish,
  type TranscriptReading,
  type TranscriptTarget,
} from "./relay-too-large-formats";

// The criteria of the live check of a message too large to relay. Each holds what the readers
// (relay-too-large-formats.ts) read of a run's outputs to what the run is known to hold from its
// inputs and its reads of the stream, and returns each failure it finds, none for a pass. The judge
// of a run (relay-too-large-judge.ts) and the fixture check (relay-too-large-fixtures.ts) both
// judge by them.

/** What a session's run is known to hold from its inputs and from reads of the stream, never from
 *  the outputs these criteria judge. */
export interface ClientFacts {
  label: Label;
  sessionId: string;
  subject: string;
  consumer: string;
  stream: string;
  injectEventId: string;
  injectSeq: number;
  injectBytes: number;
  laterText: string;
  laterSeq: number;
  laterEventId: string;
  calibrationLine: string;
  probeLine: string;
}

/** Where the first occurrence of TARGET lies in READING: its record's line, then its offset in
 *  that record's text. An Oh My Pi or Claude Code record is one message, at offset 0; a Codex hook
 *  record quotes each message it carries at an offset of its own (places). */
function firstPlace(reading: TranscriptReading, target: TranscriptTarget): [number, number] {
  const place = reading.places?.[target][0];
  return place === undefined ? [reading[target][0], 0] : [place.line, place.offset];
}

function comesBefore(reading: TranscriptReading, a: TranscriptTarget, b: TranscriptTarget) {
  const [first, second] = [firstPlace(reading, a), firstPlace(reading, b)];
  return first[0] < second[0] || (first[0] === second[0] && first[1] < second[1]);
}

/** Where the first occurrence of TARGET lies, in words: its line, and in a Codex rollout its
 *  character in that line's record. */
function placeWords(reading: TranscriptReading, target: TranscriptTarget): string {
  const place = reading.places?.[target][0];
  if (place === undefined) return `line ${reading[target][0]}`;
  return `line ${place.line}, character ${place.offset}`;
}

/** One notice of the injection, then the later message, then the calibration, each once and in a
 *  separate record, or in a Codex hook record at separate places in that order; nothing of a
 *  probe. */
export function transcriptFailures(facts: ClientFacts, reading: TranscriptReading): string[] {
  const failures: string[] = [];
  const who = `${facts.label} transcript`;
  const { notice, noticeLike, later, calibration, probe } = reading;
  if (notice.length !== 1) {
    failures.push(
      `${who} holds ${notice.length} notice records naming ${facts.injectEventId}, not one`
    );
  }
  const stray = noticeLike.length - notice.length;
  if (stray > 0) {
    failures.push(
      `${who} holds ${stray} records reading "${NOTICE_SUMMARY}" that name no ${facts.injectEventId} on ${facts.subject} of ${facts.injectBytes} bytes`
    );
  }
  if (later.length !== 1) {
    failures.push(
      `${who} holds ${later.length} later-message records ("${facts.laterText}"), not one`
    );
  }
  if (notice.length === 1 && later.length === 1 && !comesBefore(reading, "notice", "later")) {
    const [from, to] = [placeWords(reading, "notice"), placeWords(reading, "later")];
    failures.push(`${who}'s notice (${from}) does not come before its later message (${to})`);
  }
  if (probe.length > 0) {
    failures.push(
      `${who} holds ${probe.length} probe records ("${facts.probeLine}", lines ${probe.join(", ")}): nothing of the probes may reach the session`
    );
  }
  if (calibration.length !== 1) {
    failures.push(
      `${who} holds ${calibration.length} calibration records ("${facts.calibrationLine}"), not one`
    );
  } else if (later.length === 1 && !comesBefore(reading, "later", "calibration")) {
    const [from, to] = [placeWords(reading, "calibration"), placeWords(reading, "later")];
    failures.push(`${who}'s calibration (${from}) does not come after its later message (${to})`);
  }
  return failures;
}

/** Up to line UPTO of READING: exactly one notice WARN line for each session, naming its
 *  injection's stream sequence, event id and topic, none for another session, and no
 *  silent-acknowledgement WARN line. */
export function sharedLogFailures(
  reading: SharedLogReading,
  clients: ClientFacts[],
  phase: string,
  upTo = Number.POSITIVE_INFINITY
): string[] {
  const failures: string[] = [];
  const log = `listener shared's log ${phase}`;
  const notices = reading.notices.filter((warn) => warn.line <= upTo);
  const legacy = reading.legacy.filter((warn) => warn.line <= upTo);
  const known = new Set(clients.map((facts) => facts.sessionId));
  for (const warn of [...notices, ...legacy]) {
    if (!known.has(warn.sessionId)) {
      failures.push(
        `listener shared's log line ${warn.line} is a relay WARN line for session ${warn.sessionId}, no session of this run`
      );
    }
  }
  for (const facts of clients) {
    const who = `session ${facts.label} (${facts.sessionId})`;
    const own = notices.filter((warn) => warn.sessionId === facts.sessionId);
    if (own.length !== 1) {
      failures.push(`${log} holds ${own.length} notice WARN lines for ${who}, not one`);
    }
    for (const warn of own) {
      const where = `listener shared's log line ${warn.line}, ${facts.label}'s notice WARN line,`;
      if (warn.streamSeq !== facts.injectSeq) {
        failures.push(
          `${where} names stream sequence ${warn.streamSeq}, not the injection's ${facts.injectSeq}`
        );
      }
      if (warn.eventId !== facts.injectEventId) {
        failures.push(
          `${where} names event ${warn.eventId}, not the injection's ${facts.injectEventId}`
        );
      }
      if (warn.topic !== facts.subject) {
        failures.push(`${where} names topic ${warn.topic}, not ${facts.subject}`);
      }
    }
    const silent = legacy.filter((warn) => warn.sessionId === facts.sessionId).length;
    if (silent > 0) {
      failures.push(
        `${log} holds ${silent} silent-acknowledgement WARN lines ("${LEGACY_WARN}") for ${who}, not 0`
      );
    }
  }
  return failures;
}

function consumerIdentityFailures(what: string, info: ConsumerInfo, facts: ClientFacts): string[] {
  const failures: string[] = [];
  if (info.name !== facts.consumer) {
    failures.push(`${what} names consumer ${info.name}, not ${facts.consumer}`);
  }
  if (info.stream !== facts.stream) {
    failures.push(`${what} names stream ${info.stream}, not ${facts.stream}`);
  }
  return failures;
}

/** The session's consumer before the injection: its ack floor short of it. */
export function consumerBeforeFailures(
  what: string,
  info: ConsumerInfo,
  facts: ClientFacts
): string[] {
  const failures = consumerIdentityFailures(what, info, facts);
  if (info.ackFloorStreamSeq >= facts.injectSeq) {
    failures.push(
      `${what}: its ack floor ${info.ackFloorStreamSeq} is already at the injection's stream sequence ${facts.injectSeq}`
    );
  }
  return failures;
}

/** The session's consumer once it settled: its ack floor at or past the stream sequence of the
 *  injection (after the later message) or of the later message (after the probes). */
export function consumerAfterFailures(
  what: string,
  info: ConsumerInfo,
  facts: ClientFacts,
  passes: "injection" | "later message"
): string[] {
  const failures = consumerIdentityFailures(what, info, facts);
  const seq = passes === "injection" ? facts.injectSeq : facts.laterSeq;
  if (info.ackFloorStreamSeq < seq) {
    failures.push(
      `${what}: its ack floor ${info.ackFloorStreamSeq} has not passed the ${passes}'s stream sequence ${seq}`
    );
  }
  return failures;
}

/** natscli's acknowledgement names the stream, and the sequence it holds the injection at. */
export function storedPublishFailures(publish: StoredPublish, facts: ClientFacts): string[] {
  const failures: string[] = [];
  const who = `natscli acknowledged the injection of ${facts.label}`;
  if (publish.stream !== facts.stream) {
    failures.push(`${who} in stream ${publish.stream}, not ${facts.stream}`);
  }
  if (publish.seq !== facts.injectSeq) {
    failures.push(`${who} at sequence ${publish.seq}; the stream holds it at ${facts.injectSeq}`);
  }
  return failures;
}

/** The later send is answered 200, for the session, with the message the stream holds. */
export function laterSendFailures(answer: AnswerFacts, facts: ClientFacts): string[] {
  const who = `the later send to ${facts.label}`;
  if (answer.status !== 200) return [`${who} was answered ${answer.status}, not 200`];
  const pairs: [string, string | null, string][] = [
    ["event", answer.eventId, facts.laterEventId],
    ["recipient", answer.recipient, facts.sessionId],
    ["topic", answer.topic, facts.subject],
    ["summary", answer.payloadSummary, facts.laterText],
  ];
  const failures: string[] = [];
  for (const [field, seen, want] of pairs) {
    if (seen !== want) failures.push(`${who} answered ${field} ${String(seen)}, not ${want}`);
  }
  return failures;
}

/** The stream's copy of the later message is on the session's subject, at its sequence. */
export function laterStoredFailures(stored: StoredMessage, facts: ClientFacts): string[] {
  const who = `the stored later message of ${facts.label}`;
  const pairs: [string, string | number, string | number][] = [
    ["subject", stored.subject, facts.subject],
    ["stream sequence", stored.seq, facts.laterSeq],
    ["event", stored.eventId, facts.laterEventId],
    ["summary", stored.payloadSummary, facts.laterText],
  ];
  const failures: string[] = [];
  for (const [field, seen, want] of pairs) {
    if (seen !== want) failures.push(`${who} has ${field} ${seen}, not ${want}`);
  }
  return failures;
}

/** A probe of step 3, as its inputs and the calibration's stored copy size it. */
export interface ProbeFacts {
  name: string;
  index: number;
  dataBytes: number;
  physicalBytes: number;
  relayFrameBytes: number;
}

/** Where a probe stands in step 3: its first, a middle one, its last, or its only one. */
type Place = "first" | "middle" | "last" | "only";

/** The status and the refusal of an answer, all a probe's criteria read. */
export type Answered = Pick<AnswerFacts, "status" | "refusal">;

/** A probe's answer: a 413 naming no relay frame but for the last probe, whose 413 names the
 *  relay frame; each with the sizes its inputs give and the server's max payload. */
export function probeAnswerFailures(
  probe: ProbeFacts,
  answer: Answered,
  place: Place,
  maxPayload: number
): string[] {
  const what = `${probe.name} (${probe.dataBytes} bytes)`;
  const first = place === "first" || place === "only";
  const last = place === "last" || place === "only";
  const failures: string[] = [];
  if (answer.status !== 413) {
    failures.push(
      `${what} was answered ${answer.status}, not 413: step 3 stops at the first answer that is not 413, and that answer fails the check`
    );
    if (!last) failures.push(`${what} was answered ${answer.status}, and more probes followed it`);
    return failures;
  }
  const refusal = answer.refusal;
  if (refusal === null) return [`${what} was answered 413 with no error in its body`];
  if (refusal.kind === "other") {
    failures.push(
      `${what} was answered 413 with an error that names neither a physical size nor a relay frame: ${refusal.text}`
    );
    return failures;
  }
  if (refusal.maxPayload !== maxPayload) {
    failures.push(
      `${what} was refused against a max payload of ${refusal.maxPayload} bytes, not ${maxPayload}`
    );
  }
  if (refusal.kind === "relay") {
    if (first) {
      failures.push(
        `${what} is the first probe, and its 413 names a relay frame: step 3 starts from a text the route refuses naming none`
      );
    }
    if (!last) {
      failures.push(`${what} was answered 413 naming a relay frame, and more probes followed it`);
    }
    if (refusal.bytes !== probe.dataBytes) {
      failures.push(
        `${what} was refused as a message of ${refusal.bytes} bytes; the probe's envelope is ${probe.dataBytes}`
      );
    }
    if (refusal.frame !== probe.relayFrameBytes) {
      failures.push(
        `${what} was refused for a relay frame of ${refusal.frame} bytes; the envelope and the relay's header bound make ${probe.relayFrameBytes}`
      );
    }
    return failures;
  }
  if (refusal.kind === "envelope") {
    failures.push(
      `${what} was answered 413 for an envelope of ${refusal.bytes} bytes alone, main's size check, not for the message with its headers`
    );
  } else if (refusal.bytes !== probe.physicalBytes) {
    failures.push(
      `${what} was refused as a message of ${refusal.bytes} bytes with its headers; the probe's envelope and headers are ${probe.physicalBytes}`
    );
  }
  if (last) {
    failures.push(
      `${what} is the last probe, and its 413 names no relay frame: step 3 ends at a 413 that names one`
    );
  }
  return failures;
}

/** LAST stands as many steps of STEP bytes below FIRST as their indexes are apart. */
export function probeStepFailures(first: ProbeFacts, last: ProbeFacts, step: number): string[] {
  const steps = last.index - first.index;
  const want = first.dataBytes - step * steps;
  if (steps > 0 && last.dataBytes === want) return [];
  return [
    `${last.name} is ${last.dataBytes} bytes, where ${steps} steps of ${step} below ${first.name}'s ${first.dataBytes} make ${want}`,
  ];
}

function placeOf(index: number, count: number): Place {
  if (count === 1) return "only";
  if (index === 0) return "first";
  return index === count - 1 ? "last" : "middle";
}

/** Step 3 of the live check: from a 413 naming no relay frame, 20 bytes shorter at a time, to
 *  the first 413 naming the relay frame, with no answer that is not 413 and nothing after it. */
export function probeLadderFailures(
  label: Label,
  probes: ProbeFacts[],
  answers: (Answered | null)[],
  maxPayload: number,
  step: number
): string[] {
  if (probes.length === 0) return [`${label}: no probe of step 3 was sent`];
  const failures: string[] = [];
  for (const [index, probe] of probes.entries()) {
    if (probe.index !== index) {
      failures.push(
        `${probe.name} is probe ${probe.index}, where the ladder's probe ${index} stands`
      );
    }
    if (index > 0) failures.push(...probeStepFailures(probes[index - 1], probe, step));
    const answer = answers[index];
    if (answer === null || answer === undefined) continue;
    const place = placeOf(index, probes.length);
    failures.push(...probeAnswerFailures(probe, answer, place, maxPayload));
  }
  return failures;
}

/** The run's own record of the sessions it requested, by label, and of where the harness keeps
 *  each (its session id, its transcript and the directory that holds it), with the harness's
 *  evidence directory and pid: what the serve banner must name, and nothing else. */
export interface IndependentBanner {
  sessions: Partial<Record<Label, BannerSession>>;
  evidenceDir: string;
  harnessPid: number;
}

/** What the run's discovery is known to be from reads other than the banner, the port files and
 *  natsd's log: the processes holding each socket, the files the run copied, its own inputs. */
export interface IndependentDiscovery extends IndependentBanner {
  listenerPort: number;
  dispatchPort: number;
  natsdClientPort: number;
  natsdMonitorPort: number;
  maxPayload: number;
}

/** How the banner's diagnostics name each session's fields; an Oh My Pi session's banner names no
 *  directory. */
type BannerWords = { session: string; transcript: string; home?: string };
const BANNER_WORDS: Readonly<Record<Label, BannerWords>> = {
  pi: { session: "Oh My Pi session", transcript: "Oh My Pi transcript" },
  cc: {
    session: "Claude Code session",
    transcript: "Claude Code transcript",
    home: "CLAUDE_CONFIG_DIR",
  },
  codex: { session: "Codex session", transcript: "Codex transcript", home: "CODEX_HOME" },
};

/** The sessions the banner names, against those the run requested: the same set, each with the
 *  id, transcript and directory the run's own record holds; and the evidence directory and pid. */
export function bannerFailures(banner: ServeBanner, want: IndependentBanner): string[] {
  const failures: string[] = [];
  const pairs: [string, string | number | undefined, string | number | undefined][] = [];
  for (const label of LABELS) {
    const seen = banner.sessions[label];
    const asked = want.sessions[label];
    const words = BANNER_WORDS[label];
    if (asked === undefined) {
      if (seen !== undefined) {
        const named = `the serve banner names ${words.session} ${seen.id}`;
        failures.push(`${named}, which the run did not request`);
      }
      continue;
    }
    if (seen === undefined) {
      failures.push(`the serve banner names no ${words.session}, and the run requested one`);
      continue;
    }
    pairs.push([words.session, seen.id, asked.id]);
    pairs.push([words.transcript, seen.transcript, asked.transcript]);
    if (words.home !== undefined) pairs.push([words.home, seen.home, asked.home]);
  }
  pairs.push(
    ["evidence directory", banner.evidenceDir, want.evidenceDir],
    ["harness pid", banner.harnessPid, want.harnessPid]
  );
  for (const [what, seen, expected] of pairs) {
    if (seen !== expected) {
      failures.push(`the banner's ${what} is ${seen}, and the independent record is ${expected}`);
    }
  }
  return failures;
}

/** What discovery read from the banner, the port files, natsd's log, GET /v1/sessions and natsd's
 *  /varz; null for what could not be read. */
export interface Discovered {
  banner: ServeBanner | null;
  listenerPort: number | null;
  dispatchPort: number | null;
  natsd: NatsdPorts | null;
  sessions: SessionRow[] | null;
  varz: NatsdVarz | null;
}

function sessionsFailures(rows: SessionRow[], ids: string[]): string[] {
  const failures: string[] = [];
  for (const id of ids) {
    const own = rows.filter((row) => row.sessionId === id);
    if (own.length !== 1 || own[0].delivery !== "consumer") {
      failures.push(`GET /v1/sessions has no single row of session ${id} with delivery consumer`);
    }
  }
  return failures;
}

/** Every discovered value against the independent record of it. */
export function checkDiscoveryAgreement(found: Discovered, want: IndependentDiscovery): string[] {
  const failures: string[] = [];
  const { banner, listenerPort, dispatchPort, natsd, sessions, varz } = found;
  if (banner !== null) {
    failures.push(...bannerFailures(banner, want));
    if (dispatchPort !== null && banner.dispatchUrl !== `http://127.0.0.1:${dispatchPort}`) {
      failures.push(
        `the banner's Dispatch URL is ${banner.dispatchUrl}, and the Dispatch port file names ${dispatchPort}`
      );
    }
  }
  const ports: [string, number | null, number][] = [
    ["the listener shared port file names", listenerPort, want.listenerPort],
    ["the Dispatch port file names", dispatchPort, want.dispatchPort],
    ["natsd's log reports client port", natsd?.clientPort ?? null, want.natsdClientPort],
    ["natsd's log reports monitor port", natsd?.monitorPort ?? null, want.natsdMonitorPort],
  ];
  for (const [what, seen, expected] of ports) {
    if (seen !== null && seen !== expected) {
      failures.push(`${what} ${seen}, and the independent record is ${expected}`);
    }
  }
  if (sessions !== null) {
    const ids = LABELS.flatMap((label) => want.sessions[label]?.id ?? []);
    failures.push(...sessionsFailures(sessions, ids));
  }
  if (varz !== null && varz.maxPayload !== want.maxPayload) {
    failures.push(
      `natsd's /varz names max_payload ${varz.maxPayload}, and the server's bound is ${want.maxPayload}`
    );
  }
  if (varz !== null && natsd !== null && varz.port !== natsd.clientPort) {
    failures.push(
      `natsd's /varz names client port ${varz.port}, and natsd's log reports ${natsd.clientPort}`
    );
  }
  return failures;
}
