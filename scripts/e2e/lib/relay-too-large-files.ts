import { existsSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { isDeepStrictEqual } from "node:util";
import type { ClientFacts } from "./relay-too-large-criteria";
import {
  fault,
  type HttpAnswer,
  parseHttpResponse,
  parseTranscript,
  reasonOf,
  type TranscriptReading,
  type TranscriptTargets,
} from "./relay-too-large-formats";

// The reading of the files a run directory or a fixture directory holds, which the judge of a run
// (relay-too-large-judge.ts) and the fixture check (relay-too-large-fixtures.ts) both read through:
// each parse a failure where it throws, and a failure where it reads other than the value its
// manifest.json expects.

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
    eventId: facts.injectEventId,
    topic: facts.subject,
    size: facts.injectBytes,
    laterText: facts.laterText,
    calibrationLine: facts.calibrationLine,
    probeLine: facts.probeLine,
  };
  return r.read(name, () => parseTranscript(facts.label, r.text(name), targets));
}

export function fileIn(dir: string, name: string): string | undefined {
  const path = join(dir, name);
  return existsSync(path) ? readFileSync(path, "utf8") : undefined;
}
