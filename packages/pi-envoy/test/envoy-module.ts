import type { NativeBuild } from "@legion/envoy-client/host/native-build";
import type { PiApi } from "@legion/pi-shared/pi-types";
import type envoyExtension from "../extensions/envoy";

export type EnvoyModule = {
  readonly default: (hostApi: PiApi, nativePath?: NativeBuild) => Promise<void>;
};

type Same<A, B> = [A] extends [B] ? ([B] extends [A] ? true : false) : false;
type Holds<T extends true> = T;
export type FactoryMatches = Holds<Same<typeof envoyExtension, EnvoyModule["default"]>>;
