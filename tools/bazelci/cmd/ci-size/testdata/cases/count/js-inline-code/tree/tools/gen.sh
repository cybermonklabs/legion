#!/bin/bash
cd "$(dirname "$0")/.." || exit 1
bun -e 'import { v } from "./lib/v.ts"; console.log(v);'
