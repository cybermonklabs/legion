/**
 * Promises over IndexedDB's request and transaction events, for the browser's stores that read and
 * write them: the edits a browser saved of a document (`pending-edits.ts`) and the files a page
 * keeps for its uploads (Dispatch's `web/src/features/writes/kept-files.ts`, through
 * `@legion/proof-editor/indexed-db`). It loads nothing of the collaboration stack.
 */

/** Settles with `request`'s result once it succeeds, or rejects with its error. */
export function settled<T>(request: IDBRequest<T>): Promise<T> {
  const { promise, resolve, reject } = Promise.withResolvers<T>();
  request.onsuccess = () => resolve(request.result);
  request.onerror = () => reject(request.error);
  return promise;
}

/** Settles once `transaction` commits, or rejects where it fails or aborts. */
export function committed(transaction: IDBTransaction): Promise<void> {
  const { promise, resolve, reject } = Promise.withResolvers<void>();
  transaction.oncomplete = () => resolve();
  // A failed request's error event reaches the transaction with the request as its target; the
  // transaction holds no error of its own until it aborts.
  transaction.onerror = (event) =>
    reject((event.target as IDBRequest | null)?.error ?? transaction.error);
  transaction.onabort = () => reject(transaction.error ?? new Error("IndexedDB aborted a write"));
  return promise;
}
