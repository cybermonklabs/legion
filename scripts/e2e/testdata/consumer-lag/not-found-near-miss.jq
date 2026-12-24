# One sample whose error code only begins with 10014, under the not-found description: the judge
# matches the code, so this is one uncounted sample and the day passes.
include "samples"; day | .[700].consumers[1].unavailable = "read the consumer's info: nats: API error: code=404 err_code=100140 description=consumer not found"
