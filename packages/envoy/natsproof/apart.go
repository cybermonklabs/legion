package natsproof

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"maps"
)

// WithoutApart is a ConfigMap's data where a client may come into the global account again: it has no
// ApartKey, and a count that began before cannot write the key any more. It is data itself where no count
// ever began.
func WithoutApart(data map[string]string) map[string]string {
	_, stands := data[ApartKey]
	if _, counted := data[ApartRunKey]; !stands && !counted {
		return data
	}
	return marked(data)
}

func marked(data map[string]string) map[string]string {
	without := maps.Clone(data)
	if without == nil {
		without = map[string]string{}
	}
	delete(without, ApartKey)
	without[ApartRunKey] = rand.Text()
	return without
}

// BeginApart takes ApartKey away for the start of a count, and gives back the mark that the count's
// WriteApart names.
func BeginApart(ctx context.Context, proofs Proofs) (mark string, err error) {
	object, err := proofs.Get(ctx)
	if err == nil {
		object, err = proofs.Update(ctx, ConfigMap{Version: object.Version, Data: marked(object.Data)})
	}
	if err != nil {
		return "", fmt.Errorf("natsproof: begin a count for the key %s of %s: %w", ApartKey, ProofsConfigMap, err)
	}
	return object.Data[ApartRunKey], nil
}

// WriteApart writes digest, which is that of the hub's file, under ApartKey. It refuses where another count
// has begun since the one that gave mark, or the key was taken away, where LayoutKey is not digest, and
// where holds finds in the ConfigMap that is there now that the count does not hold any more.
func WriteApart(ctx context.Context, proofs Proofs, mark, digest string, holds func(data map[string]string) error) error {
	object, err := proofs.Get(ctx)
	switch {
	case err != nil:
	case !digestForm.MatchString(digest) || object.Data[LayoutKey] != digest:
		err = fmt.Errorf("the key %s is not the hash of the hub's file any more", LayoutKey)
	case mark == "" || object.Data[ApartRunKey] != mark:
		err = errors.New("another count has begun since, or something let a client into the global account")
	default:
		err = holds(object.Data)
	}
	if err == nil {
		data := maps.Clone(object.Data)
		data[ApartKey] = digest
		_, err = proofs.Update(ctx, ConfigMap{Version: object.Version, Data: data})
	}
	if err != nil {
		return fmt.Errorf("natsproof: write the key %s to %s: %w", ApartKey, ProofsConfigMap, err)
	}
	return nil
}
