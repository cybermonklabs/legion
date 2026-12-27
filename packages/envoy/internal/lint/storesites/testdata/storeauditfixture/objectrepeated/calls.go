package objectrepeated

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

var Legacy nats.ObjectStore
var Modern jetstream.ObjectStore
var directory string

func legacy() error {
	store, err := unknownLegacy()
	if err != nil {
		return err
	}
	_, first := store.GetBytes("first")
	_, second := store.GetBytes("second")
	return errors.Join(first, second)
}
func modern(ctx context.Context) error {
	store, err := unknownModern()
	if err != nil {
		return err
	}
	_, first := store.GetBytes(ctx, "first")
	_, second := store.GetBytes(ctx, "second")
	return errors.Join(first, second)
}
func known(js nats.ObjectStoreManager) error {
	store, err := js.ObjectStore("source")
	if err != nil {
		return err
	}
	_, first := store.GetBytes("first")
	_, second := store.GetBytes("second")
	return errors.Join(first, second)
}
func aliases(js nats.JetStreamContext) error {
	lookup := js.StreamInfo
	_, first := lookup("S")
	_, second := lookup("S")
	return errors.Join(first, second)
}
func ambiguous() error {
	store, err := unknownLegacy()
	if err != nil {
		return err
	}
	return errors.Join(store.GetFile("first", filepath.Join(directory, "one")), store.GetFile("second", filepath.Join(directory, "two")))
}
func unknownLegacy() (nats.ObjectStore, error) {
	if Legacy == nil {
		return nil, fmt.Errorf("legacy object store not opened")
	}
	return Legacy, nil
}
func unknownModern() (jetstream.ObjectStore, error) {
	if Modern == nil {
		return nil, fmt.Errorf("modern object store not opened")
	}
	return Modern, nil
}
func Run(ctx context.Context, js nats.JetStreamContext, name string) error {
	switch name {
	case "RepeatedLegacy":
		return legacy()
	case "RepeatedModern":
		return modern(ctx)
	case "RepeatedKnown":
		return known(js)
	case "Aliases":
		return aliases(js)
	case "RepeatedSameLine":
		var err error
		directory, err = os.MkdirTemp("", "storeaudit-object-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(directory)
		return ambiguous()
	default:
		return fmt.Errorf("unknown objectrepeated case %q", name)
	}
}
