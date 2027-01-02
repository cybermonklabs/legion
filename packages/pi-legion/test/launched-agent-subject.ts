import { children, emit, hold, observe } from "./launched-agent-observe";

// The stand-in agent: its own code runs after every preload, records what the production preload
// left, then holds the subject for the test to read from /proc.
emit({ ...observe("after"), children: children() });
hold();
