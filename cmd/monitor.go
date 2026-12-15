package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/evstack/ev-metrics/internal/clients/evm"
	"github.com/evstack/ev-metrics/pkg/exporters/balance"
	"github.com/evstack/ev-metrics/pkg/exporters/block"
	"github.com/evstack/ev-metrics/pkg/exporters/drift"
	"github.com/evstack/ev-metrics/pkg/exporters/jsonrpc"
	"github.com/evstack/ev-metrics/pkg/metrics"
	"github.com/evstack/ev-metrics/pkg/utils"
	"github.com/rs/zerolog"
	"github.com/spf13/cobra"
)

const (
	flagEvmWSURL              = "evm-ws-url"
	flagEvmRpcURL             = "evm-rpc-url"
	flagDuration              = "duration"
	flagVerbose               = "verbose"
	flagLogFormat             = "log-format"
	flagPort                  = "port"
	flagChain                 = "chain-id"
	flagReferenceNode         = "reference-node"
	flagFullNodes             = "full-nodes"
	flagPollingInterval       = "polling-interval"
	flagJsonRpcScrapeInterval = "jsonrpc-scrape-interval"
	flagBalanceAddresses      = "balance.addresses"
	flagBalanceRpcUrls        = "balance.consensus-rpc-urls"
	flagBalanceToken          = "balance.token"
	flagBalanceScrapeInterval = "balance.scrape-interval"
	flagHealthMaxHeaderAge    = "health-max-header-age"

	metricsPath = "/metrics"
)

var flags flagValues

type flagValues struct {
	evmWSURL              string
	evmRpcURL             string
	duration              int
	verbose               bool
	logFormat             string
	port                  int
	chainID               string
	referenceNode         string
	fullNodes             string
	pollingInterval       int
	jsonRpcScrapeInterval int
	balanceAddresses      string
	balanceRpcUrls        string
	balanceToken          string
	balanceScrapeInterval int
	healthMaxHeaderAge    int
}

func NewMonitorCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "monitor",
		Short: "Monitor EVM block headers and export Prometheus metrics",
		RunE:  monitorAndExportMetrics,
	}

	cmd.Flags().StringVar(&flags.evmWSURL, flagEvmWSURL, "ws://localhost:8546", "EVM client WebSocket URL")
	cmd.Flags().StringVar(&flags.evmRpcURL, flagEvmRpcURL, "", "EVM client JSON-RPC URL for health checks (optional, enables JSON-RPC monitoring)")
	cmd.Flags().IntVar(&flags.duration, flagDuration, 0, "Duration in seconds to stream (0 = infinite)")
	cmd.Flags().BoolVar(&flags.verbose, flagVerbose, false, "Enable verbose logging")
	cmd.Flags().StringVar(&flags.logFormat, flagLogFormat, "console", "Log output format: console or json")
	cmd.Flags().IntVar(&flags.port, flagPort, 2112, "HTTP server port for metrics")
	cmd.Flags().StringVar(&flags.chainID, flagChain, "testnet", "chainID identifier for metrics labels")
	cmd.Flags().StringVar(&flags.referenceNode, flagReferenceNode, "", "Reference node RPC endpoint URL (sequencer) for drift monitoring")
	cmd.Flags().StringVar(&flags.fullNodes, flagFullNodes, "", "Comma-separated list of full node RPC endpoint URLs for drift monitoring")
	cmd.Flags().IntVar(&flags.pollingInterval, flagPollingInterval, 10, "Polling interval in seconds for checking node block heights (default: 10)")
	cmd.Flags().IntVar(&flags.jsonRpcScrapeInterval, flagJsonRpcScrapeInterval, 10, "JSON-RPC health check scrape interval in seconds (default: 10)")
	cmd.Flags().StringVar(&flags.balanceAddresses, flagBalanceAddresses, "", "Comma-separated celestia addresses to monitor (enables balance checking)")
	cmd.Flags().StringVar(&flags.balanceRpcUrls, flagBalanceRpcUrls, "", "Comma-separated consensus rpc urls for balance queries (required if balance.addresses is set)")
	cmd.Flags().StringVar(&flags.balanceToken, flagBalanceToken, "", "Token sent as x-token gRPC metadata on balance queries to every consensus rpc url (optional, e.g. for DA-proxy)")
	cmd.Flags().IntVar(&flags.balanceScrapeInterval, flagBalanceScrapeInterval, 30, "Balance check scrape interval in seconds (default: 30)")
	cmd.Flags().IntVar(&flags.healthMaxHeaderAge, flagHealthMaxHeaderAge, 0, "/health fails when no block header has arrived for this many seconds (0 = disabled, only subscription state is checked)")

	return cmd
}

func newLogger(format string, verbose bool, w io.Writer) (zerolog.Logger, error) {
	switch format {
	case "console":
		w = zerolog.ConsoleWriter{Out: w, TimeFormat: time.RFC3339}
	case "json":
	default:
		return zerolog.Logger{}, fmt.Errorf("invalid --%s %q: must be console or json", flagLogFormat, format)
	}

	logLevel := zerolog.InfoLevel
	if verbose {
		logLevel = zerolog.DebugLevel
	}
	return zerolog.New(w).Level(logLevel).With().Timestamp().Logger(), nil
}

func monitorAndExportMetrics(_ *cobra.Command, _ []string) error {
	logger, err := newLogger(flags.logFormat, flags.verbose, os.Stdout)
	if err != nil {
		return err
	}

	// setup context with signal handling for graceful shutdown
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// log when signal is received
	go func() {
		<-ctx.Done()
		logger.Info().Msg("received shutdown signal (Ctrl+C), shutting down gracefully...")
	}()

	evmClient, err := evm.NewClient(ctx, flags.evmWSURL, flags.evmRpcURL, logger)
	if err != nil {
		return fmt.Errorf("failed to connect to EVM client: %w", err)
	}

	defer evmClient.Close()

	// Setup timeout if specified
	if flags.duration > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(flags.duration)*time.Second)
		defer cancel()
	}

	exporters := []metrics.Exporter{
		block.NewMetricsExporter(evmClient, flags.chainID, logger),
	}

	if flags.referenceNode != "" && flags.fullNodes != "" {
		fullNodeList := strings.Split(flags.fullNodes, ",")
		exporters = append(exporters, drift.NewMetricsExporter(flags.chainID, flags.referenceNode, fullNodeList, flags.pollingInterval, logger))
	}

	// Start JSON-RPC health monitoring if evm-rpc-url is provided
	if flags.evmRpcURL != "" {
		exporters = append(exporters, jsonrpc.NewMetricsExporter(flags.chainID, evmClient, flags.jsonRpcScrapeInterval, logger))
	}

	// start balance monitoring if balance.addresses is provided
	if flags.balanceAddresses != "" {
		if flags.balanceRpcUrls == "" {
			return fmt.Errorf("--balance.consensus-rpc-urls is required when --balance.addresses is set")
		}

		addressList := strings.Split(flags.balanceAddresses, ",")
		rpcUrls := strings.Split(flags.balanceRpcUrls, ",")

		exporters = append(exporters, balance.NewMetricsExporter(
			flags.chainID,
			addressList,
			rpcUrls,
			flags.balanceToken,
			flags.balanceScrapeInterval,
			logger,
		))

		logger.Info().
			Strs("addresses", addressList).
			Strs("rpc_urls", utils.RedactEndpoints(rpcUrls)).
			Int("scrape_interval", flags.balanceScrapeInterval).
			Msg("balance monitoring enabled")
	}

	err = metrics.StartServer(ctx, metricsPath, flags.port, time.Duration(flags.healthMaxHeaderAge)*time.Second, logger, exporters...)

	// context.Canceled (shutdown) and context.DeadlineExceeded (--duration) are clean exits
	if err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
		return err
	}

	logger.Info().Msg("shutdown complete")
	return nil
}
