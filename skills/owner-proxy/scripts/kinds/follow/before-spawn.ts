import { followWriteCancelled } from "./types.ts";

export async function guardedFollowWrite<T>(
  check: (() => Promise<boolean>) | undefined,
  send: (beforeSpawn?: () => Promise<void>) => Promise<T>
): Promise<T | typeof followWriteCancelled> {
  if (!check) return send();
  const cancellation = new Error("The follow-through write is no longer eligible");
  let cancelled = false;
  try {
    const result = await send(async () => {
      if (await check()) return;
      cancelled = true;
      throw cancellation;
    });
    return cancelled ? followWriteCancelled : result;
  } catch (error) {
    if (error === cancellation) return followWriteCancelled;
    throw error;
  }
}
