package listenerwire

// MoveBackSubject is the literal subject of fan-out's move-back endpoint, on which the cohort move
// tool sends retire as the operator entry of BROKER_NATS_SERVICES, through the CLIENTS
// account's shared import of fan-out's export of it (CheckMoveBackSender).
const MoveBackSubject = "envoy.fanout.v1.moveback"

// MoveBackQueue is the queue group in which every fan-out replica subscribes MoveBackSubject, so
// one serving replica takes each request.
const MoveBackQueue = "envoy-fanout"
