import { randomUUID } from "node:crypto";
import type { Relay } from "./host-records-relay-wire";
import { until } from "./host-records-runtime";

interface RoleHost {
  readonly id: string;
  prompt(words: string): Promise<unknown>;
  kill(): Promise<unknown>;
  capture(name: string): Promise<unknown>;
}

export interface Role {
  readonly name: string;
  readonly send: (label: string, words?: string) => Promise<string>;
  readonly heldBy: (session: string) => Promise<void>;
}

export async function claimedRole(host: RoleHost, relay: Relay, listener: string): Promise<Role> {
  const name = `host-records-${randomUUID()}`;
  const holder = async (): Promise<string | undefined> => {
    const response = await fetch(`${listener}/v1/roles/${name}`, {
      signal: AbortSignal.timeout(10_000),
    });
    // The listener says 503 while the role service does not answer it.
    if (response.status === 404 || response.status === 503) return undefined;
    if (!response.ok) throw new Error(`GET /v1/roles/${name}: HTTP ${response.status}: ${await response.text()}`);
    return ((await response.json()) as { readonly holder?: string }).holder;
  };
  const role: Role = {
    name,
    async send(label, words = `HOST-RECORDS-ROLE-${label}-${randomUUID()}`) {
      await relay.post(listener, "/v1/messages/publish", {
        source: "agent",
        source_session: "host-records-driver",
        topic: `notifications.role.${name}`,
        message: words,
        idempotency_key: randomUUID(),
      });
      return words;
    },
    async heldBy(session) {
      const from = Date.now();
      const held: { readonly afterMs: number; readonly by: string | null }[] = [];
      await until(
        "the session to hold its role",
        async () => {
          const by = (await holder()) ?? null;
          if (held.length === 0 || held.at(-1)?.by !== by) held.push({ afterMs: Date.now() - from, by });
          return by === session ? true : undefined;
        },
        60_000,
        () => ({ wanted: session, held })
      );
    },
  };
  await host.prompt(`HOST-RECORDS-ROLE:${name}`);
  await role.heldBy(host.id);
  return role;
}

export async function roleMessage<Host extends RoleHost>(
  host: Host,
  relay: Relay,
  listener: string,
  resume: () => Promise<unknown>,
  shown: (host: Host, words: string, expected?: number) => Promise<readonly unknown[]>
): Promise<void> {
  const role = await claimedRole(host, relay, listener);
  const live = await role.send("live");
  await shown(host, live);
  await host.capture("role-live");
  await host.kill();
  const waiting = await role.send("waiting");
  await resume();
  await shown(host, waiting);
  await role.heldBy(host.id);
  const after = await role.send("after");
  await shown(host, after);
  for (const words of [live, waiting]) await shown(host, words);
  await host.capture("role-after-restart");
}
