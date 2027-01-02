module protocol_gateway {
  import protocol_state.* from "./protocol_state"
  export protocol_state.* // Quint 0.35.0 needs this export: README, "Files and modules".
  action clientSend(u: str): bool = all {
    sends.get(u) < MAX_SENDS.get(u),
    pending' = pending.union(Set(u)), sends' = sends.set(u, sends.get(u) + 1),
    toAck' = toAck, acked' = acked, cancelSent' = cancelSent,
    keepLease, keepDrivers, keepEx, keepLog, keepCrashes, keepGhost, keepSeq,
  }

  action gwCommit(u: str): bool = all {
    pending.contains(u),
    val dup = inputs.get(u) > 0
    all {
      inputs' = if (dup) inputs else inputs.set(u, inputs.get(u) + 1),
      unseen' = if (dup) unseen else true,
      dupSeen' = if (dup) dupSeen.union(Set(u)) else dupSeen,
    },
    pending' = pending.exclude(Set(u)), toAck' = toAck.union(Set(u)),
    acked' = acked, sends' = sends, cancelSent' = cancelSent,
    keepTurns, keepPlans, keepStarted, keepResults, keepWriter, keepCheckpoint,
    keepLease, keepDrivers, keepEx, keepCrashes,
    // The committed input is one row; a duplicate delivery writes none.
    advanceLog(if (inputs.get(u) > 0) 0 else 1),
    reconciledAt' = reconciledAt, keepStarts, keepStopCore, keepStopHistory, keepReaper,
    waitingInputs' = if (inputs.get(u) > 0) waitingInputs else waitingInputs.union(Set(u)),
    stopInputs' = stopInputs, settlingInputs' = settlingInputs, settledInputs' = settledInputs, consumedInputs' = consumedInputs, retryNeeded' = retryNeeded,
  }

  action gwAck(u: str): bool = all {
    toAck.contains(u),
    toAck' = toAck.exclude(Set(u)), acked' = acked.union(Set(u)),
    pending' = pending, sends' = sends, cancelSent' = cancelSent,
    keepLease, keepDrivers, keepEx, keepLog, keepCrashes, keepGhost, keepSeq,
  }

  action gwCancel: bool = all {
    not(cancelSent),
    running > 0,
    cancelAsked' = true, cancelSent' = true,
    turns' = turns, turnOver' = turnOver, cancelledTurns' = cancelledTurns,
    pending' = pending, toAck' = toAck, acked' = acked, sends' = sends,
    keepInputs, keepPlans, keepStarted, keepResults, keepWriter, keepCheckpoint,
    keepLease, keepDrivers, keepEx, keepCrashes, keepGhost, advanceLog(1),
  }

  action gwCrash: bool = all {
    crashes < MAX_CRASHES,
    pending != Set() or toAck != Set(),
    pending' = Set(), toAck' = Set(), crashes' = crashes + 1,
    acked' = acked, sends' = sends, cancelSent' = cancelSent,
    keepLease, keepDrivers, keepEx, keepLog, keepGhost, keepSeq,
  }

}
