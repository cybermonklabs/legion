# Samples that name project INFRA but carry project ACME's consumer names, judged for INFRA.
include "samples"; day | map(.project = "INFRA")
