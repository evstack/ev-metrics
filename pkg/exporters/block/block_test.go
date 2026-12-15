package block

import (
	"context"
	"errors"
	"math/big"
	"slices"
	"sync"
	"testing"
	"time"

	ethereum "github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/evstack/ev-metrics/pkg/metrics"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/rs/zerolog"
)

type fakeSub struct{ err chan error }

func (s fakeSub) Unsubscribe()      {}
func (s fakeSub) Err() <-chan error { return s.err }

type fakeHeads struct {
	mu   sync.Mutex
	ch   chan<- *types.Header
	subs []fakeSub
}

func (f *fakeHeads) SubscribeNewHead(_ context.Context, ch chan<- *types.Header) (ethereum.Subscription, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ch = ch
	sub := fakeSub{err: make(chan error, 1)}
	f.subs = append(f.subs, sub)
	return sub, nil
}

func (f *fakeHeads) subscriptions() []fakeSub {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.subs)
}

func newHeader(height uint64) *types.Header {
	return &types.Header{Number: new(big.Int).SetUint64(height), TxHash: types.EmptyRootHash}
}

type harness struct {
	e     *exporter
	heads *fakeHeads
	m     *metrics.Metrics
	reg   *prometheus.Registry
}

func newHarness() *harness {
	h := &harness{
		heads: &fakeHeads{},
		reg:   prometheus.NewRegistry(),
	}
	h.m = metrics.NewWithRegistry("test", h.reg)
	h.e = NewMetricsExporter(h.heads, "chain", zerolog.Nop()).(*exporter)
	h.e.reconnectBackoff = time.Millisecond
	return h
}

func (h *harness) metric(t *testing.T, name string) float64 {
	t.Helper()
	families, err := h.reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	var sum float64
	for _, mf := range families {
		if mf.GetName() != "test_"+name {
			continue
		}
		for _, m := range mf.GetMetric() {
			switch {
			case m.Gauge != nil:
				sum += m.GetGauge().GetValue()
			case m.Counter != nil:
				sum += m.GetCounter().GetValue()
			case m.Histogram != nil:
				sum += float64(m.GetHistogram().GetSampleCount())
			}
		}
	}
	return sum
}

func (h *harness) sum(t *testing.T, name string) float64 {
	t.Helper()
	families, err := h.reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	var sum float64
	for _, mf := range families {
		if mf.GetName() != "test_"+name {
			continue
		}
		for _, m := range mf.GetMetric() {
			sum += m.GetHistogram().GetSampleSum()
		}
	}
	return sum
}

// labeled sums the series of a metric whose label equals value.
func eventually(t *testing.T, msg string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal(msg)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestExportMetricsRecordsReceiveDelayAndSloGauges(t *testing.T) {
	h := newHarness()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	go func() { done <- h.e.ExportMetrics(ctx, h.m) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()

	eventually(t, "not subscribed", func() bool {
		h.heads.mu.Lock()
		defer h.heads.mu.Unlock()
		return h.heads.ch != nil
	})
	header := newHeader(1)
	header.Time = uint64(time.Now().Add(-3 * time.Second).Unix())
	h.heads.ch <- header

	eventually(t, "receive delay not recorded", func() bool { return h.metric(t, "block_receive_delay_seconds") == 1 })
	if got := h.metric(t, "block_receive_delay_seconds"); got != 1 {
		t.Fatalf("expected 1 receive delay observation, got %v", got)
	}
	if got := h.sum(t, "block_receive_delay_seconds"); got < 2 || got > 5 {
		t.Fatalf("expected a delay of about 3s, got %v", got)
	}
	if got := h.metric(t, "block_time_slo_seconds"); got != 2+3+4+5 {
		t.Fatalf("unexpected block time SLO gauges sum %v", got)
	}
	if got := h.metric(t, "block_receive_delay_slo_seconds"); got != 1+3+5+10 {
		t.Fatalf("unexpected receive delay SLO gauges sum %v", got)
	}
}

func TestExportMetricsReconnectUpdatesCounterAndHealth(t *testing.T) {
	h := newHarness()
	if ok, _ := h.m.CheckHealth(0); ok {
		t.Fatal("expected not ready before the subscription is established")
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	go func() { done <- h.e.ExportMetrics(ctx, h.m) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()

	eventually(t, "not subscribed", func() bool { ok, _ := h.m.CheckHealth(0); return ok })
	if ok, reason := h.m.CheckHealth(0); !ok {
		t.Fatalf("expected healthy after subscribing, got %q", reason)
	}
	if got := h.metric(t, "ws_reconnects_total"); got != 0 {
		t.Fatalf("expected no reconnects yet, got %v", got)
	}

	h.heads.subscriptions()[0].err <- errors.New("dropped")

	eventually(t, "reconnect not counted", func() bool { return h.metric(t, "ws_reconnects_total") == 1 })
	eventually(t, "health not restored", func() bool {
		ok, _ := h.m.CheckHealth(0)
		return ok
	})
	if got := len(h.heads.subscriptions()); got != 2 {
		t.Fatalf("expected 2 subscriptions, got %d", got)
	}
}

func TestExportMetricsStopsOnContextCancel(t *testing.T) {
	h := newHarness()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	go func() { done <- h.e.ExportMetrics(ctx, h.m) }()

	eventually(t, "not subscribed", func() bool {
		h.heads.mu.Lock()
		defer h.heads.mu.Unlock()
		return h.heads.ch != nil
	})
	h.heads.ch <- newHeader(1)
	h.heads.ch <- newHeader(3)
	eventually(t, "block interval not recorded", func() bool { return h.metric(t, "block_time_seconds") == 1 })
	eventually(t, "last header not recorded", func() bool { return h.metric(t, "last_header_received_timestamp") > 0 })

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("ExportMetrics did not return after context cancellation")
	}
}
