package embed

import "context"

// FirstOf returns inner with each of its calls sent calls times at once: a call answers the first
// of them that answers and ends the others through their context, and fails only where every one
// of them fails, with one of their errors. Search embeds each query so (the api package's
// searchEmbedRequests), because production's query embeddings answer in two groups, near 386 ms
// and near 853 ms, and two calls sent together were both in the slow group in 19.2% of 731 pairs
// where one alone is in it 38.1% of the time. A panic of one of the calls is raised on the caller's
// goroutine. Identity and Limits are inner's.
func FirstOf(inner Embedder, calls int) Embedder {
	return firstOf{Embedder: inner, calls: calls}
}

type firstOf struct {
	Embedder
	calls int
}

type firstOfAnswer struct {
	vectors  [][]float32
	err      error
	panicked any
}

func (f firstOf) Embed(ctx context.Context, texts []string, inputType InputType) ([][]float32, error) {
	if f.calls <= 1 {
		return f.Embedder.Embed(ctx, texts, inputType)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	answers := make(chan firstOfAnswer, f.calls)
	for range f.calls {
		go func() {
			var answer firstOfAnswer
			defer func() {
				answer.panicked = recover()
				answers <- answer
			}()
			answer.vectors, answer.err = f.Embedder.Embed(ctx, texts, inputType)
		}()
	}
	var err error
	for range f.calls {
		answer := <-answers
		if answer.panicked != nil {
			panic(answer.panicked)
		}
		if answer.err == nil {
			return answer.vectors, nil
		}
		err = answer.err
	}
	return nil, err
}
