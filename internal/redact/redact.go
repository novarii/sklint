// Package redact hides credentials in URLs before they reach reports, errors
// or logs.
package redact

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
)

// URL hides a URL's userinfo (user names too: `https://TOKEN@host` is a
// common way to pass a token), query and fragment.
func URL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		// Unparseable: keep only what precedes any credentials, query or
		// fragment, never the raw string.
		cut := raw
		if i := strings.IndexAny(cut, "?#"); i >= 0 {
			cut = cut[:i] + "?…"
		}
		if i := strings.Index(cut, "://"); i >= 0 {
			if j := strings.LastIndex(cut, "@"); j > i {
				cut = cut[:i+3] + "…@" + cut[j+1:]
			}
		}
		return cut
	}
	if u.RawQuery != "" || u.ForceQuery {
		u.RawQuery = "…"
	}
	u.Fragment, u.RawFragment = "", ""
	hadUser := u.User != nil
	u.User = nil
	s := u.String()
	if hadUser {
		if i := strings.Index(s, "://"); i >= 0 {
			s = s[:i+3] + "…@" + s[i+3:]
		}
	}
	return s
}

// Error replaces a *url.Error's URL (Go puts the full request URL in its
// message) with the redacted one; other errors are returned as they are.
func Error(err error) error {
	var ue *url.Error
	if !errors.As(err, &ue) {
		return err
	}
	return fmt.Errorf("%s %s: %w", ue.Op, URL(ue.URL), ue.Err)
}
