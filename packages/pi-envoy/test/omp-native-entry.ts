import type { PiApi } from "@legion/pi-shared/pi-types";
import envoyExtension from "../extensions/envoy";
import { standInNative } from "./omp-native-build";

export default (pi: PiApi): Promise<void> => envoyExtension(pi, standInNative());
