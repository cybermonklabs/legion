/**
 * How the stores of unsent edits of one document hear that another writer changed its rows: the
 * other stores of this tab, and the stores of every other tab of this browser on the
 * `dispatch-pending-edits` broadcast channel. `pending-edits.ts` keeps a store's count in memory
 * and lets go of it on such a notice, so its next tally reads the rows again.
 */

/** The channel a tab's stores tell every other tab's on that a document's rows changed. */
const CHANNEL = "dispatch-pending-edits";

/** What a store of this tab does when another writer changes its document's rows: it forgets its
 *  count at once, and hears of the change once the writes in flight have settled. */
export interface Follower {
  /** Lets go of the count, so the next tally reads the rows. Called as the change is asked for. */
  forget: () => void;
  /** Tells the store's page to report again. Called once for a burst of writes. */
  notify: () => void;
}

/** This tab's stores of each document. */
const listening = new Map<string, Set<Follower>>();

/** The writes of each document this tab has announced and not yet seen settle, and the followers
 *  owed a notice for them: a person typing offline writes a row for each keystroke, and a
 *  follower told of each would read every row of the document that many times. */
const bursts = new Map<string, { writes: number; owed: Set<Follower> }>();

/** This tab's end of `CHANNEL`, open while a store listens. A channel delivers nothing it posts
 *  to itself, so this tab hears each change of another tab once. */
let channel: BroadcastChannel | undefined;

/** Calls `follower.forget` as another writer changes `artifactId`'s rows and `follower.notify`
 *  once that writer's burst has settled; answers the call that stops it. */
export function listen(artifactId: string, follower: Follower): () => void {
  let stores = listening.get(artifactId);
  if (stores === undefined) {
    stores = new Set();
    listening.set(artifactId, stores);
  }
  stores.add(follower);
  if (channel === undefined && typeof BroadcastChannel === "function") {
    channel = new BroadcastChannel(CHANNEL);
    channel.onmessage = (event: MessageEvent) => {
      const told = (event.data as { artifactId?: unknown } | null)?.artifactId;
      if (typeof told !== "string") return;
      // The tab that posts it does so once its burst has settled, so this is one notice a burst.
      for (const other of listening.get(told) ?? []) {
        other.forget();
        other.notify();
      }
    };
    // A test process, or a page, ends whether or not this channel is open.
    (channel as { unref?: () => void }).unref?.();
  }
  const held = stores;
  return () => {
    held.delete(follower);
    bursts.get(artifactId)?.owed.delete(follower);
    if (held.size === 0) listening.delete(artifactId);
    if (listening.size === 0 && channel !== undefined) {
      channel.close();
      channel = undefined;
    }
  };
}

/**
 * Tells this tab's other stores of `artifactId` that its rows change: each forgets its count at
 * once, so a tally after this change reads the rows again, and hears of the change once every
 * write this tab has in flight for the document has settled, whether or not each was made. Every
 * other tab hears then too, in one message. `except` is the writing store itself.
 */
export function announce(
  artifactId: string,
  except: Follower | undefined,
  done: Promise<void>
): void {
  const burst = bursts.get(artifactId) ?? { owed: new Set<Follower>(), writes: 0 };
  bursts.set(artifactId, burst);
  burst.writes += 1;
  for (const follower of listening.get(artifactId) ?? []) {
    if (follower === except) continue;
    follower.forget();
    burst.owed.add(follower);
  }
  const settled = (): void => {
    burst.writes -= 1;
    if (burst.writes > 0) return;
    bursts.delete(artifactId);
    for (const follower of burst.owed) follower.notify();
    burst.owed.clear();
    if (typeof BroadcastChannel !== "function") return;
    if (channel !== undefined) {
      channel.postMessage({ artifactId });
      return;
    }
    const once = new BroadcastChannel(CHANNEL);
    once.postMessage({ artifactId });
    once.close();
  };
  done.then(settled, settled);
}
