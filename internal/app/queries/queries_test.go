package queries_test

import (
	"context"
	"testing"
	"time"

	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"

	"github.com/techorionai/constellation-backup/internal/app/obs"
	"github.com/techorionai/constellation-backup/internal/app/queries"
	"github.com/techorionai/constellation-backup/internal/domain"
	"github.com/techorionai/constellation-backup/resources/test/fakes"
)

func manifest(id string, finished time.Time, status domain.Status) domain.Manifest {
	return domain.Manifest{
		FormatVersion: 1, ID: domain.SetID(id), StartedAt: finished, FinishedAt: finished,
		CLIVersion: "t", ServerVersion: "18.7", PgDumpVersion: "pg_dump (PostgreSQL) 18.7",
		Databases: []domain.DatabaseEntry{{Name: "aa", File: "aa.dump", SHA256: "x", Owner: "o", Status: status}},
	}
}

func gauge(t *testing.T, r *sdkmetric.ManualReader) (int64, bool) {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := r.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name == "constellation.backup.last_success" {
				g := m.Data.(metricdata.Gauge[int64])
				if len(g.DataPoints) == 0 {
					return 0, false
				}
				return g.DataPoints[0].Value, true
			}
		}
	}
	return 0, false
}

func newObs(t *testing.T) (*obs.Obs, *sdkmetric.ManualReader) {
	t.Helper()
	r := sdkmetric.NewManualReader()
	o, err := obs.New(sdkmetric.NewMeterProvider(sdkmetric.WithReader(r)).Meter("t"), sdktrace.NewTracerProvider().Tracer("t"))
	if err != nil {
		t.Fatal(err)
	}
	return o, r
}

// P2U15: at the start, last_success has the finish time of the newest complete
// set. A newer partial set does not count. With no complete set, the gauge has
// no value.
func TestP2U15_LastSuccessAtStart(t *testing.T) {
	t1 := time.Date(2026, 12, 1, 2, 0, 0, 0, time.UTC)
	t2 := t1.Add(24 * time.Hour)
	tgt := fakes.NewTarget()
	_ = tgt.WriteManifest(context.Background(), manifest("20261201T020000Z", t1, domain.StatusOK))
	_ = tgt.WriteManifest(context.Background(), manifest("20261202T020000Z", t2, domain.StatusFailed))
	o, r := newObs(t)
	got, ok, err := (&queries.LastSuccess{Target: tgt, Obs: o}).Execute(context.Background())
	if err != nil || !ok || !got.Equal(t1) {
		t.Fatalf("got %v %v %v", got, ok, err)
	}
	if v, ok := gauge(t, r); !ok || v != t1.Unix() {
		t.Fatalf("gauge %d %v", v, ok)
	}
	// The value stays between two collections, with no new run.
	if v, ok := gauge(t, r); !ok || v != t1.Unix() {
		t.Fatalf("second collection %d %v", v, ok)
	}

	o2, r2 := newObs(t)
	_, ok, err = (&queries.LastSuccess{Target: fakes.NewTarget(), Obs: o2}).Execute(context.Background())
	if err != nil || ok {
		t.Fatalf("empty target: %v %v", ok, err)
	}
	if _, ok := gauge(t, r2); ok {
		t.Fatal("the gauge must have no value")
	}
}
