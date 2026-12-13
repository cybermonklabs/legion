import { postmortem } from "@oh-my-pi/pi-utils";

interface ProcessResource {
  dispose(): void;
}

/** The key includes the plugin's installation and release: fresh ESM identities share resources,
 * but another installation or an in-place upgrade must materialize its own files. */
export function processResources<T extends ProcessResource>(id: string, create: () => T): T {
  const key = Symbol.for(id);
  const existing: T | undefined = Reflect.get(globalThis, key);
  if (existing !== undefined) return existing;
  const resource = create();
  Reflect.set(globalThis, key, resource);
  registerCleanup(id, key, resource);
  return resource;
}

function registerCleanup(id: string, key: symbol, resource: ProcessResource): void {
  let disposed = false;
  let cancel: (() => void) | undefined;
  cancel = postmortem.register(
    id,
    () => {
      if (disposed) return;
      disposed = true;
      try {
        resource.dispose();
      } finally {
        if (Reflect.get(globalThis, key) === resource) Reflect.deleteProperty(globalThis, key);
        cancel?.();
      }
    },
    { exitOnly: true }
  );
}
