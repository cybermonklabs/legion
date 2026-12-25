#!/usr/bin/env bash
set -euo pipefail
cd "$1"
lake env lean Axioms.lean
