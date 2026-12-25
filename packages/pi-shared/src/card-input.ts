import { type EnvoyCardInput, readEnvoyPluginInterface } from "./interface";

function cardInputs() {
  const reading = readEnvoyPluginInterface();
  return reading.kind === "present" ? reading.iface.cardInputs : undefined;
}

export function rememberEnvoyCardInput(
  session: string,
  eventId: string,
  input: EnvoyCardInput
): (() => void) | undefined {
  const inputs = cardInputs();
  if (inputs === undefined) return undefined;
  let pending = inputs.get(session);
  if (pending === undefined) {
    pending = new Map();
    inputs.set(session, pending);
  }
  pending.set(eventId, input);
  return () => {
    if (cardInputs()?.get(session)?.get(eventId) === input) {
      takeEnvoyCardInput(session, eventId);
    }
  };
}

export function takeEnvoyCardInput(session: string, eventId: string): EnvoyCardInput | undefined {
  const inputs = cardInputs();
  if (inputs === undefined) return undefined;
  const pending = inputs.get(session);
  if (pending === undefined) return undefined;
  const input = pending.get(eventId);
  pending.delete(eventId);
  if (pending.size === 0) inputs.delete(session);
  return input;
}

export function forgetEnvoyCardInputs(session: string): void {
  cardInputs()?.delete(session);
}
