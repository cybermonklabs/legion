import type { NativePath } from "@legion/envoy-client/host/session-transport";
import type { PiApi } from "@legion/pi-shared/pi-types";
import type envoyExtension from "../extensions/envoy";

export type EnvoyModule = {
  readonly default: (hostApi: PiApi, nativePath?: NativePath) => Promise<void>;
};

type Same<A, B> = [A] extends [B] ? ([B] extends [A] ? true : false) : false;
type Holds<T extends true> = T;
export type FactoryMatches = Holds<Same<typeof envoyExtension, EnvoyModule["default"]>>;
