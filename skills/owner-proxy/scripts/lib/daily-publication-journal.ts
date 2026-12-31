import { readReportRows, runReportPath, withRunReport } from "./run-report-storage.ts";

export interface DailyPublicationJournal {
  senders: ReadonlySet<string>;
  refusedSenders: ReadonlySet<string>;
  committed: boolean;
  recordAttempt(sender: string): Promise<(() => Promise<void>) | undefined>;
  recordCommitted(): Promise<void>;
}

export function withDailyPublicationDelivery<T>(
  identity: string,
  deliver: (journal: DailyPublicationJournal) => Promise<T>
): Promise<T> {
  return withRunReport(
    true,
    async (file) => {
      const senders = new Set<string>();
      const refusedSenders = new Set<string>();
      let committed = false;
      for (const row of await readReportRows(file)) {
        if (row?.identity !== identity) continue;
        if (row.type === "daily_publication_committed") committed = true;
        if (
          (row.type !== "daily_ask_attempt" && row.type !== "daily_publication_unsent") ||
          row.sender === null
        )
          continue;
        if (typeof row.sender !== "string" || !row.sender) {
          throw new Error("Invalid daily publication attempt");
        }
        if (row.type === "daily_publication_unsent") {
          senders.delete(row.sender);
          refusedSenders.add(row.sender);
        } else {
          senders.add(row.sender);
          refusedSenders.delete(row.sender);
        }
      }
      const append = async (row: Record<string, unknown>) => {
        await file.writeFile(`${JSON.stringify({ ...row, identity })}\n`);
        await file.sync();
      };
      return deliver({
        senders,
        refusedSenders,
        committed,
        async recordAttempt(sender) {
          if (senders.has(sender)) return;
          await append({ type: "daily_ask_attempt", sender });
          senders.add(sender);
          refusedSenders.delete(sender);
          return async () => {
            await append({ type: "daily_publication_unsent", sender });
            senders.delete(sender);
            refusedSenders.add(sender);
          };
        },
        async recordCommitted() {
          if (committed) return;
          await append({ type: "daily_publication_committed" });
          committed = true;
        },
      });
    },
    `${runReportPath()}.ask-delivery.jsonl`,
    95
  );
}
