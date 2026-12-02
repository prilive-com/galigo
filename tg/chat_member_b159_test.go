package tg

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// B-159: a chat member with a status this library does not know decodes to *ChatMemberUnknown (TEST-PLAN §2.1).

// b159User is the user of the unknown-member rows; it has non-zero fields besides id and name.
const b159User = `{"id":7,"is_bot":true,"first_name":"a","last_name":"b","username":"u"}`

// b159U1 is the U1 input: an unknown status, a full user and an unknown field.
const b159U1 = `{"status":"future_status","user":` + b159User + `,"x":{"y":[1,2]}}`

// b159Unknown decodes in and requires a non-nil *ChatMemberUnknown.
func b159Unknown(t *testing.T, in string) *ChatMemberUnknown {
	t.Helper()
	m, err := UnmarshalChatMember([]byte(in))
	require.NoError(t, err)
	u, ok := m.(*ChatMemberUnknown)
	require.True(t, ok, "type %T", m)
	require.NotNil(t, u)
	return u
}

// b159Err decodes in and requires an error and an untyped nil result.
func b159Err(t *testing.T, in string) error {
	t.Helper()
	m, err := UnmarshalChatMember([]byte(in))
	require.Error(t, err)
	assert.True(t, m == nil, "the result is an untyped nil, got %T", m)
	return err
}

func TestB159_U1(t *testing.T) {
	u := b159Unknown(t, b159U1)
	assert.Equal(t, "future_status", u.Status())
	assert.Equal(t, "future_status", u.RawStatus)
	assert.Equal(t, &User{ID: 7, IsBot: true, FirstName: "a", LastName: "b", Username: "u"}, u.GetUser())
	assert.Equal(t, b159U1, string(u.Raw))
}

func TestB159_U2(t *testing.T) {
	in := `{"status":"z"}`
	u := b159Unknown(t, in)
	assert.Equal(t, "z", u.Status())
	assert.Nil(t, u.GetUser())
	assert.Equal(t, in, string(u.Raw))
}

func TestB159_U3(t *testing.T) {
	in := make([]byte, len(b159U1), len(b159U1)+16)
	copy(in, b159U1)
	m, err := UnmarshalChatMember(in)
	require.NoError(t, err)
	u, ok := m.(*ChatMemberUnknown)
	require.True(t, ok, "type %T", m)
	require.NotNil(t, u)
	for i := range in {
		in[i] = 'X'
	}
	in = append(in, "appended"...)
	assert.Len(t, in, len(b159U1)+len("appended"))
	assert.Equal(t, b159U1, string(u.Raw))
}

func TestB159_U4(t *testing.T) {
	for _, s := range []string{"Member", "KICKED"} {
		t.Run(s, func(t *testing.T) {
			u := b159Unknown(t, `{"status":"`+s+`"}`)
			assert.Equal(t, s, u.RawStatus)
			assert.Equal(t, s, u.Status())
		})
	}
}

func TestB159_U5(t *testing.T) {
	t.Run("STATUS_member", func(t *testing.T) {
		m, err := UnmarshalChatMember([]byte(`{"STATUS":"member"}`))
		require.NoError(t, err)
		assert.IsType(t, ChatMemberMember{}, m)
	})
	t.Run("Status_future", func(t *testing.T) {
		assert.Equal(t, "future", b159Unknown(t, `{"Status":"future"}`).RawStatus)
	})
}

func TestB159_U6(t *testing.T) {
	t.Run("member_then_future", func(t *testing.T) {
		assert.Equal(t, "future", b159Unknown(t, `{"status":"member","status":"future"}`).RawStatus)
	})
	t.Run("future_then_member", func(t *testing.T) {
		m, err := UnmarshalChatMember([]byte(`{"status":"future","status":"member"}`))
		require.NoError(t, err)
		assert.IsType(t, ChatMemberMember{}, m)
	})
}

func TestB159_U7(t *testing.T) {
	const unknown = `{"status":"future_status","user":` + b159User + `}`
	const member = `{"status":"member","user":{"id":8,"is_bot":false,"first_name":"c"}}`
	for _, key := range []string{"chat_member", "my_chat_member"} {
		for _, slot := range []string{"new", "old"} {
			t.Run(key+"_"+slot, func(t *testing.T) {
				oldM, newM := member, unknown
				if slot == "old" {
					oldM, newM = unknown, member
				}
				in := `{"update_id":1,"` + key + `":{"chat":{"id":1,"type":"private"},"from":{"id":1,"is_bot":false,"first_name":"a"},"date":1,` +
					`"old_chat_member":` + oldM + `,"new_chat_member":` + newM + `}}`
				var upd Update
				require.NoError(t, json.Unmarshal([]byte(in), &upd))
				cmu := upd.ChatMember
				if key == "my_chat_member" {
					assert.Nil(t, upd.ChatMember)
					cmu = upd.MyChatMember
				} else {
					assert.Nil(t, upd.MyChatMember)
				}
				require.NotNil(t, cmu)
				gotU, gotM := cmu.NewChatMember, cmu.OldChatMember
				if slot == "old" {
					gotU, gotM = cmu.OldChatMember, cmu.NewChatMember
				}
				u, ok := gotU.(*ChatMemberUnknown)
				require.True(t, ok, "type %T", gotU)
				require.NotNil(t, u)
				assert.Equal(t, "future_status", u.Status())
				require.NotNil(t, u.GetUser())
				assert.Equal(t, int64(7), u.GetUser().ID)
				mm, ok := gotM.(ChatMemberMember)
				require.True(t, ok, "type %T", gotM)
				require.NotNil(t, mm.GetUser())
				assert.Equal(t, int64(8), mm.GetUser().ID)
			})
		}
	}
}

func TestB159_U8(t *testing.T) {
	u := b159Unknown(t, b159U1)
	out, err := json.Marshal(u)
	require.NoError(t, err)
	assert.Equal(t, `{"user":{"id":7,"is_bot":true,"first_name":"a","last_name":"b","username":"u"},"status":"future_status"}`, string(out))
	assert.Contains(t, string(u.Raw), `"x"`)
}

func TestB159_U9(t *testing.T) {
	in := `{"status":"future_status","user":null}`
	u := b159Unknown(t, in)
	assert.Nil(t, u.GetUser())
	assert.Equal(t, in, string(u.Raw))
}

func TestB159_U10(t *testing.T) {
	for name, s := range map[string]string{"lead_space": " member", "trail_space": "member "} {
		t.Run(name, func(t *testing.T) {
			u := b159Unknown(t, `{"status":"`+s+`","user":`+b159User+`}`)
			assert.Equal(t, s, u.RawStatus)
		})
	}
}

func TestB159_U11(t *testing.T) {
	in := "{ \"status\" : \"future_status\" ,\n \"user\" : null }"
	u := b159Unknown(t, in)
	assert.Equal(t, in, string(u.Raw))
}

// b159U12 has whitespace before and after the object (A-T2-04, O-T2-06).
const b159U12 = " \n{\"status\":\"future_status\"}\t "

func TestB159_U12(t *testing.T) {
	u := b159Unknown(t, b159U12)
	assert.Equal(t, b159U12, string(u.Raw))
}

func TestB159_E1(t *testing.T) {
	rows := []struct{ name, in string }{
		{"empty", `{"status":""}`},
		{"null", `{"status":null}`},
		{"missing", `{}`},
		{"user_only", `{"user":{"id":1}}`},
		{"json_null", `null`},
		{"future_then_empty", `{"status":"future","status":""}`},
		{"empty_bad_user", `{"status":"","user":7}`},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			assert.Equal(t, `unknown chat member status: ""`, b159Err(t, r.in).Error())
		})
	}
	t.Run("future_then_null", func(t *testing.T) {
		assert.Equal(t, "future", b159Unknown(t, `{"status":"future","status":null}`).RawStatus)
	})
}

func TestB159_E2(t *testing.T) {
	rows := []struct{ name, in, text string }{
		{"number_user", `{"status":"zzz","user":7}`,
			`failed to unmarshal chat member ("zzz"): json: cannot unmarshal number into Go struct field ChatMemberUnknown.user of type tg.User`},
		{"bad_user_id", `{"status":"zzz","user":{"id":"x"}}`,
			`failed to unmarshal chat member ("zzz"): json: cannot unmarshal string into Go struct field ChatMemberUnknown.user.id of type int64`},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			err := b159Err(t, r.in)
			assert.Equal(t, r.text, err.Error())
			var ute *json.UnmarshalTypeError
			assert.True(t, errors.As(err, &ute), "%v", err)
		})
	}
}

func TestB159_E2q(t *testing.T) {
	err := b159Err(t, `{"status":"a\nb\u001b[31m","user":7}`)
	assert.Contains(t, err.Error(), `("a\nb\x1b[31m")`)
	for _, c := range []byte(err.Error()) {
		assert.GreaterOrEqual(t, c, byte(0x20), "control byte in %q", err.Error())
	}
}

func TestB159_E3(t *testing.T) {
	rows := []struct {
		name, in string
		syntax   bool
	}{
		{"invalid", `{invalid`, true},
		{"status_number", `{"status":7}`, false},
		{"array", `[]`, false},
		{"string", `"member"`, false},
		{"number", `7`, false},
		{"dup_number_then_member", `{"status":7,"status":"member"}`, false},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			err := b159Err(t, r.in)
			assert.True(t, strings.HasPrefix(err.Error(), "failed to probe chat member status: "), err.Error())
			if r.syntax {
				var se *json.SyntaxError
				assert.True(t, errors.As(err, &se), "%v", err)
			} else {
				var ute *json.UnmarshalTypeError
				assert.True(t, errors.As(err, &ute), "%v", err)
			}
		})
	}
	t.Run("known_bad_user", func(t *testing.T) {
		err := b159Err(t, `{"status":"member","user":7}`)
		assert.Equal(t, `failed to unmarshal chat member (member): json: cannot unmarshal number into Go struct field ChatMemberMember.user of type tg.User`, err.Error())
		var ute *json.UnmarshalTypeError
		assert.True(t, errors.As(err, &ute), "%v", err)
	})
}

// b159Known is the K1 input of each known status: user id 9 and one non-zero field.
var b159Known = []struct{ name, in string }{
	{"creator", `{"status":"creator","user":{"id":9},"custom_title":"t"}`},
	{"administrator", `{"status":"administrator","user":{"id":9},"can_manage_chat":true}`},
	{"member", `{"status":"member","user":{"id":9},"until_date":1700000001}`},
	{"restricted", `{"status":"restricted","user":{"id":9},"until_date":1700000002}`},
	{"left", `{"status":"left","user":{"id":9}}`},
	{"kicked", `{"status":"kicked","user":{"id":9},"until_date":1700000000}`},
}

func TestB159_K1(t *testing.T) {
	for _, r := range b159Known {
		t.Run(r.name, func(t *testing.T) {
			m, err := UnmarshalChatMember([]byte(r.in))
			require.NoError(t, err)
			_, unknown := m.(*ChatMemberUnknown)
			assert.False(t, unknown)
			// The concrete value type is checked before any method call, so a nil or a typed nil fails the row (O-C1-02).
			switch v := m.(type) {
			case ChatMemberOwner:
				assert.Equal(t, "t", v.CustomTitle)
			case ChatMemberAdministrator:
				assert.True(t, v.CanManageChat)
			case ChatMemberMember:
				assert.Equal(t, int64(1700000001), v.UntilDate)
			case ChatMemberRestricted:
				assert.Equal(t, int64(1700000002), v.UntilDate)
			case ChatMemberLeft:
			case ChatMemberBanned:
				assert.Equal(t, int64(1700000000), v.UntilDate)
			default:
				t.Fatalf("type %T", m)
			}
			require.NotNil(t, m.GetUser())
			assert.Equal(t, int64(9), m.GetUser().ID)
			assert.Equal(t, r.name, m.Status())
		})
	}
	t.Run("kicked_bad_until", func(t *testing.T) {
		err := b159Err(t, `{"status":"kicked","user":{"id":9},"until_date":"x"}`)
		assert.True(t, strings.HasPrefix(err.Error(), "failed to unmarshal chat member (kicked): "), err.Error())
	})
}

func TestB159_C1(t *testing.T) {
	ia, err := UnmarshalChatMember([]byte(b159U1))
	require.NoError(t, err)
	ib, err := UnmarshalChatMember([]byte(b159U1))
	require.NoError(t, err)
	require.True(t, ia != nil && ib != nil, "nil member")
	ic := ia // a copy of the same interface value: == compares the dynamic values
	assert.NotPanics(t, func() {
		assert.True(t, ia == ic)
		assert.False(t, ia == ib)
		assert.Equal(t, 1, map[ChatMember]int{ia: 1}[ia])
		x := ChatMemberUpdated{Date: 1, NewChatMember: ia}
		y := ChatMemberUpdated{Date: 1, NewChatMember: ia}
		z := ChatMemberUpdated{Date: 1, NewChatMember: ib}
		assert.True(t, x == y)
		assert.False(t, x == z)
	})
	assert.True(t, reflect.TypeOf(ia).Comparable())
}

func TestB159_H1(t *testing.T) {
	for _, in := range []string{b159U1, `{"status":"Member"}`} {
		m, err := UnmarshalChatMember([]byte(in))
		require.NoError(t, err)
		require.IsType(t, &ChatMemberUnknown{}, m)
		assert.False(t, IsOwner(m), in)
		assert.False(t, IsAdmin(m), in)
		assert.False(t, IsMember(m), in)
		assert.False(t, IsRestricted(m), in)
		assert.False(t, IsBanned(m), in)
		assert.False(t, HasLeft(m), in)
	}
}

func TestB159_I2(t *testing.T) {
	val, ptr := reflect.TypeFor[ChatMemberUnknown](), reflect.TypeFor[*ChatMemberUnknown]()
	for name, iface := range map[string]reflect.Type{
		"ChatMember": reflect.TypeFor[ChatMember](),
		"Status":     reflect.TypeFor[interface{ Status() string }](),
		"chatMember": reflect.TypeFor[interface{ chatMember() }](),
	} {
		assert.False(t, val.Implements(iface), "the value type must not implement %s", name)
		assert.True(t, ptr.Implements(iface), "the pointer must implement %s", name)
	}
	// Field types and JSON tags (C2-03): status is a required key, so its tag has no omitempty.
	for name, want := range map[string]struct {
		typ reflect.Type
		tag string
	}{"Raw": {reflect.TypeFor[json.RawMessage](), "-"}, "RawStatus": {reflect.TypeFor[string](), "status"}} {
		f, ok := val.FieldByName(name)
		if assert.True(t, ok, "field %s", name) {
			assert.Equal(t, want.typ, f.Type, "field %s", name)
			assert.Equal(t, want.tag, f.Tag.Get("json"), "json tag of field %s", name)
		}
	}
}

// I1: a build check, not a mutation row.
var _ ChatMember = (*ChatMemberUnknown)(nil)

// b159Words is the six statuses with their own types. Each returns the value its type decodes to, so F1 compares
// the exact type and fields (O-T3-08).
var b159Words = map[string]func([]byte) (ChatMember, error){
	"creator":       b159Decode[ChatMemberOwner],
	"administrator": b159Decode[ChatMemberAdministrator],
	"member":        b159Decode[ChatMemberMember],
	"restricted":    b159Decode[ChatMemberRestricted],
	"left":          b159Decode[ChatMemberLeft],
	"kicked":        b159Decode[ChatMemberBanned],
}

// b159Decode decodes d into a T with encoding/json.
func b159Decode[T ChatMember](d []byte) (ChatMember, error) {
	var v T
	err := json.Unmarshal(d, &v)
	return v, err
}

// FuzzUnmarshalChatMember checks the outcome of UnmarshalChatMember against an outcome the target computes itself
// with encoding/json (F1). It never writes to data (testing.F: the target must not modify the engine's data).
func FuzzUnmarshalChatMember(f *testing.F) {
	for _, s := range []string{
		b159U1, `{"status":"z"}`, `{"status":"Member"}`, `{"status":"KICKED"}`, `{"STATUS":"member"}`,
		`{"Status":"future"}`, `{"status":"member","status":"future"}`, `{"status":"future","status":"member"}`,
		`{"status":"future_status","user":null}`, `{"status":" member","user":` + b159User + `}`,
		`{"status":"member ","user":` + b159User + `}`, "{ \"status\" : \"future_status\" ,\n \"user\" : null }",
		`{"status":""}`, `{"status":null}`, `{}`, `{"user":{"id":1}}`, `null`, `{"status":"future","status":""}`,
		`{"status":"future","status":null}`, `{"status":"zzz","user":7}`, `{"status":"zzz","user":{"id":"x"}}`,
		`{"status":"a\nb\u001b[31m","user":7}`, `{invalid`, `{"status":7}`, `[]`, `"member"`, `7`,
		`{"status":7,"status":"member"}`, `{"status":"member","user":7}`,
		`{"status":"kicked","user":{"id":9},"until_date":"x"}`,
		`{"status":"future_status","user":{"id":7},"USER":{"first_name":"a","language_code":"en"}}`, b159U12,
	} {
		f.Add([]byte(s))
	}
	for _, r := range b159Known {
		f.Add([]byte(r.in))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		in := append([]byte(nil), data...)
		m, err := UnmarshalChatMember(in)

		var probe struct {
			Status string `json:"status"`
		}
		var user struct {
			User *User `json:"user"`
		}
		var wantErr bool
		var wantKnown ChatMember
		perr := json.Unmarshal(data, &probe)
		switch decode, known := b159Words[probe.Status]; {
		case perr != nil, probe.Status == "":
			wantErr = true
		case known:
			var kerr error
			wantKnown, kerr = decode(data)
			wantErr = kerr != nil
		default:
			wantErr = json.Unmarshal(data, &user) != nil
		}

		if wantErr {
			if err == nil || m != nil {
				t.Fatalf("want an error and an untyped nil, got %T, %v", m, err)
			}
			return
		}
		if err != nil || m == nil {
			t.Fatalf("want a member and no error, got %T, %v", m, err)
		}
		if wantKnown != nil {
			if !reflect.DeepEqual(m, wantKnown) {
				t.Fatalf("want %T %+v, got %T %+v", wantKnown, wantKnown, m, m)
			}
			return
		}
		u, ok := m.(*ChatMemberUnknown)
		if !ok || u == nil {
			t.Fatalf("want *ChatMemberUnknown, got %T", m)
		}
		if !reflect.DeepEqual(u.GetUser(), user.User) {
			t.Fatalf("user %+v, want %+v", u.GetUser(), user.User)
		}
		if u.Status() != probe.Status || u.RawStatus != probe.Status {
			t.Fatalf("status %q / %q, want %q", u.Status(), u.RawStatus, probe.Status)
		}
		if string(u.Raw) != string(data) {
			t.Fatalf("Raw %q, want %q", u.Raw, data)
		}
		for i := range in {
			in[i] ^= 0xff
		}
		if string(u.Raw) != string(data) {
			t.Fatalf("Raw shares the input array: %q", u.Raw)
		}
	})
}
