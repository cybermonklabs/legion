import { z } from "zod";
import { legionToolDefinition } from "../../../packages/claude-envoy/src/legion-tool";
import { zodSchemaApi } from "../../../packages/contracts/src";
import { envoyToolSpecs } from "../../../packages/envoy-client/src/tool-contract";

const publish = envoyToolSpecs.find((spec) => spec.name === "envoy_publish");
if (publish === undefined) throw new Error("Envoy has no envoy_publish tool");
const legion = legionToolDefinition();

console.log(
  JSON.stringify(
    [
      {
        name: publish.name,
        description: publish.description,
        parameters: z.toJSONSchema(z.object(publish.arguments(zodSchemaApi(z)) as z.ZodRawShape)),
      },
      {
        name: legion.name,
        description: legion.description,
        parameters: legion.inputSchema,
      },
    ],
    null,
    2
  )
);
