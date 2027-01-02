# State of editor-lists (#23184), 2 January 14:30 UTC
- Final head of #23184: 23fac1748a844a58b1b6669a285027efdd266187 on legion/INFRA-10563.editor-lists-next. It fast-forwards from 93c38d591a. NOT yet on the pull request's branch.
- It is 3fc5d13067 (writer) + docs + #22303's 11f6c67980 + a Go test example + fixtures.json. The pmdoc suite and gen --check pass at 852268240a with the new fixtures.
- Running (cl/chain.sh): clean counts at 23fac1748a and 11f6c67980 with sets-3.tar.gz (generation 1798899424382966), the reached tests with 32 CPUs, cl/last.sh. Clean = a new engine after each error (cause 61).
- After that: three.py before now must give 0, 0 and only damaged-before; push once; remote-head.sh <head> all; body-next.md; check results; reviewer-2 and the architect get the hash.
- Cause 60: f442cebc1c on legion/INFRA-10563.two-empty-paragraphs, given to implementer-3 for the join of #23382. When the join is pushed: run jr/refused301.jsonl and jr/te2.jsonl on it.
- Cause 61 (a refused write leaves blocks in the next document): implementer-2 builds it. INFRA-8402 has the headless half in a437d09bf3.
- Counts of 3fc5d13067 against 11f6c67980 with the old engine: 0, 0, 301 refused, all stored with wrong words before.
