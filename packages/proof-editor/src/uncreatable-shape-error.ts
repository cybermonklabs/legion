/**
 * The refusal of content that holds a content shape the editor reads and may not create
 * (`uncreatableShape` in `./content-shapes.ts`), as `assertCreatable` throws it. A host tells it
 * from every other refusal by its `name`, which survives a host that loads the editor only when it
 * needs one and so holds no class to test against.
 */
export class UncreatableShapeError extends Error {
  override readonly name = "UncreatableShapeError";
}
