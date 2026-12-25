import type { LegionWaitNews } from "@legion/contracts/legion-api";
import { messageFor } from "@legion/envoy-client/errors";
import { z } from "zod";
import { OWED_READ_BOUND_MS } from "./claim-owed";
import { type WaitNewsInput, withBound } from "./daemon-client";
import type { ClaimCapability } from "./legion-phase-ops";

export const WAIT_NEWS_ENTRY = "legion-phase-stall";

const newsReport = z.object({ waitId: z.string().min(1), deliveryKey: z.string().optional() });
const waitNewsState = z.object({
  waitId: z.string().min(1).optional(),
  unsentNews: z.array(z.unknown()).optional(),
});

type NewsReport = z.output<typeof newsReport>;

export interface WaitNewsState {
  readonly waitId?: string;
  readonly unsentNews?: readonly NewsReport[];
}

export function waitNewsStateFrom(data: unknown): WaitNewsState | undefined {
  const reading = waitNewsState.safeParse(data);
  if (!reading.success) return undefined;
  const unsentNews = (reading.data.unsentNews ?? []).flatMap((value) => {
    const report = newsReport.safeParse(value);
    return report.success ? [report.data] : [];
  });
  return {
    ...(reading.data.waitId === undefined ? {} : { waitId: reading.data.waitId }),
    ...(unsentNews.length === 0 ? {} : { unsentNews }),
  };
}

interface WaitNewsDeps {
  readonly claim: () => ClaimCapability | undefined;
  readonly reportNews: (input: WaitNewsInput, signal: AbortSignal) => Promise<LegionWaitNews>;
  readonly save: (state: WaitNewsState) => void;
  readonly log: { readonly warn: (message: string, context?: Record<string, unknown>) => void };
}

export interface WaitNews {
  readonly restore: (state: WaitNewsState | undefined) => void;
  readonly readWait: () => (id: string | undefined) => boolean;
  readonly flush: () => Promise<void>;
  readonly news: (deliveryKey?: string) => Promise<void>;
  readonly waitDeclared: (id: string) => void;
}

export function createWaitNews(deps: WaitNewsDeps): WaitNews {
  let standing: string | undefined;
  let ended: string | undefined;
  let unsent: readonly NewsReport[] = [];
  let declarations = 0;
  let sending: Promise<void> | undefined;

  const save = (): void => {
    deps.save({
      ...(standing === undefined ? {} : { waitId: standing }),
      ...(unsent.length === 0 ? {} : { unsentNews: unsent }),
    });
  };

  const send = async (): Promise<void> => {
    const claim = deps.claim();
    if (claim === undefined) return;
    while (unsent.length > 0) {
      const report = unsent[0];
      if (report === undefined) return;
      try {
        const result = await withBound(
          (signal) =>
            deps.reportNews(
              {
                claimToken: claim.claimToken,
                sessionId: claim.sessionID,
                secret: claim.secret,
                waitId: report.waitId,
                ...(report.deliveryKey === undefined ? {} : { deliveryKey: report.deliveryKey }),
              },
              signal
            ),
          OWED_READ_BOUND_MS
        );
        if (!unsent.includes(report)) continue;
        unsent = unsent.filter((pending) => pending !== report);
        if (!result.updateAsk) {
          ended = report.waitId;
          unsent = unsent.filter((pending) => pending.waitId !== report.waitId);
          if (standing === report.waitId) standing = undefined;
        }
        save();
      } catch (error) {
        deps.log.warn("legion: the wait news report is kept for the next turn or relaunch", {
          waitId: report.waitId,
          error: messageFor(error),
        });
        return;
      }
    }
  };

  const flush = (): Promise<void> => {
    sending ??= send().finally(() => {
      sending = undefined;
    });
    return sending;
  };

  return {
    restore(state: WaitNewsState | undefined): void {
      declarations += 1;
      standing = state?.waitId;
      ended = undefined;
      unsent = state?.unsentNews ?? [];
    },
    readWait(): (id: string | undefined) => boolean {
      const readAt = declarations;
      return (id) => {
        if (readAt === declarations) {
          const next = id === ended ? undefined : id;
          if (standing !== next) {
            standing = next;
            save();
          }
        }
        return standing !== undefined && !unsent.some((report) => report.waitId === standing);
      };
    },
    flush,
    async news(deliveryKey?: string): Promise<void> {
      if (standing === undefined) return;
      const waitId = standing;
      if (
        !unsent.some((report) => report.waitId === waitId && report.deliveryKey === deliveryKey)
      ) {
        unsent = [...unsent, { waitId, ...(deliveryKey === undefined ? {} : { deliveryKey }) }];
        save();
      }
      await flush();
    },
    waitDeclared(id: string): void {
      declarations += 1;
      standing = id;
      ended = undefined;
      unsent = unsent.filter((report) => report.waitId === id);
      save();
    },
  };
}
