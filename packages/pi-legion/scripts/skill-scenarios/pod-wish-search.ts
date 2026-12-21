import { mkdir, open, readFile, writeFile } from "node:fs/promises";
import path from "node:path";
import { z } from "zod";
import { openArchive } from "../../../../scripts/sessions/archive";
import { type CutRead, captureDispatch, presentRead } from "./dispatch-capture";
import { PodStores } from "./pod-wish-contracts";
import { MEMORY, memorySignals, searchDispatchText, searchHandoffs } from "./pod-wish-dispatch";
import {
  pairWorkerDeaths,
  readWorkerDeath,
  recordedClaim,
  type TranscriptFinding,
} from "./pod-wish-dispatch-notices";
import { outRefusal, parseInstant } from "./production-dispatch";
import { readOnlyLines } from "./rebuild";
import { SessionEntry, stringsOf } from "./transcript";

// Oh My Pi flattens the working directory into the folder name. Match the workspace
// layout, not the repository or launcher. Task copies sit beside the issue workspace.
const RootPath =
  /\/--(?:[^/]+-)?(?:workspaces-[^/]+-[a-z][a-z0-9]*-[0-9]+(?:\.[^/]+)?|controller)--\/[^/]+_[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}\.jsonl$/i;
const PATH_SQL = `SELECT to_json(path) FROM public.omp_session_files
WHERE path ~* :'root_path' ORDER BY path;`;
const PIECES_SQL = `SELECT replace(encode(convert_to(content,'UTF8'),'base64'), E'\\n','')
FROM (
  SELECT -1 AS position, content FROM public.omp_session_files WHERE path = :'session_path'
  UNION ALL
  SELECT start_offset, content FROM public.omp_session_files_parts WHERE path = :'session_path'
) AS piece ORDER BY position;`;

async function* entries(pieces: AsyncIterable<string> | Iterable<string>) {
  let rest = "";
  for await (const piece of pieces) {
    let start = 0;
    for (let end = piece.indexOf("\n"); end >= 0; end = piece.indexOf("\n", start)) {
      const line = rest + piece.slice(start, end);
      if (line.trim()) yield SessionEntry.parse(JSON.parse(line));
      rest = "";
      start = end + 1;
    }
    rest += piece.slice(start);
  }
  if (rest.trim()) yield SessionEntry.parse(JSON.parse(rest));
}

async function* liveParts(file: string, env: Record<string, string | undefined>) {
  for await (const line of readOnlyLines(PIECES_SQL, [`session_path=${file}`], env))
    yield Buffer.from(line, "base64").toString("utf8");
}

async function* candidates(
  file: string,
  source: "store" | "archive",
  database: string,
  pieces: AsyncIterable<string> | Iterable<string>,
  cut: bigint
): AsyncGenerator<TranscriptFinding> {
  let session: string | undefined;
  let claim: string | undefined;
  let turn: string | undefined;
  if (!RootPath.test(file)) throw new Error("the path is not a fleet root transcript");
  for await (const entry of entries(pieces)) {
    const { timestamp, id, type, customType } = entry;
    const time = timestamp === undefined ? undefined : parseInstant(timestamp);
    if (timestamp !== undefined && time === undefined)
      throw new Error("the transcript has an invalid timestamp");
    if (type === "session" && typeof id === "string") session = id;
    if (session === undefined || (time !== undefined && time > cut)) continue;
    if (type === "custom" && customType === "envoy-role-claim")
      claim = recordedClaim(entry, session);
    if (timestamp === undefined || typeof id !== "string") continue;
    const role = entry.message?.role;
    if (role === "user" || role === "developer" || customType === "envoy-message") turn = timestamp;
    const ref = { source, database, file, session, turn, entry: id, at: timestamp };
    const death = readWorkerDeath(entry, ref);
    if (death !== undefined) {
      yield death;
      continue;
    }
    const detail = entry.message?.details;
    const exit =
      role === "toolResult" &&
      typeof detail === "object" &&
      detail !== null &&
      "exitCode" in detail &&
      detail.exitCode === 137;
    const signals = memorySignals(stringsOf(entry).join("\n"), role === "assistant", exit);
    if (signals.length > 0) yield { ...ref, kind: "transcript", claim, role, signals };
  }
  if (session === undefined) throw new Error("no root transcript or session header");
}

const DISPATCH_QUERIES = [
  '"memory guard"',
  '"OOMKilled"',
  '"SEPARATE-POD"',
  '"exit code 137"',
  '"needs more memory"',
  '"fits in the pod"',
];

async function search(storesFile: string, cutText: string, out: string) {
  if (!process.env.LEGION_ISSUE || !process.env.KUBERNETES_SERVICE_HOST)
    throw new Error("search production stores from an authorized Legion issue pod");
  const refusal = outRefusal(out);
  if (refusal !== undefined) throw new Error(refusal);
  const stores = PodStores.parse(JSON.parse(await readFile(storesFile, "utf8")));
  const cut = parseInstant(z.iso.datetime({ offset: true }).parse(cutText));
  if (cut === undefined) throw new Error("the population's cut is not an RFC 3339 instant");
  await mkdir(out, { mode: 0o700 });
  const results = await open(path.join(out, "transcript-candidates.jsonl"), "wx", 0o600);
  const observations = [];
  const noticeInputs: TranscriptFinding[] = [];
  try {
    for (const { database, serviceFile, passFile, archive } of stores) {
      const beganAt = new Date().toISOString();
      const env = { PATH: process.env.PATH, PGSERVICEFILE: serviceFile, PGPASSFILE: passFile };
      const failures: { source: "store" | "archive"; reason: string }[] = [];
      let found = 0;
      let unreadable = 0;
      const live = new Set<string>();
      const readLive = new Set<string>();
      const scan = async (
        file: string,
        source: "store" | "archive",
        pieces: AsyncIterable<string> | Iterable<string>
      ): Promise<boolean> => {
        try {
          for await (const row of candidates(file, source, database, pieces, cut)) {
            if (row.kind === "worker-died" || row.role === "toolResult") noticeInputs.push(row);
            if (row.kind === "worker-died") continue;
            const { claim: _claim, ...reference } = row;
            await results.write(`${JSON.stringify(reference)}\n`);
            found++;
          }
          return true;
        } catch {
          unreadable++;
          await results.write(`${JSON.stringify({ unreadable: true, database, source, file })}\n`);
          return false;
        }
      };
      // Drain the path query and close its read-only transaction before opening transcript reads.
      try {
        const connected = await Array.fromAsync(
          readOnlyLines("SELECT current_database();", [], env)
        );
        if (connected.length !== 1 || connected[0] !== database) {
          failures.push({ source: "store", reason: "wrong-database" });
        } else {
          for await (const item of readOnlyLines(PATH_SQL, [`root_path=${RootPath.source}`], env)) {
            const file = z.string().parse(JSON.parse(item));
            if (!RootPath.test(file)) throw new Error("the path query returned an unexpected path");
            live.add(file);
          }
        }
      } catch {
        failures.push({ source: "store", reason: "inventory-unreadable" });
      }
      for (const file of live) {
        if (await scan(file, "store", liveParts(file, env))) readLive.add(file);
      }
      let older = 0;
      let archivedRoots = 0;
      let readArchived = 0;
      try {
        // The archive verifies the object's digest and generation before returning its text.
        const archived = openArchive(archive, database, 120_000);
        for (const row of await archived.rows(0)) {
          if (!RootPath.test(row.key)) continue;
          archivedRoots++;
          if (readLive.has(row.key)) continue;
          older++;
          if (
            await scan(
              row.key,
              "archive",
              (async function* () {
                yield await archived.text(row);
              })()
            )
          ) {
            readArchived++;
          }
        }
      } catch {
        failures.push({ source: "archive", reason: "inventory-unreadable" });
      }
      observations.push({
        database,
        beganAt,
        endedAt: new Date().toISOString(),
        archive,
        live: live.size,
        readLive: readLive.size,
        archivedRoots,
        archived: older,
        readArchived,
        found,
        unreadable,
        failures,
        empty: readLive.size + readArchived === 0,
        complete: failures.length === 0 && unreadable === 0 && readLive.size + readArchived > 0,
      });
    }
  } finally {
    await results.close();
  }
  const atCut: CutRead = (paths, at) => captureDispatch(process.env, paths, at);
  const dispatch = await searchDispatchText(cutText, DISPATCH_QUERIES, atCut);
  const handoffs = await searchHandoffs(cutText, {
    atCut,
    present: (route) => presentRead(process.env, route),
  });
  const notices = pairWorkerDeaths(noticeInputs);
  const workerDeaths = {
    cut: cutText,
    source: "Envoy cards persisted in the enumerated session transcripts",
    scope: "No coverage of daemon or Envoy notices that no enumerated transcript retained.",
    complete:
      observations.every(({ complete }) => complete) &&
      notices.every(({ unreadable }) => !unreadable),
    notices,
    candidates: notices.filter(({ candidate }) => candidate).length,
    unpaired: notices.filter(({ priorMemory }) => priorMemory === undefined).length,
    unreadable: notices.filter(({ unreadable }) => unreadable).length,
  };
  const complete =
    dispatch.every((read) => read.complete) && handoffs.complete && workerDeaths.complete;
  await writeFile(
    path.join(out, "search.json"),
    JSON.stringify(
      {
        cut: cutText,
        complete,
        transcriptCandidates: "transcript-candidates.jsonl",
        pathQuery: PATH_SQL,
        rootPath: RootPath.source,
        partsQuery: PIECES_SQL,
        signals: MEMORY.map(([name, regex]) => ({
          name,
          pattern: regex.source,
          flags: regex.flags,
        })),
        observations,
        dispatch,
        handoffs,
        workerDeaths,
      },
      null,
      2
    ),
    { mode: 0o600, flag: "wx" }
  );
  if (!complete)
    throw new Error("source coverage is incomplete. Read search.json in the output directory");
}

export { candidates, pairWorkerDeaths, RootPath, searchDispatchText, searchHandoffs };

const USAGE = `usage: bun pod-wish-search.ts <stores.json> <cut> <new-private-directory>

Run in an authorized Legion issue pod. Use its scoped Dispatch read access.
The default uses a broker credential limited to reads. Use SKILL_REBUILD_AS_OF=query only with an authorized Dispatch credential.
List every deployment's session store in stores.json, including those that hold controller sessions.
Each entry needs database, absolute serviceFile and passFile paths, and a gs:// archive location.
Use read-only PostgreSQL access through the rebuild service. Use the pod's archive read access.
Set cut to the population's past RFC 3339 instant.
Set the output directory to a new path outside every checkout. Keep it private.

The search reads Dispatch text and the event inventory at the cut. Handoff bodies are present reads.
It reads worker-died notices only from retained Envoy cards in the supplied session stores and archives.
If a source is incomplete, the command saves the record and exits nonzero. Do not treat it as a clean search.`;

if (import.meta.main) {
  const [stores, cut, out, ...rest] = Bun.argv.slice(2);
  if (stores === "--help" && cut === undefined) {
    console.log(USAGE);
  } else {
    try {
      if (!stores || !cut || !out || rest.length) throw new Error(USAGE);
      await search(stores, cut, out);
    } catch (error) {
      console.error(`pod-wish-search: ${error instanceof Error ? error.message : "search failed"}`);
      process.exitCode = 1;
    }
  }
}
