// Package jsonx holds JSON checks the standard decoder doesn't make.
package jsonx

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode"
)

// UniqueKeys fails if any JSON object in raw, at any depth, names a key
// twice. Decoding silently keeps the last one, so a reply answering a
// question twice ("0.9", then "0.1"), or carrying two "answers" objects,
// would pass as a single answer. Keys equal but for case count as the same
// key: encoding/json matches field names case-insensitively. raw must be
// one JSON value.
func UniqueKeys(raw []byte) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := walk(dec); err != nil {
		return err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return fmt.Errorf("trailing data after the JSON value")
	}
	return nil
}

// walk consumes one value from dec, checking every object in it.
func walk(dec *json.Decoder) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	d, ok := tok.(json.Delim)
	if !ok {
		return nil // a scalar
	}
	switch d {
	case '{':
		seen := map[string]bool{}
		for dec.More() {
			tok, err := dec.Token()
			if err != nil {
				return err
			}
			key, _ := tok.(string)
			if seen[fold(key)] {
				return fmt.Errorf("key %q appears twice", key)
			}
			seen[fold(key)] = true
			if err := walk(dec); err != nil {
				return err
			}
		}
	case '[':
		for dec.More() {
			if err := walk(dec); err != nil {
				return err
			}
		}
	}
	_, err = dec.Token() // the closing delimiter
	return err
}

// fold maps s to one representative of the strings strings.EqualFold
// holds equal to it: each rune becomes the smallest in its case orbit.
func fold(s string) string {
	return strings.Map(func(r rune) rune {
		low := r
		for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
			low = min(low, f)
		}
		return low
	}, s)
}
