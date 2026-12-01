// Package obs has the metrics and the traces of the commands (decision D21).
package obs

import (
	"context"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
)

// Obs holds the instruments of the tool.
type Obs struct {
	tracer trace.Tracer
	runs   metric.Int64Counter
	dur    metric.Float64Histogram
	size   metric.Int64Histogram
	// lastUnix is the time of the last complete set in Unix seconds. 0 means
	// that there is no value. The observable gauge reads it at each
	// collection, so the value stays visible between runs of the command
	// schedule (decision D11 of plan 002).
	lastUnix atomic.Int64
	skipped  metric.Int64Counter
}

// New makes the instruments.
func New(meter metric.Meter, tracer trace.Tracer) (*Obs, error) {
	runs, err := meter.Int64Counter("constellation.backup.runs")
	if err != nil {
		return nil, err
	}
	dur, err := meter.Float64Histogram("constellation.backup.database.duration", metric.WithUnit("s"))
	if err != nil {
		return nil, err
	}
	size, err := meter.Int64Histogram("constellation.backup.database.size", metric.WithUnit("By"))
	if err != nil {
		return nil, err
	}
	skipped, err := meter.Int64Counter("constellation.backup.schedule.skipped")
	if err != nil {
		return nil, err
	}
	o := &Obs{tracer: tracer, runs: runs, dur: dur, size: size, skipped: skipped}
	_, err = meter.Int64ObservableGauge("constellation.backup.last_success", metric.WithUnit("s"),
		metric.WithInt64Callback(func(_ context.Context, obs metric.Int64Observer) error {
			if v := o.lastUnix.Load(); v != 0 {
				obs.Observe(v)
			}
			return nil
		}))
	if err != nil {
		return nil, err
	}
	return o, nil
}

// Start starts a span.
func (o *Obs) Start(ctx context.Context, name string, attrs ...attribute.KeyValue) (context.Context, trace.Span) {
	return o.tracer.Start(ctx, name, trace.WithAttributes(attrs...))
}

// Run counts one run of a command. outcome is ok, partial, locked, or error.
func (o *Obs) Run(ctx context.Context, command, outcome string) {
	o.runs.Add(ctx, 1, metric.WithAttributes(
		attribute.String("command", command), attribute.String("outcome", outcome)))
}

// Database records the duration of one database.
func (o *Obs) Database(ctx context.Context, command, db, outcome string, d time.Duration) {
	o.dur.Record(ctx, d.Seconds(), metric.WithAttributes(
		attribute.String("command", command),
		attribute.String("database", db),
		attribute.String("outcome", outcome)))
}

// Size records the size of the dump of one database.
func (o *Obs) Size(ctx context.Context, db string, bytes int64) {
	o.size.Record(ctx, bytes, metric.WithAttributes(attribute.String("database", db)))
}

// LastSuccess records the time of the last complete set.
func (o *Obs) LastSuccess(_ context.Context, t time.Time) {
	o.lastUnix.Store(t.Unix())
}

// ScheduleSkipped counts a run that the command schedule did not do. reason is
// busy (the previous run is active) or locked (the lock of another container).
func (o *Obs) ScheduleSkipped(ctx context.Context, reason string) {
	o.skipped.Add(ctx, 1, metric.WithAttributes(attribute.String("reason", reason)))
}
