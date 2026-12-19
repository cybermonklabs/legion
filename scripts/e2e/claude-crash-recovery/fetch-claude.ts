#!/usr/bin/env bun
// Fetches the native Claude Code builds the crash-recovery rows run, from the npm registry's
// @anthropic-ai/claude-code-linux-x64 package, checks each tarball against the registry's integrity
// value and each binary against its pinned SHA-256, and writes <dir>/claude-<version>.
//
// The pins are the coverage runs' releases (packages/daemon/internal/claudebridge/
// coverage-versions.json), the only ones a restart replays a hand-over to. Versions given after
// the directory fetch only those pins; none given fetches every pin.
//
//   bun scripts/e2e/claude-crash-recovery/fetch-claude.ts <dir> [<version>...]
import { createHash } from "node:crypto";
import { chmodSync, writeFileSync } from "node:fs";
import { join } from "node:path";

export const PINS: Record<string, string> = {
  "2.1.310": "b73676430af12f97316a798b8371f81d640f90a58bdcb8f3ce56a835bb47df56",
  "2.1.311": "86dc1fcc69498159eaf15f446613e847010f9036bfbbdffd4c49350be8489ada",
};
export const PACKAGE = "@anthropic-ai/claude-code-linux-x64";

function fail(message: string): never {
  console.error(message);
  process.exit(1);
}

/** The body at url. seconds bounds each wait for the server, not the whole download, so a slow
 *  transfer that keeps arriving completes. */
async function download(url: string, seconds: number): Promise<Uint8Array<ArrayBuffer>> {
  const abort = new AbortController();
  let timer: Timer | undefined;
  const arm = () => {
    clearTimeout(timer);
    timer = setTimeout(() => abort.abort(new Error(`${url}: timed out`)), seconds * 1000);
  };
  arm();
  try {
    const response = await fetch(url, { signal: abort.signal });
    if (!response.ok) {
      throw new Error(`${url}: HTTP Error ${response.status}: ${response.statusText}`);
    }
    const chunks: Uint8Array[] = [];
    for await (const chunk of response.body ?? []) {
      chunks.push(chunk);
      arm();
    }
    return new Uint8Array(Bun.concatArrayBuffers(chunks));
  } finally {
    clearTimeout(timer);
  }
}

export async function fetchClaude(out: string, versions: string[]): Promise<void> {
  for (const version of versions) {
    const pin = PINS[version];
    if (pin === undefined) fail(`${PACKAGE}@${version}: no pinned SHA-256`);
    const url = `https://registry.npmjs.org/${encodeURIComponent(PACKAGE)}/${version}`;
    const meta = JSON.parse(new TextDecoder().decode(await download(url, 60)));
    const data = await download(meta.dist.tarball, 600);
    const integrity: string = meta.dist.integrity;
    const dash = integrity.indexOf("-");
    if (dash < 0) {
      throw new Error(`${PACKAGE}@${version}: the integrity value ${integrity} names no algorithm`);
    }
    const algo = integrity.slice(0, dash);
    if (createHash(algo).update(data).digest("base64") !== integrity.slice(dash + 1)) {
      fail(`${PACKAGE}@${version}: the tarball does not match the registry integrity value`);
    }
    const member = (await new Bun.Archive(data).files("package/claude")).get("package/claude");
    if (member === undefined) {
      throw new Error(`${PACKAGE}@${version}: the tarball holds no package/claude`);
    }
    const binary = new Uint8Array(await member.arrayBuffer());
    if (createHash("sha256").update(binary).digest("hex") !== pin) {
      fail(`${PACKAGE}@${version}: package/claude does not match its pinned SHA-256 ${pin}`);
    }
    const path = join(out, `claude-${version}`);
    writeFileSync(path, binary);
    chmodSync(path, 0o755);
    console.log(`claude ${version} ${pin}`);
  }
}

if (import.meta.main) {
  const [out, ...versions] = process.argv.slice(2);
  if (out === undefined) fail("usage: fetch-claude.ts <dir> [<version>...]");
  await fetchClaude(out, versions.length > 0 ? versions : Object.keys(PINS));
}
