import { describe } from "bun:test";
import { registerHardBreakGridTests } from "./hard-break-before-html-grid";

describe("Go's grid", () => registerHardBreakGridTests("first", 2));
