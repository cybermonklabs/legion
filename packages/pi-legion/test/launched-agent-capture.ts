import { emit, hold, observe } from "./launched-agent-observe";

// A test preload that Bun runs before the production preload: it records the marker, descriptor and
// environment the subject arrived with, then holds the subject for the test to read from /proc.
emit(observe("before"));
hold();
