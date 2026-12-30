





module wayAServiceBelowLoss {
  import wayA.* from "./way_a"

  def aboveLoss(q: int): bool = rs.cutTo >= 0 and q > rs.cutTo
  val AtLeastOnceBelowLoss: bool =
    bkt.plog != log.id or 1.to(bkt.pseq).forall(q => aboveLoss(q) or heldOrTold(q))

  val aboveLossSeen: bool = not(AtLeastOnce) and AtLeastOnceBelowLoss

  action init = nondet p = RSPROFILES.oneOf() initProfile(p)
  action step = systemStep
}
