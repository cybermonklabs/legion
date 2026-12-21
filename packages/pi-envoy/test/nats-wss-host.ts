import { exitProcess } from "@legion/envoy-client/process-exit";
import type { PiApi } from "@legion/pi-shared/pi-types";
import envoyExtension from "../extensions/envoy";
import { createStandInHost, processSessionContext, standInListenerFetch } from "./stand-in-host";

const registered = Promise.withResolvers<void>();
globalThis.fetch = standInListenerFetch((pathname, body) => {
  if (pathname === "/v1/interests/subscribe" && body.delivery !== undefined) registered.resolve();
  return undefined;
});

const { entries, handlers, pi } = createStandInHost();
const context = processSessionContext({ sessionID: "ses_wss_host", cwd: process.cwd(), entries });
await envoyExtension(pi as unknown as PiApi);
const start = handlers.get("session_start");
const shutdown = handlers.get("session_shutdown");
if (start === undefined || shutdown === undefined) throw new Error("session handlers are missing");
const { promise: expired, reject } = Promise.withResolvers<never>();
const timer = setTimeout(() => reject(new Error("Pi did not register its NATS relay")), 20_000);
try {
  await Promise.race([start({}, context), expired]);
  await Promise.race([registered.promise, expired]);
} finally {
  clearTimeout(timer);
  await shutdown({}, context);
}
console.log("registered");
await exitProcess(0);
