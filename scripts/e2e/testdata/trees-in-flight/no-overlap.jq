# A whole day in which no two trees ever held their keys at once.
include "day"; day | map(.jsonPayload.peak = 1)
