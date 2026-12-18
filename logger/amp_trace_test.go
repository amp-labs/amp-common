package logger

import (
	"bytes"
	"context"
	"encoding/json"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestNewAmpTrace checks that a new trace has a UUIDv7 Id, the given origin and no parent.
func TestNewAmpTrace(t *testing.T) {
	t.Parallel()

	ampTrace := NewAmpTrace("api")

	parsed, err := uuid.Parse(ampTrace.Id)
	require.NoError(t, err)
	assert.Equal(t, uuid.Version(7), parsed.Version())
	assert.Equal(t, AmpTrace{Id: ampTrace.Id, Origin: "api"}, ampTrace)
	assert.NotEqual(t, ampTrace.Id, NewAmpTrace("api").Id)
}

// TestGetAmpTrace checks that GetAmpTrace returns what WithAmpTrace stored, and that a trace
// with no Id is not stored.
func TestGetAmpTrace(t *testing.T) {
	t.Parallel()

	type output struct {
		Trace AmpTrace
		Found bool
	}

	full := AmpTrace{Id: "0193a1b2-0000-7000-8000-000000000001", Origin: "scheduler", ParentId: "parent-1"}

	cases := []struct {
		name string
		ctx  context.Context //nolint:containedctx
		want output
	}{
		{name: "nil context", ctx: nil, want: output{}},
		{name: "no trace", ctx: t.Context(), want: output{}},
		{name: "trace with every field", ctx: WithAmpTrace(t.Context(), full), want: output{Trace: full, Found: true}},
		{name: "trace without an Id is not stored", ctx: WithAmpTrace(t.Context(), AmpTrace{Origin: "api"}), want: output{}},
		{
			name: "later trace replaces the earlier one",
			ctx:  WithAmpTrace(WithAmpTrace(t.Context(), AmpTrace{Id: "first"}), full),
			want: output{Trace: full, Found: true},
		},
	}

	var wg sync.WaitGroup
	for _, tc := range cases {
		wg.Go(func() {
			ampTrace, found := GetAmpTrace(tc.ctx)
			assert.Equal(t, tc.want, output{Trace: ampTrace, Found: found}, tc.name)
		})
	}

	wg.Wait()
}

// TestSetAmpTrace checks that a trace stored through a setter is found by GetAmpTrace on a context holding
// the same key and value, and that a trace without an Id is not stored.
func TestSetAmpTrace(t *testing.T) {
	t.Parallel()

	type output struct {
		Trace AmpTrace
		Found bool
	}

	cases := []struct {
		name  string
		input AmpTrace
		want  output
	}{
		{
			name:  "trace with an Id",
			input: AmpTrace{Id: "id-1", Origin: "temporal"},
			want:  output{Trace: AmpTrace{Id: "id-1", Origin: "temporal"}, Found: true},
		},
		{
			name:  "trace without an Id",
			input: AmpTrace{Origin: "temporal"},
			want:  output{},
		},
	}

	var waitGroup sync.WaitGroup
	for _, testCase := range cases {
		waitGroup.Go(func() {
			ctx := t.Context()

			SetAmpTrace(testCase.input, func(key, value any) {
				ctx = context.WithValue(ctx, key, value) //nolint:fatcontext
			})

			ampTrace, found := GetAmpTrace(ctx)
			assert.Equal(t, testCase.want, output{Trace: ampTrace, Found: found}, testCase.name)
		})
	}

	waitGroup.Wait()
}

// TestAmpTraceLogFields checks that a line logged with a trace in the context carries the
// trace fields that are set, and a line without one carries none of them.
func TestAmpTraceLogFields(t *testing.T) { //nolint:paralleltest // ConfigureLoggingWithOptions sets the default
	cases := []struct {
		name string
		ctx  context.Context //nolint:containedctx
		want map[string]any
	}{
		{
			name: "every field",
			ctx:  WithAmpTrace(t.Context(), AmpTrace{Id: "id-1", Origin: "scheduler", ParentId: "parent-1"}),
			want: map[string]any{AmpTraceIdKey: "id-1", AmpTraceOriginKey: "scheduler", AmpParentTraceIdKey: "parent-1"},
		},
		{
			name: "no parent",
			ctx:  WithAmpTrace(t.Context(), AmpTrace{Id: "id-2", Origin: "api"}),
			want: map[string]any{AmpTraceIdKey: "id-2", AmpTraceOriginKey: "api"},
		},
		{
			name: "no trace",
			ctx:  t.Context(),
			want: map[string]any{},
		},
	}

	// The default logger is global, so the cases run one after another.
	for _, testCase := range cases {
		var buf bytes.Buffer

		ConfigureLoggingWithOptions(Options{JSON: true, Output: &buf})

		Get(testCase.ctx).Info("amp trace test")

		var line map[string]any

		err := json.Unmarshal(buf.Bytes(), &line)
		require.NoError(t, err, testCase.name)

		got := map[string]any{}

		for _, key := range []string{AmpTraceIdKey, AmpTraceOriginKey, AmpParentTraceIdKey} {
			value, ok := line[key]
			if ok {
				got[key] = value
			}
		}

		assert.Equal(t, testCase.want, got, testCase.name)
	}
}
