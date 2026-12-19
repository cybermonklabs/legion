import { fileURLToPath } from "node:url";
import { defineConfig } from "@playwright/test";

export default defineConfig({
  testDir: ".",
  reporter: [["list"], [fileURLToPath(new URL("./shard-reporter.ts", import.meta.url))]],
});
