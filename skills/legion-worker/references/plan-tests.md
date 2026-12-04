# Tests named before code

Read it when you write a plan or review one: the planner, and the plan reviewer the planner runs. A plan that names each behaviour's test before the code lets the implementer prove it in one round, rather than one review round per case.

## One test for each behaviour

The plan names one test for each behaviour that the change adds or changes: an existing test extended where one covers the path, else one new test, by its file and name. A behaviour is what a user or a caller sees change, not each clause of a requirement's sentence.

## Four kinds that name a list

The plan names one of these lists only where a requirement names that class, that outside output, that timed state or that shape, and only for the members that the change touches:

- **A class** ("every surface", "all six commands"): an inventory test of those members.
- **Another system's output** (a database, a command, an API, a CI log): fixtures captured from the real system, each with the command that captured it, holding only the fields that the code reads.
- **UI state with timing** (a save in place, a debounce, a late reply): a state table, a row for each state and event that the change touches.
- **A shared data shape** (a record field, a message, a file format): each reader and writer of the shape that the change touches, with the test that holds it.

## What the plan reviewer asks for

The plan reviewer rejects a behaviour with no test, a requirement of one of the four kinds with no list, and a planned test that the request does not need. A list the plan says a later task will write is no list.
