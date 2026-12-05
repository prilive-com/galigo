package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/prilive-com/galigo/tg"
)

// B-188 (TEST-PLAN rev t3a §1, §5): the runner prints "private" in place of a configured or run-time id in the error
// and evidence text it stores and logs, and returns the original error.

// b188Runner is the §1 harness: b30Runner, then a plain text logger (only the runner's own redaction acts), then the
// run-time ids, all after NewRunner.
func b188Runner(f *b30Fake, cfg RunnerConfig) (*Runner, *Runtime, *bytes.Buffer) {
	r, rt := b30Runner(f, cfg)
	buf := &bytes.Buffer{}
	r.logger = slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	rt.ChatID = b188GC
	rt.AdminUserID = b188A1
	rt.TestUserID = b188TU
	return r, rt, buf
}

func b188Cfg() RunnerConfig { return RunnerConfig{UserIDs: []int64{b188A1, b188A2}, MaxMessages: 100} }

// b188Step returns its result and error; calls counts the calls.
type b188Step struct {
	name  string
	res   *StepResult
	errs  []error // one per call; the last one repeats
	calls int
}

func (s *b188Step) Name() string { return s.name }
func (s *b188Step) Execute(_ context.Context, _ *Runtime) (*StepResult, error) {
	s.calls++
	var err error
	if len(s.errs) > 0 {
		err = s.errs[min(s.calls, len(s.errs))-1]
	}
	res := s.res
	if res != nil {
		c := *res
		res = &c
	}
	return res, err
}

func b188ErrStep(err error) *b188Step { return &b188Step{name: "b188-err", errs: []error{err}} }

func b188Scn(steps ...Step) Scenario {
	return &BaseScenario{ScenarioName: "b188", ScenarioSteps: steps, ScenarioTimeout: 10 * time.Second}
}

// b188Common: noID on every decoded log value and on every string of the marshalled result.
func b188Common(t *testing.T, row string, res any, log string, ids []b188ID) {
	t.Helper()
	b188LogNoID(t, row, log, ids)
	raw, err := json.Marshal(res)
	require.NoError(t, err, "[b188:%s:fixture] marshal", row)
	var v any
	require.NoError(t, json.Unmarshal(raw, &v), "[b188:%s:fixture] unmarshal", row)
	var walk func(path string, v any)
	walk = func(path string, v any) {
		switch x := v.(type) {
		case string:
			b188NoIDs(t, row, "result "+path, x, ids)
		case map[string]any:
			for k, e := range x {
				walk(path+"."+k, e)
			}
		case []any:
			for i, e := range x {
				walk(fmt.Sprintf("%s[%d]", path, i), e)
			}
		}
	}
	walk("$", v)
}

// b188LogValue returns the decoded value of key in the first record with message msg.
func b188LogValue(t *testing.T, row, log, msg, key string) string {
	t.Helper()
	for _, rec := range b188ParseLog(t, row, log) {
		if rec.get("msg") == msg {
			return rec.get(key)
		}
	}
	t.Fatalf("[b188:%s:fixture] no %q record in the log", row, msg)
	return ""
}

// b188ErrorFields checks §5's "error fields": StepResult.Error = e, ScenarioResult.Error = step "b188-err" failed: + e,
// the step failed log value = e.
func b188ErrorFields(t *testing.T, row string, res *ScenarioResult, log, e string) {
	t.Helper()
	require.NotEmpty(t, res.Steps, "[b188:%s:fixture] a step ran", row)
	assert.Equal(t, e, res.Steps[0].Error, "[b188:%s] StepResult.Error", row)
	assert.Equal(t, `step "b188-err" failed: `+e, res.Error, "[b188:%s] ScenarioResult.Error", row)
	assert.Equal(t, e, b188LogValue(t, row, log, "step failed", "error"), "[b188:%s] step failed log", row)
}

// b188GiftFake answers GetUniqueGift with a fixed error.
type b188GiftFake struct {
	*b30Fake
	err error
}

func (f *b188GiftFake) GetUniqueGift(context.Context, string) (*tg.UniqueGift, error) {
	return nil, f.err
}

// §5.
func TestB188_RunnerRedact(t *testing.T) {
	ctx := context.Background()
	simple := func(row string, err error, e string) {
		t.Run(row, func(t *testing.T) {
			r, _, buf := b188Runner(newB30Fake(), b188Cfg())
			res := r.Run(ctx, b188Scn(b188ErrStep(err)))
			b188ErrorFields(t, row, res, buf.String(), e)
			b188Common(t, row, res, buf.String(), b188DefaultIDs)
		})
	}
	simple("step-error", errors.New("Bad Request: user 7300000002 not found"), "Bad Request: user private not found")

	t.Run("skip", func(t *testing.T) {
		r, _, buf := b188Runner(newB30Fake(), b188Cfg())
		res := r.Run(ctx, b188Scn(b188ErrStep(Skip("no access for 7300000004"))))
		const want = "skipped: no access for private"
		assert.Equal(t, want, res.SkipReason, "[b188:skip] SkipReason")
		assert.Equal(t, want, b188LogValue(t, "skip", buf.String(), "scenario skipped", "reason"), "[b188:skip] scenario skipped log")
		assert.Equal(t, want, b188LogValue(t, "skip", buf.String(), "step failed", "error"), "[b188:skip] step failed log")
		b188Common(t, "skip", res, buf.String(), b188DefaultIDs)
	})

	evRow := func(row string, ev any, err error, check func(t *testing.T, got any)) {
		t.Run(row, func(t *testing.T) {
			r, _, buf := b188Runner(newB30Fake(), b188Cfg())
			st := &b188Step{name: "b188-ev", res: &StepResult{StepName: "b188-ev", Evidence: ev}}
			if err != nil {
				st.errs = []error{err}
			}
			res := r.Run(ctx, b188Scn(st))
			require.NotEmpty(t, res.Steps, "[b188:%s:fixture] a step ran", row)
			check(t, res.Steps[0].Evidence)
			b188Common(t, row, res, buf.String(), b188DefaultIDs)
		})
	}
	descIs := func(row, want string) func(t *testing.T, got any) {
		return func(t *testing.T, got any) {
			m, ok := got.(map[string]any)
			require.True(t, ok, "[b188:%s:fixture] evidence is a map", row)
			assert.Equal(t, want, m["description"], "[b188:%s] description", row)
		}
	}
	evRow("evidence", map[string]any{"description": "user 7300000001", "error_code": 400}, nil, func(t *testing.T, got any) {
		descIs("evidence", "user private")(t, got)
		m, _ := got.(map[string]any)
		assert.Equal(t, 400, m["error_code"], "[b188:evidence] error_code kept as int")
	})
	evRow("evidence-runtime", map[string]any{"description": "user 7300000004"}, nil, descIs("evidence-runtime", "user private"))
	evRow("evidence-on-error", map[string]any{"description": "x 7300000004"}, errors.New("e"), descIs("evidence-on-error", "x private"))
	evRow("evidence-strings", []string{"x 7300000001"}, nil, func(t *testing.T, got any) {
		assert.Equal(t, []string{"x private"}, got, "[b188:evidence-strings] stored evidence")
	})

	cleanupRow := func(row string, id int64) {
		t.Run(row, func(t *testing.T) {
			f := newB30Fake()
			f.always[fmt.Sprintf("msg:%d/7", b188GC)] = fmt.Errorf("Bad Request: user %d", id)
			r, _, buf := b188Runner(f, b188Cfg())
			res := r.Run(ctx, b188Scn(&b30Track{ids: []int{7}}, b188ErrStep(errors.New("boom"))))
			const line = "message -1007300000005/7: Bad Request: user private"
			cl := lastStep(res)
			require.Equal(t, "cleanup after stop", cl.StepName, "[b188:%s:fixture] the cleanup step", row)
			assert.Equal(t, line, cl.Error, "[b188:%s] cleanup step Error", row)
			ev, ok := cl.Evidence.(map[string]any)
			require.True(t, ok, "[b188:%s:fixture] cleanup evidence is a map", row)
			assert.Equal(t, []string{line}, ev["failed"], "[b188:%s] cleanup evidence failed", row)
			assert.Equal(t, `step "b188-err" failed: boom; cleanup after stop: `+line, res.Error, "[b188:%s] ScenarioResult.Error", row)
			assert.Equal(t, "map[deleted_count:0 failed:["+line+"]]",
				b188LogValue(t, row, buf.String(), "cleanup after stop failed", "evidence"), "[b188:%s] cleanup log evidence", row)
			b188Common(t, row, res, buf.String(), b188DefaultIDs)
		})
	}
	cleanupRow("stop-cleanup", b188A2)
	cleanupRow("stop-cleanup-runtime", b188TU)

	t.Run("private-chat", func(t *testing.T) {
		r, rt, buf := b188Runner(newB30Fake(), b188Cfg())
		rt.ChatID = b188PC
		res := r.Run(ctx, b188Scn(b188ErrStep(errors.New("chat 7300000003 gone"))))
		b188ErrorFields(t, "private-chat", res, buf.String(), "chat private gone")
		b188Common(t, "private-chat", res, buf.String(), b188DefaultIDs)
	})
	simple("config-only", errors.New("user 7300000002"), "user private")
	t.Run("nil-userids", func(t *testing.T) {
		r, _, buf := b188Runner(newB30Fake(), RunnerConfig{MaxMessages: 100})
		res := r.Run(ctx, b188Scn(b188ErrStep(errors.New("user 7300000001"))))
		b188ErrorFields(t, "nil-userids", res, buf.String(), "user private")
		b188Common(t, "nil-userids", res, buf.String(), b188DefaultIDs)
	})
	t.Run("userids-copied", func(t *testing.T) {
		s := []int64{b188A2}
		r, _, buf := b188Runner(newB30Fake(), RunnerConfig{UserIDs: s, MaxMessages: 100})
		s[0] = 7300000099
		res1 := r.Run(ctx, b188Scn(b188ErrStep(errors.New("user 7300000002"))))
		require.NotEmpty(t, res1.Steps, "[b188:userids-copied:fixture] a step ran")
		assert.Equal(t, "user private", res1.Steps[0].Error, "[b188:userids-copied] the id given at NewRunner")
		res2 := r.Run(ctx, b188Scn(b188ErrStep(errors.New("user 7300000099"))))
		require.NotEmpty(t, res2.Steps, "[b188:userids-copied:fixture] a step ran")
		assert.Equal(t, "user 7300000099", res2.Steps[0].Error, "[b188:userids-copied] the caller's later value")
		b188Common(t, "userids-copied", []*ScenarioResult{res1, res2}, buf.String(), b188DefaultIDs)
	})
	t.Run("net-error", func(t *testing.T) {
		ue := &url.Error{Op: "Post", URL: "http://127.0.0.1:1/b188?chat_id=7300000002", Err: errors.New("connection refused")}
		r, _, buf := b188Runner(newB30Fake(), b188Cfg())
		res := r.Run(ctx, b188Scn(b188ErrStep(ue)))
		b188ErrorFields(t, "net-error", res, buf.String(), `Post "http://127.0.0.1:1/b188?chat_id=private": connection refused`)
		_, err := r.runStepWithRetry(ctx, b188ErrStep(ue))
		assert.Same(t, ue, err, "[b188:net-error] the error returned up is the original *url.Error")
		b188Common(t, "net-error", res, buf.String(), b188DefaultIDs)
	})
	t.Run("runtime-change", func(t *testing.T) {
		r, rt, buf := b188Runner(newB30Fake(), b188Cfg())
		resA := r.Run(ctx, b188Scn(b188ErrStep(errors.New("user 7300000004"))))
		require.NotEmpty(t, resA.Steps, "[b188:runtime-change:fixture] a step ran")
		assert.Equal(t, "user private", resA.Steps[0].Error, "[b188:runtime-change] scenario A")
		rt.TestUserID = 7300000006
		resB := r.Run(ctx, b188Scn(b188ErrStep(errors.New("old 7300000004 new 7300000006"))))
		require.NotEmpty(t, resB.Steps, "[b188:runtime-change:fixture] a step ran")
		assert.Equal(t, "old 7300000004 new private", resB.Steps[0].Error, "[b188:runtime-change] scenario B")
		b188Common(t, "runtime-change", []*ScenarioResult{resA, resB}, buf.String(),
			[]b188ID{{"a1", "7300000001"}, {"a2", "7300000002"}, {"pc", "7300000003"}, {"tu2", "7300000006"}})
	})
	t.Run("retry-429", func(t *testing.T) {
		orig := &tg.APIError{Code: 429, Method: "b188m", Description: "Too Many Requests: 7300000002", RetryAfter: time.Millisecond}
		st := &b188Step{name: "b188-err", errs: []error{orig, nil}}
		cfg := b188Cfg()
		cfg.RetryOn429, cfg.Max429Retries = true, 1
		r, _, buf := b188Runner(newB30Fake(), cfg)
		res := r.Run(ctx, b188Scn(st))
		require.Equal(t, 2, st.calls, "[b188:retry-429:fixture] the step ran twice")
		require.True(t, res.Success, "[b188:retry-429:fixture] the scenario passes")
		assert.Equal(t, "Too Many Requests: 7300000002", orig.Description, "[b188:retry-429] no in-place edit")
		assert.Equal(t, "galigo: b188m failed: Too Many Requests: private (code=429, retry_after=1ms)",
			b188LogValue(t, "retry-429", buf.String(), "step failed", "error"), "[b188:retry-429] first attempt's log")
		b188Common(t, "retry-429", res, buf.String(), b188DefaultIDs)
	})
	t.Run("typed-kept", func(t *testing.T) {
		orig := fmt.Errorf("x: %w", &tg.APIError{Code: 400, Method: "b188m", Description: "d 7300000001"})
		r, _, buf := b188Runner(newB30Fake(), b188Cfg())
		sr, err := r.runStepWithRetry(ctx, b188ErrStep(orig))
		assert.Same(t, orig, err, "[b188:typed-kept] the returned error is the original")
		var apiErr *tg.APIError
		if assert.True(t, errors.As(err, &apiErr), "[b188:typed-kept] errors.As reaches *tg.APIError") {
			assert.Equal(t, "d 7300000001", apiErr.Description, "[b188:typed-kept] the original description")
		}
		require.NotNil(t, sr, "[b188:typed-kept:fixture] a step result")
		assert.Equal(t, "x: galigo: b188m failed: d private (code=400)", sr.Error, "[b188:typed-kept] stored StepResult.Error")
		b188Common(t, "typed-kept", sr, buf.String(), b188DefaultIDs)
	})
	fmtRow := func(row string, e *b188Fmt, step, scenario, log string) {
		t.Run(row, func(t *testing.T) {
			r, _, buf := b188Runner(newB30Fake(), b188Cfg())
			res := r.Run(ctx, b188Scn(b188ErrStep(e)))
			require.NotEmpty(t, res.Steps, "[b188:%s:fixture] a step ran", row)
			assert.Equal(t, step, res.Steps[0].Error, "[b188:%s] StepResult.Error", row)
			assert.Equal(t, scenario, res.Error, "[b188:%s] ScenarioResult.Error", row)
			assert.Equal(t, log, b188LogValue(t, row, buf.String(), "step failed", "error"), "[b188:%s] step failed log", row)
			b188Common(t, row, res, buf.String(), b188DefaultIDs)
		})
	}
	fmtRow("formatter-fields", &b188Fmt{short: "short", plain: "plain 7300000004", detail: "detail 7300000004", str: "str 7300000004"},
		"short", `step "b188-err" failed: plain private`, "detail private")
	fmtRow("formatter-error-id", &b188Fmt{short: "short 7300000004", plain: "plain", detail: "detail", str: "str"},
		"short private", `step "b188-err" failed: plain`, "detail")
	fmtRow("runner-log-formatter", &b188Fmt{short: "short", plain: "plain", detail: "detail none", str: "str"},
		"short", `step "b188-err" failed: plain`, "detail none")
	t.Run("formatter-skip", func(t *testing.T) {
		r, _, buf := b188Runner(newB30Fake(), b188Cfg())
		e := &b188Fmt{short: "skip short 7300000004", plain: "skip plain", detail: "skip detail 7300000004", str: "skip str",
			inner: Skip("r")}
		res := r.Run(ctx, b188Scn(b188ErrStep(e)))
		require.True(t, res.Skipped, "[b188:formatter-skip:fixture] a skip")
		const want = "skip short private"
		assert.Equal(t, want, res.SkipReason, "[b188:formatter-skip] SkipReason")
		assert.Equal(t, want, b188LogValue(t, "formatter-skip", buf.String(), "scenario skipped", "reason"), "[b188:formatter-skip] scenario skipped log")
		require.NotEmpty(t, res.Steps, "[b188:formatter-skip:fixture] a step ran")
		assert.Equal(t, want, res.Steps[0].Error, "[b188:formatter-skip] StepResult.Error")
		assert.Equal(t, "skip detail private", b188LogValue(t, "formatter-skip", buf.String(), "step failed", "error"), "[b188:formatter-skip] step failed log")
		b188Common(t, "formatter-skip", res, buf.String(), b188DefaultIDs)
	})
	t.Run("no-id-identity", func(t *testing.T) {
		r, _, buf := b188Runner(newB30Fake(), b188Cfg())
		res := r.Run(ctx, b188Scn(b188ErrStep(errors.New("boom 42"))))
		assert.Equal(t, `step "b188-err" failed: boom 42`, res.Error, "[b188:no-id-identity] step error")
		b188Common(t, "no-id-identity", res, buf.String(), b188DefaultIDs)

		rb, _, bufB := b188Runner(newB30Fake(), RunnerConfig{UserIDs: []int64{1}, MaxMessages: 1})
		first := &b188Step{name: "first", res: &StepResult{StepName: "first", MessageIDs: []int{1}}}
		resB := rb.Run(ctx, b188Scn(first, &b188Step{name: "second"}))
		assert.Equal(t, "message budget exceeded (1)", resB.Error, "[b188:no-id-identity] budget text")
		b188Common(t, "no-id-identity", resB, bufB.String(), b188DefaultIDs)

		rc, _, bufC := b188Runner(newB30Fake(), b188Cfg())
		cctx, cancel := context.WithCancel(ctx)
		cancel()
		resC := rc.Run(cctx, b188Scn(&b188Step{name: "never"}))
		assert.Equal(t, "context canceled", resC.Error, "[b188:no-id-identity] cancelled before the first step")
		b188Common(t, "no-id-identity", resC, bufC.String(), b188DefaultIDs)

		// The pace wait cancelled after a passing step (folded in from the former row pace-cancel, c2 O-C2-04).
		cfgD := b188Cfg()
		cfgD.BaseDelay = time.Hour
		rd, _, bufD := b188Runner(newB30Fake(), cfgD)
		dctx, dcancel := context.WithCancel(ctx)
		defer dcancel()
		resD := rd.Run(dctx, b188Scn(&b30Track{cancel: dcancel}))
		assert.Equal(t, "context canceled", resD.Error, "[b188:no-id-identity] pace cancelled: ScenarioResult.Error")
		if assert.Len(t, resD.Steps, 1, "[b188:no-id-identity] pace cancelled: one step ran") {
			assert.True(t, resD.Steps[0].Success, "[b188:no-id-identity] the step passed, so the pace wait was reached")
		}
		b188Common(t, "no-id-identity", resD, bufD.String(), b188DefaultIDs)
	})
	t.Run("real-refusal", func(t *testing.T) {
		f := newB30Fake()
		r, rt, buf := b188Runner(f, b188Cfg())
		rt.Sender = &b188GiftFake{b30Fake: f, err: &tg.APIError{Code: 400, Method: "getUniqueGift",
			Description: "Bad Request: UNIQUE_GIFT_INVALID for 7300000004"}}
		res := r.Run(ctx, b188Scn(&GetUniqueGiftStep{GiftName: "x", WantError: "UNIQUE_GIFT_INVALID for 7300000004"}))
		require.NotEmpty(t, res.Steps, "[b188:real-refusal:fixture] a step ran")
		assert.True(t, res.Steps[0].Success, "[b188:real-refusal] the step matched the original text")
		m, ok := res.Steps[0].Evidence.(map[string]any)
		require.True(t, ok, "[b188:real-refusal:fixture] evidence is a map")
		assert.Equal(t, "Bad Request: UNIQUE_GIFT_INVALID for private", m["description"], "[b188:real-refusal] stored description")
		b188Common(t, "real-refusal", res, buf.String(), b188DefaultIDs)
	})
}
