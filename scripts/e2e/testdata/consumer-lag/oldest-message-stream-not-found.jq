# One sample in which only the read of the GitHub consumer's oldest waiting message failed with
# err_code=10059: the not-found rule needs the "read the consumer's info:" prefix, so this is one
# uncounted sample and the day passes.
include "samples"; day | .[700].consumers[1].waiting = 1 | .[700].consumers[1].unavailable = "read the oldest waiting message: nats: API error: code=404 err_code=10059 description=stream not found"
