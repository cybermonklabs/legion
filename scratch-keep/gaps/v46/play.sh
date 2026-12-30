#!/bin/bash
# play.sh : go.sh search, with a fresh result file
rm -f /legion/scratch/tmp/core62/gaps/v46/search.txt
/legion/scratch/tmp/core62/gaps/v46/go.sh search > /legion/scratch/tmp/core62/gaps/v46/search.txt 2>&1
echo over >> /legion/scratch/tmp/core62/gaps/v46/search.txt
