import { createHash, randomUUID } from "node:crypto";
import { mkdir, readdir, readFile, rename, rm, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { githubResponsePath, withGitHubResponsePath } from "./request.ts";
import type { GitHubRead } from "./transport.ts";

export class PacketBindingChanged extends Error {}

type SavedResponse = { status: number; headers: [string, string][]; body: string; path?: string };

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
  return {
    status: reply.status,
    headers: [...reply.headers],
    body: bytes.toString("base64"),
    path: githubResponsePath(reply),
  };
}

export function restoreResponse(saved: SavedResponse): Response {
  return withGitHubResponsePath(
    new Response(saved.body ? Buffer.from(saved.body, "base64") : null, saved),
    saved.path
  );
}

export function mutableDeploymentRead(path: string): boolean {
  return (
    /\/actions\/runs(?:\?|\/\d+\/(?:artifacts\?|approvals\?|pending_deployments$))/.test(path) ||
    /^\/repos\/[^/]+\/[^/]+\/pulls\/\d+\/reviews(?:\?|$)/.test(path)
  );
}

export type ReplayedRead = {
  identity: string;
  request: Parameters<GitHubRead>;
  response: SavedResponse;
};

export async function verifyReplayedReads(
  read: GitHubRead,
  reads: ReplayedRead[],
  checkpoint: { directory: string; revision: string }
) {
  if (reads.length === 0) return;
  const { directory, revision } = checkpoint;
  const files = await readdir(directory, { withFileTypes: true });
  const verified = new Set(files.filter((file) => file.isFile()).map((file) => file.name));
  const pending = reads.flatMap(({ identity, request, response }) => {
    const [, owner, path, accept] = request;
    const link = new Headers(response.headers).get("link");
    const hash = createHash("sha256")
      .update(
        JSON.stringify([
          1,
          revision,
          identity,
          owner.toLowerCase(),
          path,
          accept,
          response.status,
          link,
        ])
      )
      .update(response.body)
      .digest("hex");
    const name = `verified-${hash}`;
    return verified.has(name) ? [] : [{ name, request, response, link }];
  });
  for (let offset = 0; offset < pending.length; offset += 6) {
    const results = await Promise.allSettled(
      pending.slice(offset, offset + 6).map(async ({ name, request, response, link }) => {
        const reply = await read(...request);
        if (!reply.ok)
          throw new Error(
            `Could not refresh saved GitHub packet read ${request[2]}: HTTP ${reply.status}`
          );
        const current = await snapshotResponse(reply);
        if (
          current.status !== response.status ||
          current.body !== response.body ||
          new Headers(current.headers).get("link") !== link
        ) {
          throw new PacketBindingChanged(
            `GitHub ${request[2]} changed after it was saved for a packet`
          );
        }
        await saveCheckpoint(join(directory, name), name);
      })
    );
    let failure: PromiseRejectedResult | undefined;
    for (const result of results) {
      if (result.status !== "rejected") continue;
      if (result.reason instanceof PacketBindingChanged) throw result.reason;
      failure ??= result;
    }
    if (failure) throw failure.reason;
  }
}
