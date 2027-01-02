#!/bin/bash
# short.sh <log>: the lines of a kinds run that decide
grep -E "^\[[0-9.]+s\] (ok|FAIL|VERDICT|==|NOT|both|comments|even|the|long|migrate)|   kind |on the issues of|held save|spread of|   slow [a-z.0-9]+ on [a-z]+ [0-9]+ ms in|refused|TEST_EXIT|CRASHES|rror:" $1 | grep -v '"severity"' | cut -c1-${2:-330}
