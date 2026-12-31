package logger

import (
	"context"
	"log/slog"

	"github.com/google/uuid"
)

// Log attribute names for AmpTrace. Services that copy the trace into message attributes or
// database columns read these names too, so a log search uses one name everywhere.
const (
	AmpTraceIdKey       = "amp_trace_id"
	AmpTraceOriginKey   = "amp_trace_origin"
	AmpParentTraceIdKey = "amp_parent_trace_id"
)

// AmpTrace identifies one data lifecycle across services: an API request, an inbound provider
// webhook or a scheduled run. Retries of the same work keep it; a new request gets a new one.
type AmpTrace struct {
	// Id is the OpenTelemetry trace ID of the request that started the lifecycle, or a UUIDv7 when that
	// request had no span.
	Id string
	// Origin is the subsystem the lifecycle started in, such as api or messenger.
	Origin string
	// ParentId is the Id of the lifecycle that set this one up, such as the request that
	// created a read schedule. Empty when there is none.
	ParentId string
}

// NewAmpTrace starts a lifecycle in the given subsystem with a new UUIDv7 as its Id. Use it only where there is
// no OpenTelemetry span to take the trace ID from.
func NewAmpTrace(origin string) AmpTrace {
	id := uuid.Must(uuid.NewV7())

	return AmpTrace{
		Id:     id.String(),
		Origin: origin,
	}
}

// WithAmpTrace adds the trace to the context, so every line logged with it carries the trace.
// A trace with an empty Id is not added.
func WithAmpTrace(ctx context.Context, ampTrace AmpTrace) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}

	if ampTrace.Id == "" {
		return ctx
	}

	return context.WithValue(ctx, contextKey("amp_trace"), ampTrace)
}

// SetAmpTrace stores the trace through a setter, for contexts that are not a context.Context, such as a
// Temporal workflow context: set(key, value) must store value under key. A trace with an empty Id is not stored.
func SetAmpTrace(ampTrace AmpTrace, set func(any, any)) {
	if set == nil || ampTrace.Id == "" {
		return
	}

	set(contextKey("amp_trace"), ampTrace)
}

// GetAmpTrace returns the trace in the context, and false when there is none.
func GetAmpTrace(ctx context.Context) (AmpTrace, bool) { //nolint:contextcheck
	if ctx == nil {
		ctx = context.Background()
	}

	ampTrace, ok := ctx.Value(contextKey("amp_trace")).(AmpTrace)

	return ampTrace, ok
}

// ampTraceAttrs returns the log attributes for a trace, leaving out the empty ones.
func ampTraceAttrs(ampTrace AmpTrace) []any {
	attrs := []any{slog.String(AmpTraceIdKey, ampTrace.Id)}

	if ampTrace.Origin != "" {
		attrs = append(attrs, slog.String(AmpTraceOriginKey, ampTrace.Origin))
	}

	if ampTrace.ParentId != "" {
		attrs = append(attrs, slog.String(AmpParentTraceIdKey, ampTrace.ParentId))
	}

	return attrs
}
