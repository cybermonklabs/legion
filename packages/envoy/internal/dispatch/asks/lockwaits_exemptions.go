package asks

//lockwaits:exempt ["settle.go", "heldAnswerStatement", "from asks k where k.id = $1::uuid for no key update of k", "a row lock whose answer its caller reads"]
