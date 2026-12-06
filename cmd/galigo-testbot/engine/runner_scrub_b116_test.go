package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/prilive-com/galigo/internal/testutil"
	"github.com/prilive-com/galigo/tg"
)

// B-116 (TEST-PLAN rev t3a §2 runner rows): the runner removes the bot token from the error, evidence and file id text
// it stores and logs, and returns the original error.

// b116Runner: a B-30 runtime on sc, the token config, and a plain text logger (no hook), so only the runner's own
// scrub acts.
func b116Runner(sc SenderClient, cfg RunnerConfig) (*Runner, *Runtime, *bytes.Buffer) {
	if cfg.MaxMessages == 0 {
		cfg.MaxMessages = 10
	}
	rt := NewRuntime(sc, b30Chat, 555)
	r := NewRunner(rt, cfg, nil)
	buf := &bytes.Buffer{}
	r.logger = slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	return r, rt, buf
}

func b116Cfg() RunnerConfig {
	return RunnerConfig{Token: tg.SecretToken(b116Raw), UserIDs: b116IDs, MaxMessages: 10}
}

// b116TrackFail tracks message 7 in chat -1005, then fails with err.
type b116TrackFail struct{ err error }

func (s *b116TrackFail) Name() string { return "b116-track" }
func (s *b116TrackFail) Execute(_ context.Context, rt *Runtime) (*StepResult, error) {
	rt.TrackMessage(-1005, 7)
	return &StepResult{StepName: "b116-track"}, s.err
}

// b116Webhook adds GetWebhookInfo to the B-30 fake.
type b116Webhook struct {
	*b30Fake
	url string
}

func (f *b116Webhook) GetWebhookInfo(context.Context) (*WebhookInfo, error) {
	return &WebhookInfo{URL: f.url}, nil
}

// b116Report is json.Marshal of the result, decoded ("report": evidence imports engine).
func b116Report(t *testing.T, row string, res *ScenarioResult) map[string]any {
	t.Helper()
	raw, err := json.Marshal(res)
	require.NoError(t, err, "[b116:%s:fixture] marshal", row)
	var m map[string]any
	require.NoError(t, json.Unmarshal(raw, &m), "[b116:%s:fixture] unmarshal", row)
	return m
}

func b116ReportStep(t *testing.T, row string, res *ScenarioResult, i int) map[string]any {
	t.Helper()
	steps, ok := b116Report(t, row, res)["steps"].([]any)
	require.True(t, ok && len(steps) > i, "[b116:%s:fixture] report step %d", row, i)
	s, ok := steps[i].(map[string]any)
	require.True(t, ok, "[b116:%s:fixture] report step %d is an object", row, i)
	return s
}

// b116LogLeak: leak in the in-scope log values (msg, error, reason, evidence, data), not times or durations.
func b116LogLeak(t *testing.T, row, log, raw string) {
	t.Helper()
	for _, rec := range b188ParseLog(t, row, log) {
		for _, k := range []string{"msg", "error", "reason", "evidence", "data"} {
			assert.False(t, b116Leak(rec.get(k), raw), "[b116:%s] leak in log %s: %q", row, k, rec.get(k))
		}
	}
}

func b116Scn(steps ...Step) Scenario {
	return &BaseScenario{ScenarioName: "b116", ScenarioSteps: steps, ScenarioTimeout: 10 * time.Second}
}

func TestB116_RunnerToken(t *testing.T) {
	ctx := context.Background()
	stepErr := fmt.Errorf("mismatch: got %q (fakeS)", b116Raw)
	const stepErrWant = `mismatch: got "[REDACTED]" ([REDACTED])`
	const cleanupLabel = "message -1005/7: delete failed: [REDACTED]"
	cleanupFake := func() *b30Fake {
		f := newB30Fake()
		f.always["msg:-1005/7"] = errors.New("delete failed: " + b116Raw)
		return f
	}

	t.Run("step-error", func(t *testing.T) {
		r, _, buf := b116Runner(newB30Fake(), b116Cfg())
		res := r.Run(ctx, b116Scn(&b188Step{name: "b116-err", errs: []error{stepErr}}))
		require.NotEmpty(t, res.Steps, "[b116:step-error:fixture] a step ran")
		assert.Equal(t, stepErrWant, res.Steps[0].Error, "[b116:step-error] step")
		assert.Equal(t, `step "b116-err" failed: `+stepErrWant, res.Error, "[b116:step-error] scenario")
		assert.Equal(t, stepErrWant, b188LogValue(t, "step-error", buf.String(), "step failed", "error"),
			"[b116:step-error] log")
	})

	t.Run("step-evidence", func(t *testing.T) {
		r, _, _ := b116Runner(newB30Fake(), b116Cfg())
		ev := map[string]any{"title": "got fakeS", "ids": []string{b116Raw}}
		before := map[string]any{"title": "got fakeS", "ids": []string{b116Raw}}
		res := r.Run(ctx, b116Scn(&b188Step{name: "b116-ev", res: &StepResult{StepName: "b116-ev", Evidence: ev}}))
		got, _ := b116ReportStep(t, "step-evidence", res, 0)["evidence"].(map[string]any)
		assert.Equal(t, "got [REDACTED]", got["title"], "[b116:step-evidence] title")
		assert.Equal(t, []any{"[REDACTED]"}, got["ids"], "[b116:step-evidence] ids")
		assert.Equal(t, before, ev, "[b116:step-evidence] unchanged")
	})

	t.Run("step-error-formatter", func(t *testing.T) {
		r, _, buf := b116Runner(newB30Fake(), b116Cfg())
		res := r.Run(ctx, b116Scn(&b188Step{name: "b116-fmt",
			errs: []error{&b116Fmt{short: "safe", full: "full " + b116Raw}}}))
		require.NotEmpty(t, res.Steps, "[b116:step-error-formatter:fixture] a step ran")
		assert.Equal(t, "full [REDACTED]", b188LogValue(t, "step-error-formatter", buf.String(), "step failed", "error"),
			"[b116:step-error-formatter] log")
		assert.Equal(t, "safe", res.Steps[0].Error, "[b116:step-error-formatter] stored")
	})

	t.Run("skip", func(t *testing.T) {
		r, _, buf := b116Runner(newB30Fake(), b116Cfg())
		res := r.Run(ctx, b116Scn(&b188Step{name: "b116-skip", errs: []error{Skip("skip " + b116Raw)}}))
		const want = "skipped: skip [REDACTED]"
		assert.Equal(t, want, res.SkipReason, "[b116:skip] reason")
		assert.Equal(t, want, b188LogValue(t, "skip", buf.String(), "scenario skipped", "reason"), "[b116:skip] log")
	})

	t.Run("cleanup-after-stop", func(t *testing.T) {
		r, _, buf := b116Runner(cleanupFake(), b116Cfg())
		res := r.Run(ctx, b116Scn(&b116TrackFail{err: errors.New("stop")}))
		require.Len(t, res.Steps, 2, "[b116:cleanup-after-stop:fixture] the step and the cleanup step")
		cl := res.Steps[1]
		require.Equal(t, "cleanup after stop", cl.StepName, "[b116:cleanup-after-stop:fixture] cleanup step")
		assert.Equal(t, cleanupLabel, cl.Error, "[b116:cleanup-after-stop] error")
		ev, _ := cl.Evidence.(map[string]any)
		assert.Equal(t, []string{cleanupLabel}, ev["failed"], "[b116:cleanup-after-stop] failed evidence")
		assert.Contains(t, b188LogValue(t, "cleanup-after-stop", buf.String(), "cleanup after stop failed", "evidence"),
			"failed:["+cleanupLabel+"]", "[b116:cleanup-after-stop] log evidence")
		assert.Equal(t, `step "b116-track" failed: stop; cleanup after stop: `+cleanupLabel, res.Error,
			"[b116:cleanup-after-stop] suffix")
	})

	t.Run("retry-original", func(t *testing.T) {
		orig := &tg.APIError{Code: 429, Method: "b116m", Description: "slow " + b116Raw, RetryAfter: time.Millisecond}
		cfg := b116Cfg()
		cfg.RetryOn429, cfg.Max429Retries = true, 1
		r, _, buf := b116Runner(newB30Fake(), cfg)
		st := &b188Step{name: "b116-retry", errs: []error{orig, nil}}
		res := r.Run(ctx, b116Scn(st))
		assert.Equal(t, 2, st.calls, "[b116:retry-original] ran twice")
		assert.True(t, res.Success, "[b116:retry-original] passes")
		assert.Equal(t, "slow "+b116Raw, orig.Description, "[b116:retry-original] original")
		assert.Equal(t, "galigo: b116m failed: slow [REDACTED] (code=429, retry_after=1ms)",
			b188LogValue(t, "retry-original", buf.String(), "step failed", "error"), "[b116:retry-original] log")
	})

	t.Run("error-identity", func(t *testing.T) {
		orig := fmt.Errorf("x: %w", &tg.APIError{Code: 400, Method: "b116m", Description: "d " + b116Raw})
		r, _, _ := b116Runner(newB30Fake(), b116Cfg())
		sr, err := r.runStepWithRetry(ctx, &b188Step{name: "b116-id", errs: []error{orig}})
		assert.Same(t, orig, err, "[b116:error-identity] same")
		var apiErr *tg.APIError
		if assert.True(t, errors.As(err, &apiErr), "[b116:error-identity] as") {
			assert.Equal(t, "d "+b116Raw, apiErr.Description, "[b116:error-identity] as")
		}
		require.NotNil(t, sr, "[b116:error-identity:fixture] a step result")
		assert.Equal(t, "x: galigo: b116m failed: d [REDACTED] (code=400)", sr.Error, "[b116:error-identity] stored")
	})

	t.Run("plain-logger", func(t *testing.T) {
		r, _, buf := b116Runner(cleanupFake(), b116Cfg())
		r.Run(ctx, b116Scn(&b188Step{name: "b116-err", errs: []error{stepErr}}))
		r.Run(ctx, b116Scn(&b188Step{name: "b116-skip", errs: []error{Skip("skip " + b116Raw)}}))
		r.Run(ctx, b116Scn(&b116TrackFail{err: errors.New("stop")}))
		log := buf.String()
		assert.Equal(t, stepErrWant, b188LogValue(t, "plain-logger", log, "step failed", "error"),
			"[b116:plain-logger] step failed")
		assert.Equal(t, "skipped: skip [REDACTED]", b188LogValue(t, "plain-logger", log, "scenario skipped", "reason"),
			"[b116:plain-logger] scenario skipped")
		assert.Contains(t, b188LogValue(t, "plain-logger", log, "cleanup after stop failed", "evidence"), cleanupLabel,
			"[b116:plain-logger] cleanup after stop failed")
		b116LogLeak(t, "plain-logger", log, b116Raw)
	})

	t.Run("file-ids", func(t *testing.T) {
		r, _, _ := b116Runner(newB30Fake(), b116Cfg())
		ids := []string{"AgAD" + b116Raw, "AgADfakeS", "plain"}
		res := r.Run(ctx, b116Scn(&b188Step{name: "b116-fid",
			res: &StepResult{StepName: "b116-fid", FileIDs: ids, Evidence: map[string]any{"file_id": ids}}}))
		got := b116ReportStep(t, "file-ids", res, 0)["file_ids"]
		assert.Equal(t, []any{"AgAD[REDACTED]", "AgAD[REDACTED]", "plain"}, got, "[b116:file-ids] file_ids")
		assert.Equal(t, []string{"AgAD" + b116Raw, "AgADfakeS", "plain"}, ids, "[b116:file-ids] unchanged")
	})

	t.Run("file-ids-nil", func(t *testing.T) {
		r, _, _ := b116Runner(newB30Fake(), b116Cfg())
		res := r.Run(ctx, b116Scn(&b188Step{name: "b116-nil", res: &StepResult{StepName: "b116-nil"}}))
		require.NotEmpty(t, res.Steps, "[b116:file-ids-nil:fixture] a step ran")
		assert.Nil(t, res.Steps[0].FileIDs, "[b116:file-ids-nil] nil")
	})

	t.Run("file-ids-on-error", func(t *testing.T) {
		r, _, _ := b116Runner(newB30Fake(), b116Cfg())
		res := r.Run(ctx, b116Scn(&b188Step{name: "b116-fe", errs: []error{errors.New("x")},
			res: &StepResult{StepName: "b116-fe", FileIDs: []string{b116Raw}, Evidence: map[string]any{"t": "got fakeS"}}}))
		require.NotEmpty(t, res.Steps, "[b116:file-ids-on-error:fixture] a step ran")
		assert.Equal(t, []string{"[REDACTED]"}, res.Steps[0].FileIDs, "[b116:file-ids-on-error] file_ids")
		ev, _ := res.Steps[0].Evidence.(map[string]any)
		assert.Equal(t, "got [REDACTED]", ev["t"], "[b116:file-ids-on-error] evidence")
	})

	t.Run("webhook-url", func(t *testing.T) {
		raw := "https://bot.example.org/" + b116Raw
		r, rt, _ := b116Runner(&b116Webhook{b30Fake: newB30Fake(), url: raw}, b116Cfg())
		res := r.Run(ctx, b116Scn(&GetWebhookInfoStep{StoreAs: "u"}))
		ev, _ := b116ReportStep(t, "webhook-url", res, 0)["evidence"].(map[string]any)
		assert.Equal(t, "https://bot.example.org/[REDACTED]", ev["url"], "[b116:webhook-url] url")
		assert.Equal(t, raw, rt.CapturedFileIDs["u"], "[b116:webhook-url] raw URL kept")
	})

	t.Run("file-ids-ids-kept", func(t *testing.T) {
		cfg := RunnerConfig{Token: tg.SecretToken(testutil.TestToken), UserIDs: []int64{7300000001}, MaxMessages: 10}
		r, _, _ := b116Runner(newB30Fake(), cfg)
		ids := []string{"7300000001"}
		res := r.Run(ctx, b116Scn(&b188Step{name: "b116-kept", res: &StepResult{StepName: "b116-kept", FileIDs: ids}}))
		require.NotEmpty(t, res.Steps, "[b116:file-ids-ids-kept:fixture] a step ran")
		stored := res.Steps[0].FileIDs
		assert.Equal(t, []string{"7300000001"}, stored, "[b116:file-ids-ids-kept] value")
		if len(stored) > 0 {
			stored[0] = "changed"
		}
		assert.Equal(t, "7300000001", ids[0], "[b116:file-ids-ids-kept] owned")
	})
}

func TestB116_RunnerFormat(t *testing.T) {
	const text = "engine.Runner{[REDACTED]}"
	r := NewRunner(NewRuntime(newB30Fake(), b30Chat, 555), RunnerConfig{Token: tg.SecretToken(b116Raw)}, nil)
	t.Run("pointer", func(t *testing.T) { testutil.AssertFormatsAs(t, r, text, b116Raw) })
	t.Run("value", func(t *testing.T) { testutil.AssertFormatsAs(t, *r, text, b116Raw) })
	t.Run("zero-value", func(t *testing.T) { testutil.AssertFormatsAs(t, Runner{}, text) })
	t.Run("zero-pointer", func(t *testing.T) { testutil.AssertFormatsAs(t, &Runner{}, text) })
	t.Run("slog", func(t *testing.T) {
		for _, v := range []struct {
			name string
			v    any
		}{{"value", *r}, {"pointer", r}} {
			txt, js := testutil.SlogLines("r", v.v)
			assert.Equal(t, "level=INFO msg=m r="+text+"\n", txt, "[b116:slog] text %s", v.name)
			assert.Equal(t, `{"level":"INFO","msg":"m","r":{}}`+"\n", js, "[b116:slog] json %s", v.name)
		}
	})
	t.Run("nil-width", func(t *testing.T) {
		assert.Equal(t, "<nil>", fmt.Sprintf("%20.3v", (*Runner)(nil)), "[b116:nil-width] bare <nil>")
	})
	// Controls: the same without Format.
	t.Run("nil-plain", func(t *testing.T) {
		assert.Equal(t, "<nil>", fmt.Sprintf("%v", (*Runner)(nil)), "[b116:nil-plain] <nil>")
	})
	t.Run("json", func(t *testing.T) {
		b, err := json.Marshal(Runner{}) //nolint:staticcheck // SA9005 (no exported field) is the point: the row pins {}
		require.NoError(t, err, "[b116:json:fixture] marshal")
		assert.Equal(t, "{}", string(b), "[b116:json] {}")
	})
	t.Run("config", func(t *testing.T) {
		s := fmt.Sprintf("%+v", RunnerConfig{Token: tg.SecretToken(b116Raw)})
		assert.False(t, b116Leak(s, b116Raw), "[b116:config] leak in %q", s)
	})
}
