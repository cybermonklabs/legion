Each named test has its "--- PASS" line in the stored log, and no test failed or was skipped. This pull request changes one test of the daemon, so these are the tests of `main` at `3ee19fdfd8`.

An issue of 100 documents and one of 10 send exactly the same number of statements in all 14 comparisons, close / reopen:
- PATCH: no question 59 / 70; a question in no document 82 / 95; a question and one copy 122 / 174; a copy in every other document 99 / not compared.
- PUT: no question 106 / 98; a question in no document 129 / 123; a question and one copy 169 / 202; a copy in every other document 146 / not compared.

TestTheSourceOfACopyIsReadWithoutTheOtherDocumentsOfItsIssue, which fails above 5 documents read, passes in 3.27 s.
