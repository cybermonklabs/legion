# A stalled application: the GitHub consumer's prefix lag rises past 300 s in one minute.
include "day"; day | .[500].jsonPayload.consumers["legion-go-ACME-github"].prefixLagSeconds = 301
