import { mock } from "bun:test";

mock.module("../shell/roving", () => ({ x: 2 }));
