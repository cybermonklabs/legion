const CHANNEL = "dispatch-pending-edits";

export interface Follower {
  forget: () => void;
  notify: () => void;
}

const listening = new Map<string, Set<Follower>>();

const bursts = new Map<string, { writes: number; owed: Set<Follower> }>();

let channel: BroadcastChannel | undefined;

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
      for (const other of listening.get(told) ?? []) {
        other.forget();
        other.notify();
      }
    };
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
