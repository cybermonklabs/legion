import type {
  CheckInReminder,
  RecordReminderResult,
  SessionCheckIn,
  SessionCheckIns,
} from "@legion/envoy-client/dispatch-http";

export interface CheckInDispatch {
  list(session: string): Promise<SessionCheckIns>;
  record(
    session: string,
    issueKey: string,
    checkInId: string,
    key: string
  ): Promise<RecordReminderResult>;
}

export interface CheckInHost {
  give(text: string): Promise<void>;
  setTimeout(run: () => void, ms: number): unknown;
  clearTimeout(handle: unknown): void;
}

export interface CheckInTimerDeps {
  readonly dispatch: CheckInDispatch;
  readonly host: CheckInHost;
  readonly session: () => string | undefined;
  readonly log?: (line: string) => void;
  readonly info?: (line: string) => void;
  readonly unrouted?: (error: unknown) => boolean;
}

export const CHECK_IN_CHANGED = "check_in.changed";
const RETRY_MS = 60_000;
// The list shows these states, so reading it again arms nothing until the state changes back.
const LISTED_REFUSALS: Readonly<Record<string, true>> = {
  CHECK_IN_PAUSED: true,
  ISSUE_CLOSED: true,
  CHECK_IN_OTHER_SESSION: true,
};

function msUntil(time: string, now: string): number {
  return Math.max(0, Date.parse(time) - Date.parse(now));
}

function takesReminders(checkIn: SessionCheckIn | undefined): checkIn is SessionCheckIn {
  return checkIn !== undefined && checkIn.state === "active" && checkIn.issue_open;
}

function errorText(error: unknown): string {
  return error instanceof Error ? error.message : String(error);
}

interface Wait {
  handle: unknown;
  key?: string;
  keyDue?: string | null;
  keyGeneration?: number;
}

export class CheckInTimer {
  readonly #dispatch: CheckInDispatch;
  readonly #host: CheckInHost;
  readonly #session: () => string | undefined;
  readonly #log: (line: string) => void;
  readonly #info: (line: string) => void;
  readonly #unrouted: (error: unknown) => boolean;
  #run = 0;
  #lists = 0;
  #stopped = true;
  #outage = false;
  #unroutedLogged = false;
  readonly #waits = new Map<string, Wait>();
  #generation = 0;
  #listRetry: unknown;

  constructor(deps: CheckInTimerDeps) {
    this.#dispatch = deps.dispatch;
    this.#host = deps.host;
    this.#session = deps.session;
    this.#log = deps.log ?? (() => undefined);
    this.#info = deps.info ?? (() => undefined);
    this.#unrouted = deps.unrouted ?? (() => false);
  }

  async start(): Promise<void> {
    this.#reset();
    this.#stopped = false;
    await this.#refresh();
  }

  onNotice(type: string): void {
    if (type !== CHECK_IN_CHANGED) return;
    this.#generation += 1;
    this.#background(this.#refresh());
  }

  onConnection(): void {
    this.#generation += 1;
    this.#background(this.#refresh());
  }

  stop(): void {
    this.#reset();
    this.#stopped = true;
  }

  #reset(): void {
    this.#run += 1;
    this.#outage = false;
    this.#unroutedLogged = false;
    this.#clearWaits();
    this.#clearListRetry();
  }

  async #refresh(): Promise<void> {
    if (this.#stopped) return;
    const run = this.#run;
    this.#lists += 1;
    const list = this.#lists;
    const session = this.#session();
    if (session === undefined) return;
    this.#clearListRetry();
    let listed: SessionCheckIns;
    try {
      listed = await this.#dispatch.list(session);
    } catch (error) {
      if (run !== this.#run || list !== this.#lists) return;
      if (this.#unrouted(error)) {
        this.#noRoutes(session);
        return;
      }
      this.#failed(`the list of check-ins of session ${session}`, error);
      this.#listRetry = this.#host.setTimeout(() => this.#background(this.#refresh()), RETRY_MS);
      return;
    }
    this.#answered();
    if (run !== this.#run || list !== this.#lists) return;
    this.#clearWaits(new Set(listed.check_ins.filter(takesReminders).map(({ id }) => id)));
    this.#arm(listed);
  }

  #arm(listed: SessionCheckIns): void {
    for (const checkIn of listed.check_ins) {
      if (!takesReminders(checkIn) || checkIn.next_due_at === null) continue;
      if (this.#waits.has(checkIn.id)) continue;
      this.#wait(checkIn.id, msUntil(checkIn.next_due_at, checkIn.now));
    }
  }

  #wait(id: string, ms: number, wait: Wait = { handle: undefined }): void {
    wait.handle = this.#host.setTimeout(() => this.#background(this.#due(id, wait)), ms);
    this.#waits.set(id, wait);
  }

  async #due(id: string, wait: Wait): Promise<void> {
    const session = this.#session();
    if (session === undefined) return;
    const retryingRecord = wait.key !== undefined;
    let result: RecordReminderResult;
    let due: string | null = null;
    try {
      const listed = await this.#dispatch.list(session);
      if (this.#waits.get(id) !== wait) return;
      const checkIn = listed.check_ins.find((candidate) => candidate.id === id);
      if (!takesReminders(checkIn)) {
        this.#waits.delete(id);
        this.#arm(listed);
        return;
      }
      if (wait.key === undefined) {
        wait.key = crypto.randomUUID();
        wait.keyDue = checkIn.next_due_at;
        wait.keyGeneration = this.#generation;
      }
      due = checkIn.next_due_at;
      result = await this.#dispatch.record(session, checkIn.issue_key, id, wait.key);
    } catch (error) {
      if (this.#waits.get(id) !== wait) return;
      if (this.#unrouted(error)) {
        this.#waits.delete(id);
        this.#noRoutes(session);
        return;
      }
      this.#failed(`the due-time request of check-in ${id}`, error);
      this.#wait(id, RETRY_MS, wait);
      return;
    }
    this.#answered();
    if (this.#waits.get(id) === wait) {
      if (retryingRecord && result.kind === "recorded") {
        // A replay carries the first answer's time. Read the current schedule.
        this.#waits.delete(id);
        this.#background(this.#refresh());
      } else {
        this.#next(id, result, wait, due);
      }
    }
    if (result.kind === "recorded") await this.#hand(session, id, result.reminder);
  }

  async #hand(session: string, id: string, reminder: CheckInReminder): Promise<void> {
    const current = this.#session();
    if (!this.#stopped && current === session) {
      try {
        await this.#host.give(reminder.message);
      } catch (error) {
        this.#log(
          `check-in timer: the host refused the reminder of check-in ${id} due at ${reminder.due_at} for session ${session}: ${errorText(error)}`
        );
        return;
      }
      this.#info(
        `check-in timer: gave the reminder of check-in ${id} due at ${reminder.due_at} to session ${session}`
      );
      return;
    }
    const after = this.#stopped
      ? "the timer stopped"
      : current === undefined
        ? "this process stopped serving that session"
        : `this process moved to session ${current}`;
    this.#log(
      `check-in timer: Dispatch recorded the reminder of check-in ${id} due at ${reminder.due_at} for session ${session} after ${after}, so that session's agent does not get it; the thread shows it, and the next due time gives a new one`
    );
  }

  #next(id: string, result: RecordReminderResult, wait: Wait, due: string | null): void {
    switch (result.kind) {
      case "recorded":
        this.#wait(id, msUntil(result.next_due_at, result.now));
        return;
      case "not_due":
        this.#wait(id, msUntil(result.due_at, result.now));
        this.#background(this.#refresh());
        return;
      case "answer_unavailable":
        this.#waits.delete(id);
        this.#background(this.#refresh());
        return;
      case "refused":
        this.#log(
          `check-in timer: Dispatch refused the reminder of check-in ${id}: ${result.code}`
        );
        this.#waits.delete(id);
        // The refusal answers the schedule its key was made for; a notice, a connection or a
        // new due time since then can have made it stale.
        if (
          LISTED_REFUSALS[result.code] === true ||
          wait.keyGeneration !== this.#generation ||
          wait.keyDue !== due
        ) {
          this.#background(this.#refresh());
        }
        return;
    }
  }

  #failed(what: string, error: unknown): void {
    if (this.#outage) return;
    this.#outage = true;
    this.#log(
      `check-in timer: ${what} failed, so the timer asks again each minute and logs nothing more until Dispatch answers: ${errorText(error)}`
    );
  }

  #answered(): void {
    this.#unroutedLogged = false;
    if (!this.#outage) return;
    this.#outage = false;
    this.#log("check-in timer: Dispatch answers again");
  }

  #noRoutes(session: string): void {
    const logged = this.#unroutedLogged;
    this.#answered();
    this.#unroutedLogged = true;
    if (logged) return;
    this.#info(
      `check-in timer: Dispatch has no check-in routes, so the timer reads the check-ins of session ${session} again only at the next Envoy connection or check_in.changed notice`
    );
  }

  #clearWaits(active?: ReadonlySet<string>): void {
    for (const [id, wait] of this.#waits) {
      // A relist can see the next due time before we receive the record's answer.
      if (wait.key !== undefined && active?.has(id)) continue;
      this.#host.clearTimeout(wait.handle);
      this.#waits.delete(id);
    }
  }

  #clearListRetry(): void {
    if (this.#listRetry === undefined) return;
    this.#host.clearTimeout(this.#listRetry);
    this.#listRetry = undefined;
  }

  #background(work: Promise<void>): void {
    void work.catch((error: unknown) => this.#log(`check-in timer: ${errorText(error)}`));
  }
}
