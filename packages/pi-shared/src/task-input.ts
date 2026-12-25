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

export function taskCardDeliveryID(envelope: TaskEnvelope): string | undefined {
  if (
    envelope.source !== "legion-task" ||
    !/^legion-daemon:[^\s:]+$/.test(envelope.source_session ?? "") ||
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

export function takeTaskInput(
  session: string,
  id: string,
  route: Route,
  copy?: TaskCopy
): (() => void) | undefined {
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
  return () => {
    if (held.get(id) !== reservation) return;
    if (previous !== undefined) {
      held.set(id, previous);
      return;
    }
    held.delete(id);
    if (held.size === 0 && sessions.get(session) === held) sessions.delete(session);
  };
}

export interface EnvoyCardInput {
  readonly deliveryKey: string | undefined;
  readonly taskDeliveryId: string | undefined;
}

const cardInputKey = Symbol.for("legion.pi-shared.envoy-card-input");
const cardSlots = globalThis as typeof globalThis & {
  [key: symbol]: Map<string, Map<string, EnvoyCardInput>> | undefined;
};
cardSlots[cardInputKey] ??= new Map();
const cardInputs = cardSlots[cardInputKey];

export function rememberEnvoyCardInput(
  session: string,
  eventId: string,
  input: EnvoyCardInput
): () => void {
  let pending = cardInputs.get(session);
  if (pending === undefined) {
    pending = new Map();
    cardInputs.set(session, pending);
  }
  pending.set(eventId, input);
  return () => {
    if (cardInputs.get(session)?.get(eventId) === input) takeEnvoyCardInput(session, eventId);
  };
}

export function takeEnvoyCardInput(session: string, eventId: string): EnvoyCardInput | undefined {
  const pending = cardInputs.get(session);
  if (pending === undefined) return undefined;
  const input = pending.get(eventId);
  pending.delete(eventId);
  if (pending.size === 0) cardInputs.delete(session);
  return input;
}

export function forgetTaskInputs(session: string): void {
  sessions.delete(session);
  cardInputs.delete(session);
}
