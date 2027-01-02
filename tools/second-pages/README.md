Second part, page repair (reviewer-4's six findings, tester-3's lost sentence, the extra copies). Started 2 January, 12:08Z.
Base: join48/assembled-1.sha (d1af24eb). Sources: second-pages/*.{proof-editor,dispatch}; new files: second-pages/new/. edit1.py, edit2.py, edit3.py made them, in that order.
Commit: second-pages/sha. Job: ./second-pages/job.sh <n> <arrival>; command.in holds one control per rule.
Design: refused() reads what is set apart beside what is sendable; planRefusal drops a recovery row whose refused content other refused rows hold, and parks one that holds more; withoutSetApart takes set apart content out of a recovery row at admission, or parks the row where the text it took out is collected; cutBack keeps deleted text (gc: false).
Left as is, to be answered: the words stay after a discard while the document has another kept edit (they name no edit).
