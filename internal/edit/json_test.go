// SPDX-License-Identifier: GPL-3.0-or-later

package edit

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func TestSharedMergeFixtures(t *testing.T) {
	b, err := os.ReadFile("../../tests/fixtures/edit/merge.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name               string
		Input, Patch, Want json.RawMessage
		Changed, Error     bool
	}
	if err = json.Unmarshal(b, &cases); err != nil {
		t.Fatal(err)
	}
	for _, tc := range cases {
		t.Run(tc.Name, func(t *testing.T) {
			for _, merge := range []func([]byte, []byte) (Result, error){MergeJSON, MergeJSONC} {
				r, err := merge(tc.Input, tc.Patch)
				if tc.Error {
					if err == nil {
						t.Fatal("expected error")
					}
					continue
				}
				if err != nil {
					t.Fatal(err)
				}
				if r.Changed != tc.Changed {
					t.Fatalf("changed=%v", r.Changed)
				}
				check, err := MergeJSON(r.Bytes, tc.Want)
				if err != nil || check.Changed {
					t.Fatalf("unexpected output %s: %v", r.Bytes, err)
				}
				// Reverse comparison also catches unwanted extra keys.
				check, err = MergeJSON(tc.Want, r.Bytes)
				if err != nil || check.Changed {
					t.Fatalf("extra output: %s", r.Bytes)
				}
				if !tc.Changed && !bytes.Equal(r.Bytes, tc.Input) {
					t.Fatal("no-op changed bytes")
				}
				again, err := merge(r.Bytes, tc.Patch)
				if err != nil || again.Changed || !bytes.Equal(again.Bytes, r.Bytes) {
					t.Fatal("not idempotent")
				}
			}
		})
	}
}

func TestJSONCCommentsAndWhitespace(t *testing.T) {
	b, err := os.ReadFile("../../tests/fixtures/edit/client.jsonc")
	if err != nil {
		t.Fatal(err)
	}
	r, err := MergeJSONC(b, []byte(`{"provider":{"endpoint":"new"}}`))
	if err != nil {
		t.Fatal(err)
	}
	want := bytes.Replace(b, []byte(`"old"`), []byte(`"new"`), 1)
	if !bytes.Equal(r.Bytes, want) {
		t.Fatalf("not bounded:\n%s", r.Bytes)
	}
	r, err = MergeJSONC(r.Bytes, []byte(`{"extra":null,"provider":{"more":1}}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"// keep endpoint note", "// keep provider tail", "// keep root tail", "// keep document tail", "9007199254740993"} {
		if !bytes.Contains(r.Bytes, []byte(s)) {
			t.Fatalf("lost %s", s)
		}
	}
	if !bytes.HasSuffix(r.Bytes, b[bytes.LastIndex(b, []byte("}"))+1:]) {
		t.Fatal("lost trailing whitespace")
	}
	for _, patch := range []string{`{"provider":null}`, `{"provider":[]}`} {
		if _, err := MergeJSONC(b, []byte(patch)); err == nil {
			t.Fatal("discarded comments")
		}
	}
}

func TestJSONRemoval(t *testing.T) {
	for _, tc := range []struct {
		input string
		path  []string
		want  string
		bad   bool
	}{
		{`{"a":null,"b":2}`, []string{"a"}, `{"b":2}`, false},
		{`{"a":1,"b":2}`, []string{"b"}, `{"a":1}`, false},
		{`{"a":{"b":1}}`, []string{"a", "b"}, `{"a":{}}`, false},
		{`{"a":1}`, []string{"missing"}, `{"a":1}`, false},
		{`{"a":1}`, []string{"a", "b"}, "", true},
		{`{"a":1}`, nil, "", true},
	} {
		t.Run(tc.input+strings.Join(tc.path, "/"), func(t *testing.T) {
			r, err := RemoveJSON([]byte(tc.input), tc.path)
			if tc.bad {
				if err == nil {
					t.Fatal("expected error")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if string(r.Bytes) != tc.want {
				t.Fatalf("got %s", r.Bytes)
			}
		})
	}
	if _, err := RemoveJSONC([]byte("{\n// important\n\"a\":1}"), []string{"a"}); err == nil {
		t.Fatal("lost comments")
	}
	r, err := RemoveJSONC([]byte("{\"a\":1,\"b\":2,\n// tail\n}\n"), []string{"b"})
	if err != nil || !bytes.Contains(r.Bytes, []byte("// tail")) {
		t.Fatalf("tail: %s %v", r.Bytes, err)
	}
}

func TestInvalidJSON(t *testing.T) {
	for _, s := range []string{``, `null`, `{"a":NaN}`, `{"a":1} {}`, `{"a":}`, `{"a":1,"a":2}`, "{\"s\":\"\xff\"}"} {
		if _, err := MergeJSONC([]byte(s), []byte(`{}`)); err == nil {
			t.Fatalf("accepted %q", s)
		}
	}
	for _, s := range []string{`{"a":1,}`, "{/*comment*/}"} {
		if _, err := MergeJSON([]byte(s), []byte(`{}`)); err == nil {
			t.Fatal("ordinary JSON accepted extension")
		}
	}
}
