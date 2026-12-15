package metrics

import (
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

// Metrics contains the Prometheus collectors shared by exporters.
type Metrics struct {
	// ReferenceBlockHeight tracks the block height for reference endpoint (sequencer).
	ReferenceBlockHeight *prometheus.GaugeVec
	// CurrentBlockHeight tracks the block height for target endpoints (operator nodes).
	CurrentBlockHeight *prometheus.GaugeVec
	// BlockHeightDrift tracks the drift between reference and target endpoints for a specific node.
	BlockHeightDrift *prometheus.GaugeVec
	// BlockTime tracks the time between consecutive blocks with histogram buckets for accurate SLO calculations.
	BlockTime *prometheus.HistogramVec
	// BlockTimeSummary tracks block time with percentiles over a rolling window.
	BlockTimeSummary *prometheus.SummaryVec
	// TimeSinceLastBlock tracks seconds since last block was received.
	TimeSinceLastBlock *prometheus.GaugeVec
	// BlockReceiveDelay tracks the delay between block creation and reception with histogram buckets.
	BlockReceiveDelay *prometheus.HistogramVec
	// JsonRpcRequestDuration tracks the duration of JSON-RPC requests to the EVM node.
	JsonRpcRequestDuration *prometheus.HistogramVec
	// JsonRpcRequestDurationSummary tracks JSON-RPC request duration with percentiles over a rolling window.
	JsonRpcRequestDurationSummary *prometheus.SummaryVec
	// JsonRpcRequestSloSeconds exports constant SLO thresholds for JSON-RPC requests.
	JsonRpcRequestSloSeconds *prometheus.GaugeVec
	// BlockTimeSloSeconds exports constant SLO thresholds for block time.
	BlockTimeSloSeconds *prometheus.GaugeVec
	// BlockReceiveDelaySloSeconds exports constant SLO thresholds for block receive delay.
	BlockReceiveDelaySloSeconds *prometheus.GaugeVec
	// EndpointAvailability tracks whether an endpoint is reachable (1.0 = available, 0.0 = unavailable).
	EndpointAvailability *prometheus.GaugeVec
	// EndpointErrors tracks endpoint connection errors by type.
	EndpointErrors *prometheus.CounterVec
	// AccountBalance tracks native token balance for Celestia addresses.
	AccountBalance *prometheus.GaugeVec
	// ConsensusRpcEndpointAvailability tracks consensus RPC endpoint health.
	ConsensusRpcEndpointAvailability *prometheus.GaugeVec
	// ConsensusRpcEndpointErrors tracks consensus RPC endpoint errors by type.
	ConsensusRpcEndpointErrors *prometheus.CounterVec

	// WsReconnectsTotal tracks successful re-subscriptions of the block header WebSocket.
	WsReconnectsTotal *prometheus.CounterVec
	// LastHeaderReceivedTimestamp tracks the unix time at which the last header arrived from the subscription.
	LastHeaderReceivedTimestamp *prometheus.GaugeVec

	// health state read by the /health endpoint
	subscriptionUp     atomic.Bool
	subscriptionSeen   atomic.Bool
	subscriptionSince  atomic.Int64 // unix nanos of the first established subscription
	lastHeaderReceived atomic.Int64 // unix nanos

	// internal tracking for block time calculation (uses arrival time for ms precision)
	lastBlockArrivalTime map[string]time.Time // key: chainID

	mu sync.Mutex
}

// New creates a new Metrics instance using the default Prometheus registry
func New(namespace string) *Metrics {
	return NewWithRegistry(namespace, prometheus.DefaultRegisterer)
}

// NewWithRegistry creates a new Metrics instance with a custom registry
func NewWithRegistry(namespace string, registerer prometheus.Registerer) *Metrics {
	factory := promauto.With(registerer)
	m := &Metrics{
		ReferenceBlockHeight: factory.NewGaugeVec(
			prometheus.GaugeOpts{
				Namespace: namespace,
				Name:      "reference_block_height",
				Help:      "current block height of the reference endpoint (sequencer)",
			},
			[]string{"chain_id", "endpoint"},
		),
		CurrentBlockHeight: factory.NewGaugeVec(
			prometheus.GaugeOpts{
				Namespace: namespace,
				Name:      "target_block_height",
				Help:      "current block height of target endpoints (operator nodes)",
			},
			[]string{"chain_id", "endpoint"},
		),
		BlockHeightDrift: factory.NewGaugeVec(
			prometheus.GaugeOpts{
				Namespace: namespace,
				Name:      "block_height_drift",
				Help:      "block height difference between reference and target endpoints (positive = target behind, negative = target ahead)",
			},
			[]string{"chain_id", "target_endpoint"},
		),
		BlockTime: factory.NewHistogramVec(
			prometheus.HistogramOpts{
				Namespace: namespace,
				Name:      "block_time_seconds",
				Help:      "time between consecutive blocks with histogram buckets for accurate SLO calculations",
				Buckets:   []float64{0.1, 0.15, 0.2, 0.25, 0.3, 0.35, 0.4, 0.45, 0.5, 0.55, 0.6, 0.65, 0.7, 0.75, 0.8, 0.85, 0.9, 0.95, 1, 1.5, 2},
			},
			[]string{"chain_id"},
		),
		BlockTimeSummary: factory.NewSummaryVec(
			prometheus.SummaryOpts{
				Namespace: namespace,
				Name:      "block_time_summary_seconds",
				Help:      "block time with percentiles over a 60-second rolling window",
				Objectives: map[float64]float64{
					0.5:  0.05,
					0.9:  0.01,
					0.95: 0.01,
					0.99: 0.001,
				},
				MaxAge:     60 * time.Second,
				AgeBuckets: 6,
			},
			[]string{"chain_id"},
		),
		TimeSinceLastBlock: factory.NewGaugeVec(
			prometheus.GaugeOpts{
				Namespace: namespace,
				Name:      "time_since_last_block_seconds",
				Help:      "seconds since last block was received",
			},
			[]string{"chain_id"},
		),
		BlockReceiveDelay: factory.NewHistogramVec(
			prometheus.HistogramOpts{
				Namespace: namespace,
				Name:      "block_receive_delay_seconds",
				Help:      "delay between block creation and reception with histogram buckets",
				Buckets:   []float64{0.1, 0.25, 0.5, 1.0, 2.0, 3.0, 5.0, 10.0, 15.0, 30.0, 60.0},
			},
			[]string{"chain_id"},
		),
		JsonRpcRequestDuration: factory.NewHistogramVec(
			prometheus.HistogramOpts{
				Namespace: namespace,
				Name:      "jsonrpc_request_duration_seconds",
				Help:      "duration of JSON-RPC requests to the EVM node",
				Buckets:   []float64{0.05, 0.1, 0.15, 0.2, 0.25, 0.3, 0.35, 0.4, 0.5, 0.6, 0.7, 0.8, 0.9, 1.0},
			},
			[]string{"chain_id"},
		),
		JsonRpcRequestDurationSummary: factory.NewSummaryVec(
			prometheus.SummaryOpts{
				Namespace: namespace,
				Name:      "jsonrpc_request_duration_summary_seconds",
				Help:      "JSON-RPC request duration with percentiles over a rolling window",
				Objectives: map[float64]float64{
					0.5:  0.05,
					0.9:  0.01,
					0.95: 0.01,
					0.99: 0.001,
				},
				MaxAge:     60 * time.Second,
				AgeBuckets: 6,
			},
			[]string{"chain_id"},
		),
		JsonRpcRequestSloSeconds: factory.NewGaugeVec(
			prometheus.GaugeOpts{
				Namespace: namespace,
				Name:      "jsonrpc_request_slo_seconds",
				Help:      "SLO thresholds for JSON-RPC request duration",
			},
			[]string{"chain_id", "quantile"},
		),
		BlockTimeSloSeconds: factory.NewGaugeVec(
			prometheus.GaugeOpts{
				Namespace: namespace,
				Name:      "block_time_slo_seconds",
				Help:      "SLO thresholds for block time",
			},
			[]string{"chain_id", "quantile"},
		),
		BlockReceiveDelaySloSeconds: factory.NewGaugeVec(
			prometheus.GaugeOpts{
				Namespace: namespace,
				Name:      "block_receive_delay_slo_seconds",
				Help:      "SLO thresholds for block receive delay",
			},
			[]string{"chain_id", "quantile"},
		),
		EndpointAvailability: factory.NewGaugeVec(
			prometheus.GaugeOpts{
				Namespace: namespace,
				Name:      "endpoint_availability",
				Help:      "endpoint availability status (1.0 = available, 0.0 = unavailable)",
			},
			[]string{"chain_id", "endpoint"},
		),
		EndpointErrors: factory.NewCounterVec(
			prometheus.CounterOpts{
				Namespace: namespace,
				Name:      "endpoint_errors_total",
				Help:      "total number of endpoint connection errors by type",
			},
			[]string{"chain_id", "endpoint", "error_type"},
		),
		AccountBalance: factory.NewGaugeVec(
			prometheus.GaugeOpts{
				Namespace: namespace,
				Name:      "account_balance",
				Help:      "native token balance for celestia addresses",
			},
			[]string{"chain_id", "address", "denom"},
		),
		ConsensusRpcEndpointAvailability: factory.NewGaugeVec(
			prometheus.GaugeOpts{
				Namespace: namespace,
				Name:      "consensus_rpc_endpoint_availability",
				Help:      "consensus rpc endpoint availability status (1.0 = available, 0.0 = unavailable)",
			},
			[]string{"chain_id", "endpoint"},
		),
		ConsensusRpcEndpointErrors: factory.NewCounterVec(
			prometheus.CounterOpts{
				Namespace: namespace,
				Name:      "consensus_rpc_endpoint_errors_total",
				Help:      "total number of consensus rpc endpoint errors by type",
			},
			[]string{"chain_id", "endpoint", "error_type"},
		),
		WsReconnectsTotal: factory.NewCounterVec(
			prometheus.CounterOpts{
				Namespace: namespace,
				Name:      "ws_reconnects_total",
				Help:      "total number of successful block header WebSocket re-subscriptions",
			},
			[]string{"chain_id"},
		),
		LastHeaderReceivedTimestamp: factory.NewGaugeVec(
			prometheus.GaugeOpts{
				Namespace: namespace,
				Name:      "last_header_received_timestamp",
				Help:      "unix timestamp in seconds of the last block header received from the subscription",
			},
			[]string{"chain_id"},
		),
		lastBlockArrivalTime: make(map[string]time.Time),
	}

	return m
}

// RecordReferenceBlockHeight records the current block height of the reference endpoint
func (m *Metrics) RecordReferenceBlockHeight(chainID, endpoint string, height uint64) {
	m.ReferenceBlockHeight.WithLabelValues(chainID, endpoint).Set(float64(height))
}

// RecordCurrentBlockHeight records the current block height of a target endpoint
func (m *Metrics) RecordCurrentBlockHeight(chainID, endpoint string, height uint64) {
	m.CurrentBlockHeight.WithLabelValues(chainID, endpoint).Set(float64(height))
}

// RecordBlockHeightDrift calculates and records the drift between reference and target
func (m *Metrics) RecordBlockHeightDrift(chainID, targetEndpoint string, referenceHeight, targetHeight uint64) {
	drift := int64(referenceHeight) - int64(targetHeight)
	m.BlockHeightDrift.WithLabelValues(chainID, targetEndpoint).Set(float64(drift))
}

// uses wall clock time when blocks arrive for millisecond precision
func (m *Metrics) RecordBlockTime(chainID string, arrivalTime time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()

	lastArrival, exists := m.lastBlockArrivalTime[chainID]
	if exists {
		blockTime := arrivalTime.Sub(lastArrival)
		// only record positive durations
		if blockTime > 0 {
			m.BlockTime.WithLabelValues(chainID).Observe(blockTime.Seconds())
			m.BlockTimeSummary.WithLabelValues(chainID).Observe(blockTime.Seconds())
		}
	}

	m.updateLastBlockTimeUnsafe(chainID, arrivalTime)
}

// UpdateLastBlockTime updates the last block arrival time and resets time since last block metric
// without recording block time histogram. This is used by pollers that can't measure inter-block time.
func (m *Metrics) UpdateLastBlockTime(chainID string, arrivalTime time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.updateLastBlockTimeUnsafe(chainID, arrivalTime)
}

// updateLastBlockTimeUnsafe is an unexported helper that updates the last block arrival time
// and resets the time since last block gauge.
// This function is not thread-safe and should be called with a lock held.
func (m *Metrics) updateLastBlockTimeUnsafe(chainID string, arrivalTime time.Time) {
	// update last seen arrival time
	m.lastBlockArrivalTime[chainID] = arrivalTime
	// reset time since last block to 0
	m.TimeSinceLastBlock.WithLabelValues(chainID).Set(0)
}

// UpdateTimeSinceLastBlock updates the time_since_last_block metric for all chains
// should be called periodically to keep the metric current.
func (m *Metrics) UpdateTimeSinceLastBlock() {
	m.mu.Lock()
	defer m.mu.Unlock()

	now := time.Now()
	for chainID, lastArrival := range m.lastBlockArrivalTime {
		timeSince := now.Sub(lastArrival).Seconds()
		m.TimeSinceLastBlock.WithLabelValues(chainID).Set(timeSince)
	}
}

// RecordBlockReceiveDelay records the delay between block creation and reception
func (m *Metrics) RecordBlockReceiveDelay(chainID string, delay time.Duration) {
	m.BlockReceiveDelay.WithLabelValues(chainID).Observe(delay.Seconds())
}

// RecordJsonRpcRequestDuration records the duration of a JSON-RPC request
func (m *Metrics) RecordJsonRpcRequestDuration(chainID string, duration time.Duration) {
	m.JsonRpcRequestDuration.WithLabelValues(chainID).Observe(duration.Seconds())
	m.JsonRpcRequestDurationSummary.WithLabelValues(chainID).Observe(duration.Seconds())
}

func (m *Metrics) InitializeSubscriptionMetrics(chainID string) {
	m.WsReconnectsTotal.WithLabelValues(chainID).Add(0)
	m.LastHeaderReceivedTimestamp.WithLabelValues(chainID).Set(0)
}

// RecordWsReconnect counts a re-established header subscription.
func (m *Metrics) RecordWsReconnect(chainID string) {
	m.WsReconnectsTotal.WithLabelValues(chainID).Inc()
}

// SetSubscriptionUp records whether the block header subscription is currently established.
func (m *Metrics) SetSubscriptionUp(up bool) {
	if up && m.subscriptionSeen.CompareAndSwap(false, true) {
		m.subscriptionSince.Store(time.Now().UnixNano())
	}
	m.subscriptionUp.Store(up)
}

// RecordHeaderReceived records the arrival of a block header from the subscription.
func (m *Metrics) RecordHeaderReceived(chainID string, t time.Time) {
	m.lastHeaderReceived.Store(t.UnixNano())
	m.LastHeaderReceivedTimestamp.WithLabelValues(chainID).Set(float64(t.Unix()))
}

// CheckHealth reports whether the monitor is ready. It fails until a subscription
// has been established, while the subscription is down, and, when maxHeaderAge is
// positive, when no header has arrived for longer than maxHeaderAge (measured from
// the first subscription if no header has arrived yet).
func (m *Metrics) CheckHealth(maxHeaderAge time.Duration) (bool, string) {
	if !m.subscriptionSeen.Load() {
		return false, "not ready: block header subscription not established"
	}
	if !m.subscriptionUp.Load() {
		return false, "block header subscription is down"
	}
	if maxHeaderAge > 0 {
		last := max(m.lastHeaderReceived.Load(), m.subscriptionSince.Load())
		if age := time.Since(time.Unix(0, last)); age > maxHeaderAge {
			return false, fmt.Sprintf("no block header received for %s (limit %s)", age.Round(time.Second), maxHeaderAge)
		}
	}
	return true, ""
}

// InitializeJsonRpcSloThresholds initializes the constant SLO threshold gauges for JSON-RPC requests
func (m *Metrics) InitializeJsonRpcSloThresholds(chainID string) {
	m.JsonRpcRequestSloSeconds.WithLabelValues(chainID, "0.5").Set(0.2)
	m.JsonRpcRequestSloSeconds.WithLabelValues(chainID, "0.9").Set(0.35)
	m.JsonRpcRequestSloSeconds.WithLabelValues(chainID, "0.95").Set(0.4)
	m.JsonRpcRequestSloSeconds.WithLabelValues(chainID, "0.99").Set(0.5)
}

// InitializeBlockTimeSloThresholds initializes the constant SLO threshold gauges for block time
func (m *Metrics) InitializeBlockTimeSloThresholds(chainID string) {
	m.BlockTimeSloSeconds.WithLabelValues(chainID, "0.5").Set(2.0)
	m.BlockTimeSloSeconds.WithLabelValues(chainID, "0.9").Set(3.0)
	m.BlockTimeSloSeconds.WithLabelValues(chainID, "0.95").Set(4.0)
	m.BlockTimeSloSeconds.WithLabelValues(chainID, "0.99").Set(5.0)
}

// InitializeBlockReceiveDelaySloThresholds initializes the constant SLO threshold gauges for block receive delay
func (m *Metrics) InitializeBlockReceiveDelaySloThresholds(chainID string) {
	m.BlockReceiveDelaySloSeconds.WithLabelValues(chainID, "0.5").Set(1.0)
	m.BlockReceiveDelaySloSeconds.WithLabelValues(chainID, "0.9").Set(3.0)
	m.BlockReceiveDelaySloSeconds.WithLabelValues(chainID, "0.95").Set(5.0)
	m.BlockReceiveDelaySloSeconds.WithLabelValues(chainID, "0.99").Set(10.0)
}

// RecordEndpointAvailability records whether an endpoint is reachable
// available should be true if endpoint is reachable, false otherwise
func (m *Metrics) RecordEndpointAvailability(chainID, endpoint string, available bool) {
	value := 0.0
	if available {
		value = 1.0
	}
	m.EndpointAvailability.WithLabelValues(chainID, endpoint).Set(value)
}

// RecordEndpointError records an endpoint connection error with its type
func (m *Metrics) RecordEndpointError(chainID, endpoint, errorType string) {
	m.EndpointErrors.WithLabelValues(chainID, endpoint, errorType).Inc()
}

// RecordAccountBalance records the native token balance for a celestia address
func (m *Metrics) RecordAccountBalance(chainID, address, denom string, balance float64) {
	m.AccountBalance.WithLabelValues(chainID, address, denom).Set(balance)
}

// RecordConsensusRpcEndpointAvailability records whether a consensus rpc endpoint is reachable
func (m *Metrics) RecordConsensusRpcEndpointAvailability(chainID, endpoint string, available bool) {
	value := 0.0
	if available {
		value = 1.0
	}
	m.ConsensusRpcEndpointAvailability.WithLabelValues(chainID, endpoint).Set(value)
}

// RecordConsensusRpcEndpointError records a consensus rpc endpoint error with its type
func (m *Metrics) RecordConsensusRpcEndpointError(chainID, endpoint, errorType string) {
	m.ConsensusRpcEndpointErrors.WithLabelValues(chainID, endpoint, errorType).Inc()
}
