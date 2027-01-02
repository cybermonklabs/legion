# v-branch-ci-evidence: notes
- Fault 1 (required test absent): the approved words "The reports show which required tests ran and passed at the tested commit" are checked by `.github/scripts/ci-package-results.py`; the mutant drops the line that requires every selected label to have events, and the mapped test's `filtered` case (a report without `//mod:go_vet`) then exits 0.
