// A planted fault for the control of case 39: in the test's own process, open and close the database file once
// while the test holds SQLite's write lock on it. On Linux that drops every `fcntl` lock of this process on the file.
import { openSync, closeSync, existsSync } from "node:fs";

setTimeout(() => {
  if (existsSync("data39.db")) closeSync(openSync("data39.db", "r"));
}, 600);
