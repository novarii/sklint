// Package jsonx holds JSON checks the standard decoder doesn't make.
package jsonx

import (
	"bytes"
	"encoding/json"
	"fmt"
)

// UniqueKeys fails if the JSON object in raw names any key twice. Decoding
// into a map silently keeps the last one, so a reply answering a question
// twice ("0.9", then "0.1") would pass as a single answer. null is accepted
// (an absent object); anything else that isn't an object is an error.
func UniqueKeys(raw []byte) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	if tok == nil {
		return nil
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return fmt.Errorf("expected a JSON object")
	}
	seen := map[string]bool{}
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		key, _ := tok.(string)
		if seen[key] {
			return fmt.Errorf("key %q appears twice", key)
		}
		seen[key] = true
		var skip json.RawMessage // the value, whatever it is
		if err := dec.Decode(&skip); err != nil {
			return err
		}
	}
	return nil
}
