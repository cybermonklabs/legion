import { makeNotDumpable } from "../preload/make-not-dumpable";

makeNotDumpable(() => 1, process.ppid);
