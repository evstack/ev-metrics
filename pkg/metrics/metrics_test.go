package metrics

import (
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"
)

func gatheredValue(t *testing.T, reg *prometheus.Registry, name string) (float64, bool) {
	t.Helper()
	families, err := reg.Gather()
	require.NoError(t, err)
	for _, mf := range families {
		if mf.GetName() != name {
			continue
		}
		require.Len(t, mf.GetMetric(), 1)
		m := mf.GetMetric()[0]
		if m.Gauge != nil {
			return m.GetGauge().GetValue(), true
		}
		return m.GetCounter().GetValue(), true
	}
	return 0, false
}

func TestMetrics_SubscriptionMetrics(t *testing.T) {
	reg := prometheus.NewRegistry()
	m := NewWithRegistry("test", reg)
	names := []string{
		"test_ws_reconnects_total",
		"test_last_header_received_timestamp",
	}

	m.InitializeSubscriptionMetrics("chain")
	for _, name := range names {
		v, ok := gatheredValue(t, reg, name)
		require.True(t, ok, name)
		require.Zero(t, v, name)
	}

	m.RecordWsReconnect("chain")
	m.RecordWsReconnect("chain")
	m.RecordHeaderReceived("chain", time.Unix(1700000000, 0))

	for name, want := range map[string]float64{
		"test_ws_reconnects_total":            2,
		"test_last_header_received_timestamp": 1700000000,
	} {
		v, ok := gatheredValue(t, reg, name)
		require.True(t, ok, name)
		require.Equal(t, want, v, name)
	}
}

func TestMetrics_CheckHealth(t *testing.T) {
	m := NewWithRegistry("test", prometheus.NewRegistry())

	ok, reason := m.CheckHealth(0)
	require.False(t, ok)
	require.Contains(t, reason, "not ready")

	m.SetSubscriptionUp(true)
	ok, _ = m.CheckHealth(0)
	require.True(t, ok)

	m.SetSubscriptionUp(false)
	ok, reason = m.CheckHealth(0)
	require.False(t, ok)
	require.Contains(t, reason, "down")
}
