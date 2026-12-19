import { spawnSync } from "node:child_process";
spawnSync("tools/agg.sh", ["--check"], { stdio: "inherit" });
Bun.spawn(["bash", "tools/other.sh"]);
