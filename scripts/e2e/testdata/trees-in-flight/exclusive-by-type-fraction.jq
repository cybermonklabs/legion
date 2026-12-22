# One line whose exclusiveByType holds a count of 0.5, which is no whole number.
include "day"; day | .[500].jsonPayload.exclusiveByType = {BasePush: 1, OwedPass: 0.5}
