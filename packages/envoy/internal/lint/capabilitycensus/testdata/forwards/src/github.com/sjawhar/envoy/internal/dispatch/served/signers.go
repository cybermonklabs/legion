package served

import (
	"errors"
	"os"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/indexer"
)

// paramSigner's Sign runs the key it is handed and a call the census table names as computing
// only its result, and nothing else: its conversion counts for none, since the walk meets the key
// at SignWith's call.
type paramSigner struct{}

func (paramSigner) Sign(key func() error) error {
	if strings.TrimSpace("key") == "" {
		return nil
	}
	return key()
}

// loudSigner's Sign also resets ErrServed, a function of the module.
type loudSigner struct{}

func (loudSigner) Sign(key func() error) error {
	resetServed()
	return key()
}

// fileSigner's Sign also removes a file, a call outside the module the table does not name.
type fileSigner struct{}

func (fileSigner) Sign(key func() error) error {
	if err := os.Remove("key"); err != nil {
		return err
	}
	return key()
}

// signs converts each signer to indexer.Signer, which a judge's walk calls: only loudSigner's and
// fileSigner's conversions count.
func signs() error {
	return errors.Join(indexer.SignWith(paramSigner{}), indexer.SignWith(loudSigner{}), indexer.SignWith(fileSigner{}))
}
