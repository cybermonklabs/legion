import type { DispatchExchange } from "./served-rows-dispatch-proxy";
import type { OwnedProcess } from "./session-recovery-host";

function receiptOf(post: DispatchExchange): "written" | "taken" | undefined {
  let body: unknown;
  try {
    body = JSON.parse(post.body ?? "");
  } catch {
    return undefined;
  }
  if (typeof body !== "object" || body === null) return undefined;
  if (!("taken" in body)) return "written";
  const { taken } = body;
  const reason = typeof taken === "object" && taken !== null && "reason" in taken && taken.reason;
  return reason === "row_unsaved" ? "taken" : undefined;
}

export function postedEachOutcomeOnceBy(
  posts: DispatchExchange[],
  by: OwnedProcess | undefined,
  takenOffRow: boolean
): boolean {
  const reached = posts.filter((post) => post.outcome === "forwarded");
  const receipts = reached.map(receiptOf);
  const written = receipts.indexOf("written");
  const taken = receipts.filter((receipt) => receipt === "taken").length;
  return (
    by !== undefined &&
    reached.every(
      (post) =>
        (post.status ?? 0) >= 200 &&
        (post.status ?? 0) < 300 &&
        post.caller.role === "plugin" &&
        post.caller.pid === by.pid
    ) &&
    written === reached.length - 1 &&
    taken === written &&
    taken <= (takenOffRow ? 1 : 0)
  );
}
