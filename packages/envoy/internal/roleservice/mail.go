package roleservice

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/rolemailbox"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

// copyHeader holds the rolelease.CopyRecord of a copy.
const copyHeader = "Envoy-Role-Copy"

func newMail(stores Stores, options Options) *rolemailbox.Box {
	return &rolemailbox.Box{
		Store: stores.Mail, Now: options.Now, MaxAge: rolelease.CopyAge,
		PageBytes: stores.MaxAnswer - native.RolePageMetadataMaxBytes, Fits: pageBytes,
	}
}

func copyMeta(record rolelease.CopyRecord) (map[string]string, error) {
	text, err := rolelease.EncodeCopy(record)
	return map[string]string{copyHeader: string(text)}, err
}

func copyRecord(c rolemailbox.Copy) (rolelease.CopyRecord, error) {
	record, err := rolelease.DecodeCopy([]byte(c.Meta[copyHeader]))
	if err != nil {
		return rolelease.CopyRecord{}, fmt.Errorf("%w: copy %s: %w", rolemailbox.ErrUnreadable, c.ID, err)
	}
	return record, nil
}

// pageBytes counts a copy as its page carries it, with the comma before it. The box does not say whose
// copy it is, so its longest project stands for the role's own, which is one of them.
func pageBytes(c rolemailbox.Copy) int {
	record, _ := copyRecord(c)
	project := ""
	for _, named := range record.Projects {
		if len(named) > len(project) {
			project = named
		}
	}
	return 1 + native.RolePageCopyBytes(native.RoleMailCopy{
		Copy: string(c.ID), PublicationDigest: record.Digest, OriginSubject: record.Origin, OriginProject: project, Body: string(c.Body),
	})
}
