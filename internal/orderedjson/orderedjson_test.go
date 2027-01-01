package orderedjson

import (
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestObjectOperations(t *testing.T) {
	o := New()
	if o.Len() != 0 || len(o.Keys()) != 0 {
		t.Fatalf("new object not empty: %+v", o)
	}
	if v, ok := o.Get("missing"); ok || v != nil {
		t.Fatalf("Get(missing) = %v, %v", v, ok)
	}
	o.Set("z", 1)
	o.Set("a", "first")
	o.Set("m", true)
	o.Set("a", "updated") // keeps original position
	if o.Len() != 3 || !slices.Equal(o.Keys(), []string{"z", "a", "m"}) {
		t.Fatalf("keys = %v, len=%d", o.Keys(), o.Len())
	}
	if v, ok := o.Get("a"); !ok || v != "updated" {
		t.Fatalf("Get(a) = %v, %v", v, ok)
	}
	o.Del("missing")
	o.Del("a")
	if o.Len() != 2 || !slices.Equal(o.Keys(), []string{"z", "m"}) {
		t.Fatalf("after Del keys = %v", o.Keys())
	}
	if _, ok := o.Get("a"); ok {
		t.Fatal("deleted key still present")
	}
}

func TestParseAndErrors(t *testing.T) {
	raw := []byte("{\n  \"b\": 10000,\n  \"a\": [true, false, null, \"x\"],\n  \"nested\": {\"z\": 1, \"a\": 2}\n}\n")
	v, err := Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	obj, ok := v.(*Object)
	if !ok {
		t.Fatalf("got %T, want *Object", v)
	}
	if !slices.Equal(obj.Keys(), []string{"b", "a", "nested"}) {
		t.Fatalf("order lost: %v", obj.Keys())
	}
	bVal, _ := obj.Get("b")
	if num, ok := bVal.(json.Number); !ok || num.String() != "10000" {
		t.Fatalf("number = %#v", bVal)
	}
	// Trailing value, empty input, syntax errors, non-string object key.
	for name, bad := range map[string]string{
		"empty":          "   ",
		"trailing value": `{}{}`,
		"trailing comma": `{"a":1,}`,
		"bad token":      `tru`,
		"bad array":      `[1, bad]`,
		"bad object val": `{"a": bad}`,
		"unclosed obj":   `{"a": 1`,
		"missing colon":  `{"a" 1}`,
	} {
		if _, err := Parse([]byte(bad)); err == nil {
			t.Errorf("%s: accepted %q", name, bad)
		} else if name == "empty" {
			if !errors.Is(err, io.EOF) {
				t.Errorf("%s: err = %v, want io.EOF", name, err)
			}
		} else if name == "trailing value" {
			if !errors.Is(err, ErrNotJSON) {
				t.Errorf("%s: err = %v, want ErrNotJSON", name, err)
			}
		}
	}
}

func TestRenderQuoteAndIndentOf(t *testing.T) {
	if got := IndentOf([]byte("{\n\t\"a\": 1\n}")); got != "\t" {
		t.Fatalf("tab indent = %q", got)
	}
	if got := IndentOf([]byte("{\n    \"a\": 1\n}")); got != "    " {
		t.Fatalf("4-space indent = %q", got)
	}
	if got := IndentOf([]byte("{\"a\":1}")); got != "  " {
		t.Fatalf("compact fallback indent = %q", got)
	}
	if got := Quote("<>&\""); got != `"<>&\""` {
		t.Fatalf("Quote escaped HTML unexpectedly: %s", got)
	}

	root := New()
	root.Set("empty_obj", New())
	root.Set("empty_arr", []any{})
	root.Set("arr", []any{json.Number("42"), nil, false, "hi"})
	nested := New()
	nested.Set("k", "<b>")
	root.Set("obj", nested)

	rendered := string(Render(root, "  "))
	want := "{\n  \"empty_obj\": {},\n  \"empty_arr\": [],\n  \"arr\": [\n    42,\n    null,\n    false,\n    \"hi\"\n  ],\n  \"obj\": {\n    \"k\": \"<b>\"\n  }\n}\n"
	if rendered != want {
		t.Fatalf("Render:\n%s\nwant:\n%s", rendered, want)
	}
	if got := string(Render([]any{"x"}, "")); got != "[\n\"x\"\n]\n" {
		t.Fatalf("Render empty indent: %q", got)
	}
}

func TestEachAndMapStrings(t *testing.T) {
	v, err := Parse([]byte(`{"k":"one","nested":{"inner":"two"},"arr":["three", 123, true]}`))
	if err != nil {
		t.Fatal(err)
	}
	var seen []string
	EachString(v, func(s string) { seen = append(seen, s) })
	if !slices.Equal(seen, []string{"one", "two", "three"}) {
		t.Fatalf("EachString = %v", seen)
	}
	mapped := MapStrings(v, strings.ToUpper)
	out := string(Render(mapped, "  "))
	for _, want := range []string{`"k": "ONE"`, `"inner": "TWO"`, `"THREE"`} {
		if !strings.Contains(out, want) {
			t.Fatalf("MapStrings output missing %s:\n%s", want, out)
		}
	}
	// Original tree must not be mutated.
	if !strings.Contains(string(Render(v, "  ")), `"one"`) {
		t.Fatal("original tree mutated")
	}
}

func TestFromValueAndRoundTrip(t *testing.T) {
	in := map[string]any{
		"z": []any{map[string]any{"b": 2, "a": 1}, "s"},
		"a": nil,
	}
	tree := FromValue(in)
	obj, ok := tree.(*Object)
	if !ok || !slices.Equal(obj.Keys(), []string{"a", "z"}) {
		t.Fatalf("FromValue keys not sorted: %#v", tree)
	}
	// Passing an already-ordered *Object sorts nothing and preserves order recursively.
	custom := New()
	custom.Set("second", 2)
	custom.Set("first", 1)
	if same := FromValue(custom).(*Object); !slices.Equal(same.Keys(), []string{"second", "first"}) {
		t.Fatalf("FromValue reordered *Object: %v", same.Keys())
	}
	if !reflect.DeepEqual(FromValue([]any{1, "x"}), []any{json.Number("1"), "x"}) {
		t.Fatal("FromValue scalar slice mismatch")
	}
	if !reflect.DeepEqual(FromValue([]string{"a", "b"}), []any{"a", "b"}) {
		t.Fatal("FromValue string slice mismatch")
	}
}
