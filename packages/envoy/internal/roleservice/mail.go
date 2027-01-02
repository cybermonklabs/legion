package roleservice

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/rolemailbox"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

const (
	copyHeader = "Envoy-Role-Record"
	endLead    = time.Hour
)

func newMail(stores Stores, options Options) *rolemailbox.Box {
	return &rolemailbox.Box{
		Store: stores.Mail, Now: options.Now, MaxAge: rolelease.CopyAge, Skew: ClockLimit, Lead: endLead,
		PageBytes: stores.MaxAnswer - native.RolePageMetadataMaxBytes, Fits: pageBytes, Ended: options.Signals.endedBy,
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
