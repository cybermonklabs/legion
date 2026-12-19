import { helper } from "./lib.ts";
import { util } from "@acme/core/util";

const extra = await import(process.argv[2]);
console.log(helper, util, extra);
