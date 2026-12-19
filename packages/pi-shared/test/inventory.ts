// The inventory each plugin's rows read off a session, shared by pi-envoy's
// `extensions/inventory.test.ts` and pi-legion's `extensions/legion.test.ts`: what the host's
// registering calls were passed, and the sorted form a row compares with the plugin's inventory.
// Each file records the calls through a host of its own, since the two hosts' types differ.

/** The name each registering call of the host was passed, one entry per call. */
export interface Registrations {
  readonly tools: string[];
  readonly commands: string[];
  readonly renderers: string[];
  readonly events: string[];
}

/** The recorded names sorted, each event with the number of handlers registered for it, and the
 *  staged skill directories sorted. */
export function inventory(calls: Registrations, skills: readonly string[]) {
  const handlers = new Map<string, number>();
  for (const event of calls.events) handlers.set(event, (handlers.get(event) ?? 0) + 1);
  return {
    tools: calls.tools.toSorted(),
    commands: calls.commands.toSorted(),
    renderers: calls.renderers.toSorted(),
    events: Object.fromEntries(
      [...handlers.keys()].toSorted().map((event) => [event, handlers.get(event)])
    ),
    skills: skills.toSorted(),
  };
}
