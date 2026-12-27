import { createHash } from "node:crypto";
import { existsSync, readdirSync, readFileSync } from "node:fs";
import { join, resolve } from "node:path";
import type { StoredEntry } from "./conversation.ts";
import type { fixedPlan, Run } from "./plan.ts";
import { argument, type Json } from "./server.ts";

/** One line of a log. */
export interface Line {
  readonly at: string;
  readonly event: string;
}

/** One effect as the destination's own log holds it. */
export interface Arrival extends Line {
  readonly run: string;
  readonly id: string;
  readonly kind: string;
  readonly key: string;
  readonly body: string;
  readonly copy: string;
}

/** One line of a machine's supervisor about a program or a link of a run. */
export interface HostLine extends Line {
  readonly name: string;
  readonly pid?: number;
}

/** One attempt as the driver recorded it. */
export interface Result extends Run {
  readonly attempt: number;
  readonly id: string;
  readonly inputs: Record<string, string>;
  readonly manifestSha256: string;
  readonly events: ReadonlyArray<Line & Json>;
  readonly failure: string | null;
  readonly refusals?: readonly string[];
  readonly end: (Json & { readonly success: boolean }) | null;
  readonly programs: Record<string, readonly HostLine[]>;
  readonly effects: ReadonlyArray<Omit<Arrival, "at" | "event" | "run">> | null;
  readonly check: (Json & { readonly passed: boolean }) | null;
  readonly conversation: readonly StoredEntry[] | null;
}

/** One block of a model's answer. */
export interface Block {
  readonly type: string;
  readonly id?: string;
  readonly name?: string;
  readonly text?: string;
  readonly input?: Json;
}

/** One line of the relay: a model request, or the answer to it. */
export interface Call extends Line {
  readonly id: string;
  readonly run: string;
  readonly copy: string;
  readonly request?: Json;
  readonly status?: number;
  readonly scripted?: boolean;
  readonly error?: string;
  readonly delivered?: boolean;
  readonly limited?: boolean;
  readonly model?: string;
  readonly content?: readonly Block[];
  readonly usage?: Record<"input" | "output" | "cacheRead" | "cacheWrite", number>;
}

interface Manifest extends Json {
  readonly recordedAt: string;
  readonly commit: string;
  readonly image: string | null;
  readonly model: string;
  readonly hosts: Record<string, string>;
  readonly files: Record<string, string>;
  readonly inputs: Record<string, Record<string, string>>;
  readonly lateCalls: number;
  readonly plan: ReturnType<typeof fixedPlan>;
}

const evidence = resolve(argument("evidence"));

/** What is wrong with the evidence or the report; the report is complete only while this is empty. */
export const problems: string[] = [];

/** The path of a file of the evidence. */
export function inEvidence(...path: string[]): string {
  return join(evidence, ...path);
}

/** Reads a log, one JSON value on each line; a log that is not there is empty. */
export function lines<T>(file: string): T[] {
  if (!existsSync(file)) return [];
  return readFileSync(file, "utf8")
    .split("\n")
    .filter((line) => line !== "")
    .map((line) => JSON.parse(line) as T);
}

/** Reads a JSON file. */
export function readJson<T>(file: string): T {
  return JSON.parse(readFileSync(file, "utf8")) as T;
}

/** A value as JSON with its fields in one order, so that equal values give equal text. */
export function canonical(value: unknown): string {
  return JSON.stringify(value, (_, inner: unknown) =>
    inner === null || typeof inner !== "object" || Array.isArray(inner)
      ? inner
      : Object.fromEntries(Object.entries(inner).sort(([a], [b]) => (a < b ? -1 : 1)))
  );
}

/** The SHA-256 of a text. */
export function sha256(text: string): string {
  return createHash("sha256").update(text).digest("hex");
}

/** The seconds from one time to another, or null when one of them is not there. */
export function seconds(from: string | undefined, to: string | undefined): number | null {
  if (from === undefined || to === undefined) return null;
  return Math.round((Date.parse(to) - Date.parse(from)) / 100) / 10;
}

/** The sum of some numbers. */
export function sum(numbers: readonly number[]): number {
  return numbers.reduce((total, number) => total + number, 0);
}

const manifestText = readFileSync(inEvidence("manifest.json"), "utf8");
/** What the driver wrote down before the first run. */
export const manifest = JSON.parse(manifestText) as Manifest;
export const manifestSha256 = sha256(manifestText);
/** Every effect in the destination's own log. */
export const arrivals = lines<Arrival>(inEvidence("destination.jsonl")).filter(
  (line) => line.event === "effect"
);
/** Every model request and answer in the relay's own log. */
export const calls = lines<Call>(inEvidence("relay.jsonl"));

/** Reads one of the trial's inputs. */
export function input(path: string): string {
  return readFileSync(inEvidence("inputs", path), "utf8").trimEnd();
}

/** The lines that a program under test logged on one machine; the daemon keeps no such log. */
export function programLog(id: string, machine: string): Array<Line & Json> {
  return readdirSync(inEvidence("runs", id))
    .filter((file) => new RegExp(`^${machine}-(omp|pi)-log\\.jsonl$`).test(file))
    .flatMap((file) => lines<Line & Json>(inEvidence("runs", id, file)));
}

/** The texts of a message's or a system prompt's content. */
export function texts(content: unknown): string[] {
  if (typeof content === "string") return [content];
  return ((content ?? []) as Json[]).flatMap((block) =>
    block["type"] === "text" ? [String(block["text"])] : []
  );
}
