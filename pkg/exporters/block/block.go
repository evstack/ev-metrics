package block

import (
	"context"
	"time"

	ethereum "github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/evstack/ev-metrics/pkg/metrics"
	"github.com/rs/zerolog"
)

var _ metrics.Exporter = &exporter{}

type headSource interface {
	SubscribeNewHead(ctx context.Context, ch chan<- *types.Header) (ethereum.Subscription, error)
}

type exporter struct {
	evmClient        headSource
	chainID          string
	reconnectBackoff time.Duration
	logger           zerolog.Logger
}

func NewMetricsExporter(client headSource, chainID string, logger zerolog.Logger) metrics.Exporter {
	return &exporter{
		evmClient:        client,
		chainID:          chainID,
		reconnectBackoff: 5 * time.Second,
		logger:           logger.With().Str("component", "block_monitor").Logger(),
	}
}

func (e *exporter) ExportMetrics(ctx context.Context, m *metrics.Metrics) error {
	headers := make(chan *types.Header, 10)
	sub, err := e.evmClient.SubscribeNewHead(ctx, headers)
	if err != nil {
		return err
	}
	m.SetSubscriptionUp(true)

	defer m.SetSubscriptionUp(false)
	m.InitializeBlockTimeSloThresholds(e.chainID)
	m.InitializeBlockReceiveDelaySloThresholds(e.chainID)
	m.InitializeSubscriptionMetrics(e.chainID)

	refreshTicker := time.NewTicker(10 * time.Second)
	defer refreshTicker.Stop()

	for {
		select {
		case <-ctx.Done():
			sub.Unsubscribe()
			return nil
		case subErr := <-sub.Err():
			// WebSocket subscription dropped — reconnect with backoff.
			if subErr != nil {
				e.logger.Error().Err(subErr).Msg("WebSocket subscription error, reconnecting")
			} else {
				e.logger.Warn().Msg("WebSocket subscription closed, reconnecting")
			}
			sub.Unsubscribe()
			m.SetSubscriptionUp(false)
			newSub := e.reconnectSubscription(ctx, headers)
			if newSub == nil {
				return nil
			}
			sub = newSub
			m.SetSubscriptionUp(true)
			m.RecordWsReconnect(e.chainID)
			e.logger.Info().Msg("WebSocket subscription re-established")
		case <-refreshTicker.C:
			// update time since last block metric
			m.UpdateTimeSinceLastBlock()
		case header := <-headers:
			// record block arrival time for millisecond precision
			arrivalTime := time.Now()
			m.RecordBlockTime(e.chainID, arrivalTime)
			m.RecordHeaderReceived(e.chainID, arrivalTime)
			m.RecordBlockReceiveDelay(e.chainID, max(0, arrivalTime.Sub(time.Unix(int64(header.Time), 0))))

			height := header.Number.Uint64()
			e.logger.Debug().
				Uint64("block_height", height).
				Time("arrival_time", arrivalTime).
				Msg("received block header from subscription")
		}
	}
}

// reconnectSubscription attempts to re-establish the WebSocket block header subscription
// with exponential backoff. Returns nil if the context is cancelled before reconnecting.
func (e *exporter) reconnectSubscription(ctx context.Context, headers chan *types.Header) ethereum.Subscription {
	backoff := e.reconnectBackoff
	const maxBackoff = 60 * time.Second

	for {
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(backoff):
		}

		sub, err := e.evmClient.SubscribeNewHead(ctx, headers)
		if err != nil {
			if backoff*2 < maxBackoff {
				backoff *= 2
			} else {
				backoff = maxBackoff
			}
			e.logger.Warn().Err(err).Dur("retry_in", backoff).Msg("failed to reconnect WebSocket subscription, retrying")
			continue
		}
		return sub
	}
}
