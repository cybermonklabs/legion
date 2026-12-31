import {
  finishAct,
  finishStaleAct,
  reportAct,
} from "../../../../skills/owner-proxy/scripts/lib/act-finish.ts";
import { loadConfig } from "../../../../skills/owner-proxy/scripts/lib/config.ts";
import { openLedger } from "../../../../skills/owner-proxy/scripts/lib/ledger.ts";
import { wakeCommand } from "../../../../skills/owner-proxy/scripts/lib/wake.ts";

const [path, mode, id] = Bun.argv.slice(2);
if (!path) throw new Error("Supply a fixture config");
if (mode === "wake") {
  await wakeCommand([], path);
} else {
  const config = loadConfig(path);
  const ledger = openLedger(config.ledger);
  const entry = (await ledger.readDays()).find((row) => row.id === id);
  const session = process.env.OMP_SESSION_ID;
  if (!entry || !session) throw new Error("Supply a fixture ledger row and session");
  const options = { config, ledger, entry, session };
  if (mode === "finish-stale") await finishStaleAct(options);
  else if (mode === "recover-pending-reversal") {
    await finishStaleAct({
      ...options,
      async undo() {
        throw new Error("A deployment reversal reached the owner-write callback");
      },
    });
  } else if (mode === "finish-missing-attribution") await finishAct(options);
  else if (mode === "act") {
    const reportLedger = process.env.NOTICE_FIXTURE_REPORT_LEDGER;
    await reportAct(
      { config: reportLedger ? { ...config, ledger: reportLedger } : config, ledger },
      entry
    );
  } else throw new Error(`Unexpected fixture notice worker mode ${mode}`);
}
