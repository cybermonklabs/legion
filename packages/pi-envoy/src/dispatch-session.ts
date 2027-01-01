import { linkBaseOf } from "@legion/envoy-client/dispatch-commands/links";
import { activeDispatchSettings } from "@legion/envoy-client/dispatch-config";
import { DispatchClient } from "@legion/envoy-client/dispatch-http";
import {
  type SessionConfigFile,
  sessionDispatchSettings,
} from "@legion/envoy-client/session-settings";
import { nativeLeftOut } from "./admission-socket";

export interface DispatchSession {
  readonly client: DispatchClient;
  readonly linkBase?: string | undefined;
}

export async function sessionDispatchClient(
  file: SessionConfigFile,
  cwd: string,
  limit: { readonly signal?: AbortSignal; readonly deadlineMs?: number },
  session: () => string,
  userAgent: string
): Promise<DispatchSession | undefined> {
  const config = activeDispatchSettings(
    (
      await sessionDispatchSettings(file, process.env, {
        cwd,
        session,
        namesPath: true,
        nativeLeftOut: nativeLeftOut(),
      })
    ).dispatch
  );
  return config === null
    ? undefined
    : {
        client: new DispatchClient(config.url, config.credential, fetch, { ...limit, userAgent }),
        linkBase: linkBaseOf(config.publicUrl ?? config.url),
      };
}
