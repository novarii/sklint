package jsonx

import "testing"

func TestUniqueKeys(t *testing.T) {
	for _, bad := range []string{
		`{"a":1,"a":2}`,
		`{"a":{"b":1,"b":2}}`,
		`{"x":[{"p":1},{"p":1,"p":2}]}`,
		`{"a":1} {"a":2}`,
		`{"a":`,
		`{"noul":1,"Noul":2}`,
		`{"x":{"ANSWERS":{},"answers":{}}}`,
		`{"sk":1,"ſK":2}`, // long s and Kelvin sign fold to s and k
	} {
		if UniqueKeys([]byte(bad)) == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	for _, ok := range []string{`{"a":{"b":1},"c":{"b":2}}`, `null`, `[{"a":1},{"a":1}]`, ` {"a":"a"} `} {
		if err := UniqueKeys([]byte(ok)); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
}
