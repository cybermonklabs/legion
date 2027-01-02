const TAB = "dispatch.fixed-editor-operations.tab.v1";

export interface UndoTab {
  id: string;
  close(): void;
}

export async function openUndoTab(window: Window): Promise<UndoTab> {
  const [navigation] = window.performance.getEntriesByType(
    "navigation"
  ) as PerformanceNavigationTiming[];
  const storage = window.sessionStorage;
  let id = (navigation?.type === "reload" && storage.getItem(TAB)) || window.crypto.randomUUID();
  const locks = window.navigator.locks;
  if (locks === undefined) {
    storage.setItem(TAB, id);
    return { id, close() {} };
  }
  const release = Promise.withResolvers<void>();
  const claim = async (tabId: string): Promise<boolean> => {
    const ready = Promise.withResolvers<boolean>();
    void locks
      .request(`${TAB}:${tabId}`, { ifAvailable: true }, async (lock) => {
        ready.resolve(lock !== null);
        if (lock !== null) await release.promise;
      })
      .catch(ready.reject);
    return ready.promise;
  };
  if (!(await claim(id))) {
    id = window.crypto.randomUUID();
    if (!(await claim(id))) throw new Error("Could not open a tab identity for document Undo");
  }
  try {
    storage.setItem(TAB, id);
  } catch (error) {
    release.resolve();
    throw error;
  }
  return { id, close: release.resolve };
}
