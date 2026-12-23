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

export const MANIFEST = "manifest.json";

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

export interface DiscoveryFiles {
  banner: string;
  listener: string;
  dispatch: string;
  natsd: string;
  sessions: string;
  varz: string | null;
}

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
