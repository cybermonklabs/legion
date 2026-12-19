package embed

import "context"

// FirstOf returns an Embedder that sends each call to every one of embedders at once: a call
// answers with the first of them that answers, ends the others through their context, and fails
// only where every one of them fails, with one of their errors. It returns once every call it sent
// has returned, so no call outlives the embedding: not the search's meaning slot, which bounds the
// embedding calls in flight, nor its record's list of calls, nor a test's count of them. A call
// whose context has ended returns at once (the clients' calls end with their context), so the
// wait for the others costs the time a cancel takes. Search embeds each query so (the api
// package's queryEmbedders), because production's query embeddings answer in two groups, near 386
// ms and near 853 ms, and two calls sent together were both in the slow group in 19.2% of 731 pairs
// where one alone is in it 38.1% of the time. Where the call's context carries a CallLog
// (WithCallLog), FirstOf marks the call whose answer it took (Call.Taken), and reads the idle time
// of each host it calls before it sends any call, which each call to that host lists (Call.Idle).
// A panic of one of the calls is raised on the caller's goroutine, once the others have returned.
//
// The first embedder is the primary, whose Identity and Limits FirstOf keeps, so a vector it
// answers is compared as the primary's whichever embedder answered it: the others must serve the
// same model and version, as search's second deployment does (DISPATCH_AZURE_EMBED_HEDGE_DEPLOYMENT).
// embedders holds at least one.
func FirstOf(embedders ...Embedder) Embedder {
	return firstOf{Embedder: embedders[0], embedders: embedders}
}

type firstOf struct {
	Embedder
	embedders []Embedder
}

type firstOfAnswer struct {
	vectors  [][]float32
	err      error
	panicked any
	// slot is where the client the call reached wrote the call's place in the CallLog, nil where the
	// context carries none.
	slot *callSlot
}

func (f firstOf) Embed(ctx context.Context, texts []string, inputType InputType) ([][]float32, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	log := callLogOf(ctx)
	if log != nil {
		log.beginEmbedding(f.embedders)
	}
	answers := make(chan firstOfAnswer, len(f.embedders))
	for _, embedder := range f.embedders {
		go func() {
			var answer firstOfAnswer
			defer func() {
				answer.panicked = recover()
				answers <- answer
			}()
			call := ctx
			if log != nil {
				answer.slot = &callSlot{at: -1}
				call = context.WithValue(ctx, callSlotKey{}, answer.slot)
			}
			answer.vectors, answer.err = embedder.Embed(call, texts, inputType)
		}()
	}
	var taken *firstOfAnswer
	var err error
	var panicked any
	for range f.embedders {
		answer := <-answers
		switch {
		case answer.panicked != nil:
			if panicked == nil {
				panicked = answer.panicked
			}
			cancel()
		case answer.err != nil:
			err = answer.err
		case taken == nil:
			taken = &answer
			cancel()
		}
	}
	if panicked != nil {
		panic(panicked)
	}
	if taken == nil {
		return nil, err
	}
	log.take(taken.slot)
	return taken.vectors, nil
}
