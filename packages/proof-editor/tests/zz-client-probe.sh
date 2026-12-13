# LINUX-3830's client spelling probe (not for merge), run from a repository root at any ref that
# holds packages/envoy/internal/dispatch/docs (ReplacementRendering, SeedRendering) and
# packages/envoy-client/src/dispatch-commands/stored-spelling.ts (storedUpload). It writes its own
# test files, so the same script runs at the switch and at main. For each text it records what
# Dispatch's round trip (POST /api/v1/markdown/round-trip: docs.ReplacementRendering for an
# existing document, docs.SeedRendering for a new one) answers, and what the `dispatch artifact`
# inline-content check (storedUpload) does with that answer: sends the text, sends the stored
# spelling, or refuses.
# Usage: PROBE_TEXTS=<texts.json> PROBE_LABEL=<label> bash zz-client-probe.sh
set -uo pipefail
out=${PROBE_DIR:-/work/out}; mkdir -p "$out"
label=${PROBE_LABEL:?}
texts=${PROBE_TEXTS:?}
mkdir -p packages/envoy/internal/dispatch/pmdoc/testdata
cp "$texts" packages/envoy/internal/dispatch/pmdoc/testdata/zz-client-texts.json
cat > packages/envoy/internal/dispatch/pmdoc/zz_client_probe_test.go <<'EOF'
package pmdoc_test

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

func zzErr(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func TestZZClientRoundTrip(t *testing.T) {
	raw, err := os.ReadFile("testdata/zz-client-texts.json")
	if err != nil {
		t.Fatal(err)
	}
	var rows [][2]string
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(os.Getenv("PROBE_OUT"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	enc := json.NewEncoder(f)
	for _, row := range rows {
		replacement, rerr := docs.ReplacementRendering(row[1])
		seed, serr := docs.SeedRendering(row[1])
		if err := enc.Encode(map[string]any{"name": row[0], "given": row[1], "replacement": replacement, "replacementErr": zzErr(rerr), "seed": seed, "seedErr": zzErr(serr)}); err != nil {
			t.Fatal(err)
		}
	}
}
EOF
cat > packages/envoy-client/zz-client-probe.ts <<'EOF'
import { readFileSync, writeFileSync } from "node:fs";
import { storedUpload } from "./src/dispatch-commands/stored-spelling";

const rows = readFileSync(process.env.PROBE_IN as string, "utf8").trim().split("\n").map((line) => JSON.parse(line));
const verdict = (given: string, stored: string, err: string) => {
  if (err !== "") return { server: err };
  const upload = storedUpload(given, stored, "spec.md");
  if ("refusal" in upload) return { client: "refused", why: upload.refusal.split("\n")[0] };
  return { client: upload.sent === given ? "sends the text" : "sends the stored spelling", reordered: upload.reordered.length };
};
writeFileSync(
  process.env.PROBE_OUT as string,
  `${rows.map((row) => JSON.stringify({ name: row.name, existing: verdict(row.given, row.replacement, row.replacementErr), newDocument: verdict(row.given, row.seed, row.seedErr) })).join("\n")}\n`
);
EOF
(cd packages/envoy && PROBE_OUT="$out/roundtrip-$label.jsonl" go test -count=1 -run '^TestZZClientRoundTrip$' ./internal/dispatch/pmdoc/ > "$out/roundtrip-$label.log" 2>&1); echo "$(date -u +%FT%TZ) $label round trip exit $?" | tee -a "$out/status.txt"
(cd packages/envoy-client && PROBE_IN="$out/roundtrip-$label.jsonl" PROBE_OUT="$out/client-$label.jsonl" bun zz-client-probe.ts > "$out/client-$label.log" 2>&1); echo "$(date -u +%FT%TZ) $label client check exit $?" | tee -a "$out/status.txt"
rm -f packages/envoy/internal/dispatch/pmdoc/zz_client_probe_test.go packages/envoy/internal/dispatch/pmdoc/testdata/zz-client-texts.json packages/envoy-client/zz-client-probe.ts
