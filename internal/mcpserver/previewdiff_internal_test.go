package mcpserver

import (
	"strings"
	"testing"
)

func TestCompare(t *testing.T) {
	const record = `{"id":7,"name":"Blue mug","stock":3,"ratio":1.0,"big":9007199254740993,"tags":["a"],"note":"","size":{"h":10,"w":8},"empty":{}}`
	cases := []struct {
		name, method, now, sent, unwrap string
		want                            string // substring of the text form
		not                             string
	}{
		{name: "change", method: "PATCH", now: record, sent: `{"stock":4,"name":"Blue mug"}`, want: "  stock: 3 -> 4\n", not: "leaves out"},
		{name: "nested", method: "PATCH", now: record, sent: `{"name":"x","size":{"h":11}}`, want: "  size.h: 10 -> 11\n"},
		{name: "put leaves fields out", method: "PUT", now: record, sent: `{"id":7,"name":"Blue mug","stock":3,"ratio":1,"big":9007199254740993,"size":{"h":10}}`, want: "leaves out size.w, tags.", not: "note"},
		{name: "type changes count", method: "PATCH", now: record, sent: `{"stock":"3"}`, want: `stock: 3 -> "3"`},
		{name: "same number written differently", method: "PATCH", now: record, sent: `{"ratio":1,"stock":3.0}`, want: "already has every value"},
		{name: "long ids are not rounded", method: "PATCH", now: record, sent: `{"big":9007199254740992}`, want: `big: "9007199254740993" -> "9007199254740992"`},
		{name: "new field", method: "PATCH", now: record, sent: `{"name":"Blue mug","colour":"blue"}`, want: `colour: (not set) -> "blue"`},
		{name: "delete lists plain facts", method: "DELETE", now: record, want: "There now:\n  id: 7\n  name: \"Blue mug\"\n", not: "tags"},
		{name: "wrapped without a hint", method: "PUT", now: `{"ok":true,"result":` + record + `}`, sent: `{"stock":4}`, want: "none of the fields"},
		{name: "wrapped", method: "PUT", now: `{"ok":true,"result":` + record + `}`, sent: `{"stock":4}`, unwrap: "result", want: "  stock: 3 -> 4\n"},
		{name: "wrapped both ways", method: "PATCH", now: `{"data":{"item":` + record + `}}`, sent: `{"data":{"item":{"stock":4}}}`, unwrap: "data.item", want: "  stock: 3 -> 4\n"},
		{name: "wrapper missing", method: "PUT", now: record, sent: `{"stock":4}`, unwrap: "result", want: `has no "result"`},
		{name: "a list", method: "DELETE", now: `[1,2,3]`, want: "a list of 3, not one record"},
		{name: "body is no record", method: "PUT", now: record, sent: `[1]`, want: "isn't a record"},
		{name: "body is no JSON", method: "PUT", now: record, sent: `a=1`, want: "isn't JSON"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			now, err := decodeJSON([]byte(c.now))
			if err != nil {
				t.Fatal(err)
			}
			got := compare(c.method, now, []byte(c.now), c.sent, c.unwrap).text()
			if !strings.Contains(got, c.want) {
				t.Errorf("got:\n%s\nwant it to contain %q", got, c.want)
			}
			if c.not != "" && strings.Contains(got, c.not) {
				t.Errorf("got:\n%s\nwant it without %q", got, c.not)
			}
		})
	}
}

// The View warns when the version moved, so it must follow the values the
// write touches and nothing else.
func TestCompareVersion(t *testing.T) {
	version := func(now string) string {
		v, err := decodeJSON([]byte(now))
		if err != nil {
			t.Fatal(err)
		}
		return compare("PATCH", v, []byte(now), `{"stock":4,"name":"m"}`, "").Version
	}
	base := version(`{"stock":3,"name":"m","seen":1}`)
	if version(`{"stock":3,"name":"m","seen":2}`) != base {
		t.Error("a field the write doesn't touch moved the version")
	}
	for _, now := range []string{`{"stock":2,"name":"m"}`, `{"stock":3,"name":"n"}`, `{"stock":4,"name":"m"}`} {
		if version(now) == base {
			t.Errorf("%s has the same version as before", now)
		}
	}
	long := strings.Repeat("x", 2*maxPreviewValue)
	if version(`{"stock":"`+long+`a","name":"m"}`) == version(`{"stock":"`+long+`b","name":"m"}`) {
		t.Error("a difference past the cut goes unnoticed")
	}
}
