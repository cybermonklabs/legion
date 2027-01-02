#!/usr/bin/env bun

import { deepDocument, heavyShapes, lazyDocument, mixedDocument } from "./markdown-texts.js";

interface Request {
  readonly texts: { readonly from: number; readonly count: number };
}

const shapes = heavyShapes();
const makers = [
  mixedDocument,
  lazyDocument,
  deepDocument,
  (seed: number) => shapes[seed % shapes.length][1],
];

function answer({ texts: { from, count } }: Request): readonly string[] {
  return Array.from({ length: count }, (_, at) => {
    const index = from + at;
    return makers[index % makers.length](Math.floor(index / makers.length));
  });
}

for await (const line of console) {
  if (line === "") continue;
  let reply: { readonly answer: unknown } | { readonly failed: string };
  try {
    reply = { answer: answer(JSON.parse(line)) };
  } catch (error) {
    reply = { failed: error instanceof Error ? (error.stack ?? error.message) : String(error) };
  }
  process.stdout.write(`${JSON.stringify(reply)}\n`);
}
