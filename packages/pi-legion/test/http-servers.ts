import { afterAll, afterEach } from "bun:test";
import { loopbackHost } from "@legion/test-fixtures/loopback-host";
import type { Server } from "bun";

type Handler = (request: Request) => Response | Promise<Response>;
interface Slot {
  readonly server: Server<undefined>;
  readonly idleTimeout?: number;
  lease?: { readonly fetch: Handler };
}

export function useHttpServers(options: { hostname?: string; autoRelease?: boolean } = {}) {
  const slots: Slot[] = [];
  if (options.autoRelease !== false) {
    afterEach(() => {
      for (const slot of slots) slot.lease = undefined;
    });
  }
  afterAll(async () => {
    await Promise.all(slots.map(({ server }) => server.stop(true)));
  });
  return ({ fetch, idleTimeout }: { fetch: Handler; idleTimeout?: number }) => {
    let slot = slots.find(
      (candidate) => candidate.lease === undefined && candidate.idleTimeout === idleTimeout
    );
    if (slot === undefined) {
      const active: Slot = {
        idleTimeout,
        server: Bun.serve({
          hostname: options.hostname ?? loopbackHost(),
          port: 0,
          ...(idleTimeout === undefined ? {} : { idleTimeout }),
          fetch: (request) => active.lease?.fetch(request) ?? new Response(null, { status: 503 }),
        }),
      };
      slots.push(active);
      slot = active;
    }
    const leased = slot;
    const lease = { fetch };
    leased.lease = lease;
    return {
      url: leased.server.url,
      release() {
        if (leased.lease === lease) leased.lease = undefined;
      },
    };
  };
}
