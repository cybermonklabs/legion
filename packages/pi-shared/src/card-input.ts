import { type EnvoyCardInput, envoyPluginInterface } from "./interface";

export function rememberEnvoyCardInput(
  session: string,
  eventId: string,
  input: EnvoyCardInput
): () => void {
  const inputs = envoyPluginInterface().cardInputs;
  let pending = inputs.get(session);
  if (pending === undefined) {
    pending = new Map();
    inputs.set(session, pending);
  }
  pending.set(eventId, input);
  return () => {
    if (envoyPluginInterface().cardInputs.get(session)?.get(eventId) === input) {
      takeEnvoyCardInput(session, eventId);
    }
  };
}

export function takeEnvoyCardInput(session: string, eventId: string): EnvoyCardInput | undefined {
  const inputs = envoyPluginInterface().cardInputs;
  const pending = inputs.get(session);
  if (pending === undefined) return undefined;
  const input = pending.get(eventId);
  pending.delete(eventId);
  if (pending.size === 0) inputs.delete(session);
  return input;
}

export function forgetEnvoyCardInputs(session: string): void {
  envoyPluginInterface().cardInputs.delete(session);
}
