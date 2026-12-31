import { constants } from "node:fs";
import { type FileHandle, lstat, mkdir, open } from "node:fs/promises";
import { dirname } from "node:path";
import type { ProxyConfig } from "./config.ts";
import { DispatchCreateRefused } from "./dispatch-create-outcome.ts";
import { acquireExclusiveFlock } from "./file-flock.ts";
import { asObject } from "./json.ts";
import { runReportPath } from "./run-report-file.ts";

export interface DailyRunReport {
  type: "daily_report";
  stream: string;
  day: string;
  at: string;
  acts: number;
  act_keys: string[];
  correction_entry_ids: string[];
  feedback_event_ids?: number[];
  feedback_retry_from?: Record<string, string>;
  feedback_retry_complete?: true;
  body: string;
  owner: string;
  session?: string;
  destination?: string;
  key?: string;
}

export function dailyReportStream(config: Pick<ProxyConfig, "path" | "owner">) {
  return JSON.stringify([config.path, config.owner.email.toLowerCase()]);
}

async function withRunReport<T>(
  readable: boolean,
  use: (file: FileHandle) => Promise<T>,
  path = runReportPath(),
  lockWaitSeconds: number | null = 5
) {
  const directory = dirname(path);
  await mkdir(directory, { recursive: true, mode: 0o700 });
  const parent = await lstat(directory);
  if (!parent.isDirectory() || parent.uid !== process.getuid?.() || parent.mode & 0o022) {
    throw new Error(`Unsafe owner proxy report directory: ${directory}`);
  }
  const file = await open(
    path,
    (readable ? constants.O_RDWR : constants.O_WRONLY) |
      constants.O_APPEND |
      constants.O_CREAT |
      constants.O_NOFOLLOW |
      constants.O_NONBLOCK,
    0o600
  );
  try {
    const stat = await file.stat();
    if (!stat.isFile() || stat.uid !== parent.uid || stat.nlink !== 1) {
      throw new Error(`Unsafe owner proxy report file: ${path}`);
    }
    if ((stat.mode & 0o777) !== 0o600) await file.chmod(0o600);
    if (
      lockWaitSeconds !== null &&
      !(await acquireExclusiveFlock(file.fd, lockWaitSeconds * 1_000))
    ) {
      throw new Error(`Cannot lock owner proxy report file: ${path}`);
    }
    return await use(file);
  } finally {
    await file.close();
  }
}

async function readReportText(file: FileHandle): Promise<string> {
  const contents = await file.readFile();
  const end = contents.lastIndexOf(10) + 1;
  if (end === contents.length) return contents.toString("utf8");
  try {
    JSON.parse(contents.subarray(end).toString("utf8"));
  } catch (error) {
    if (!(error instanceof SyntaxError)) throw error;
    await file.truncate(end);
    await file.writeFile(
      `${JSON.stringify({
        type: "report_tail_recovered",
        at: new Date().toISOString(),
        discarded_bytes: contents.length - end,
      })}\n`
    );
    await file.sync();
    return contents.subarray(0, end).toString("utf8");
  }
  await file.writeFile("\n");
  await file.sync();
  return contents.toString("utf8");
}

async function readReportRows(file: FileHandle) {
  return (await readReportText(file))
    .split("\n")
    .filter(Boolean)
    .map((line) => asObject(JSON.parse(line)));
}

async function readDailyReports(file: FileHandle, stream: string) {
  const reports: DailyRunReport[] = [];
  for (const row of await readReportRows(file)) {
    if (row?.type !== "daily_report" || row.stream !== stream) continue;
    const correctionEntryIds = row.correction_entry_ids ?? [];
    const feedbackEventIds = row.feedback_event_ids ?? [];
    const retryFrom = asObject(row.feedback_retry_from);
    if (
      typeof row.day !== "string" ||
      typeof row.at !== "string" ||
      typeof row.body !== "string" ||
      typeof row.owner !== "string" ||
      !Array.isArray(row.act_keys) ||
      !row.act_keys.every((key) => typeof key === "string") ||
      row.acts !== row.act_keys.length ||
      !Array.isArray(correctionEntryIds) ||
      !correctionEntryIds.every((id) => typeof id === "string") ||
      !Array.isArray(feedbackEventIds) ||
      !feedbackEventIds.every(
        (id) => typeof id === "number" && Number.isSafeInteger(id) && id > 0
      ) ||
      (row.feedback_retry_from !== undefined &&
        (!retryFrom ||
          !Object.values(retryFrom).every(
            (at) => typeof at === "string" && Number.isFinite(Date.parse(at))
          )))
    )
      throw new Error(`Invalid daily report in ${runReportPath()}`);
    reports.push({
      type: "daily_report",
      stream,
      day: row.day,
      at: row.at,
      body: row.body,
      owner: row.owner,
      session: typeof row.session === "string" ? row.session : undefined,
      acts: row.acts,
      act_keys: row.act_keys,
      correction_entry_ids: correctionEntryIds,
      feedback_event_ids: feedbackEventIds,
      ...(retryFrom && { feedback_retry_from: retryFrom as Record<string, string> }),
      ...(row.feedback_retry_complete === true && { feedback_retry_complete: true }),
      destination: typeof row.destination === "string" ? row.destination : undefined,
      key: typeof row.key === "string" ? row.key : undefined,
    });
  }
  return reports;
}

export function readDailyRunReports(stream: string): Promise<DailyRunReport[]> {
  return withRunReport(true, (file) => readDailyReports(file, stream));
}

export function dailyFeedbackRetryStarts(reports: readonly DailyRunReport[]) {
  let starts: Record<string, string> = {};
  for (const report of reports) {
    if (report.feedback_retry_complete) starts = {};
    for (const [ask, at] of Object.entries(report.feedback_retry_from ?? {})) {
      const existing = starts[ask];
      if (existing === undefined || Date.parse(at) < Date.parse(existing)) starts[ask] = at;
    }
  }
  return starts;
}

export function saveDailyRunReport(report: DailyRunReport): Promise<DailyRunReport> {
  return withRunReport(true, async (file) => {
    const previous = (await readDailyReports(file, report.stream)).find(
      (row) => row.day === report.day
    );
    if (previous) return previous;
    await file.writeFile(`${JSON.stringify(report)}\n`);
    await file.sync();
    return report;
  });
}

export interface DailyRunReview {
  day: string;
  body: string;
  destination?: string | null;
  to: string;
}

function dailyRunReview(row: Record<string, unknown>): DailyRunReview {
  const { day, body, destination, to } = row;
  const savedTo =
    to ??
    (typeof body === "string"
      ? /^From \S+ through (\S+) \(excluded\)\.$/m.exec(body)?.[1]
      : undefined);
  if (
    typeof day !== "string" ||
    !/^\d{4}-\d{2}-\d{2}$/.test(day) ||
    !Number.isFinite(Date.parse(day)) ||
    typeof body !== "string" ||
    (destination !== undefined && destination !== null && typeof destination !== "string") ||
    typeof savedTo !== "string" ||
    !Number.isFinite(Date.parse(savedTo)) ||
    savedTo.slice(0, 10) !== day
  )
    throw new Error(`Invalid daily review in ${runReportPath()}`);
  return { day, body, destination, to: savedTo };
}

function legacyReviewBelongsToLedger(
  row: Record<string, unknown>,
  entryIds?: ReadonlySet<string>,
  owner?: string
): boolean {
  if (
    !entryIds ||
    owner === undefined ||
    row.stream !== undefined ||
    row.owner !== owner ||
    typeof row.body !== "string"
  )
    return false;
  const sections = [...row.body.matchAll(/^## Review ([0-7][0-9A-HJKMNP-TV-Z]{25})$/gm)];
  return sections.length > 0 && sections.every(([, id]) => entryIds.has(id ?? ""));
}

export function readDailyRunReviews(
  stream: string,
  entryIds?: ReadonlySet<string>,
  owner?: string
): Promise<DailyRunReview[]> {
  return withRunReport(true, async (file) => {
    const byDay = new Map<string, DailyRunReview>();
    const legacyByDay = new Map<string, DailyRunReview | null>();
    for (const row of await readReportRows(file)) {
      if (row?.type !== "daily_review") continue;
      if (row.stream === stream) {
        const review = dailyRunReview(row);
        if (!byDay.has(review.day)) byDay.set(review.day, review);
      } else if (legacyReviewBelongsToLedger(row, entryIds, owner)) {
        const review = dailyRunReview(row);
        legacyByDay.set(review.day, legacyByDay.has(review.day) ? null : review);
      }
    }
    for (const [day, review] of legacyByDay) {
      if (review && !byDay.has(day)) byDay.set(day, review);
    }
    return [...byDay.values()];
  });
}

export function saveDailyRunReview(
  identity: Omit<DailyRunReview, "body"> & { stream: string; owner: string },
  entryIds: ReadonlySet<string>,
  render: () => string | undefined
): Promise<string | undefined> {
  return withRunReport(true, async (file) => {
    const reviews = (await readReportRows(file)).filter(
      (row) => row?.type === "daily_review" && row.day === identity.day
    );
    const previous = reviews.find((row) => row?.stream === identity.stream);
    if (previous) return dailyRunReview(previous).body;
    const legacyBodies = reviews.flatMap((row) =>
      row && legacyReviewBelongsToLedger(row, entryIds, identity.owner)
        ? [dailyRunReview(row).body]
        : []
    );
    const body = legacyBodies.length === 1 ? legacyBodies[0] : render();
    if (body === undefined) return;
    await file.writeFile(`${JSON.stringify({ type: "daily_review", ...identity, body })}\n`);
    await file.sync();
    return body;
  });
}

export function withDailyReportDelivery<T>(deliver: () => Promise<T>): Promise<T> {
  return withRunReport(false, deliver, `${runReportPath()}.delivery.lock`);
}

export function withDailyReviewDelivery<T>(deliver: () => Promise<T>): Promise<T> {
  return withRunReport(false, deliver, `${runReportPath()}.review-delivery.lock`);
}

export function readDailyAskAttempts(origin: string, owner: string) {
  return withRunReport(
    true,
    async (file) => {
      const destinations = new Map<string, Map<string, Set<string>>>();
      const contents = await file.readFile();
      const complete = contents.subarray(0, contents.lastIndexOf(10) + 1).toString("utf8");
      for (const line of complete.split("\n").filter(Boolean)) {
        let row: Record<string, unknown> | null;
        let identity: unknown;
        try {
          row = asObject(JSON.parse(line));
          if (typeof row?.identity !== "string" || typeof row.sender !== "string") continue;
          identity = JSON.parse(row.identity);
        } catch {
          continue;
        }
        if (
          !Array.isArray(identity) ||
          identity.length !== 4 ||
          identity[0] !== origin ||
          identity[2] !== owner
        )
          continue;
        const [, destination, , key] = identity;
        if (typeof destination !== "string" || typeof key !== "string") continue;
        const attempts = destinations.get(destination) ?? new Map<string, Set<string>>();
        const senders = attempts.get(key) ?? new Set<string>();
        if (row.type === "daily_ask_attempt") senders.add(row.sender);
        else if (
          row.type === "daily_publication_unsent" ||
          row.type === "daily_publication_refused"
        )
          senders.delete(row.sender);
        else continue;
        attempts.set(key, senders);
        destinations.set(destination, attempts);
      }
      return destinations;
    },
    `${runReportPath()}.ask-delivery.jsonl`,
    null
  );
}

export interface DailyPublicationJournal {
  senders: ReadonlySet<string>;
  committed: boolean;
  readonly firstAttemptAt: number | null | undefined;
  readonly unknown: boolean;
  recordAttempt(sender: string): Promise<(() => Promise<void>) | undefined>;
  recordRefusal(code: string, sender?: string): Promise<void>;
  recordCommitted(): Promise<void>;
  recordUnknown(): Promise<void>;
  readonly generation: number;
  renewAfterAbsence(): Promise<void>;
}

export function withDailyPublicationDelivery<T>(
  identity: string,
  deliver: (journal: DailyPublicationJournal) => Promise<T>
): Promise<T> {
  return withRunReport(
    true,
    async (file) => {
      const senders = new Set<string>();
      const attemptTimes = new Map<string, number | null>();
      let committed = false;
      let unknown = false;
      let generation = 0;
      const renew = () => {
        generation++;
        senders.clear();
        attemptTimes.clear();
        committed = false;
        unknown = false;
      };
      for (const row of await readReportRows(file)) {
        if (row?.identity !== identity) continue;
        if (row.type === "daily_publication_refused" && typeof row.code === "string") {
          throw new DispatchCreateRefused(row.code);
        }
        if (row.type === "daily_publication_committed") committed = true;
        if (row.type === "daily_publication_unknown") unknown = true;
        if (row.type === "daily_publication_renewed") renew();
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
          attemptTimes.delete(row.sender);
        } else {
          senders.add(row.sender);
          const at = typeof row.at === "string" ? Date.parse(row.at) : NaN;
          attemptTimes.set(row.sender, Number.isFinite(at) ? at : null);
        }
      }
      const append = async (row: Record<string, unknown>) => {
        await file.writeFile(`${JSON.stringify({ ...row, identity })}\n`);
        await file.sync();
      };
      return deliver({
        senders,
        get committed() {
          return committed;
        },
        get firstAttemptAt() {
          let earliest: number | undefined;
          for (const at of attemptTimes.values()) {
            if (at === null) return null;
            earliest = Math.min(earliest ?? at, at);
          }
          return earliest;
        },
        get unknown() {
          return unknown;
        },
        get generation() {
          return generation;
        },
        async renewAfterAbsence() {
          await append({ type: "daily_publication_renewed" });
          renew();
        },
        async recordAttempt(sender) {
          if (senders.has(sender)) return;
          const at = new Date().toISOString();
          await append({ type: "daily_ask_attempt", sender, at });
          attemptTimes.set(sender, Date.parse(at));
          senders.add(sender);
          return async () => {
            await append({ type: "daily_publication_unsent", sender });
            senders.delete(sender);
            attemptTimes.delete(sender);
          };
        },
        async recordRefusal(code, sender) {
          await append({ type: "daily_publication_refused", code, sender });
        },
        async recordCommitted() {
          if (committed) return;
          await append({ type: "daily_publication_committed" });
          committed = true;
        },
        async recordUnknown() {
          if (unknown) return;
          await append({ type: "daily_publication_unknown" });
          unknown = true;
        },
      });
    },
    `${runReportPath()}.ask-delivery.jsonl`,
    95
  );
}

function runFailureType(record: Record<string, unknown>) {
  if (
    record.type === "report" &&
    record.kind === "proxy" &&
    record.state === "committed_unattributed" &&
    record.failure_type === "dispatch_committed_unattributed"
  ) {
    return record.failure_type;
  }
  return record.type;
}

export function appendRunReportOnce(
  record: { type: string; failure_key: string } & Record<string, unknown>
): Promise<void> {
  return withRunReport(true, async (file) => {
    const type = runFailureType(record);
    const rows = await readReportRows(file);
    if (rows.some((row) => row?.failure_key === record.failure_key && runFailureType(row) === type))
      return;
    await file.writeFile(`${JSON.stringify(record)}\n`);
    await file.sync();
  });
}
