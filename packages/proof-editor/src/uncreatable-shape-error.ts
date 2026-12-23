/**
 * The refusal of content that holds a content shape the editor reads and may not create
 * (`uncreatableShape` in `./content-shapes.ts`), as `assertCreatable` throws it.
 */
export class UncreatableShapeError extends Error {
  override readonly name = "UncreatableShapeError";
}
