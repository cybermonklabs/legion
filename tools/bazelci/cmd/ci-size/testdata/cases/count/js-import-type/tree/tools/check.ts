import type { Shape } from "./shape.ts";
import { area } from "./area.ts";

const s: Shape = { w: 2, h: 3 };
console.log(area(s));
