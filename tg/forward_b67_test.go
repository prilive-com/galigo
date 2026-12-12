package tg_test

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/prilive-com/galigo/tg"
)

// B-67: Message no longer has ForwardFrom, ForwardFromChat and ForwardDate (removed in Bot API 7.0; the server
// sends forward_origin beside them). Plain decode drops the old keys; a strict decoder now refuses them.

var b67OldNames = []string{"ForwardFrom", "ForwardFromChat", "ForwardDate"}

// b67JSONName is the JSON name encoding/json uses for a field: the tag name, or the Go name when the tag has none.
func b67JSONName(f reflect.StructField) string {
	name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
	if name == "" {
		return f.Name
	}
	return name
}

// T-b67-1: no field of the three names, also none promoted from an embedded type.
func TestB67_NoOldFields(t *testing.T) {
	for _, name := range b67OldNames {
		t.Run(name, func(t *testing.T) {
			for _, f := range reflect.VisibleFields(reflect.TypeOf(tg.Message{})) {
				assert.NotEqual(t, name, f.Name, "Message field %s (index %v)", f.Name, f.Index)
			}
		})
	}
}

// b67Fields lists every field of t with its index path, also the fields of embedded structs whose JSON tag has no
// name (no tag, or options only such as ",omitempty"), which encoding/json enters even where a Go selector hides them,
// and of named struct fields with the "embed" option, which encoding/json also flattens (Go 1.27).
// seen stops the walk at a type already on the path.
func b67Fields(t reflect.Type, index []int, seen map[reflect.Type]bool, out []reflect.StructField) []reflect.StructField {
	if seen[t] {
		return out
	}
	seen[t] = true
	defer delete(seen, t)
	for i := range t.NumField() {
		f := t.Field(i)
		f.Index = append(append([]int(nil), index...), i)
		ft := f.Type
		if ft.Kind() == reflect.Pointer {
			ft = ft.Elem()
		}
		name, opts, _ := strings.Cut(f.Tag.Get("json"), ",")
		if ft.Kind() == reflect.Struct && (f.Anonymous && name == "" || slices.Contains(strings.Split(opts, ","), "embed")) {
			out = b67Fields(ft, f.Index, seen, out)
			continue
		}
		out = append(out, f)
	}
	return out
}

// T-b67-2: no field of Message (direct or embedded, also a hidden one, exported or not) has an old JSON name, in any
// letter case.
func TestB67_NoOldJSONNames(t *testing.T) {
	for _, f := range b67Fields(reflect.TypeOf(tg.Message{}), nil, map[reflect.Type]bool{}, nil) {
		for _, old := range []string{"forward_from", "forward_from_chat", "forward_date"} {
			assert.False(t, strings.EqualFold(b67JSONName(f), old), "Message field %s (index %v) has JSON name %q", f.Name, f.Index, b67JSONName(f))
		}
	}
}

// T-b67-3: a strict decoder now refuses the old keys (the documented break).
func TestB67_StrictOldKey(t *testing.T) {
	for _, tc := range []struct {
		name, in, want string
		v              any
	}{
		{"user", b48aMsgOldUser, `json: unknown field "forward_from"`, &tg.Message{}},
		{"channel", b48aMsgOldChannel, `json: unknown field "forward_from_chat"`, &tg.Message{}},
		// forward_date as the only old key, so the third removed key is checked strictly too.
		{"update", `{"update_id":1,"message":` + b48aMsgBase + `,"forward_date":4102444800,"forward_origin":` + b48aOriginUser + `}}`, `json: unknown field "forward_date"`, &tg.Update{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := api96Strict(t, []byte(tc.in), tc.v)
			require.Error(t, err)
			assert.EqualError(t, err, tc.want)
		})
	}
}

// T-b67-4 (control): the modern message still decodes strictly.
func TestB67_StrictModern(t *testing.T) {
	var m tg.Message
	require.NoError(t, api96Strict(t, []byte(b48aMsgForward), &m))
	require.NotNil(t, m.ForwardOrigin)
	assert.Equal(t, "user", m.ForwardOrigin.Type)
}

// T-b67-5: a message with only the old keys (saved before Bot API 7.0) gains no ForwardOrigin, and the old keys are
// not written back.
func TestB67_OldOnly(t *testing.T) {
	in := b48aMsgBase + `,"forward_from":{"id":5000000001,"is_bot":true,"first_name":"Bot"},"forward_date":4102444800}`
	var m tg.Message
	require.NoError(t, json.Unmarshal([]byte(in), &m))
	assert.Nil(t, m.ForwardOrigin)
	assert.JSONEq(t, b48aMsgBase+`}`, api102aMarshal(t, m))
}
