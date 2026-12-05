package acquisition

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

func TestComputeBackoffCapsAt30s(t *testing.T) {
	base := 500 * time.Millisecond
	if got := ComputeBackoff(base, 0); got != base {
		t.Fatalf("failures=0 got %v, want %v", got, base)
	}
	if got := ComputeBackoff(base, 1); got != base {
		t.Fatalf("failures=1 got %v, want %v", got, base)
	}
	if got := ComputeBackoff(base, 2); got != time.Second {
		t.Fatalf("failures=2 got %v, want 1s", got)
	}
	if got := ComputeBackoff(base, 10); got != 30*time.Second {
		t.Fatalf("failures=10 got %v, want 30s", got)
	}
}

type scalingFakeDriver struct {
	mu      sync.Mutex
	written Value
	testErr error
	offset  time.Duration
}

func (d *scalingFakeDriver) Start(ctx context.Context) error {
	d.mu.Lock()
	d.offset = StartOffsetFromContext(ctx)
	d.mu.Unlock()
	return nil
}
func (d *scalingFakeDriver) Stop(context.Context) error { return nil }
func (d *scalingFakeDriver) Read(context.Context, []Tag) ([]Sample, error) {
	return nil, nil
}
func (d *scalingFakeDriver) Write(_ context.Context, _ Tag, v Value) error {
	d.mu.Lock()
	d.written = v
	d.mu.Unlock()
	return nil
}
func (d *scalingFakeDriver) Test(context.Context, []Tag) error { return d.testErr }

func TestEngineScalingEngineeringLimitsStaggerAndTestChannel(t *testing.T) {
	minV, maxV := 0.0, 100.0
	drivers := map[string]*scalingFakeDriver{}
	var publishFn func(Sample)

	engine := NewEngine(
		[]Channel{
			{ID: "ch-1", Enabled: true, PollIntervalMs: 1000},
			{ID: "ch-2", Enabled: true, PollIntervalMs: 1000},
		},
		[]Tag{
			{ID: "t-scaled", ChannelID: "ch-1", Name: "Temp", Scale: 0.1, Offset: -10, EngMin: &minV, EngMax: &maxV},
		},
		func(ch Channel, _ []Tag, publish func(Sample), _ func(ChannelStatus)) Driver {
			if ch.ID == "ch-1" {
				publishFn = publish
			}
			d := &scalingFakeDriver{}
			drivers[ch.ID] = d
			return d
		},
	)
	if err := engine.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer engine.Stop(context.Background())

	// Phase staggering: ch-1 offset=0ms, ch-2 offset=500ms
	if drivers["ch-1"].offset != 0 {
		t.Fatalf("ch-1 offset=%v, want 0", drivers["ch-1"].offset)
	}
	if drivers["ch-2"].offset != 500*time.Millisecond {
		t.Fatalf("ch-2 offset=%v, want 500ms", drivers["ch-2"].offset)
	}

	// Read scaling: raw 350 -> 350*0.1 - 10 = 25.0
	publishFn(Sample{TagID: "t-scaled", Value: NumberValue(350), Quality: QualityGood, SampledAt: 1000})
	got, ok := engine.SnapshotByID("t-scaled")
	if !ok || got.Value.Number == nil || *got.Value.Number != 25.0 {
		t.Fatalf("scaled snapshot=%+v, want 25.0", got)
	}

	// Write engineering limit check
	if err := engine.Write(context.Background(), "t-scaled", NumberValue(150)); err == nil {
		t.Fatal("expected EngMax violation error")
	}
	if err := engine.Write(context.Background(), "t-scaled", NumberValue(-1)); err == nil {
		t.Fatal("expected EngMin violation error")
	}

	// Write inverse scaling: eng 30.0 -> raw (30 - (-10)) / 0.1 = 400
	if err := engine.Write(context.Background(), "t-scaled", NumberValue(30)); err != nil {
		t.Fatalf("Write failed: %v", err)
	}
	if drivers["ch-1"].written.Number == nil || *drivers["ch-1"].written.Number != 400 {
		t.Fatalf("driver received raw=%+v, want 400", drivers["ch-1"].written)
	}
	// Snapshot must hold engineering value (30), NOT double-scaled
	snap, _ := engine.SnapshotByID("t-scaled")
	if snap.Value.Number == nil || *snap.Value.Number != 30 {
		t.Fatalf("post-write snapshot=%+v, want 30", snap)
	}

	// Real TestChannel probe
	if _, _, err := engine.TestChannel(context.Background(), "ch-1"); err != nil {
		t.Fatalf("TestChannel ok failed: %v", err)
	}
	drivers["ch-1"].testErr = errors.New("handshake failed")
	if _, _, err := engine.TestChannel(context.Background(), "ch-1"); err == nil {
		t.Fatal("TestChannel should propagate Driver.Test error")
	}
}
