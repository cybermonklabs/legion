/**
 * The first-line population: the tester's boundary values, each at the start of the textblock of
 * eight containers before each of ten followers, written by every writer and read by both readers
 * (pmdoc's html_first_line_population_test.go and tests/html-first-line-population.test.ts). This
 * module reads and writes the three files those tests share in pmdoc's testdata: the values file
 * (html-first-line-population-values.json) and the two goldens.
 *
 * The values file is authored: each value, its family, whether its family's class decision is
 * pending, whether the compact witness loop holds it, the class a fixed list gives it (`listed`),
 * and the class its form names as a candidate (`candidate`). The browser test's update mode adds
 * the readers' evidence to each candidate, and the candidate's class with the record that
 * accepted it where both readers establish the class's definition (`validatesCandidate`); no
 * failing writing and no writer's rule makes a class.
 *
 * The Go golden (testdata/html-first-line-population.json) holds Go's writing of each probe and
 * each row and Go's reader's verdict on each writer's line; the browser golden
 * (testdata/html-first-line-population-browser.json) the browser writers' writings and the
 * engine's verdict on each writer's line. A row is in R1 for a writer where either reader opens a
 * block of HTML on that writer's line as it writes it with the node unshielded: its writing of the
 * row's probe with the probe's text replaced by the value.
 *
 * Both goldens hold a value's rows container by container, follower by follower. A writing is
 * held as its head, what stands in the place of the probe's text in the writer's writing of the
 * row's probe, where the rest of the writing is the probe's; as one string where every row's head
 * is that string; and whole (`{ whole }`) where the writing does not keep the probe's bytes around
 * the head. A verdict is a string of one `0` or `1` per row, left out where every one is `0`.
 * Each golden also holds its reader's complete tree or refusal for []()+value+"\n\nAfter\n",
 * for every original value, pending ones included. The original JSON string preserves its UTF-8
 * bytes. Full profiles retain token extents that whole-node keep bits cannot distinguish.
 */

import { existsSync, readFileSync } from "node:fs";
import type { DocumentJSON } from "../src/document-json";
import { type GridContainer, type GridFollower, PMDOC_TESTDATA } from "./html-first-line-grid";

export const POPULATION_VALUES_PATH = new URL(
  "html-first-line-population-values.json",
  PMDOC_TESTDATA
);

export const POPULATION_PATH = new URL("html-first-line-population.json", PMDOC_TESTDATA);

export const POPULATION_BROWSER_PATH = new URL(
  "html-first-line-population-browser.json",
  PMDOC_TESTDATA
);

export type PopulationClass = "composite" | "unclosed" | "markSpan";

export type Candidate = "composite" | "unclosed";

/** One inline node of a reader's reading: an html node's value, a text node's text, or another
 *  node's type. */
export interface InlineReading {
  readonly html?: string;
  readonly text?: string;
  readonly node?: string;
}

/** A reader's evidence on a value: its reading of `[]()` and the value, the paragraph's inline
 *  nodes, the blocks where it is not one paragraph, or its refusal. Whether a block of HTML opens
 *  is no part of it: each row's whole written line decides that, in its container. */
export interface ReaderEvidence {
  readonly inline?: readonly InlineReading[];
  readonly blocks?: readonly string[];
  readonly refused?: string;
}

export interface PopulationValue {
  readonly html: string;
  readonly family: string;
  readonly pending?: true;
  readonly witness?: true;
  readonly candidate?: Candidate;
  readonly class?: PopulationClass;
  readonly listed?: string;
  readonly accepted?: string;
  readonly evidence?: { readonly go: ReaderEvidence; readonly engine: ReaderEvidence };
  readonly measurement?: {
    readonly at: string;
    readonly source: string;
    readonly ruling: string;
    readonly markdown: string;
    readonly go: DocumentJSON;
    readonly engine: DocumentJSON;
  };
}

export interface PopulationValues {
  readonly values: readonly PopulationValue[];
}

export interface Lines {
  readonly go?: string;
  readonly live?: string;
  readonly headless?: string;
}

export type Writings = string | readonly (string | { readonly whole: string })[];

export interface BrowserProbes {
  readonly live: readonly string[];
  readonly headless: readonly string[];
}

/** testdata/html-first-line-population.json, whose head comment (`htmlFirstLinePopulationGolden`
 *  in pmdoc's html_first_line_population_test.go) says what each field holds. */
export interface Population {
  readonly accepted: string;
  readonly inputs: string;
  readonly editorVerdicts: boolean;
  readonly html: DocumentJSON;
  readonly probe: DocumentJSON;
  readonly containers: readonly GridContainer[];
  readonly followers: readonly GridFollower[];
  readonly witness: {
    readonly containers: readonly number[];
    readonly followers: readonly number[];
  };
  readonly probes: readonly string[];
  readonly editorProbes?: BrowserProbes;
  readonly values: readonly {
    readonly html: string;
    readonly go: Writings;
    readonly opensInGo: Lines;
    readonly evidence?: ReaderEvidence;
    readonly guarded?: { readonly tree?: DocumentJSON; readonly refused?: string };
  }[];
}

export interface PopulationBrowserValue {
  readonly live: Writings;
  readonly headless: Writings;
  readonly opensInEngine: Lines;
  readonly guarded: { readonly tree?: DocumentJSON; readonly refused?: string };
}

/** testdata/html-first-line-population-browser.json: the Go golden's `inputs` and Go's probe
 *  writings it was written from, the browser writers' writing of each probe, and each value's
 *  rows' writings and the engine's verdicts. */
export interface PopulationBrowser {
  readonly inputs: string;
  readonly goProbes: readonly string[];
  readonly probes: BrowserProbes;
  readonly values: readonly PopulationBrowserValue[];
}

export function readPopulationValues(): PopulationValues {
  return JSON.parse(readFileSync(POPULATION_VALUES_PATH, "utf8"));
}

export function readPopulation(): Population {
  return JSON.parse(readFileSync(POPULATION_PATH, "utf8"));
}

export function readPopulationBrowser(): PopulationBrowser | undefined {
  return existsSync(POPULATION_BROWSER_PATH)
    ? JSON.parse(readFileSync(POPULATION_BROWSER_PATH, "utf8"))
    : undefined;
}

/** Where a writer's writing of a probe holds the probe's text: the bytes before and after it, and
 *  its line, from 1. */
export interface Site {
  readonly before: string;
  readonly after: string;
  readonly line: number;
}

export function siteOf(probe: string, probeText: string): Site {
  const at = probe.indexOf(probeText);
  if (at < 0 || probe.includes(probeText, at + probeText.length)) {
    throw new Error(
      `${JSON.stringify(probe)} does not hold the probe's text ${JSON.stringify(probeText)} once`
    );
  }
  return {
    before: probe.slice(0, at),
    after: probe.slice(at + probeText.length),
    line: probe.slice(0, at).split("\n").length,
  };
}

/** The writing `site` gives with `head` in the probe's text's place: the line a value's node
 *  stands on, unshielded, where `head` is the value. */
export function withHead(site: Site, head: string): string {
  return `${site.before}${head}${site.after}`;
}

function headOf(site: Site, writing: string): string | undefined {
  const fits =
    writing.length >= site.before.length + site.after.length &&
    writing.startsWith(site.before) &&
    writing.endsWith(site.after);
  return fits ? writing.slice(site.before.length, writing.length - site.after.length) : undefined;
}

export function encodeWritings(sites: readonly Site[], writings: readonly string[]): Writings {
  const items = writings.map((writing, at) => {
    const site = sites[at];
    if (site === undefined) throw new Error(`no probe stands for row ${at}`);
    return headOf(site, writing) ?? { whole: writing };
  });
  const [first] = items;
  return typeof first === "string" && items.every((item) => item === first) ? first : items;
}

export function decodeWritings(encoded: Writings, sites: readonly Site[]): string[] {
  if (typeof encoded === "string") return sites.map((site) => withHead(site, encoded));
  if (encoded.length !== sites.length) {
    throw new Error(`${encoded.length} writings for ${sites.length} rows`);
  }
  return encoded.map((item, at) => {
    const site = sites[at];
    if (site === undefined) throw new Error(`no probe stands for row ${at}`);
    return typeof item === "string" ? withHead(site, item) : item.whole;
  });
}

export function encodeVerdicts(verdicts: readonly boolean[]): string | undefined {
  return verdicts.includes(true)
    ? verdicts.map((verdict) => (verdict ? "1" : "0")).join("")
    : undefined;
}

export function decodeVerdicts(encoded: string | undefined, rows: number): boolean[] {
  if (encoded === undefined) return new Array(rows).fill(false);
  if (encoded.length !== rows || /[^01]/.test(encoded)) {
    throw new Error(
      `the verdicts ${JSON.stringify(encoded)} are no 0 or 1 for each of ${rows} rows`
    );
  }
  return [...encoded].map((verdict) => verdict === "1");
}

/** Whether both readers establish `candidate`'s shape for `html`: in each reader's reading of
 *  `[]()` and the value no html node of the exact value stands alone, and a composite reads as a
 *  complete html node of the value's start with more of the value after it, an unclosed value as
 *  text at its start. The class applies only in a row whose written line is in R1. */
export function validatesCandidate(
  candidate: Candidate,
  html: string,
  go: ReaderEvidence,
  engine: ReaderEvidence
): boolean {
  return [go, engine].every(({ inline = [] }) => {
    const [first] = inline;
    if (first === undefined || (inline.length === 1 && first.html === html)) return false;
    return candidate === "composite"
      ? first.html !== undefined && first.html.length < html.length && html.startsWith(first.html)
      : first.text !== undefined;
  });
}

/** `character` as a JSON escape, as the values file writes DEL and each character past ASCII, so
 *  that a space of another script or an accent shows in the file as the character it is. */
function escaped(character: string): string {
  return `\\u${character.charCodeAt(0).toString(16).padStart(4, "0")}`;
}

/** The values file as it is committed: each value on a line of its own, its fields in one
 *  order. */
export function encodeValues({ values }: PopulationValues): string {
  const line = (value: PopulationValue): string => {
    const ordered: PopulationValue = {
      html: value.html,
      family: value.family,
      ...(value.pending === undefined ? {} : { pending: value.pending }),
      ...(value.witness === undefined ? {} : { witness: value.witness }),
      ...(value.candidate === undefined ? {} : { candidate: value.candidate }),
      ...(value.class === undefined ? {} : { class: value.class }),
      ...(value.listed === undefined ? {} : { listed: value.listed }),
      ...(value.accepted === undefined ? {} : { accepted: value.accepted }),
      ...(value.evidence === undefined ? {} : { evidence: value.evidence }),
      ...(value.measurement === undefined ? {} : { measurement: value.measurement }),
    };
    return `    ${JSON.stringify(ordered).replace(/[\u007f-\uffff]/g, escaped)}`;
  };
  return ["{", '  "values": [', values.map(line).join(",\n"), "  ]", "}", ""].join("\n");
}
