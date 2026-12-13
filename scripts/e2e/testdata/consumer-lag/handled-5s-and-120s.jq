# Two samples whose GitHub lastHandledAt is 5 s and exactly 120 s after their at.
include "samples"; day | .[700].consumers[1].lastHandledAt = (1767225600 + 700 * 60 + 30 + 5 | strftime("%Y-%m-%dT%H:%M:%SZ")) |
  .[800].consumers[1].lastHandledAt = (1767225600 + 800 * 60 + 30 + 120 | strftime("%Y-%m-%dT%H:%M:%SZ"))
