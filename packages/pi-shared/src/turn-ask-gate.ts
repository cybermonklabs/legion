import { envoyPluginInterface, readEnvoyPluginInterface } from "./interface";
import type { TurnAskGate } from "./turn-ask";

export function publishTurnAsk(gate: TurnAskGate): void {
  envoyPluginInterface().turnAsk = gate;
}

export function withdrawTurnAsk(session: string): void {
  const reading = readEnvoyPluginInterface();
  if (reading.kind !== "present") return;
  if (reading.iface.turnAsk?.session !== session) return;
  reading.iface.turnAsk = undefined;
}

export function turnAskFor(session: string): TurnAskGate | undefined {
  const reading = readEnvoyPluginInterface();
  if (reading.kind !== "present") return undefined;
  const gate = reading.iface.turnAsk;
  return gate?.session === session ? gate : undefined;
}
