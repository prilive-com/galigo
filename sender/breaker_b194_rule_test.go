package sender

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// B-194: the rule that decides whether an I/O error is the caller's own end. callerEnded is true only when the
// caller's context has ended and the error's tree holds the caller's own value (its ctx.Err() or its cause), compared
// with ==, not through an Is method. holdsErr is that tree walk; a panic while comparing is no match.

// b194IsOnly matches target only through its Is method; it is never == to it.
type b194IsOnly struct{ target error }

func (e b194IsOnly) Error() string        { return "b194 is-only" }
func (e b194IsOnly) Is(target error) bool { return target == e.target } //nolint:errorlint // identity on purpose

// b194RuleCall runs f and turns a panic into a test error.
func b194RuleCall(t *testing.T, f func() bool) (got bool) {
	t.Helper()
	defer func() {
		if p := recover(); p != nil {
			t.Errorf("panic: %v", p)
			got = false
		}
	}()
	return f()
}

func TestB194HoldsErr(t *testing.T) {
	target := errors.New("b194 target")
	other := errors.New("b194 other")
	uncomparable := b194Uncomparable{v: []string{"x"}}
	rows := []struct {
		name   string
		err    error
		target error
		want   bool
	}{
		{"depth0", target, target, true},
		{"depth1", fmt.Errorf("a: %w", target), target, true},
		{"depth3", fmt.Errorf("a: %w", fmt.Errorf("b: %w", fmt.Errorf("c: %w", target))), target, true},
		{"join-second-branch", errors.Join(other, fmt.Errorf("w: %w", target)), target, true},
		{"join-first-only-other", fmt.Errorf("x: %w", errors.Join(other, errors.New("y"))), target, false},
		{"is-only", fmt.Errorf("a: %w", b194IsOnly{target: target}), target, false},
		{"absent", fmt.Errorf("a: %w", other), target, false},
		{"nil-err", nil, target, false},
		{"uncomparable-target-other-type", fmt.Errorf("a: %w", other), uncomparable, false},
		{"uncomparable-same-type-node", fmt.Errorf("a: %w", b194Uncomparable{v: []string{"x"}}), uncomparable, false},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			assert.Equal(t, row.want, b194RuleCall(t, func() bool { return holdsErr(row.err, row.target) }))
		})
	}
}

func TestB194CallerEndedRule(t *testing.T) {
	custom := errors.New("b194 custom")
	distinct := errors.New("b194 distinct")
	uncomparable := b194Uncomparable{v: []string{"x"}}
	ended := func(cause error) context.Context {
		ctx, cancel := context.WithCancelCause(context.Background())
		cancel(cause)
		return ctx
	}
	pastDeadline := func(cause error) context.Context {
		ctx, cancel := context.WithDeadlineCause(context.Background(), time.Now().Add(-time.Second), cause)
		t.Cleanup(cancel)
		return ctx
	}
	rows := []struct {
		name string
		ctx  context.Context
		raw  error
		want bool
	}{
		{"live", context.Background(), fmt.Errorf("a: %w", context.Canceled), false},
		{"canceled-holds-err", ended(nil), fmt.Errorf("Post: %w", context.Canceled), true},
		{"a-holds-err-cause-differs", ended(custom), fmt.Errorf("Post: %w", context.Canceled), true},
		{"b-holds-cause-only", ended(custom), fmt.Errorf("Post: %w", custom), true},
		{"sentinel-cause-held", ended(context.DeadlineExceeded), fmt.Errorf("Post: %w", context.DeadlineExceeded), true},
		{"other-error", ended(custom), fmt.Errorf("Post: %w", distinct), false},
		{"cause-is-only", ended(custom), fmt.Errorf("Post: %w", b194IsOnly{target: custom}), false},
		{"c-uncomparable-same-type-node", ended(uncomparable), fmt.Errorf("Post: %w", b194Uncomparable{v: []string{"x"}}),
			false},
		{"d-past-deadline-is-only-timeout", pastDeadline(distinct),
			fmt.Errorf("Post: %w", b194IsOnly{target: context.DeadlineExceeded}), false},
		{"past-deadline-holds-err", pastDeadline(distinct), fmt.Errorf("Post: %w", context.DeadlineExceeded), true},
		{"past-deadline-holds-cause", pastDeadline(distinct), fmt.Errorf("Post: %w", distinct), true},
		{"joined-cause", ended(custom), errors.Join(distinct, fmt.Errorf("w: %w", custom)), true},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			assert.Equal(t, row.want, b194RuleCall(t, func() bool { return callerEnded(row.ctx, row.raw) }))
		})
	}
}
