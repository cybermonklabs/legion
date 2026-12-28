import { strict as assert } from "node:assert";
import { randomUUID } from "node:crypto";
import type { Relay } from "./host-records-relay-wire";
import { until } from "./host-records-runtime";

interface RoleHost {
  readonly id: string;
  prompt(words: string): Promise<unknown>;
  kill(): Promise<unknown>;
  capture(name: string): Promise<unknown>;
}

export async function roleMessage<Host extends RoleHost>(
  host: Host,
  relay: Relay,
  listener: string,
  resume: () => Promise<unknown>,
  shown: (host: Host, words: string, expected?: number) => Promise<readonly unknown[]>
): Promise<void> {
  const role = `host-records-${randomUUID()}`;
  const holder = async (): Promise<string | undefined> => {
    const response = await fetch(`${listener}/v1/roles/${role}`, {
      signal: AbortSignal.timeout(10_000),
    });
    if (response.status === 404) return undefined;
    assert(response.ok, `GET /v1/roles/${role}: HTTP ${response.status}`);
    return ((await response.json()) as { readonly holder?: string }).holder;
  };
  const send = async (label: string): Promise<string> => {
    const words = `HOST-RECORDS-ROLE-${label}-${randomUUID()}`;
    await relay.post(listener, "/v1/messages/publish", {
      source: "agent",
      source_session: "host-records-driver",
      topic: `notifications.role.${role}`,
      message: words,
      idempotency_key: randomUUID(),
    });
    return words;
  };
  const holds = () =>
    until("the session to hold its role", async () =>
      (await holder()) === host.id ? true : undefined
    );
  await host.prompt(`HOST-RECORDS-ROLE:${role}`);
  await holds();
  const live = await send("live");
  await shown(host, live);
  await host.capture("role-live");
  await host.kill();
  const waiting = await send("waiting");
  await resume();
  await shown(host, waiting);
  await holds();
  const after = await send("after");
  await shown(host, after);
  for (const words of [live, waiting]) await shown(host, words);
  await host.capture("role-after-restart");
}
