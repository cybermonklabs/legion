import { randomUUID } from "node:crypto";
import { openLedger } from "../../lib/ledger.ts";
import { registerKind } from "../registry.ts";
import { graphDeps } from "./deps.ts";
import { launchGraphJudge } from "./judge-run.ts";
import { createGraphKind } from "./kind.ts";

registerKind(
  createGraphKind({
    graph: (config) => graphDeps(config),
    ledger: (config) => openLedger(config.ledger),
    launch: launchGraphJudge,
    session: randomUUID,
    now: () => new Date(),
  })
);
