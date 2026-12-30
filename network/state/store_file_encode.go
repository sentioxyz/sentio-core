package state

import (
	"encoding/base64"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

// encodeState returns state as YAML. Every text of the state, whatever is in
// it, reads back the same; encodeState checks that before it returns.
func encodeState(state *PlainState) ([]byte, error) {
	content := reflect.ValueOf(state).Elem()
	data, err := yaml.Marshal(toText(content, plainStateWithText()).Interface())
	if err != nil {
		return nil, err
	}
	var got PlainState
	if err := yaml.Unmarshal(data, &got); err != nil {
		return nil, fmt.Errorf("the encoded state cannot be read: %w", err)
	}
	if !sameContent(content, reflect.ValueOf(&got).Elem()) {
		return nil, errors.New("the encoded state reads as another state")
	}
	return data, nil
}

// text is a string that yaml.v3 writes such that it reads back the same. Of a
// plain string that is not so: one with several lines becomes a block, where
// white space at the start is taken for the indentation, and the key << is
// taken for a merge. These get double quotes. Other texts look as before.
type text string

func (t text) MarshalYAML() (any, error) {
	s := string(t)
	switch {
	case !utf8.ValidString(s) || isBinaryForm(s):
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!binary", Style: yaml.DoubleQuotedStyle, Value: binaryForm(s)}, nil
	case s == "<<" || strings.Contains(s, "\n") && strings.TrimLeft(s, " \t\n\u2028\u2029") != s:
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Style: yaml.DoubleQuotedStyle, Value: s}, nil
	}
	return s, nil
}

// binaryForm returns how a text that is not valid UTF-8 is written. The line
// break at the end does not count when it is decoded. It is there because the
// decoder refuses two keys of a map that are written alike, even if one of
// them is binary: without it the keys "\xff" and "/w==" would be. A text that
// looks like a binary form is written in this form, too, for the same reason.
func binaryForm(s string) string {
	return base64.StdEncoding.EncodeToString([]byte(s)) + "\n"
}

func isBinaryForm(s string) bool {
	encoded, ok := strings.CutSuffix(s, "\n")
	if !ok {
		return false
	}
	_, err := base64.StdEncoding.DecodeString(encoded)
	return err == nil
}

// plainStateWithText is the type PlainState with text in place of string.
var plainStateWithText = sync.OnceValue(func() reflect.Type {
	return withText(reflect.TypeFor[PlainState]())
})

func withText(t reflect.Type) reflect.Type {
	switch t.Kind() {
	case reflect.String:
		return reflect.TypeFor[text]()
	case reflect.Map:
		return reflect.MapOf(withText(t.Key()), withText(t.Elem()))
	case reflect.Slice:
		return reflect.SliceOf(withText(t.Elem()))
	case reflect.Struct:
		fields := make([]reflect.StructField, t.NumField())
		for i := range fields {
			fields[i] = reflect.StructField{Name: t.Field(i).Name, Type: withText(t.Field(i).Type), Tag: t.Field(i).Tag}
		}
		return reflect.StructOf(fields)
	}
	return t
}

// toText returns a copy of v that has the type t, which is withText of the
// type of v.
func toText(v reflect.Value, t reflect.Type) reflect.Value {
	out := reflect.New(t).Elem()
	switch v.Kind() {
	case reflect.String:
		out.SetString(v.String())
	case reflect.Map:
		out.Set(reflect.MakeMapWithSize(t, v.Len()))
		for entry := v.MapRange(); entry.Next(); {
			out.SetMapIndex(toText(entry.Key(), t.Key()), toText(entry.Value(), t.Elem()))
		}
	case reflect.Slice:
		out.Set(reflect.MakeSlice(t, v.Len(), v.Len()))
		for i := range v.Len() {
			out.Index(i).Set(toText(v.Index(i), t.Elem()))
		}
	case reflect.Struct:
		for i := range v.NumField() {
			out.Field(i).Set(toText(v.Field(i), t.Field(i).Type))
		}
	default:
		out.Set(v)
	}
	return out
}

// sameContent reports whether a and b, which have the same type, hold the
// same. An empty map or slice is the same as none.
func sameContent(a, b reflect.Value) bool {
	switch a.Kind() {
	case reflect.Map:
		if a.Len() != b.Len() {
			return false
		}
		for entry := a.MapRange(); entry.Next(); {
			other := b.MapIndex(entry.Key())
			if !other.IsValid() || !sameContent(entry.Value(), other) {
				return false
			}
		}
		return true
	case reflect.Slice:
		if a.Len() != b.Len() {
			return false
		}
		for i := range a.Len() {
			if !sameContent(a.Index(i), b.Index(i)) {
				return false
			}
		}
		return true
	case reflect.Struct:
		for i := range a.NumField() {
			if !sameContent(a.Field(i), b.Field(i)) {
				return false
			}
		}
		return true
	}
	return a.Equal(b)
}
