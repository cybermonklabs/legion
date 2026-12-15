// The captured-ask tests' oracle (captured-asks.test.ts): a program that calls a checkout's own ask
// writer directly, without the parser program or its ask-state glue, built with `go build -overlay`
// in that checkout's envoy module. served-parsers.ts builds the served commit's ahead of the test
// run, and a test builds one where no such build is given.
import { writeFileSync } from "node:fs";
import path from "node:path";
import { spawnWithin } from "@legion/test-fixtures/row-clock";
import { BUILD_ENVIRONMENT, environmentOf } from "./dispatch-blocks-environment";
import { withGoOverlay } from "./go-overlay";
import { PARSER_BUILD } from "./test-limit";

/** Builds the oracle of `module`, a checkout's envoy module, as `directory`/ask-oracle, and answers
 *  its path: the form that marks an ask by its block-id attribute, or with `nodeOnly` the form that
 *  reads its node's id and also answers the served rendering. A build that fails throws, with what
 *  go printed. */
export function buildAskOracle(module: string, directory: string, nodeOnly: boolean): string {
  const oracle = path.join(directory, "ask-oracle");
  const docs = path.join(directory, "oracle-docs.go");
  const main = path.join(directory, "oracle-main.go");
  writeFileSync(
    docs,
    `package docs
import (
  "github.com/sjawhar/envoy/internal/dispatch/model"
  "github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)
func SkillScenariosAskOracle(markdown, id, copied string, ask model.Ask) (map[string]any, error) {
  tree, err := pmdoc.ParseRendering(markdown)
  if err != nil { return nil, err }
  pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
    if node.Type == "ask" && ${nodeOnly ? "node.ID()" : "node.Attrs[pmdoc.BlockIDAttr]"} == id {
      ${nodeOnly ? "keptAskState(ask, copied)(node)" : "setAskServerAttributes(node, ask, copied, false)"}
    }
    return true
  })
  markdown, blocks, err := documentBlocks(tree)
  if err != nil { return nil, err }
  result := map[string]any{"markdown": markdown, "blocks": blocks}
  ${
    nodeOnly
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
    directory
  );
  if (built.exitCode !== 0 || built.stderr.toString() !== "") {
    throw new Error(
      `go build of the ask oracle in ${module} exited ${built.exitCode}: ${built.stderr.toString()}`
    );
  }
  return oracle;
}
