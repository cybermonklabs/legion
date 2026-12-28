import { rmSync, writeFileSync } from "node:fs";
import path from "node:path";
import { spawnWithin } from "@legion/test-fixtures/row-clock";
import { BUILD_ENVIRONMENT, environmentOf } from "./dispatch-blocks-environment";
import type { ASK_GLUE } from "./dispatch-blocks-glue";
import { withGoOverlay } from "./go-overlay";
import { PARSER_BUILD } from "./test-limit";

export type AskOracleForm = keyof typeof ASK_GLUE.forms;

const SCHEMA = "pmdoc.CurrentSchemaContext()";

const ORACLE_CALLS: Readonly<
  Record<AskOracleForm, { setState: string; servedTree?: string; blocksSchema: string }>
> = {
  attributes: { setState: "setAskServerAttributes(node, ask, copied, false)", blocksSchema: "" },
  nodes: {
    setState: "keptAskState(ask, copied)(node)",
    servedTree: "servedAskTree(tree, false)",
    blocksSchema: "",
  },
  schemaNodes: {
    setState: `keptAskState(${SCHEMA}, ask, copied)(node)`,
    servedTree: "servedAskTree(tree, false)",
    blocksSchema: "",
  },
  schemaTrees: {
    setState: `keptAskState(${SCHEMA}, ask, copied)(node)`,
    servedTree: `servedAskTree(${SCHEMA}, tree, false)`,
    blocksSchema: `${SCHEMA}, `,
  },
};

export const ASK_ORACLE_ARGS = ["-trimpath", "-buildvcs=false", "./cmd/ask-oracle"] as const;

/** The Go files the ask oracle adds to the module, each by its path from the module. */
export function askOracleSources(form: AskOracleForm): Readonly<Record<string, string>> {
  const { setState, servedTree, blocksSchema } = ORACLE_CALLS[form];
  return {
    "internal/dispatch/docs/skill_scenarios_ask_oracle.go": `package docs
import (
  "github.com/sjawhar/envoy/internal/dispatch/model"
  "github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)
func SkillScenariosAskOracle(markdown, id, copied string, ask model.Ask) (map[string]any, error) {
  tree, err := pmdoc.ParseRendering(markdown)
  if err != nil { return nil, err }
  pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
    if node.Type == "ask" && ${servedTree === undefined ? "node.Attrs[pmdoc.BlockIDAttr]" : "node.ID()"} == id {
      ${setState}
    }
    return true
  })
  markdown, blocks, err := documentBlocks(${blocksSchema}tree)
  if err != nil { return nil, err }
  result := map[string]any{"markdown": markdown, "blocks": blocks}
  ${
    servedTree === undefined
      ? ""
      : `served, _ := ${servedTree}
  markdown, blocks, err = documentBlocks(${blocksSchema}served)
  if err != nil { return nil, err }
  result["read"] = map[string]any{"markdown": markdown, "blocks": blocks}`
  }
  return result, nil
}
`,
    "cmd/ask-oracle/main.go": `package main
import (
  "encoding/json"
  "os"
  "github.com/sjawhar/envoy/internal/dispatch/docs"
  "github.com/sjawhar/envoy/internal/dispatch/model"
)
func main() {
  var req struct { Markdown, ID, Copied string; Ask model.Ask }
  if err := json.NewDecoder(os.Stdin).Decode(&req); err != nil { panic(err) }
  answer, err := docs.SkillScenariosAskOracle(req.Markdown, req.ID, req.Copied, req.Ask)
  if err != nil { panic(err) }
  json.NewEncoder(os.Stdout).Encode(answer)
}
`,
  };
}

export function buildAskOracle(module: string, oracle: string, form: AskOracleForm): string {
  const written: Record<string, string> = {};
  try {
    for (const [index, [at, source]] of Object.entries(askOracleSources(form)).entries()) {
      const file = `${oracle}-${index}.go`;
      written[path.join(module, at)] = file;
      writeFileSync(file, source);
    }
    const built = withGoOverlay(
      written,
      (overlay) =>
        spawnWithin(
          { ...PARSER_BUILD, part: "build served ask oracle" },
          ["go", "build", "-overlay", overlay, "-o", oracle, ...ASK_ORACLE_ARGS],
          { cwd: module, env: environmentOf(BUILD_ENVIRONMENT) }
        ),
      path.dirname(oracle)
    );
    if (built.exitCode !== 0) {
      throw new Error(
        `go build of the ask oracle in ${module} exited ${built.exitCode}: ${built.stderr.toString()}`
      );
    }
    return oracle;
  } finally {
    for (const source of Object.values(written)) rmSync(source, { force: true });
  }
}
