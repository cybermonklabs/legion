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
    dueAt: string,
    key: string | null,
    signal: AbortSignal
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
const UNSUPPORTED_RETRY_MS = 60 * RETRY_MS;
const NOT_DUE_RETRY_MS = 1_000;

function msUntil(time: string, now: string): number {
  return Math.max(0, Date.parse(time) - Date.parse(now));
}

function takesReminders(
  checkIn: SessionCheckIn | undefined
): checkIn is SessionCheckIn & { readonly next_due_at: string } {
  return checkIn?.state === "active" && checkIn.next_due_at !== null;
}

function errorText(error: unknown): string {
  return error instanceof Error ? error.message : String(error);
}

interface Wait {
  handle?: unknown;
  readonly issueKey: string;
  dueAt: string;
  reread: boolean;
  awaitingRecord?: boolean;
  record?: AbortController;
  triedImmediately?: boolean;
}

interface ReminderAttempt {
  readonly key: string;
  readonly dueAt: string;
}

export class CheckInTimer {
  readonly #dispatch: CheckInDispatch;
  readonly #host: CheckInHost;
  readonly #session: () => string | undefined;
  readonly #log: (line: string) => void;
  readonly #info: (line: string) => void;
  readonly #unrouted: (error: unknown) => boolean;
  #lists = 0;
  #stopped = true;
  #serving: string | undefined;
  #outage = false;
  #unroutedLogged = false;
  readonly #waits = new Map<string, Wait>();
  readonly #attempts = new Map<string, ReminderAttempt>();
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
    const session = this.#session();
    if (this.#stopped || session !== this.#serving) this.#reset();
    this.#serving = session;
    this.#stopped = false;
    await this.#refresh();
  }

  onNotice(type: string, canceledCheckIn?: string): void {
    if (type !== CHECK_IN_CHANGED) return;
    if (canceledCheckIn !== undefined) {
      const wait = this.#waits.get(canceledCheckIn);
      if (wait !== undefined) this.#cancelWait(canceledCheckIn, wait);
    }
    this.#background(this.#refresh());
  }

  onConnection(): void {
    this.#background(this.#refresh());
  }

  stop(): void {
    this.#reset();
    this.#stopped = true;
  }

  #reset(): void {
    this.#lists += 1;
    this.#outage = false;
    this.#unroutedLogged = false;
    this.#clearWaits();
    this.#clearListRetry();
  }

  async #refresh(): Promise<void> {
    if (this.#stopped) return;
    this.#lists += 1;
    const list = this.#lists;
    const session = this.#session();
    if (session === undefined) return;
    this.#clearListRetry();
    let listed: SessionCheckIns;
    try {
      listed = await this.#dispatch.list(session);
    } catch (error) {
      if (list !== this.#lists || session !== this.#session()) return;
      if (this.#unrouted(error)) {
        this.#noRoutes(session);
        return;
      }
      this.#failed(`the list of check-ins of session ${session}`, error);
      this.#listRetry = this.#host.setTimeout(() => this.#background(this.#refresh()), RETRY_MS);
      return;
    }
    if (list !== this.#lists || session !== this.#session()) return;
    this.#answered();
    this.#clearWaits(new Set(listed.check_ins.filter(takesReminders).map(({ id }) => id)));
    this.#arm(listed);
  }

  #arm(listed: SessionCheckIns): void {
    for (const checkIn of listed.check_ins) {
      if (!takesReminders(checkIn) || this.#waits.has(checkIn.id)) continue;
      this.#wait(checkIn.id, msUntil(checkIn.next_due_at, checkIn.now), {
        issueKey: checkIn.issue_key,
        dueAt: checkIn.next_due_at,
        reread: true,
      });
    }
  }

  #wait(id: string, ms: number, wait: Wait): void {
    wait.handle = this.#host.setTimeout(() => this.#background(this.#due(id, wait)), ms);
    this.#waits.set(id, wait);
  }

  async #due(id: string, wait: Wait): Promise<void> {
    const session = this.#session();
    if (session === undefined || this.#waits.get(id) !== wait) return;
    wait.awaitingRecord = true;
    let attempt: ReminderAttempt | undefined;
    let result: RecordReminderResult;
    let listsBeforeRecord: number;
    let retrying = false;
    let recovering = false;
    try {
      if (wait.reread) {
        const list = this.#lists;
        const listed = await this.#dispatch.list(session);
        if (this.#waits.get(id) !== wait || session !== this.#session()) return;
        const checkIn = listed.check_ins.find((candidate) => candidate.id === id);
        if (!takesReminders(checkIn)) {
          this.#waits.delete(id);
          if (list === this.#lists) this.#arm(listed);
          else this.#background(this.#refresh());
          return;
        }
        wait.reread = false;
      }
      listsBeforeRecord = this.#lists;
      const previous = this.#attempts.get(id);
      attempt =
        previous?.dueAt === wait.dueAt ? previous : { key: crypto.randomUUID(), dueAt: wait.dueAt };
      retrying = previous === attempt;
      this.#attempts.set(id, attempt);
      const controller = new AbortController();
      wait.record = controller;
      result = await this.#dispatch.record(
        session,
        wait.issueKey,
        id,
        wait.dueAt,
        attempt.key,
        controller.signal
      );
      if (result.kind === "answer_lost") {
        if (this.#waits.get(id) !== wait || session !== this.#session()) return;
        recovering = true;
        const recovered = await this.#dispatch.record(
          session,
          wait.issueKey,
          id,
          wait.dueAt,
          null,
          controller.signal
        );
        if (recovered.kind === "answer_lost") {
          throw new Error("Dispatch returned a keyed result to an unkeyed reminder request");
        }
        result = recovered;
      }
    } catch (error) {
      if (this.#waits.get(id) !== wait || session !== this.#session()) return;
      if (this.#unrouted(error)) {
        if (attempt !== undefined) this.#attempts.delete(id);
        this.#noRoutes(session);
        return;
      }
      this.#failed(`the due-time request of check-in ${id}`, error);
      this.#wait(id, RETRY_MS, wait);
      return;
    } finally {
      wait.record = undefined;
    }
    const current = this.#waits.get(id) === wait && session === this.#session();
    if (
      result.kind !== "in_flight" &&
      (current || result.kind === "not_due" || result.kind === "refused") &&
      this.#attempts.get(id) === attempt
    ) {
      this.#attempts.delete(id);
    }
    const delivery =
      result.kind === "recorded" && (result.reminder.repeated === false || recovering)
        ? result
        : undefined;
    if (current) {
      this.#answered();
      this.#unroutedLogged = false;
      wait.awaitingRecord = false;
      const readAgain =
        listsBeforeRecord !== this.#lists || (retrying && result.kind === "recorded");
      this.#next(id, wait, result, readAgain);
      if (delivery !== undefined && delivery.next_due_at !== null) {
        await this.#hand(session, id, delivery.reminder);
      }
    } else if (delivery !== undefined && (this.#stopped || session !== this.#session())) {
      this.#logUndelivered(session, id, delivery.reminder);
    }
  }

  async #hand(session: string, id: string, reminder: CheckInReminder): Promise<void> {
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
  }

  #logUndelivered(session: string, id: string, reminder: CheckInReminder): void {
    const current = this.#session();
    const after = this.#stopped
      ? "the timer stopped"
      : current === undefined
        ? "this process stopped serving that session"
        : `this process moved to session ${current}`;
    this.#log(
      `check-in timer: Dispatch recorded the reminder of check-in ${id} due at ${reminder.due_at} for session ${session} after ${after}, so that session's agent does not get it; the thread shows it, and the next due time gives a new one`
    );
  }

  #next(
    id: string,
    wait: Wait,
    result: Exclude<RecordReminderResult, { kind: "answer_lost" }>,
    relistedWhileRecording: boolean
  ): void {
    if (relistedWhileRecording && result.kind === "recorded") {
      this.#waits.delete(id);
      this.#background(this.#refresh());
      return;
    }
    switch (result.kind) {
      case "recorded":
        if (result.next_due_at === null) this.#waits.delete(id);
        else {
          wait.dueAt = result.next_due_at;
          wait.reread = true;
          wait.triedImmediately = false;
          this.#wait(id, msUntil(wait.dueAt, result.now), wait);
        }
        return;
      case "not_due": {
        const ms = msUntil(result.due_at, result.now);
        wait.dueAt = result.due_at;
        this.#wait(id, ms === 0 && wait.triedImmediately ? NOT_DUE_RETRY_MS : ms, wait);
        wait.triedImmediately = ms === 0;
        if (relistedWhileRecording) this.#background(this.#refresh());
        return;
      }
      case "replaced":
      case "answer_unavailable":
        this.#waits.delete(id);
        this.#background(this.#refresh());
        return;
      case "in_flight":
        wait.awaitingRecord = true;
        this.#wait(id, RETRY_MS, wait);
        return;
      case "refused":
        this.#log(
          `check-in timer: Dispatch refused the reminder of check-in ${id}: ${result.code}`
        );
        this.#waits.delete(id);
        if (
          result.code === "CHECK_IN_PAUSED" ||
          result.code === "ISSUE_CLOSED" ||
          result.code === "CHECK_IN_OTHER_SESSION"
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
    if (!this.#outage) return;
    this.#outage = false;
    this.#log("check-in timer: Dispatch answers again");
  }

  #noRoutes(session: string): void {
    this.#lists += 1;
    this.#clearWaits();
    this.#clearListRetry();
    this.#listRetry = this.#host.setTimeout(
      () => this.#background(this.#refresh()),
      UNSUPPORTED_RETRY_MS
    );
    const logged = this.#unroutedLogged;
    this.#answered();
    this.#unroutedLogged = true;
    if (logged) return;
    this.#info(
      `check-in timer: Dispatch does not support check-ins, so the timer reads the check-ins of session ${session} again each hour and on an Envoy connection or check_in.changed notice`
    );
  }

  #clearWaits(active?: ReadonlySet<string>): void {
    for (const [id, wait] of this.#waits) {
      // An active check-in can advance before the answer to our record reaches us.
      if (wait.awaitingRecord && active?.has(id)) continue;
      this.#cancelWait(id, wait);
    }
  }

  #cancelWait(id: string, wait: Wait): void {
    this.#waits.delete(id);
    this.#host.clearTimeout(wait.handle);
    wait.record?.abort();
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
