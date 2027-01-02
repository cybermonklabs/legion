package routing

import (
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/text/nuljson"
)

// ReadJSON is the one read of a JSON body where Huma reads the request, which Huma and the chain's own
// look at the body both make. A member matches its name in the same case alone. A member given twice,
// of which encoding/json takes the last, and text that Dispatch cannot store are refused.
func ReadJSON(data []byte, into any) error {
	err := jsonv2.Unmarshal(data, into, json.DefaultOptionsV1(),
		jsontext.AllowDuplicateNames(false), jsontext.AllowInvalidUTF8(false), jsonv2.MatchCaseInsensitiveNames(false))
	if err != nil {
		return err
	}
	if place, _, found := nuljson.NulInJSON("", data); found {
		return fmt.Errorf("%s holds %s", place, unstorable)
	}
	return nil
}
