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
type Reservation = { readonly route: Route };
const gateKey = Symbol.for("legion.pi-shared.task-input");
const slots = globalThis as typeof globalThis & {
  [key: symbol]: Map<string, Map<string, Reservation>> | undefined;
};
const sessions = (slots[gateKey] ??= new Map());
const keepEnvoyReservation = (): void => {};

export function takeTaskInput(session: string, id: string, route: Route): (() => void) | undefined {
  let deliveries = sessions.get(session);
  if (deliveries === undefined) {
    deliveries = new Map();
    sessions.set(session, deliveries);
  }
  const previous = deliveries.get(id);
  if (previous !== undefined) {
    return route === "envoy" && previous.route === "envoy" ? keepEnvoyReservation : undefined;
  }
  const reservation: Reservation = { route };
  const held = deliveries;
  held.set(id, reservation);
  return () => {
    if (held.get(id) !== reservation) return;
    held.delete(id);
    if (held.size === 0 && sessions.get(session) === held) sessions.delete(session);
  };
}

export function forgetTaskInputs(session: string): void {
  sessions.delete(session);
}
