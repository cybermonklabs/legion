# One line whose exclusiveByType holds a count that is a string.
include "day"; day | .[500].jsonPayload.exclusiveByType = {BasePush: 1, OwedPass: "1"}
