# One line missing a field.
include "day"; day | del(.[500].jsonPayload.exclusiveWaits)
