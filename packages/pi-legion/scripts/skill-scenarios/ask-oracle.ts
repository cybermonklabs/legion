import { rmSync, writeFileSync } from "node:fs";
import path from "node:path";
import { spawnWithin } from "@legion/test-fixtures/row-clock";
import { BUILD_ENVIRONMENT, environmentOf, envoyImportPrefix } from "./dispatch-blocks-environment";
import type { ASK_GLUE } from "./dispatch-blocks-glue";
import { withGoOverlay } from "./go-overlay";
import { PARSER_BUILD } from "./test-limit";

export type AskOracleForm = keyof typeof ASK_GLUE.forms;

export function buildAskOracle(module: string, oracle: string, form: AskOracleForm): string {
  const prefix = envoyImportPrefix(module);
  const docs = `${oracle}-docs.go`;
  const main = `${oracle}-main.go`;
  const nodes = form === "nodes";
  try {
    writeFileSync(
      docs,
      `package docs
import (
  "${prefix}/internal/dispatch/model"
  "${prefix}/internal/dispatch/pmdoc"
)
func SkillScenariosAskOracle(markdown, id, copied string, ask model.Ask) (map[string]any, error) {
  tree, err := pmdoc.ParseRendering(markdown)
  if err != nil { return nil, err }
  pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
    if node.Type == "ask" && ${nodes ? "node.ID()" : "node.Attrs[pmdoc.BlockIDAttr]"} == id {
      ${nodes ? "keptAskState(ask, copied)(node)" : "setAskServerAttributes(node, ask, copied, false)"}
    }
    return true
  })
  markdown, blocks, err := documentBlocks(tree)
  if err != nil { return nil, err }
  result := map[string]any{"markdown": markdown, "blocks": blocks}
  ${
    nodes
      ? `served, _ := servedAskTree(tree, false)
  markdown, blocks, err = documentBlocks(served)
  if err != nil { return nil, err }
  result["read"] = map[string]any{"markdown": markdown, "blocks": blocks}`
      : ""
  }
  return result, nil
}
`
    );
    writeFileSync(
      main,
      `package main
import (
  "encoding/json"
  "os"
  "${prefix}/internal/dispatch/docs"
  "${prefix}/internal/dispatch/model"
)
func main() {
  var req struct { Markdown, ID, Copied string; Ask model.Ask }
  if err := json.NewDecoder(os.Stdin).Decode(&req); err != nil { panic(err) }
  answer, err := docs.SkillScenariosAskOracle(req.Markdown, req.ID, req.Copied, req.Ask)
  if err != nil { panic(err) }
  json.NewEncoder(os.Stdout).Encode(answer)
}
`
    );
    const built = withGoOverlay(
      {
        [path.join(module, "internal/dispatch/docs/skill_scenarios_ask_oracle.go")]: docs,
        [path.join(module, "cmd/ask-oracle/main.go")]: main,
      },
      (overlay) =>
        spawnWithin(
          { ...PARSER_BUILD, part: "build served ask oracle" },
          [
            "go",
            "build",
            "-overlay",
            overlay,
            "-trimpath",
            "-buildvcs=false",
            "-o",
            oracle,
            "./cmd/ask-oracle",
          ],
          { cwd: module, env: environmentOf(BUILD_ENVIRONMENT) }
        ),
      path.dirname(oracle)
    );
    if (built.exitCode !== 0 || built.stderr.toString() !== "") {
      throw new Error(
        `go build of the ask oracle in ${module} exited ${built.exitCode}: ${built.stderr.toString()}`
      );
    }
    return oracle;
  } finally {
    for (const source of [docs, main]) rmSync(source, { force: true });
  }
}
