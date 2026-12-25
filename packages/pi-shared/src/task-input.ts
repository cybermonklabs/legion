import { legionTaskKey } from "@legion/contracts";
import { z } from "zod";

const taskCard = z.object({
  claim: z.string().min(1),
  delivery_id: z.string().min(1),
  task: z.string().min(1),
});

type TaskEnvelope = {
  readonly source?: string | undefined;
  readonly source_session?: string | undefined;
  readonly topic?: string | undefined;
  readonly payload?: string | undefined;
};

const daemonSession = /^legion-daemon:[^\s:]+$/;

export function taskCardDeliveryID(envelope: TaskEnvelope): string | undefined {
  if (
    envelope.source !== "legion-task" ||
    !daemonSession.test(envelope.source_session ?? "") ||
    envelope.payload === undefined
  ) {
    return undefined;
  }
  let value: unknown;
  try {
    value = JSON.parse(envelope.payload);
  } catch {
    return undefined;
  }
  const parsed = taskCard.safeParse(value);
  if (!parsed.success || envelope.topic !== `notifications.role.${parsed.data.claim}`) {
    return undefined;
  }
  return parsed.data.delivery_id;
}

export function daemonCardKey(envelope: {
  readonly source?: string | undefined;
  readonly source_session?: string | undefined;
  readonly dedupe_key?: string | undefined;
}): string | undefined {
  return envelope.source === "legion-daemon" && daemonSession.test(envelope.source_session ?? "")
    ? envelope.dedupe_key
    : undefined;
}

type Route = "envoy" | "recovery";
type TaskCopy = {
  readonly event_id?: string | undefined;
  readonly dedupe_key?: string | undefined;
};
type Reservation = { readonly route: Route; readonly eventID: string | undefined };
const gateKey = Symbol.for("legion.pi-shared.task-input");
const slots = globalThis as typeof globalThis & {
  [key: symbol]: Map<string, Map<string, Reservation>> | undefined;
};
slots[gateKey] ??= new Map();
const sessions = slots[gateKey];

export interface TaskReservation {
  readonly first: boolean;
  readonly release: () => void;
}

export function takeTaskInput(
  session: string,
  id: string,
  route: Route,
  copy?: TaskCopy
): TaskReservation | undefined {
  let deliveries = sessions.get(session);
  if (deliveries === undefined) {
    deliveries = new Map();
    sessions.set(session, deliveries);
  }
  const previous = deliveries.get(id);
  if (previous !== undefined) {
    const retry =
      route === "envoy" &&
      previous.route === "envoy" &&
      previous.eventID !== undefined &&
      copy?.event_id !== undefined &&
      legionTaskKey(copy.dedupe_key) === `${id}.${previous.eventID}`;
    if (!retry) return undefined;
  }
  const reservation: Reservation = { route, eventID: copy?.event_id };
  const held = deliveries;
  held.set(id, reservation);
  return {
    first: previous === undefined,
    release: () => {
      if (held.get(id) !== reservation) return;
      if (previous !== undefined) {
        held.set(id, previous);
        return;
      }
      held.delete(id);
      if (held.size === 0 && sessions.get(session) === held) sessions.delete(session);
    },
  };
}

export function forgetTaskInputs(session: string): void {
  sessions.delete(session);
}
