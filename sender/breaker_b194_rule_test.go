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

// b194RuleCall runs f in its own goroutine and turns a panic, or no result within b194Wait (a walk that never ends),
// into a test error.
func b194RuleCall(t *testing.T, f func() bool) bool {
	t.Helper()
	type result struct {
		got      bool
		panicked any
	}
	done := make(chan result, 1)
	go func() {
		var r result
		defer func() {
			r.panicked = recover()
			done <- r
		}()
		r.got = f()
	}()
	select {
	case r := <-done:
		if r.panicked != nil {
			t.Errorf("panic: %v", r.panicked)
			return false
		}
		return r.got
	case <-time.After(b194Wait):
		t.Errorf("no result within %v: the walk does not end", b194Wait)
		return false
	}
}

// b194Loop is an error whose Unwrap returns itself: a walk that goes below it never ends.
type b194Loop struct{}

func (e *b194Loop) Error() string { return "b194 loop" }
func (e *b194Loop) Unwrap() error { return e }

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
	loopCause := errors.Join(errors.New("b194 first"), &b194Loop{})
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
		// c1 (O-C1-01): the cause holds a branch that never ends; the walk stops at the cause itself, above that branch.
		{"cause-above-a-loop", ended(loopCause), fmt.Errorf("Post: %w", loopCause), true},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			assert.Equal(t, row.want, b194RuleCall(t, func() bool { return callerEnded(row.ctx, row.raw) }))
		})
	}
}
