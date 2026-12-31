import { PROJECT_KEY, type ProxyConfig } from "./config.ts";
import { asObject } from "./json.ts";
import { UnreadableDispatchFact } from "./judge-read-failures.ts";
import { DailyReadFailure, getDailyFact, readDailyFact } from "./learning-daily-history-read.ts";
import {
  assertDailySourceCoverage,
  type NativeSourceEvent,
  readDailySourceStore,
  type StoreCapture,
} from "./learning-daily-store.ts";

export async function verifyDailySourceCoverage(
  config: ProxyConfig,
  events: readonly NativeSourceEvent[],
  bounds: StoreCapture,
  unavailable: (project: string, ref: string, error: unknown) => void
) {
  const item = "dispatch://owner-proxy/daily-learning";
  const read = "events.dispatch_events_public";
  const missing = new Map<string, number[]>();
  const unread = new Set<string>();
  const skipped = new Set<number>();
  try {
    await readDailyFact(
      config,
      {
        kind: "proxy",
        item,
        project: "",
        revision: bounds.after || bounds.from.toISOString(),
        arrived: null,
      },
      read,
      async () => {
        const rows = await readDailySourceStore(bounds);
        assertDailySourceCoverage(rows, events, bounds, (event) => {
          const { project, id } = event;
          if (typeof project !== "string" || !PROJECT_KEY.test(project)) return false;
          const ids = missing.get(project);
          if (ids) ids.push(id);
          else missing.set(project, [id]);
          return true;
        });
      }
    );
  } catch (error) {
    if (!(error instanceof DailyReadFailure)) throw error;
    unavailable("", item, error);
    if (!error.terminal) unread.add("");
    return { unread, skipped: new Set(events.map(({ id }) => id)) };
  }
  for (const [project, ids] of missing) {
    const [id] = ids;
    const ref = `dispatch://${project}`;
    const path = `/api/v2/projects/${project}/access`;
    try {
      await readDailyFact(
        config,
        { kind: "proxy", item: ref, project, revision: id, arrived: null },
        `${read} source event ${id} and ${path}`,
        async () => {
          const access = asObject(await getDailyFact(path));
          if (access?.project === project && access.visibility === "private") return;
          if (access?.project === project && access.visibility === "public")
            throw new Error(`The public daily source store did not include Dispatch event ${id}`);
          throw new UnreadableDispatchFact(
            `Dispatch did not establish access for project ${project}`
          );
        }
      );
    } catch (error) {
      if (!(error instanceof DailyReadFailure)) throw error;
      unavailable(project, ref, error);
      if (!error.terminal) unread.add(project);
      for (const id of ids) skipped.add(id);
    }
  }
  return { unread, skipped };
}
