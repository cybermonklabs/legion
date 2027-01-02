#!/usr/bin/env bun

import "../src/engine-bundle.js";
import { type ComparedTexts, comparedTexts } from "./compared-texts.js";
import { deepDocument, heavyShapes, lazyDocument, mixedDocument } from "./markdown-texts.js";

interface Engine {
  install(schemaJSON: string): void;
  ready(): boolean;
  call(requestJSON: string): string;
}

type Request =
  | { readonly op: string }
  | { readonly install: unknown }
  | { readonly compared: ComparedTexts }
  | { readonly texts: { readonly from: number; readonly count: number } };

const engine = (globalThis as unknown as { readonly dispatchEngine: Engine }).dispatchEngine;

const shapes = heavyShapes();
const makers = [
  mixedDocument,
  lazyDocument,
  deepDocument,
  (seed: number) => shapes[seed % shapes.length][1],
];

function textsOf({ from, count }: { readonly from: number; readonly count: number }) {
  return Array.from({ length: count }, (_, at) => {
    const index = from + at;
    return makers[index % makers.length](Math.floor(index / makers.length));
  });
}

async function install(schema: unknown): Promise<true> {
  engine.install(JSON.stringify(schema));
  while (!engine.ready()) await Bun.sleep(1);
  return true;
}

async function answer(line: string): Promise<string> {
  const request = JSON.parse(line) as Request;
  if ("op" in request) return engine.call(line);
  if ("install" in request) return JSON.stringify(await install(request.install));
  if ("compared" in request) return JSON.stringify(comparedTexts(request.compared));
  return JSON.stringify(textsOf(request.texts));
}

for await (const line of console) {
  if (line === "") continue;
  let reply: string;
  try {
    reply = `{"answer":${await answer(line)}}`;
  } catch (error) {
    const failed = error instanceof Error ? (error.stack ?? error.message) : String(error);
    reply = JSON.stringify({ failed });
  }
  process.stdout.write(`${reply}\n`);
}
