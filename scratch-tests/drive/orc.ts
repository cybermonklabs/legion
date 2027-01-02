import { oracle } from "./oracle";
import { Server, startBus } from "./rig";
const B = process.env.BINS as string;
await startBus(`${B}/natsd`, 13723);
const base = new Server("base", `${B}/dispatch-${process.env.WHICH ?? "base"}`, 13721);
await base.start({ DISPATCH_TABLE_COPIES: "off" });
await oracle("alone", base, undefined);
await base.stop();
process.exit(0);
