#!/bin/bash
bash -ec 'out=$1
bash tools/inner.sh "$out"' bash x
