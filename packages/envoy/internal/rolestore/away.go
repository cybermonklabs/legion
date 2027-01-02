package rolestore

import (
	"context"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/rolemailbox"
	"github.com/sjawhar/envoy/internal/roleservice"
)

var errMailAway = fmt.Errorf("%w: %w", rolemailbox.ErrTryAgain, roleservice.ErrAway)

type away struct{}

func (away) Read(context.Context, string) (roleservice.Record, error) {
	return roleservice.Record{}, roleservice.ErrAway
}

func (away) Write(context.Context, string, []byte, uint64) (bool, error) {
	return false, roleservice.ErrAway
}

func (away) Delete(context.Context, string, uint64) (bool, error) { return false, roleservice.ErrAway }

func (away) Keys(context.Context, string) ([]string, error) { return nil, roleservice.ErrAway }

func (away) time(context.Context) (time.Time, error) { return time.Time{}, roleservice.ErrAway }

func (away) All(context.Context) (map[string][]byte, error) { return nil, roleservice.ErrAway }

type mailAway struct{}

func (mailAway) Identity(context.Context, rolemailbox.Name) (string, error) { return "", errMailAway }

func (mailAway) Put(context.Context, string, map[string]string, []byte) error { return errMailAway }

func (mailAway) Read(context.Context, string) (rolemailbox.Copy, error) {
	return rolemailbox.Copy{}, errMailAway
}

func (mailAway) Subjects(context.Context, rolemailbox.Name) ([]string, error) {
	return nil, errMailAway
}

func (mailAway) Parts(context.Context) []rolemailbox.Part {
	return []rolemailbox.Part{{Err: errMailAway}}
}

func (mailAway) End(context.Context, string, uint64) error { return errMailAway }

func (mailAway) EndStray(context.Context, int, string, func(rolemailbox.Copy) bool) error {
	return errMailAway
}
