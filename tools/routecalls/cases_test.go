package main

type fixtureCase struct {
	name, before, after string
	sites               []string
}

var fixtureCases = []fixtureCase{
	{
		name: "RequiresTheSuccessAndDecodes",
		before: `
	made := kit.Do(t, h, http.MethodPost, "/api/v1/books/"+book.ID+"/notes", map[string]any{
		"body": "one",
	}, "ann")
	if made.Code != http.StatusCreated {
		t.Fatalf("make a note: status=%d body=%s", made.Code, made.Body.String())
	}
	note := kit.Decode[kit.Note](t, made)
	use(note.ID)`,
		after: `
	note := kit.AddNote(t, h, book.ID, map[string]any{
		"body": "one",
	}, "ann")
	use(note.ID)`,
		sites: []string{"moved setup POST /api/v1/books/{book}/notes: kit.AddNote"},
	},
	{
		name: "UsesOneFieldOfAnotherType",
		before: `
	made := kit.Do(t, h, http.MethodPost, "/api/v1/books/b1/notes", map[string]any{"body": "one"}, "ann")
	if made.Code != http.StatusCreated {
		t.Fatalf("make a note: status=%d", made.Code)
	}
	id := kit.Decode[kit.Record](t, made).ID
	use(id, kit.Decode[kit.Record](t, made).ID)`,
		after: `
	made := kit.AddNote(t, h, "b1", map[string]any{"body": "one"}, "ann")
	id := made.ID
	use(id, made.ID)`,
		sites: []string{"moved setup POST /api/v1/books/{book}/notes: kit.AddNote"},
	},
	{
		name: "RequiresTheSuccessInTheSameStatement",
		before: `
	if made := kit.DoAgent(t, h, http.MethodPost, "/api/v1/books/"+book.ID+"/notes", map[string]any{"body": "one", "actor": kit.Actor()}); made.Code != http.StatusCreated {
		t.Fatalf("make a note: status=%d", made.Code)
	}
	if edited := kit.Do(t, h, http.MethodPatch, "/api/v1/notes/"+book.ID, map[string]any{"body": "two"}, "ann"); edited.Code != http.StatusOK {
		t.Fatal("edit the note")
	}`,
		after: `
	kit.AddNote(t, h, book.ID, map[string]any{"body": "one", "actor": kit.Actor()}, "")
	kit.EditNote(t, h, book.ID, "two", "ann")`,
		sites: []string{
			"moved setup POST /api/v1/books/{book}/notes: kit.AddNote",
			"moved setup PATCH /api/v1/notes/{id}: kit.EditNote",
		},
	},
	{
		name: "RequiresTheSuccessThroughAWrapper",
		before: `
	first := kit.Decode[kit.Note](t, kit.Created(t, "first", kit.Do(t, h, http.MethodPost, "/api/v1/books/b1/notes", map[string]any{"body": "one"}, "ann")))
	kit.Want(t, "edit", kit.Do(t, h, http.MethodPatch, "/api/v1/notes/"+first.ID, map[string]any{"body": "two"}, "ann"), http.StatusOK)`,
		after: `
	first := kit.AddNote(t, h, "b1", map[string]any{"body": "one"}, "ann")
	kit.EditNote(t, h, first.ID, "two", "ann")`,
		sites: []string{
			"moved setup POST /api/v1/books/{book}/notes: kit.AddNote",
			"moved setup PATCH /api/v1/notes/{id}: kit.EditNote",
		},
	},
	{
		name: "KeepsTheAddressInAVariable",
		before: `
	notes := "/api/v1/books/" + book.ID + "/notes"
	root := kit.AgentNote(t, h, notes, map[string]any{"body": "one"})
	kit.AgentNote(t, h, notes, map[string]any{
		"body": "two", "under": root.ID,
	})`,
		after: `
	root := kit.AddNote(t, h, book.ID, map[string]any{"body": "one", "actor": kit.Actor()}, "")
	kit.AddNote(t, h, book.ID, map[string]any{
		"body": "two", "under": root.ID, "actor": kit.Actor(),
	}, "")`,
		sites: []string{
			"moved setup POST /api/v1/books/{book}/notes: kit.AddNote",
			"moved setup POST /api/v1/books/{book}/notes: kit.AddNote",
		},
	},
	{
		name: "TakesAHelperThatGivesTheRawAnswer",
		before: `
	sent := kit.Do(t, h, http.MethodPost, "/api/v1/shelves/s1/notes", map[string]any{"body": "one"}, "ann")
	if sent.Code != http.StatusCreated {
		t.Fatalf("send: status=%d", sent.Code)
	}
	note := kit.Decode[kit.Note](t, sent)
	taken := kit.DoAgent(t, h, http.MethodPost, "/api/v1/notes/"+note.ID+"/takes/1", map[string]any{"actor": kit.Actor()})
	if taken.Code != http.StatusOK {
		t.Fatalf("take: status=%d", taken.Code)
	}`,
		after: `
	sent := kit.SendShelfNote(t, h, "s1", map[string]any{"body": "one"})
	if sent.Code != http.StatusCreated {
		t.Fatalf("send: status=%d", sent.Code)
	}
	note := kit.Decode[kit.Note](t, sent)
	taken := kit.TakeNote(t, h, note.ID, 1)
	if taken.Code != http.StatusOK {
		t.Fatalf("take: status=%d", taken.Code)
	}`,
		sites: []string{
			"moved setup POST /api/v1/shelves/{shelf}/notes: kit.SendShelfNote",
			"moved setup POST /api/v1/notes/{id}/takes/{attempt}: kit.TakeNote",
		},
	},
	{
		name: "NestsOneRequestInTheBodyOfAnother",
		before: `
	kit.Created(t, "reply", kit.Do(t, h, http.MethodPost, "/api/v1/books/b1/notes", map[string]any{
		"under": kit.Decode[kit.Note](t, kit.Created(t, "root", kit.Do(t, h, http.MethodPost, "/api/v1/books/b1/notes", map[string]any{"body": "one"}, "ann"))).ID,
	}, "ann"))`,
		after: `
	kit.AddNote(t, h, "b1", map[string]any{
		"under": kit.AddNote(t, h, "b1", map[string]any{"body": "one"}, "ann").ID,
	}, "ann")`,
		sites: []string{
			"moved setup POST /api/v1/books/{book}/notes: kit.AddNote",
			"moved setup POST /api/v1/books/{book}/notes: kit.AddNote",
		},
	},
	{
		name: "TakesAHelperOfASenderThatRequiresItsOwnSuccess",
		before: `
	notes := "/api/v1/books/" + book.ID + "/notes"
	use(kit.SeedPair(t, h, notes, "one"))
	kit.SeedPair(t, h, notes, "two")`,
		after: `
	use(kit.SeedBookPair(t, h, book.ID, "one"))
	kit.SeedBookPair(t, h, book.ID, "two")`,
		sites: []string{
			"moved setup POST /api/v1/books/{book}/notes: kit.SeedBookPair",
			"moved setup POST /api/v1/books/{book}/notes: kit.SeedBookPair",
		},
	},
	{
		name: "TakesAVariableOfACallAsItIs",
		before: `
	name := pick("b1")
	kit.Created(t, "add", kit.Do(t, h, http.MethodPost, "/api/v1/books/"+name+"/notes", map[string]any{"body": "one"}, "ann"))`,
		after: `
	name := pick("b1")
	kit.AddNote(t, h, name, map[string]any{"body": "one"}, "ann")`,
		sites: []string{"moved setup POST /api/v1/books/{book}/notes: kit.AddNote"},
	},
	{
		name: "TheAddressHoldsACall",
		before: `
	notes := "/api/v1/books/" + pick("b1") + "/notes"
	kit.Created(t, "add", kit.Do(t, h, http.MethodPost, notes, map[string]any{"body": "one"}, "ann"))`,
		sites: []string{"left setup POST /api/v1/books/{book}/notes: kit.AddNote: book: a call gives it where the address is set"},
	},
	{
		name: "AnotherVariableHasTheName",
		before: `
	notes := "/api/v1/books/" + book.ID + "/notes"
	for _, book := range []string{"b2"} {
		use(book)
		kit.Created(t, "add", kit.Do(t, h, http.MethodPost, notes, map[string]any{"body": "one"}, "ann"))
	}`,
		sites: []string{"left setup POST /api/v1/books/{book}/notes: kit.AddNote: book: book names another variable here"},
	},
	{
		name: "ChecksTheAnswerAgainstAValueSetLater",
		before: `
	made := kit.Created(t, "add", kit.Do(t, h, http.MethodPost, "/api/v1/books/b1/notes", map[string]any{"body": "one"}, "ann"))
	want := kit.Note{ID: "n1", Body: "one"}
	if note := kit.Decode[kit.Note](t, made); note != want {
		t.Fatalf("made %v", note)
	}`,
		sites: []string{"left tests POST /api/v1/books/{book}/notes: the test checks what the route answered"},
	},
	{
		name: "LooksElsewhereWithTheAnswer",
		before: `
	made := kit.Decode[kit.Note](t, kit.Created(t, "add", kit.Do(t, h, http.MethodPost, "/api/v1/books/b1/notes", map[string]any{"body": "one"}, "ann")))
	if read := kit.ReadNote(t, h, "read", made.ID); read.Body != "one" {
		t.Fatalf("read %v", read)
	}`,
		after: `
	made := kit.AddNote(t, h, "b1", map[string]any{"body": "one"}, "ann")
	if read := kit.ReadNote(t, h, "read", made.ID); read.Body != "one" {
		t.Fatalf("read %v", read)
	}`,
		sites: []string{"moved setup POST /api/v1/books/{book}/notes: kit.AddNote"},
	},
	{
		name: "TakesAHelperThatAddsToTheBody",
		before: `
	kit.Created(t, "send", kit.DoAgent(t, h, http.MethodPost, "/api/v1/shelves/s1/notes", map[string]any{"body": "one", "actor": kit.Actor()}))`,
		after: `
	kit.Created(t, "send", kit.SendAgentShelfNote(t, h, "s1", map[string]any{"body": "one", "actor": kit.Actor()}))`,
		sites: []string{"moved setup POST /api/v1/shelves/{shelf}/notes: kit.SendAgentShelfNote"},
	},
	{
		name: "AHelperAddsWhatTheRequestDoesNotSend",
		before: `
	kit.Created(t, "send", kit.DoAgent(t, h, http.MethodPost, "/api/v1/shelves/s1/notes", map[string]any{"body": "one", "actor": "bob"}))`,
		sites: []string{"left setup POST /api/v1/shelves/{shelf}/notes: kit.SendAgentShelfNote sends another body"},
	},
	{
		name: "AHelperDoesNotGiveTheLogin",
		before: `
	kit.Created(t, "send", kit.Do(t, h, http.MethodPost, "/api/v1/shelves/s1/notes", map[string]any{"body": "one"}, "bob"))`,
		sites: []string{"left setup POST /api/v1/shelves/{shelf}/notes: kit.SendShelfNote sends another login"},
	},
	{
		name: "AHelperSendsTwiceForThisLogin",
		before: `
	kit.Want(t, "remove", kit.DoAgent(t, h, http.MethodDelete, "/api/v1/notes/n1", map[string]any{"actor": kit.Actor()}), http.StatusOK)`,
		sites: []string{"left setup DELETE /api/v1/notes/{id}: kit.RemoveNote sends with kit.Do"},
	},
	{
		name: "AHelperChoosesByALoginThatIsNotKnown",
		before: `
	for _, login := range []string{"ann", "bob"} {
		kit.Created(t, "add", kit.Do(t, h, http.MethodPost, "/api/v1/books/b1/notes", map[string]any{"body": "one"}, login))
	}`,
		sites: []string{"left setup POST /api/v1/books/{book}/notes: kit.AddNote chooses by login, which is not a constant here"},
	},
	{
		name: "NoHelperHoldsTheRoute",
		before: `
	kit.Created(t, "add", kit.Do(t, h, http.MethodPost, "/api/v2/books/b1/notes", map[string]any{"body": "one"}, "ann"))`,
		sites: []string{"left setup POST /api/v2/books/{book}/notes: no helper sends this request"},
	},
	{
		name: "RequiresARefusal",
		before: `
	refused := kit.Do(t, h, http.MethodPost, "/api/v1/books/b1/notes", map[string]any{"body": ""}, "ann")
	if refused.Code != http.StatusBadRequest {
		t.Fatalf("status=%d", refused.Code)
	}`,
		sites: []string{"left tests POST /api/v1/books/{book}/notes: the test requires status 400"},
	},
	{
		name: "LooksAtTheStatus",
		before: `
	made := kit.Do(t, h, http.MethodPost, "/api/v1/books/b1/notes", map[string]any{"body": "one"}, "ann")
	use(made.Code)`,
		sites: []string{"left tests POST /api/v1/books/{book}/notes: the test looks at the status"},
	},
	{
		name: "LooksAtAHeader",
		before: `
	made := kit.Do(t, h, http.MethodPost, "/api/v1/books/b1/notes", map[string]any{"body": "one"}, "ann")
	if made.Code != http.StatusCreated {
		t.Fatal("add")
	}
	use(made.Header().Get("ETag"))`,
		sites: []string{"left tests POST /api/v1/books/{book}/notes: the test looks at the headers"},
	},
	{
		name: "LooksAtTheRawAnswer",
		before: `
	made := kit.Created(t, "add", kit.Do(t, h, http.MethodPost, "/api/v1/books/b1/notes", map[string]any{"body": "one"}, "ann"))
	use(made.Body.String())`,
		sites: []string{"left tests POST /api/v1/books/{book}/notes: the test looks at the raw answer"},
	},
	{
		name: "ChecksWhatTheRouteAnswered",
		before: `
	made := kit.Do(t, h, http.MethodPost, "/api/v1/books/b1/notes", map[string]any{"body": "one"}, "ann")
	if made.Code != http.StatusCreated {
		t.Fatal("add")
	}
	if note := kit.Decode[kit.Note](t, made); note.Body != book.ID {
		t.Fatalf("note = %#v", note)
	}`,
		sites: []string{"left tests POST /api/v1/books/{book}/notes: the test checks what the route answered"},
	},
	{
		name: "SendsAHeaderOfItsOwn",
		before: `
	kit.Created(t, "add", kit.DoKeyed(t, h, http.MethodPost, "/api/v1/books/b1/notes", map[string]any{"body": "one"}, "ann", "k1"))`,
		sites: []string{"left tests POST /api/v1/books/{book}/notes: the request carries a header of the test's own: key"},
	},
	{
		name: "IsAboutTheRoute",
		before: `
	kit.Created(t, "add", kit.Do(t, h, http.MethodPost, "/api/v1/books/b1/notes", map[string]any{"body": "one"}, "ann"))
	kit.Want(t, "add it again", kit.Do(t, h, http.MethodPost, "/api/v1/books/b1/notes", map[string]any{"body": "one"}, "ann"), http.StatusConflict)`,
		sites: []string{
			"left tests POST /api/v1/books/{book}/notes: the test is about this route: another request of it is a test",
			"left tests POST /api/v1/books/{book}/notes: the test requires status 409",
		},
	},
	{
		name: "KeepsTheAddressInATable",
		before: `
	for _, c := range []struct{ path string }{{"/api/v1/books/b1/notes"}} {
		use(kit.Do(t, h, http.MethodGet, c.path, nil, "ann").Code)
	}`,
		sites: []string{"left unjudged ANY /api/v1/books/{book}/notes: the address stands in a table"},
	},
	{
		name: "HandsTheAddressOn",
		before: `
	use("/api/v1/books/b1/notes")`,
		sites: []string{"left unjudged ANY /api/v1/books/{book}/notes: the address goes to use"},
	},
	{
		name: "SetsAParameterFromItself",
		before: `
	send := func(path string) {
		path = path + "?all=1"
		use(path)
	}
	send("/api/v1/books/b1/notes")`,
		sites: []string{"left unjudged ANY /api/v1/books/{book}/notes: the address goes to send"},
	},
	{
		name: "AWrapperSetsAVariableFromItself",
		before: `
	kit.Created(t, "add", kit.SendWrappedTwice(t, h, "/api/v1/books/b1/notes", map[string]any{"body": "one"}))`,
		sites: []string{"left setup POST /api/v1/books/{book}/notes: kit.AddNote: input: map[string]any{…} has no name here"},
	},
	{
		name: "HandsTheAnswerOn",
		before: `
	use(kit.Do(t, h, http.MethodGet, "/api/v1/books/b1/notes", nil, "ann"))`,
		sites: []string{"left unjudged GET /api/v1/books/{book}/notes: the answer goes to use"},
	},
	{
		name: "RunsInAFunctionThatIsHandedOn",
		before: `
	later(func() {
		kit.Created(t, "add", kit.Do(t, h, http.MethodPost, "/api/v1/books/b1/notes", map[string]any{"body": "one"}, "ann"))
	})`,
		sites: []string{"left unjudged POST /api/v1/books/{book}/notes: the request runs in a function that is handed to later"},
	},
	{
		name: "RequiresNoSuccess",
		before: `
	kit.Do(t, h, http.MethodPost, "/api/v1/books/b1/notes", map[string]any{"body": "one"}, "ann")`,
		sites: []string{"left unjudged POST /api/v1/books/{book}/notes: nothing requires its success"},
	},
	{
		name: "GoesOnAfterAnotherStatus",
		before: `
	made := kit.Do(t, h, http.MethodPost, "/api/v1/books/b1/notes", map[string]any{"body": "one"}, "ann")
	if made.Code != http.StatusCreated {
		t.Errorf("status=%d", made.Code)
	}`,
		sites: []string{"left unjudged POST /api/v1/books/{book}/notes: the test goes on after another status"},
	},
	{
		name: "UsesOneVariableForTwoAnswers",
		before: `
	made := kit.Do(t, h, http.MethodPost, "/api/v1/books/b1/notes", map[string]any{"body": "one"}, "ann")
	kit.Created(t, "first", made)
	made = kit.Do(t, h, http.MethodPost, "/api/v1/books/b2/notes", map[string]any{"body": "two"}, "ann")
	kit.Created(t, "second", made)`,
		sites: []string{
			"left unjudged POST /api/v1/books/{book}/notes: made holds more than one answer",
			"left unjudged POST /api/v1/books/{book}/notes: made holds more than one answer",
		},
	},
	{
		name: "AWrapperSendsMore",
		before: `
	kit.TwoNotes(t, h, "/api/v1/books/b1/notes", "one")`,
		sites: []string{"left unjudged POST /api/v1/books/{book}/notes: kit.TwoNotes sends more than this request"},
	},
	{
		name: "DecidesAPartOfTheAddressElsewhere",
		before: `
	post := func(path string) { kit.Created(t, path, kit.Do(t, h, http.MethodPost, "/api/v1/books/b1"+path, nil, "ann")) }
	post("/notes")
	for _, version := range []string{"v1", "v2"} {
		use(kit.Do(t, h, http.MethodGet, "/api/"+version+"/books/b1/notes", nil, "ann").Code)
	}`,
		sites: []string{
			"left unjudged POST /notes: a part of the address is decided elsewhere",
			"left unjudged GET /api/v1/books/{book}/notes: a part of the address is decided elsewhere",
		},
	},
	{
		name: "LosesTheOnlyUseOfAVariable",
		before: `
	for name, book := range map[string]string{"one": "b1"} {
		made := kit.Do(t, h, http.MethodPost, "/api/v1/books/"+book+"/notes", map[string]any{"body": "one"}, "ann")
		if made.Code != http.StatusCreated {
			t.Fatalf("%s: status=%d", name, made.Code)
		}
	}`,
		sites: []string{"left setup POST /api/v1/books/{book}/notes: only its failure message uses name"},
	},
	{
		name: "AHelperSendsAnotherRequestForThisLogin",
		before: `
	kit.Created(t, "add", kit.Do(t, h, http.MethodPost, "/api/v1/books/b1/notes", map[string]any{"body": "one"}, ""))`,
		sites: []string{"left setup POST /api/v1/books/{book}/notes: kit.AddNote sends another request for this login"},
	},
	{
		name: "AHelperNeedsWhatTheRequestDoesNotShow",
		before: `
	kit.Want(t, "read", kit.Do(t, h, http.MethodGet, "/api/v1/notes/n1", nil, "ann"), http.StatusOK)`,
		sites: []string{"left setup GET /api/v1/notes/{id}: kit.ReadNote needs what, which the request does not show"},
	},
	{
		name: "AHelperTakesAnotherType",
		before: `
	kit.Created(t, "add", kit.Do(t, h, http.MethodPost, "/api/v1/books/b1/notes", struct{ Body string }{"one"}, "ann"))`,
		sites: []string{"left setup POST /api/v1/books/{book}/notes: kit.AddNote takes another type of input"},
	},
	{
		name: "AHelperRequiresAnotherStatus",
		before: `
	kit.Want(t, "add", kit.Do(t, h, http.MethodPost, "/api/v1/books/b1/notes", map[string]any{"body": "one"}, "ann"), http.StatusOK)`,
		sites: []string{"left setup POST /api/v1/books/{book}/notes: kit.AddNote requires status 201, and the test 200"},
	},
	{
		name: "AHelperDoesNotGiveTheAnswer",
		before: `
	edited := kit.Do(t, h, http.MethodPatch, "/api/v1/notes/n1", map[string]any{"body": "two"}, "ann")
	kit.Want(t, "edit", edited, http.StatusOK)
	use(kit.Decode[kit.Note](t, edited))`,
		sites: []string{"left setup PATCH /api/v1/notes/{id}: kit.EditNote does not give the answer"},
	},
	{
		name: "AHelperGivesAnotherType",
		before: `
	use(kit.Decode[kit.Page](t, kit.Created(t, "add", kit.Do(t, h, http.MethodPost, "/api/v1/books/b1/notes", map[string]any{"body": "one"}, "ann"))))`,
		sites: []string{"left setup POST /api/v1/books/{book}/notes: kit.AddNote gives no kit.Page"},
	},
	{
		name: "TakesAPartOfTheAnswerFromAWrapper",
		before: `
	use(kit.AgentNoteID(t, h, "/api/v1/books/b1/notes"))`,
		sites: []string{"left setup POST /api/v1/books/{book}/notes: kit.AddNote gives the whole answer, and the test takes a part from a wrapper"},
	},
	{
		name: "AWrapperAddsToAMapOfTheTest",
		before: `
	input := map[string]any{"body": "one"}
	kit.AgentNote(t, h, "/api/v1/books/b1/notes", input)`,
		sites: []string{"left setup POST /api/v1/books/{book}/notes: kit.AddNote: input: a function adds to a map that is no literal"},
	},
	{
		name: "AWrapperBuildsTheBody",
		before: `
	kit.LoudNote(t, h, "/api/v1/books/b1/notes", "one")`,
		sites: []string{"left setup POST /api/v1/books/{book}/notes: kit.AddNote: input: map[string]any{…} has no name here"},
	},
	{
		name: "AWrapperHoldsTheBody",
		before: `
	kit.DraftNote(t, h, "/api/v1/books/b1/notes")`,
		sites: []string{"left setup POST /api/v1/books/{book}/notes: kit.AddNote: input: draft is not exported"},
	},
	{
		name: "KeepsTheAddressInAVariableThatChanges",
		before: `
	path := "/api/v1/books/b1/notes"
	path += "?all=1"
	use(path)`,
		sites: []string{"left unjudged ANY /api/v1/books/{book}/notes: a variable that changes holds the address"},
	},
	{
		name: "GivesTheAddressToItsCallers",
		before: `
	path := func() string { return "/api/v1/books/b1/notes" }
	use(path())`,
		sites: []string{"left unjudged ANY /api/v1/books/{book}/notes: a function gives the address to its callers"},
	},
	{
		name: "ConvertsTheAddress",
		before: `
	use([]byte("/api/v1/books/b1/notes"))`,
		sites: []string{"left unjudged ANY /api/v1/books/{book}/notes: the code converts the address"},
	},
	{
		name: "DecidesTheMethodElsewhere",
		before: `
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		kit.Want(t, "send", kit.Do(t, h, method, "/api/v1/books/b1/notes", nil, "ann"), http.StatusOK)
	}`,
		sites: []string{"left unjudged ANY /api/v1/books/{book}/notes: the method is decided elsewhere"},
	},
	{
		name: "RunsBesideTheTest",
		before: `
	go func() {
		kit.Created(t, "add", kit.Do(t, h, http.MethodPost, "/api/v1/books/b1/notes", map[string]any{"body": "one"}, "ann"))
	}()`,
		sites: []string{"left unjudged POST /api/v1/books/{book}/notes: the request runs beside the test"},
	},
	{
		name: "RunsInAFunctionThatIsHandedOnByName",
		before: `
	add := func() {
		kit.Created(t, "add", kit.Do(t, h, http.MethodPost, "/api/v1/books/b1/notes", map[string]any{"body": "one"}, "ann"))
	}
	later(add)`,
		sites: []string{"left unjudged POST /api/v1/books/{book}/notes: the request runs in a function that is handed on: add"},
	},
	{
		name: "GivesTheAnswerToItsCallers",
		before: `
	add := func() any { return kit.Do(t, h, http.MethodPost, "/api/v1/books/b1/notes", map[string]any{"body": "one"}, "ann") }
	use(add())`,
		sites: []string{"left unjudged POST /api/v1/books/{book}/notes: a function gives the answer to its callers"},
	},
	{
		name: "KeepsTheAnswerInAValue",
		before: `
	use([]any{kit.Do(t, h, http.MethodPost, "/api/v1/books/b1/notes", map[string]any{"body": "one"}, "ann")})`,
		sites: []string{"left unjudged POST /api/v1/books/{book}/notes: the answer goes into a value of the test's own"},
	},
	{
		name: "GoesOnInAnElse",
		before: `
	if made := kit.Do(t, h, http.MethodPost, "/api/v1/books/b1/notes", map[string]any{"body": "one"}, "ann"); made.Code != http.StatusCreated {
		t.Fatal("no note")
	} else {
		use(made)
	}`,
		sites: []string{"left unjudged POST /api/v1/books/{book}/notes: the test goes on in an else"},
	},
	{
		name: "UsesTheAnswerInsideOneStatement",
		before: `
	if made := kit.Do(t, h, http.MethodPost, "/api/v1/books/b1/notes", map[string]any{"body": "one"}, "ann"); kit.Decode[kit.Note](t, made).ID == "" {
		t.Fatal("no note")
	}`,
		sites: []string{"left unjudged POST /api/v1/books/{book}/notes: the answer is used inside one statement"},
	},
	{
		name: "ChecksMoreThanTheStatus",
		before: `
	made := kit.Do(t, h, http.MethodPost, "/api/v1/books/b1/notes", map[string]any{"body": "one"}, "ann")
	if size := len(book.ID); made.Code != http.StatusCreated {
		t.Fatal(size)
	}`,
		sites: []string{"left unjudged POST /api/v1/books/{book}/notes: the check of the status does more"},
	},
	{
		name: "AWrapperSendsInsideAnExpression",
		before: `
	use(kit.CountNotes(t, h, "/api/v2/books/b1/notes"))`,
		sites: []string{"left unjudged ANY /api/v2/books/{book}/notes: the address goes to kit.CountNotes: a request stands inside another expression"},
	},
	{
		name: "AWrapperSendsInALoop",
		before: `
	kit.EachNote(t, h, "/api/v2/books/b1/notes")`,
		sites: []string{"left unjudged ANY /api/v2/books/{book}/notes: the address goes to kit.EachNote: it sends from a statement that the tool does not follow"},
	},
	{
		name: "AWrapperGivesTwoResults",
		before: `
	use(kit.NoteAndPath(t, h, "/api/v2/books/b1/notes"))`,
		sites: []string{"left unjudged ANY /api/v2/books/{book}/notes: the address goes to kit.NoteAndPath: it gives more than one result"},
	},
	{
		name: "AWrapperGoesOnAfterAnotherStatus",
		before: `
	use(kit.WarnNote(t, h, "/api/v2/books/b1/notes"))`,
		sites: []string{"left unjudged ANY /api/v2/books/{book}/notes: the address goes to kit.WarnNote: it goes on after another status"},
	},
	{
		name: "AWrapperChoosesWhatItSends",
		before: `
	kit.Created(t, "add", kit.SendByBody(t, h, "/api/v1/books/b1/notes", "one"))`,
		sites: []string{"left unjudged ANY /api/v1/books/{book}/notes: the address goes to kit.SendByBody: it chooses by something that the tool does not follow"},
	},
	{
		name: "NamesTheRouteAndSendsNothing",
		before: `
	if book.ID == "/api/v1/books/b1/notes" {
		t.Fatalf("GET %s", "/api/v1/books/b1/notes")
	}`,
	},
	{
		name: "AWrapperTakesAList",
		before: `
	kit.NoteEach(t, h, "/api/v1/books/b1/notes", "one", "two")`,
		sites: []string{"left unjudged ANY /api/v1/books/{book}/notes: the address goes to kit.NoteEach"},
	},
	{
		name: "AWrapperSpreadsACall",
		before: `
	kit.SpreadNote(t, h, "/api/v1/books/b1/notes")`,
		sites: []string{"left unjudged ANY /api/v1/books/{book}/notes: the address goes to kit.SpreadNote: the arguments of kit.Do are a list"},
	},
	{
		name: "AWrapperSpreadsACallOfAWrapper",
		before: `
	kit.SpreadDraft(t, h, "/api/v1/books/b1/notes")`,
		sites: []string{"left unjudged ANY /api/v1/books/{book}/notes: the address goes to kit.SpreadDraft: the arguments of kit.DraftNote are a list"},
	},
	{
		name: "AWrapperSendsAVariableOfItsOwn",
		before: `
	kit.EmptyNote(t, h, "/api/v1/books/b1/notes")`,
		sites: []string{"left setup POST /api/v1/books/{book}/notes: kit.AddNote: input: input is a variable of another function"},
	},
	{
		name: "AWrapperSendsAHiddenField",
		before: `
	kit.HiddenDraftNote(t, h, "/api/v1/books/b1/notes")`,
		sites: []string{"left setup POST /api/v1/books/{book}/notes: kit.AddNote: input: input is not exported"},
	},
	{
		name: "SendsOutsideAFunction",
		before: `
	use(packageNote.ID)
}

var packageNote = kit.LoudNote(nil, http.NewServeMux(), "/api/v1/books/b1/notes", "one")

func TestBesideThePackageNote(t *testing.T) {
	use(packageNote)`,
		sites: []string{"left setup POST /api/v1/books/{book}/notes: it stands outside a function"},
	},
	{
		name: "StandsInAFileToLeave",
		before: `
	kit.Created(t, "add", kit.Do(t, h, http.MethodPost, "/api/v1/books/b1/notes", map[string]any{"body": "one"}, "ann"))`,
		sites: []string{"left setup POST /api/v1/books/{book}/notes: the input leaves this file"},
	},
}
