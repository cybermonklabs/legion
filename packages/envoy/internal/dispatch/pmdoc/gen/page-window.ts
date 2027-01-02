import { Window } from "happy-dom";

export const window = new Window();
Object.assign(globalThis, { document: window.document, window });
