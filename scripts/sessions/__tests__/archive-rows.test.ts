import { expect, test } from "bun:test";
import { ARCHIVE_READERS, archiveOf, type ObjectStore } from "../archive";

/**
 * `Archive.rows` over a store of the test's own, whose every manifest read is a promise the test
 * settles: the reads a run has open at once are the ones `get` holds, traced as they start. No
 * server and no clock. A session's competing copies, two manifests of the same newest write, are
 * read one after the other (`newest`), and `rows` reads at most ARCHIVE_READERS sessions at once
 * (`mapped`), so the run never has more than ARCHIVE_READERS manifest reads open, nor two copies of
 * one session.
 */

const DATABASE = "example-rows";

/** One manifest read the store holds: the object's name, its session, and what lets it answer. */
interface HeldRead {
  readonly name: string;
  readonly sessionId: string;
  readonly answer: () => void;
}

/** The store's reads: every one started, the ones open now, and the most open at once, and the
 *  most copies of one session open at once. */
interface HeldReads {
  readonly store: ObjectStore;
  readonly started: string[];
  readonly open: HeldRead[];
  readonly most: () => number;
  readonly mostOfOneSession: () => number;
}

/** The manifest of one copy of `sessionId`, which finished at `finishedAtUs` and holds no rows. */
function manifest(sessionId: string, finishedAtUs: number): Uint8Array {
  return new TextEncoder().encode(
    JSON.stringify({
      database: DATABASE,
      session_id: sessionId,
      finished_at_us: finishedAtUs,
      rows: [],
    })
  );
}

/** A store holding `sessions` sessions, each with two competing copies of one newest write, whose
 *  manifest reads are held until the test answers them. */
function heldStore(sessions: number): HeldReads {
  const objects = new Map<string, Uint8Array>();
  for (let place = 0; place < sessions; place += 1) {
    const sessionId = `01a30000-0000-7000-8000-${String(place).padStart(12, "0")}`;
    for (const [copy, finished] of [
      ["a", 1],
      ["b", 2],
    ] as const) {
      objects.set(
        `manifests/${DATABASE}/${sessionId}/1000-${copy}0-${copy}1.json`,
        manifest(sessionId, finished)
      );
    }
  }
  const started: string[] = [];
  const open: HeldRead[] = [];
  let most = 0;
  let mostOfOneSession = 0;
  const store: ObjectStore = {
    async names(prefix) {
      return [...objects.keys()].filter((name) => name.startsWith(prefix)).sort();
    },
    async get(name) {
      const bytes = objects.get(name);
      if (bytes === undefined) throw new Error(`no object ${name}`);
      const sessionId = name.split("/")[2] as string;
      started.push(name);
      const { promise, resolve } = Promise.withResolvers<void>();
      open.push({ name, sessionId, answer: resolve });
      most = Math.max(most, open.length);
      mostOfOneSession = Math.max(
        mostOfOneSession,
        open.filter((read) => read.sessionId === sessionId).length
      );
      await promise;
      open.splice(
        open.findIndex((read) => read.name === name),
        1
      );
      return bytes;
    },
  };
  return { store, started, open, most: () => most, mostOfOneSession: () => mostOfOneSession };
}

/** One turn of the event loop, so every reader whose read was answered has started its next. */
const turn = (): Promise<void> => new Promise((resolve) => setImmediate(resolve));

test("rows reads at most ARCHIVE_READERS manifests at once, and a session's copies one after the other", async () => {
  const sessions = 2 * ARCHIVE_READERS + 3;
  const reads = heldStore(sessions);
  const rows = archiveOf(reads.store, DATABASE).rows(0);
  await turn();
  // Answer the open reads, newest first, as they start, until no read is open: the bound is an
  // upper one, so however few reads the run keeps open it finishes here.
  while (reads.open.length > 0) {
    for (const read of [...reads.open].reverse()) read.answer();
    await turn();
  }
  expect(await rows).toEqual([]);
  expect(reads.started.length).toBe(2 * sessions);
  expect(new Set(reads.started).size).toBe(2 * sessions);
  expect(reads.most()).toBeLessThanOrEqual(ARCHIVE_READERS);
  expect(reads.mostOfOneSession()).toBe(1);
});
