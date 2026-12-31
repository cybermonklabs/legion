module every {
  import role_move(SETTINGS = Set({ name: "mail", serves: "listener", holder: "a", client: "new", mail: [], messages: Set("m1", "m2"), sessions: Set(), loses: Set(), acts: Set("send"), begins: 2, moves: 2 },
    { name: "mail1", serves: "listener", holder: "a", client: "new", mail: [], messages: Set("m1"), sessions: Set(), loses: Set(), acts: Set("send"), begins: 1, moves: 2 },
    { name: "claim", serves: "listener", holder: "a", client: "new", mail: [], messages: Set(), sessions: Set("b"), loses: Set(), acts: Set("claim"), begins: 2, moves: 2 },
    { name: "claims", serves: "listener", holder: "a", client: "new", mail: [], messages: Set(), sessions: Set("b", "c"), loses: Set(), acts: Set("claim"), begins: 3, moves: 2 },
    { name: "releases", serves: "listener", holder: "a", client: "new", mail: [], messages: Set(), sessions: Set("b"), loses: Set(), acts: Set("claim", "release"), begins: 3, moves: 2 },
    { name: "renewals", serves: "listener", holder: "a", client: "new", mail: [], messages: Set(), sessions: Set("b"), loses: Set(), acts: Set("claim", "renewal"), begins: 3, moves: 2 },
    { name: "both", serves: "listener", holder: "a", client: "new", mail: [], messages: Set("m1"), sessions: Set("b"), loses: Set(), acts: Set("claim", "send", "release"), begins: 3, moves: 2 },
    { name: "both1", serves: "listener", holder: "a", client: "new", mail: [], messages: Set("m1"), sessions: Set("b"), loses: Set(), acts: Set("claim", "send"), begins: 2, moves: 2 },
    { name: "claimloss", serves: "listener", holder: "a", client: "new", mail: [], messages: Set(), sessions: Set("b"), loses: Set("roles"), acts: Set("claim"), begins: 2, moves: 2 },
    { name: "claimloss1", serves: "listener", holder: "a", client: "new", mail: [], messages: Set(), sessions: Set("b"), loses: Set("roles"), acts: Set("claim"), begins: 1, moves: 2 },
    { name: "renewloss", serves: "listener", holder: "a", client: "new", mail: [], messages: Set(), sessions: Set("b"), loses: Set("roles"), acts: Set("claim", "renewal"), begins: 2, moves: 2 },
    { name: "bothloss", serves: "listener", holder: "a", client: "new", mail: [], messages: Set("m1"), sessions: Set("b"), loses: Set("roles"), acts: Set("claim", "send"), begins: 2, moves: 1 },
    { name: "mailloss", serves: "listener", holder: "a", client: "new", mail: [], messages: Set("m1", "m2"), sessions: Set(), loses: Set("mail"), acts: Set("send"), begins: 2, moves: 2 },
    { name: "back", serves: "service", holder: "a", client: "new", mail: ["m1", "m2"], messages: Set(), sessions: Set(), loses: Set(), acts: Set("end"), begins: 1, moves: 2 },
    { name: "backsend", serves: "service", holder: "a", client: "new", mail: ["m1"], messages: Set("m2"), sessions: Set(), loses: Set(), acts: Set("send"), begins: 2, moves: 2 },
    { name: "ends", serves: "listener", holder: "nobody", client: "new", mail: ["m1"], messages: Set(), sessions: Set(), loses: Set(), acts: Set("end"), begins: 2, moves: 2 },
    { name: "back2", serves: "service", holder: "a", client: "new", mail: ["m1", "m2"], messages: Set(), sessions: Set(), loses: Set(), acts: Set("end"), begins: 2, moves: 2 },
    { name: "ends2", serves: "listener", holder: "nobody", client: "new", mail: ["m1", "m2"], messages: Set(), sessions: Set(), loses: Set(), acts: Set("end"), begins: 2, moves: 2 },
    { name: "copies2", serves: "service", holder: "a", client: "today", mail: ["m1", "m2"], messages: Set(), sessions: Set("b"), loses: Set(), acts: Set("claim"), begins: 1, moves: 2 },
    { name: "copies1", serves: "service", holder: "a", client: "today", mail: ["m1"], messages: Set(), sessions: Set("b"), loses: Set(), acts: Set("claim", "release"), begins: 2, moves: 2 },
    { name: "bothloss2", serves: "listener", holder: "a", client: "new", mail: [], messages: Set("m1"), sessions: Set("b"), loses: Set("roles"), acts: Set("claim", "send"), begins: 2, moves: 2 },
    { name: "releaseloss", serves: "listener", holder: "a", client: "new", mail: [], messages: Set(), sessions: Set("b"), loses: Set("roles"), acts: Set("claim", "release"), begins: 2, moves: 2 },
    { name: "backloss", serves: "service", holder: "a", client: "new", mail: ["m1"], messages: Set(), sessions: Set("b"), loses: Set("roles"), acts: Set("claim"), begins: 1, moves: 2 },
    { name: "backrenewloss", serves: "service", holder: "a", client: "new", mail: [], messages: Set(), sessions: Set("b"), loses: Set("roles"), acts: Set("claim", "renewal"), begins: 2, moves: 2 },
    { name: "late3", serves: "listener", holder: "a", client: "new", mail: ["m1"], messages: Set(), sessions: Set("b"), loses: Set("roles"), acts: Set("claim"), begins: 1, moves: 3 },
    { name: "late3back", serves: "service", holder: "a", client: "new", mail: ["m1"], messages: Set(), sessions: Set("b"), loses: Set("roles"), acts: Set("claim"), begins: 1, moves: 3 },
    { name: "backmailloss", serves: "service", holder: "a", client: "new", mail: ["m1"], messages: Set("m2"), sessions: Set(), loses: Set("mail"), acts: Set("send"), begins: 2, moves: 2 },
    { name: "rr", serves: "listener", holder: "a", client: "new", mail: [], messages: Set(), sessions: Set("b"), loses: Set(), acts: Set("claim", "renewal", "release"), begins: 3, moves: 2 },
    { name: "copies", serves: "service", holder: "a", client: "today", mail: ["m1", "m2"], messages: Set(), sessions: Set(), loses: Set(), acts: Set(), begins: 0, moves: 2 })) as M from "../role_move"
  action init = M::init
  action step = M::step
  val view = M::view
  val noMessageIsLost = M::noMessageIsLost
  val noMessageComesLate = M::noMessageComesLate
  val oneHolder = M::oneHolder
  val noMessageAtAFormerHolder = M::noMessageAtAFormerHolder
  val noMessageEndsAndGoesOn = M::noMessageEndsAndGoesOn
  val noMessageEndsDuringAMove = M::noMessageEndsDuringAMove
  val moved = M::moved
  val cameBack = M::cameBack
  val newHolder = M::newHolder
  val toldOfAnEnd = M::toldOfAnEnd
}
