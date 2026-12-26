import { basename, dirname } from "node:path";
import { envValue } from "./no-native-ask-common";

const root = envValue("XDG_RUNTIME_DIR");
const prefix = "ws+unix://";
const suffix = ":/";

globalThis.WebSocket = new Proxy(WebSocket, {
  construct(target, args, newTarget) {
    const url: unknown = args[0];
    if (typeof url === "string" && url.startsWith(prefix) && url.endsWith(suffix)) {
      const socket = url.slice(prefix.length, -suffix.length);
      const launch = dirname(socket);
      if (
        dirname(launch) === root &&
        basename(launch).startsWith("dispatch-codex-") &&
        basename(socket) === "sock"
      ) {
        args[0] = `${prefix}${socket}.tap${suffix}`;
      }
    }
    return Reflect.construct(target, args, newTarget);
  },
});
