package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/getsentry/sentry-go"

	"github.com/getlago/lago/events-processor/config/tracing"
	"github.com/getlago/lago/events-processor/processors"
	"github.com/getlago/lago/events-processor/utils"
)

const (
	envEnv       = "ENV"
	envSentryDsn = "SENTRY_DSN"
	envPipeline  = "LAGO_EVENTS_PROCESSOR_PIPELINE"

	pipelineEvents        = "events"
	pipelineProductEvents = "product_events"
)

func main() {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	env := utils.GetEnvOrDefault(envEnv, "development")

	// Each pipeline runs in its own deployment, so a product events failure or
	// backlog never holds back the subscription events.
	pipeline := utils.GetEnvOrDefault(envPipeline, pipelineEvents)
	if pipeline != pipelineEvents && pipeline != pipelineProductEvents {
		panic(fmt.Sprintf("%s must be %q or %q, got %q", envPipeline, pipelineEvents, pipelineProductEvents, pipeline))
	}

	logLevel := slog.LevelInfo
	if env == "development" {
		logLevel = slog.LevelDebug
	}

	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{
		Level: logLevel,
	})).With("service", "post_process", "pipeline", pipeline)
	slog.SetDefault(logger)

	setupGracefulShutdown(cancel)

	tracerProvider := tracing.InitTracerProvider()
	if tracerProvider == nil {
		slog.Error("Failed to initialize tracer provider, tracing disabled")
	} else {
		defer tracerProvider.Stop()
		tracing.InitTracer(tracerProvider)
	}

	err := sentry.Init(sentry.ClientOptions{
		Dsn:              os.Getenv(envSentryDsn),
		Environment:      env,
		Debug:            false,
		AttachStacktrace: true,
	})

	if err != nil {
		fmt.Printf("Sentry initialization failed: %v\n", err)
	}

	defer sentry.Flush(2 * time.Second)

	config := &processors.Config{
		TracerProvider: tracerProvider,
	}

	// start processing events & loop forever
	if pipeline == pipelineProductEvents {
		processors.StartProcessingProductEvents(ctx, config)
	} else {
		processors.StartProcessingEvents(ctx, config)
	}
}

func setupGracefulShutdown(cancel context.CancelFunc) {
	signChan := make(chan os.Signal, 1)
	signal.Notify(signChan, syscall.SIGINT, syscall.SIGTERM)

	go func() {
		sig := <-signChan
		slog.Info("Received shutdown signal", slog.String("signal", sig.String()))
		cancel()
	}()
}
