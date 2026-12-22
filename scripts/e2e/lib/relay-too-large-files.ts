import { existsSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { isDeepStrictEqual } from "node:util";
import {
  type ClientFacts,
  checkDiscoveryAgreement,
  type Discovered,
  type IndependentDiscovery,
} from "./relay-too-large-criteria";
import {
  fault,
  type HealthzKind,
  type HttpAnswer,
  healthzHealthy,
  parseHealthz,
  parseHttpResponse,
  parseNatsdLog,
  parseNatsdVarz,
  parsePortFile,
  parseServeBanner,
  parseSessions,
  parseTranscript,
  reasonOf,
  type TranscriptReading,
  type TranscriptTargets,
} from "./relay-too-large-formats";

// The reading of the files a run directory or a fixture directory holds, which the judge of a run
// (relay-too-large-judge.ts) and the fixture check (relay-too-large-fixtures.ts) both read through:
// each parse a failure where it throws, and a failure where it reads other than the value its
// manifest.json expects. Discovery's reads and its /healthz check are here too, given only the
// names of the files, so the fixture check holds its discovery fixtures to the rule the judge holds
// a run's discovery to.

/** The manifest each directory holds: a run's record of itself, or the fixtures' sources and
 *  expected values. */
export const MANIFEST = "manifest.json";

/** Reads named files, each parse a failure where it throws and, where an expected value is
 *  recorded under its key, a failure where it reads anything else. */
export interface Reader {
  file: (name: string) => string | undefined;
  text: (name: string) => string;
  read: <T>(key: string, parse: () => T, project?: (value: T) => unknown) => T | null;
  parsed: <T>(name: string, parse: (text: string) => T) => T | null;
}

export function makeReader(
  file: (name: string) => string | undefined,
  expected: Record<string, unknown>,
  failures: string[]
): Reader {
  function text(name: string): string {
    const value = file(name);
    if (value === undefined) fault(`${name} is missing`);
    return value;
  }
  function read<T>(key: string, parse: () => T, project?: (value: T) => unknown): T | null {
    let value: T;
    try {
      value = parse();
    } catch (error) {
      failures.push(`${key}: ${reasonOf(error)}`);
      return null;
    }
    const want = expected[key];
    const seen = project === undefined ? value : project(value);
    if (want !== undefined && !isDeepStrictEqual(seen, want)) {
      failures.push(
        `${key}: read ${JSON.stringify(seen)}, and manifest.json expects ${JSON.stringify(want)}`
      );
    }
    return value;
  }
  function parsed<T>(name: string, parse: (text: string) => T): T | null {
    return read(name, () => parse(text(name)));
  }
  return { file, text, read, parsed };
}

export function httpOf(r: Reader, stem: string): HttpAnswer {
  return parseHttpResponse(r.text(`${stem}.headers`), r.text(`${stem}.body`));
}

export function transcriptOf(
  r: Reader,
  name: string,
  facts: ClientFacts
): TranscriptReading | null {
  const targets: TranscriptTargets = {
    sessionId: facts.sessionId,
    eventId: facts.injectEventId,
    topic: facts.subject,
    size: facts.injectBytes,
    laterText: facts.laterText,
    calibrationLine: facts.calibrationLine,
    probeLine: facts.probeLine,
  };
  return r.read(name, () => parseTranscript(facts.label, r.text(name), targets));
}

/** The files that hold one run's discovery: its serve banner, its two port files, natsd's log,
 *  GET /v1/sessions and natsd's /varz, null where the run kept none. */
export interface DiscoveryFiles {
  banner: string;
  listener: string;
  dispatch: string;
  natsd: string;
  sessions: string;
  varz: string | null;
}

/** What discovery reads from NAMES against the independent record WANT (checkDiscoveryAgreement).
 *  VARZORDER preserves the reader's diagnostic order; an unreadable file is R's failure. */
export function discoveryFailures(
  r: Reader,
  names: DiscoveryFiles,
  want: IndependentDiscovery,
  varzOrder: "first" | "last" = "last"
): string[] {
  const varz =
    varzOrder === "first" && names.varz !== null ? r.parsed(names.varz, parseNatsdVarz) : null;
  const found: Discovered = {
    banner: r.parsed(names.banner, parseServeBanner),
    listenerPort: r.read(names.listener, () => parsePortFile(r.file(names.listener))),
    dispatchPort: r.read(names.dispatch, () => parsePortFile(r.file(names.dispatch))),
    natsd: r.parsed(names.natsd, parseNatsdLog),
    sessions: r.parsed(names.sessions, parseSessions),
    varz: varzOrder === "last" && names.varz !== null ? r.parsed(names.varz, parseNatsdVarz) : varz,
  };
  return checkDiscoveryAgreement(found, want);
}

/** Each /healthz body of BODIES read as its kind's, and a failure in FAILURES for each that does
 *  not read healthy; a body that does not read is R's failure, as every read is. */
export function healthzFailures(
  r: Reader,
  bodies: readonly [string, HealthzKind][],
  failures: string[]
): void {
  for (const [name, kind] of bodies) {
    const health = r.parsed(name, (text) => parseHealthz(kind, text));
    if (health !== null && !healthzHealthy(health)) {
      failures.push(`${name}: ${kind} answered /healthz ${JSON.stringify(health)}, not healthy`);
    }
  }
}

export function fileIn(dir: string, name: string): string | undefined {
  const path = join(dir, name);
  return existsSync(path) ? readFileSync(path, "utf8") : undefined;
}
