package roleservice

import (
	"encoding/base64"
	"encoding/json"
	"fmt"

	"github.com/sjawhar/envoy/internal/rolemailbox"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

// copyHeader holds the rolelease.CopyRecord of a copy, in base64, so that no text of a sender stands in a
// header.
const copyHeader = "Envoy-Role-Copy"

func newMail(stores Stores, options Options) *rolemailbox.Box {
	return &rolemailbox.Box{
		Store: stores.Mail, Now: options.Now, MaxAge: rolelease.CopyAge,
		PageBytes: stores.MaxAnswer - native.RolePageMetadataMaxBytes, Fits: pageBytes,
		Note: func(c rolemailbox.Copy) (string, error) {
			record, err := copyRecord(c)
			if err != nil {
				options.Logger.Error("a copy cannot be read", "error", err)
				return "", err
			}
			note, err := json.Marshal(record.Mentions)
			return string(note), err
		},
	}
}

func copyMeta(record rolelease.CopyRecord) (map[string]string, error) {
	text, err := rolelease.EncodeCopy(record)
	return map[string]string{copyHeader: base64.StdEncoding.EncodeToString(text)}, err
}

func copyRecord(c rolemailbox.Copy) (rolelease.CopyRecord, error) {
	header, ours := c.Meta[copyHeader]
	if !ours {
		return rolelease.CopyRecord{}, fmt.Errorf("%w: message %s has no record", rolemailbox.ErrForeign, c.ID)
	}
	text, err := base64.StdEncoding.DecodeString(header)
	var record rolelease.CopyRecord
	if err == nil {
		record, err = rolelease.DecodeCopy(text)
	}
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
