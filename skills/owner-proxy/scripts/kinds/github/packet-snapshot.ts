import { randomUUID } from "node:crypto";
import { mkdir, readFile, rename, rm, writeFile } from "node:fs/promises";
import { join } from "node:path";
import type { GitHubRead } from "./transport.ts";

export class PacketBindingChanged extends Error {}

type SavedResponse = { status: number; headers: [string, string][]; body: string };

export async function saveCheckpoint(path: string, value: SavedResponse | string) {
  const pending = `${path}.${randomUUID()}`;
  try {
    await writeFile(pending, JSON.stringify(value), { flag: "wx", mode: 0o600 });
    await rename(pending, path);
  } finally {
    await rm(pending, { force: true });
  }
}

export async function selectRevision(directory: string, revision: string) {
  const binding = join(directory, "binding");
  const saved = await readFile(binding, "utf8").catch((error: NodeJS.ErrnoException) => {
    if (error.code !== "ENOENT") throw error;
    return undefined;
  });
  if (saved === JSON.stringify(revision)) return;
  await rm(directory, { recursive: true, force: true });
  await mkdir(directory, { mode: 0o700 });
  await saveCheckpoint(binding, revision);
}

export async function readResponse(path: string): Promise<SavedResponse | undefined> {
  try {
    return JSON.parse(await readFile(path, "utf8"));
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code !== "ENOENT") throw error;
  }
}

export async function snapshotResponse(reply: Response): Promise<SavedResponse> {
  const bytes = Buffer.from(await reply.arrayBuffer());
  return { status: reply.status, headers: [...reply.headers], body: bytes.toString("base64") };
}

export function restoreResponse(saved: SavedResponse): Response {
  return new Response(saved.body ? Buffer.from(saved.body, "base64") : null, saved);
}

export function mutableDeploymentRead(path: string): boolean {
  return /\/actions\/runs(?:\?|\/\d+\/(?:artifacts\?|approvals\?|pending_deployments$))/.test(path);
}

export type ReplayedRead = { request: Parameters<GitHubRead>; response: SavedResponse };

export async function verifyReplayedReads(read: GitHubRead, reads: ReplayedRead[]) {
  for (let offset = 0; offset < reads.length; offset += 6) {
    const results = await Promise.allSettled(
      reads.slice(offset, offset + 6).map(async ({ request, response }) => {
        const reply = await read(...request);
        if (!reply.ok)
          throw new Error(
            `Could not refresh saved GitHub packet read ${request[2]}: HTTP ${reply.status}`
          );
        const current = await snapshotResponse(reply);
        if (
          current.status !== response.status ||
          current.body !== response.body ||
          new Headers(current.headers).get("link") !== new Headers(response.headers).get("link")
        ) {
          throw new PacketBindingChanged(
            `GitHub ${request[2]} changed after it was saved for a packet`
          );
        }
      })
    );
    for (const result of results) if (result.status === "rejected") throw result.reason;
  }
}
