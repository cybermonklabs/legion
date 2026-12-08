import { planTaskSizeProblem, SIZE_ATTRIBUTE } from "@legion/contracts/dispatch-task-size";
import type { BlockAttributeSchema } from "./block-schema.js";

/** The size name has one meaning across typed blocks, as parent does. */
export function validateSizeSchema(
  typeName: string,
  name: string,
  attribute: BlockAttributeSchema
): void {
  if (name !== SIZE_ATTRIBUTE) return;
  if (attribute.kind !== "string") {
    throw new Error(
      `typed block ${JSON.stringify(typeName)} attribute ${JSON.stringify(name)} holds an authored estimate, so it must be a string attribute`
    );
  }
  if (attribute.default !== undefined) validateSizeValue(typeName, name, attribute.default);
}

export function validateSizeValue(typeName: string, name: string, value: unknown): void {
  if (name !== SIZE_ATTRIBUTE) return;
  const problem = planTaskSizeProblem(value);
  if (problem !== undefined) {
    throw new Error(
      `typed block ${JSON.stringify(typeName)} attribute ${JSON.stringify(name)}: ${problem}`
    );
  }
}
