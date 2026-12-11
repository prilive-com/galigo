package sender

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"sync/atomic"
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

// b194PanicUnwrap is an error whose Unwrap panics (a nil pointer), like a wrapper with a nil field.
type b194PanicUnwrap struct{ inner *error }

func (e b194PanicUnwrap) Error() string { return "b194 panic unwrap" }
func (e b194PanicUnwrap) Unwrap() error { return *e.inner }

// b194Block is an error whose Unwrap blocks until release is closed.
type b194Block struct{ release chan struct{} }

func (e b194Block) Error() string { return "b194 block" }
func (e b194Block) Unwrap() error { <-e.release; return nil }

// b194NilWrap is an error whose Unwrap returns nil: it has no child.
type b194NilWrap struct{}

func (b194NilWrap) Error() string { return "b194 nil wrap" }
func (b194NilWrap) Unwrap() error { return nil }

// b194Chain returns a chain of n errors whose last error is target.
func b194Chain(n int, target error) error {
	err := target
	for range n - 1 {
		err = fmt.Errorf("w: %w", err)
	}
	return err
}

// b194UncWrap cannot be compared with == (a slice field) and wraps inner.
type b194UncWrap struct {
	v     []string
	inner error
}

func (e b194UncWrap) Error() string { return "b194 uncomparable wrapper" }
func (e b194UncWrap) Unwrap() error { return e.inner }

// b194LateCtx is a context whose Err returns nil on its first call and context.Canceled after it: a cancel that
// lands between two reads. It is not a cancelCtx, so context.Cause calls its Err again.
type b194LateCtx struct {
	context.Context
	reads atomic.Int32
}

func (c *b194LateCtx) Err() error {
	if c.reads.Add(1) == 1 {
		return nil
	}
	return context.Canceled
}

func TestB194HoldsErr(t *testing.T) {
	target := errors.New("b194 target")
	other := errors.New("b194 other")
	uncomparable := b194Uncomparable{v: []string{"x"}}
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	nilWraps := make([]error, 500)
	for i := range nilWraps {
		nilWraps[i] = b194NilWrap{}
	}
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
		// c2 (O-C2-01): an earlier branch never ends; the walk still reaches the target in a later branch.
		{"cause-after-a-loop", errors.Join(other, &b194Loop{}, target), target, true},
		{"loop-no-match", &b194Loop{}, target, false},
		// c2: the target sits below a branch that comes before a loop.
		{"cause-below-before-a-loop", errors.Join(other, fmt.Errorf("w: %w", target), &b194Loop{}), target, true},
		// c2 (O-C2-02): an earlier branch's Unwrap panics; its siblings are still walked.
		{"panic-sibling", errors.Join(other, b194PanicUnwrap{}, fmt.Errorf("w: %w", target)), target, true},
		// c3: the target sits one level below a loop that comes first.
		{"cause-below-after-a-loop", errors.Join(&b194Loop{}, fmt.Errorf("w: %w", target)), target, true},
		// c3 (O-C3-02): the target is found with its siblings, before the blocking sibling is unwrapped.
		{"blocking-sibling", errors.Join(other, b194Block{release: release}, target), target, true},
		// c3 (O-C3-03): nil children are not counted: 1000 errors that are not nil, the target last.
		{"nil-children-not-counted", errors.Join(append(nilWraps, b194Chain(499, target))...), target, true},
		// c3 (A-C3-03): at most errWalkLimit (1000) errors are compared.
		{"limit-1000", b194Chain(1000, target), target, true},
		{"limit-1001", b194Chain(1001, target), target, false},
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
		// c2 (A-C2-02): comparing the node with the cause panics (same type, a slice field); that one compare is no
		// match, and the walk goes on to the caller's ctx.Err() below the node.
		{"uncomparable-before-the-end", ended(b194UncWrap{v: []string{"1"}}),
			fmt.Errorf("Post: %w", b194UncWrap{v: []string{"2"}, inner: context.Canceled}), true},
		// c2 (O-C2-04): the first ctx.Err() read is nil, a later one is not: the caller had not ended at the read.
		{"late-cancel", &b194LateCtx{Context: context.Background()}, fmt.Errorf("Post: %w", context.Canceled), false},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			assert.Equal(t, row.want, b194RuleCall(t, func() bool { return callerEnded(row.ctx, row.raw) }))
		})
	}
}

func TestB194WalkMemory(t *testing.T) {
	// c3 (O-C3-01, A-C3-02): a very wide error tree is not copied into the walk's queue: the queue holds at most
	// errWalkLimit errors.
	wide := make([]error, 1<<20)
	for i := range wide {
		wide[i] = b194NilWrap{}
	}
	err := errors.Join(wide...)
	target := errors.New("b194 target")
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	got := holdsErr(err, target)
	runtime.ReadMemStats(&after)
	assert.False(t, got)
	assert.Less(t, after.TotalAlloc-before.TotalAlloc, uint64(1<<20), "bytes allocated by the walk")
}
