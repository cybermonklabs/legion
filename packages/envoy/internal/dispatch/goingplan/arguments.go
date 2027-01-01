package goingplan

import (
	"encoding/json"
	"strconv"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/goingtools"
)

func decodeArguments(raw json.RawMessage) (goingtools.Arguments, error) {
	args, err := goingtools.DecodeArguments(raw)
	if err != nil {
		return nil, refusal("arguments must be one JSON object")
	}
	return args, nil
}

func argumentInteger(number int64) json.RawMessage {
	return strconv.AppendInt(nil, number, 10)
}

func rewriteIssueRefs(args goingtools.Arguments, tool string, rename func(int) (string, error)) error {
	rewrite := func(value json.RawMessage) (json.RawMessage, error) {
		index, symbolic := issueRef(goingtools.ArgumentText(value))
		if !symbolic {
			return value, nil
		}
		reference, err := rename(index)
		return goingtools.ArgumentString(reference), err
	}
	for _, name := range issueRefArguments(tool) {
		value, given := args[name]
		if !given {
			continue
		}
		var err error
		if items, list := goingtools.ArgumentList[json.RawMessage](value); list {
			for i, item := range items {
				if items[i], err = rewrite(item); err != nil {
					return err
				}
			}
			args[name] = goingtools.ArgumentArray(items...)
		} else {
			args[name], err = rewrite(value)
		}
		if err != nil {
			return err
		}
	}
	return nil
}
