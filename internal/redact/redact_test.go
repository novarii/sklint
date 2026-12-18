package redact

import (
	"errors"
	"net/url"
	"strings"
	"testing"
)

func TestURL(t *testing.T) {
	for _, raw := range []string{
		"https://x.example/%zz?token=SECRET",
		"http://user:SECRET@[bad/SKILL.md",
		"https://x.example/SKILL.md?token=SECRET",
		"https://x.example/SKILL.md#SECRET",
		"https://SECRET@x.example/SKILL.md",
		"https://SECRET:@x.example/SKILL.md",
		"https://user:SECRET@x.example/SKILL.md",
	} {
		if r := URL(raw); strings.Contains(r, "SECRET") {
			t.Errorf("%q -> %q", raw, r)
		}
	}
	if got := URL("https://ghp_TOKEN@x.example/a/SKILL.md"); got != "https://…@x.example/a/SKILL.md" {
		t.Errorf("username-only: %q", got)
	}
}

func TestError(t *testing.T) {
	err := Error(&url.Error{Op: "Post", URL: "https://x.example/v1?key=SECRET", Err: errors.New("boom")})
	if strings.Contains(err.Error(), "SECRET") || !strings.Contains(err.Error(), "boom") {
		t.Fatal(err)
	}
}
