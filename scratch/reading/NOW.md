# State at the replacement of the pod, 2 January 14:08 UTC
Heads: room.next 60835fee6b (infra-8402/room-wip), own layer 042590b5d4 (infra-8402/reading-wip), joined f91c6c5f9a.
Runs, each on theorem-us-central1 behind the manager theorem-multikueue, namespace builds:
- room6: Job legion-rt-c7zm6, pod legion-rt-c7zm6-l9vsk, run 20270102T132206Z-60835fee6b40-d3cd, at 60835fee6b, script room1.sh. TYPES, VET and BUILD 0, SMALL 1 (see room6-until-small.log); the docs suite had not reported.
- own3: ended at 13:54, all green at 042590b5d4: the nine named forms with both real copies, and each of the nine planted faults is exit 1 (own3.log). Only the V8 run is left, after the next join.
A client that gets SIGTERM deletes its Job. A run with --sh stores no log: where its log is lost, start the script again at the same commit.

To do in the room branch, from SMALL:
1. doctext/callers/testdata/pmdoc.json and calls/reading.json by the lines of the log (14 names, 19 calls without a task, 31 calls that are gone).
2. TestAPieceKeepsItsReferencesToFootnotesOutsideIt, row "with more marks in its label than a text can hold" (gocopy_test.go:501): the piece alone now has an empty Source, the piece with the footnote has its four places. Likely from af51aed236 (implementer-14) together with the room's changes to pmdoc/pieces.go. Find which of the two is right.

Asked by the architect at 13:48 and 13:50:
1. The comparison Job also counts the share of blocks, and of documents, that hold marks of comments, suggestions, authorship (proofAuthored) or questions, and the most marked runs in one paragraph. Counts only. The marks are only in the Yjs updates: no Markdown and no column of a version holds them. docs.NewPgVersioned(...).LoadDocument folds doc_updates; doc_updates, doc_checkpoints, doc_guarded_ranges, doc_retired_clients and doc_refused_clients then belong in readTables (stored/stored.go).
2. reading-room: a test with the switch on and documents of 2.2 MiB and 4.3 MiB (not 1.2 MB): opening, saving and deleting work; an edit that makes the document longer may be refused. If it does not work, tell the architect at which size it ends, and change no limit.

agent-infra: READY sent for #29983 (7cc93856a3) and #29948 (df571212c5). #29983 lands alone once bootstrap/ is free. Not on main by 20:00 UTC today: ask PODS (session 01a27c74-ab7d-718f-b08c-01a5d5e21ec2) for help. Applied by 3 January 12:00 UTC; then tell the architect.
