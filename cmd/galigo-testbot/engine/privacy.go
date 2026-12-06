package engine

import (
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strconv"
	"strings"

	"github.com/prilive-com/galigo/internal/scrub"
	"github.com/prilive-com/galigo/tg"
)

// ChatRef returns how a chat id may appear in reports, labels and logs. Under the Bot API id rule, a positive id is a
// user, or that user's private chat with the bot, so it is a user id and prints as "private". Every other chat
// (groups, supergroups, channels) has a negative id and keeps it as an int64, which JSON writes as a number (B-124).
func ChatRef(id int64) any {
	if id > 0 {
		return "private"
	}
	return id
}

// redactIDs returns text with each maximal run of ASCII digits 0-9 whose value, after its leading zeros, equals a
// positive id in ids replaced by "private", the word ChatRef prints for a user id (B-188). Everything else is copied.
// Ids <= 0 are ignored: a group id is not a user, and a non-positive TESTBOT_ADMINS entry is B-190's scope. Only
// plain ASCII decimal is matched (no other digit forms, no separators). A number in upstream text that happens to
// equal an id is replaced too; that over-redaction is accepted. "private" holds no digit, so a second pass changes
// nothing. In the getUserGifts error the first admin id already reads "[user]" (B-145); that earlier scrub matches a
// part of a number, so on that path the whole-number rule holds for the text after it.
func redactIDs(text string, ids []int64) string {
	if !slices.ContainsFunc(ids, func(id int64) bool { return id > 0 }) ||
		!strings.ContainsAny(text, "0123456789") {
		return text
	}
	var b strings.Builder
	b.Grow(len(text))
	for i := 0; i < len(text); {
		if !isDigit(text[i]) {
			b.WriteByte(text[i])
			i++
			continue
		}
		j := i
		for j < len(text) && isDigit(text[j]) {
			j++
		}
		run := text[i:j]
		if isPrivateID(strings.TrimLeft(run, "0"), ids) {
			b.WriteString("private")
		} else {
			b.WriteString(run)
		}
		i = j
	}
	return b.String()
}

// redactSecrets returns text with each configured id printed as "private" (redactIDs, B-188) and then every piece of
// the bot token replaced by "[REDACTED]" (scrub.TokenFromText, the B-71 rule; B-116). The ids go first, so a token
// piece never cuts an id. The token rule then sees the text after the ids became "private": a token byte that was
// covered only together with bytes of a replaced id can stay visible (at most 3 bytes on each side of "private"), and
// "private" itself can be partly replaced when a token piece matches it. With an empty token it is redactIDs.
func redactSecrets(text string, ids []int64, token tg.SecretToken) string {
	return scrub.TokenFromText(redactIDs(text, ids), token)
}

func isDigit(c byte) bool { return '0' <= c && c <= '9' }

// isPrivateID reports whether the digits (no leading zeros) are the decimal of a positive id in ids.
func isPrivateID(digits string, ids []int64) bool {
	if digits == "" || len(digits) > 19 {
		return false
	}
	v, err := strconv.ParseInt(digits, 10, 64)
	if err != nil || v <= 0 {
		return false
	}
	return slices.Contains(ids, v)
}

// redactEvidence returns a copy of v whose string leaves are redacted with redactSecrets: the ids (B-188), then the bot
// token (B-116). It walks string, map[string]any, []any, []string and []map[string]any; it builds new maps and slices
// and never changes v. A nil map or slice is returned as it is, so the report keeps null. Any other value (a number, a
// struct, a typed slice of structs, an error) is returned as it is and is not redacted.
func redactEvidence(v any, ids []int64, token tg.SecretToken) any {
	switch x := v.(type) {
	case string:
		return redactSecrets(x, ids, token)
	case map[string]any:
		if x == nil {
			return v
		}
		out := make(map[string]any, len(x))
		for k, e := range x {
			out[k] = redactEvidence(e, ids, token)
		}
		return out
	case []any:
		if x == nil {
			return v
		}
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = redactEvidence(e, ids, token)
		}
		return out
	case []string:
		if x == nil {
			return v
		}
		out := make([]string, len(x))
		for i, e := range x {
			out[i] = redactSecrets(e, ids, token)
		}
		return out
	case []map[string]any:
		if x == nil {
			return v
		}
		out := make([]map[string]any, len(x))
		for i, m := range x {
			out[i], _ = redactEvidence(m, ids, token).(map[string]any)
		}
		return out
	default:
		return v
	}
}

// redactAttr returns a slog ReplaceAttr hook that prints "private" in place of each positive id in ids (B-188) and
// "[REDACTED]" in place of each piece of the bot token (B-116), with redactSecrets. It copies ids. A string value is
// redacted; an error is printed as fmt's %+v (the text the text handler prints for an error that is not an
// encoding.TextAppender or TextMarshaler; a typed-nil error prints <nil>) and redacted; a value of a type
// redactEvidence walks is replaced by its redacted copy. Every other value (numbers, structs, typed slices, a
// map[string]string) is kept as it is.
func redactAttr(ids []int64, token tg.SecretToken) func(groups []string, a slog.Attr) slog.Attr {
	ids = slices.Clone(ids)
	return func(_ []string, a slog.Attr) slog.Attr {
		switch a.Value.Kind() {
		case slog.KindString:
			a.Value = slog.StringValue(redactSecrets(a.Value.String(), ids, token))
		case slog.KindAny:
			switch v := a.Value.Any().(type) {
			case error:
				a.Value = slog.StringValue(redactSecrets(fmt.Sprintf("%+v", v), ids, token))
			case map[string]any, []any, []string, []map[string]any:
				a.Value = slog.AnyValue(redactEvidence(v, ids, token))
			}
		}
		return a
	}
}

// NewLogger returns the testbot's text logger: slog's text handler at level, writing to w, whose ReplaceAttr hook
// prints "private" in place of each positive id in ids (B-188) and "[REDACTED]" in place of each piece of token
// (B-116). With no ids and an empty token it prints as the plain text handler, except that an error is always printed
// as fmt's %+v (see redactAttr). The hook acts only inside slog's built-in handlers; a custom handler must keep it.
func NewLogger(w io.Writer, level slog.Level, ids []int64, token tg.SecretToken) *slog.Logger {
	return slog.New(slog.NewTextHandler(w, &slog.HandlerOptions{Level: level, ReplaceAttr: redactAttr(ids, token)}))
}
