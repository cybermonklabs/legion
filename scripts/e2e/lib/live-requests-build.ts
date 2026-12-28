import assert from "node:assert/strict";
import { readFile, writeFile } from "node:fs/promises";
import { basename, join } from "node:path";

// Go overlays instrument only the private binaries. No test knob, authentication
// exception, or trace file is installed in a production host.
const [, , tree, out, variant] = process.argv;
assert(tree && out && variant && ["observe", "wait", "no-send"].includes(variant));
const replace: Record<string, string> = {};
async function overlay(file: string, changes: [RegExp, string][]) {
  const source = join(tree, file);
  const path = join(out, `${variant}-${basename(file)}`);
  let contents = await readFile(source, "utf8");
  for (const [pattern, replacement] of changes) {
    assert.equal([...contents.matchAll(pattern)].length, 1, `${file}: cannot isolate ${pattern}`);
    contents = contents.replace(pattern, replacement);
  }
  await writeFile(path, contents);
  replace[source] = path;
}

if (variant === "no-send") {
  await overlay("packages/envoy/internal/dispatch/api/route_api_v2_agents_{session_id}_tool-approvals+post.go", [
    [/OAuthScopes:\s*v2PersonScope,/gu, "OAuthScopes: nil,"],
    [/actor, ok := s\.actingPerson\(w, r\)\s*if !ok \{\s*return\s*\}/gu, `caller, _, authErr := s.optionalActor(r)
    if authErr != nil || caller.Credential == nil {
      http.Error(w, "authentication required", http.StatusUnauthorized)
      return
    }
    actor := personActor(caller, "")`],
  ]);
} else {
  await overlay("packages/daemon/internal/claudebridge/bridge.go", [
    [/func \(b \*bridge\) fromClaude\(line \[\]byte\) \{/gu, `func recordFixtureLine(line []byte, direction string) {
    f, err := os.OpenFile(os.Getenv("LIVE_REQUESTS_NATIVE"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
    if err != nil { panic(err) }
    defer f.Close()
    var record map[string]json.RawMessage
    if err := json.Unmarshal(line, &record); err != nil { panic(err) }
    record["_fixtureDirection"], err = json.Marshal(direction)
    if err != nil { panic(err) }
    if err := json.NewEncoder(f).Encode(record); err != nil { panic(err) }
}
$&
    recordFixtureLine(line, "from-runtime")`],
    [/func \(b \*bridge\) writeClaude\(v any\) \{\s*line, err := json.Marshal\(v\)/gu, `$&
    if err == nil { recordFixtureLine(line, "to-runtime") }`],
  ]);
  if (variant === "wait") {
    await overlay("packages/daemon/internal/claudebridge/approvals.go", [
      [/if !b\.approvalReady\(\) \{\s*return false\s*\}/gu, `if !b.approvalReady() {
        recordFixtureLine([]byte(\`{"type":"held_without_viewer"}\`), "bridge")
        return true
      }`],
    ]);
  }
}
await writeFile(join(out, `${variant}.json`), JSON.stringify({ Replace: replace }));
