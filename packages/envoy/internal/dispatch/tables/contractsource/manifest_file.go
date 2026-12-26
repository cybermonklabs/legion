package contractsource

import (
	"encoding/json"
	"fmt"
)

// manifestFields has the fields of a Manifest without its methods.
type manifestFields Manifest

// storedManifest is a Manifest as its file holds it. Many sites run the same composed text, so the
// file holds each text once, and a site names its texts by their places in Texts.
type storedManifest struct {
	manifestFields
	Sites []storedSite `json:"sites"`
	Texts []Composed   `json:"texts,omitempty"`
}

type storedSite struct {
	Site
	Composed []int `json:"composed,omitempty"`
}

type composedPlace struct {
	at   string
	text *[][]TextPart
}

// MarshalJSON writes each composed text once.
func (manifest Manifest) MarshalJSON() ([]byte, error) {
	stored := storedManifest{manifestFields: manifestFields(manifest), Sites: make([]storedSite, len(manifest.Sites))}
	stored.manifestFields.Sites = nil
	places, texts := map[composedPlace]int{}, map[string]int{}
	for index, site := range manifest.Sites {
		stored.Sites[index].Site = site
		for _, composed := range site.Composed {
			if len(composed.Text) == 0 {
				return nil, fmt.Errorf("%s:%d: a composed statement has no text", site.Location.File, site.Location.Line)
			}
			place := composedPlace{composed.At, &composed.Text[0]}
			number, known := places[place]
			if !known {
				data, err := json.Marshal(composed)
				if err != nil {
					return nil, err
				}
				if number, known = texts[string(data)]; !known {
					number = len(stored.Texts)
					texts[string(data)] = number
					stored.Texts = append(stored.Texts, composed)
				}
				places[place] = number
			}
			stored.Sites[index].Composed = append(stored.Sites[index].Composed, number)
		}
	}
	return json.Marshal(stored)
}

// UnmarshalJSON gives the sites that run one text the same Composition.
func (manifest *Manifest) UnmarshalJSON(data []byte) error {
	var stored storedManifest
	if err := json.Unmarshal(data, &stored); err != nil {
		return err
	}
	*manifest = Manifest(stored.manifestFields)
	if stored.Sites != nil {
		manifest.Sites = make([]Site, len(stored.Sites))
	}
	for index, site := range stored.Sites {
		manifest.Sites[index] = site.Site
		for _, number := range site.Composed {
			if number < 0 || number >= len(stored.Texts) || len(stored.Texts[number].Text) == 0 {
				return fmt.Errorf("site %d names composed text %d, which the summary does not hold", index, number)
			}
			manifest.Sites[index].Composed = append(manifest.Sites[index].Composed, stored.Texts[number])
		}
	}
	return nil
}
