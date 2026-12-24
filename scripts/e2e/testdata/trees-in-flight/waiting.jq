# An exclusive request that never acquires: the oldest waiter passes 5 s while no wait finishes.
include "day"; day | .[500].jsonPayload.exclusiveWaitingOldestSeconds = 6
