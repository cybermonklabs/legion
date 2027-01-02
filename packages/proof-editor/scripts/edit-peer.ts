#!/usr/bin/env bun

import { deepDocument, heavyShapes, lazyDocument, mixedDocument } from "./markdown-texts.js";

interface TextsRequest {
  readonly texts: { readonly from: number; readonly count: number };
}

interface Engine {
  install(schemaJSON: string): void;
  ready(): boolean;
  call(requestJSON: string): string;
}

const shapes = heavyShapes();
const makers = [
  mixedDocument,
  lazyDocument,
  deepDocument,
  (seed: number) => shapes[seed % shapes.length][1],
];

function textsOf({ from, count }: TextsRequest["texts"]): readonly string[] {
  return Array.from({ length: count }, (_, at) => {
    const index = from + at;
    return makers[index % makers.length](Math.floor(index / makers.length));
  });
}

let engine: Engine | undefined;

async function installed(schema: unknown): Promise<null> {
  await import("../src/engine-bundle.js");
  ({ dispatchEngine: engine } = globalThis as unknown as { dispatchEngine: Engine });
  engine.install(JSON.stringify(schema));
  while (!engine.ready()) await Bun.sleep(1);
  return null;
}

async function answer(line: string): Promise<string> {
  const request = JSON.parse(line);
  if (request.texts !== undefined) return JSON.stringify(textsOf(request.texts));
  if (request.install !== undefined) return JSON.stringify(await installed(request.install));
  if (engine === undefined) throw new Error("no block schema is installed");
  return engine.call(line);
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
