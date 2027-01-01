#!/usr/bin/env bash
# people-answer-set-faults.sh: every planted fault of the change, then the sign-in with every answer stored first, then the new and adapted tests again and again
bash wipcheck/people-answer-faults.sh
bash wipcheck/people-answer-repeat.sh 10
bash wipcheck/people-answer-repeat.sh 3 -race
