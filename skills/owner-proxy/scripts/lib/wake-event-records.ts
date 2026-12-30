import type { SourceEvent } from "../kinds/registry.ts";
import { checkWakeDeadline } from "./wake-deadline.ts";
import { observeDispatchDecision } from "./wake-hooks.ts";
import type { WakeScope, WakeState } from "./wake-state.ts";

const EVENT_MAX_AGE_MS = 15 * 60_000;

export async function recordEventFailure(
  state: WakeState,
  id: number,
  cause: string
): Promise<void> {
  const { runtime } = state;
  const now = runtime.clock?.() ?? runtime.now;
  const at = now.toISOString();
  state.sourceFailures.add({ at, cause, read: `Dispatch event ${id}` });
  const first = state.records.find(
    ({ type, event_id }) => type === "event_wait" && event_id === id
  );
  if (!first) {
    checkWakeDeadline();
    await state.append({ kind: "proxy", type: "event_wait", event_id: id });
  } else if (now.getTime() - Date.parse(first.at) >= EVENT_MAX_AGE_MS) {
    checkWakeDeadline();
    await state.report({
      type: "event_unhandled",
      at,
      key: `event_unhandled:${id}`,
      message: `Dispatch event ${id} remains unhandled after its first read at ${first.at}: ${cause}`,
    });
  }
}

export async function recordEvent(
  state: WakeState,
  event: SourceEvent,
  scope: WakeScope
): Promise<void> {
  const mode = scope.mode(event.item.project);
  if (mode === "off") return;
  const { runtime } = state;
  const observedAt = (runtime.clock?.() ?? runtime.now).toISOString();
  const id = event.id;
  const item = event.item.item;
  const historical = state.records.some(
    (entry) =>
      entry.kind === scope.kind &&
      entry.item === item &&
      entry.type === "handled" &&
      typeof entry.event_id === "number" &&
      entry.event_id > id
  );
  if (Date.parse(observedAt) - Date.parse(event.at) >= EVENT_MAX_AGE_MS) {
    checkWakeDeadline();
    await state.report({
      type: "event_unhandled",
      at: observedAt,
      key: `event_unhandled:${id}`,
      kind: scope.kind,
      item,
      message: `Dispatch event ${id} for ${item} arrived at ${event.at} and was still unhandled at ${observedAt}.`,
    });
  }
  const fields = {
    kind: scope.kind,
    item,
    project: event.item.project,
    revision: event.item.revision,
    mode,
    state: event.state,
    event_id: id,
    event_at: event.at,
    ...(event.closureRead && { closure_read: event.closureRead }),
    ...(historical && { historical_event: true }),
  };
  checkWakeDeadline();
  if (event.state === "waiting" && !historical) {
    await state.discover(scope, event.item, "event", id, observedAt);
  }
  checkWakeDeadline();
  const observedOwnerAnswer =
    event.state === "closed" && (await observeDispatchDecision(state, event, scope));
  if (
    !observedOwnerAnswer &&
    event.ownerAnswer !== undefined &&
    !state.records.some((entry) => entry.type === "owner_answer" && entry.event_id === id)
  ) {
    checkWakeDeadline();
    await state.append({
      ...fields,
      type: "owner_answer",
      owner_answer: event.ownerAnswer,
      previous_answer: event.previousAnswer,
    });
  }
  checkWakeDeadline();
  await state.append({ ...fields, type: "handled" });
}
