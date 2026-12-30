import { test } from "@playwright/test";

import type { FakeEmbedCall, FakeEmbedCalls } from "./fake-embedder";
import { usesFakeEmbedder } from "./harness-embedder";
import { harnessPorts } from "./harness-ports";

function fixtureURL(path: string): string {
  return `http://127.0.0.1:${harnessPorts().fakeEmbedder.port}${path}`;
}

async function fixtureWrite(path: string, body: unknown): Promise<void> {
  const response = await fetch(fixtureURL(path), {
    body: JSON.stringify(body),
    headers: { "Content-Type": "application/json" },
    method: "PUT",
  });
  if (!response.ok) {
    throw new Error(`fake embedder ${path}: ${response.status}`);
  }
}

export async function setEmbedMarkers(markers: readonly (readonly string[])[]): Promise<void> {
  test.skip(
    !usesFakeEmbedder,
    "this run's server embeds at no fake embedder (DISPATCH_E2E_EMBEDDER=fake)"
  );
  await fixtureWrite("/__fixture/markers", markers);
}

export async function forgetEmbedCalls(): Promise<void> {
  await fixtureWrite("/__fixture/calls", {});
}

export async function embedCalls(): Promise<readonly FakeEmbedCall[]> {
  const response = await fetch(fixtureURL("/__fixture/calls"));
  if (!response.ok) {
    throw new Error(`fake embedder /__fixture/calls: ${response.status}`);
  }
  return ((await response.json()) as FakeEmbedCalls).calls;
}

const callsPerQueryEmbedding = 2;

export async function queryEmbeddings(): Promise<Readonly<Record<string, number>>> {
  const texts = (await embedCalls())
    .filter((call) => call.input_type === "search_query")
    .flatMap((call) => [...call.texts]);
  const embeddings: Record<string, number> = {};
  for (const text of new Set(texts)) {
    const calls = texts.filter((each) => each === text).length;
    embeddings[text] = Math.ceil(calls / callsPerQueryEmbedding);
  }
  return embeddings;
}

export async function resetFakeEmbedder(): Promise<void> {
  if (!usesFakeEmbedder) return;
  await fixtureWrite("/__fixture/reset", {});
}
