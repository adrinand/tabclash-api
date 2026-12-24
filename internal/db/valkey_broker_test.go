package db

import (
	"context"
	"io"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/adrinand/tabclash-api/internal/realtime"
)

func newLiveValkeyBroker(t *testing.T) *realtime.ValkeyBroker {
	t.Helper()
	url := strings.TrimSpace(os.Getenv("TEST_VALKEY_URL"))
	if url == "" {
		t.Skip("TEST_VALKEY_URL not set")
	}
	broker, err := realtime.NewValkeyBroker(context.Background(), realtime.Config{
		URL:    url,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("NewValkeyBroker() error = %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := broker.WaitReady(ctx); err != nil {
		broker.CloseAll()
		t.Fatalf("WaitReady() error = %v", err)
	}
	t.Cleanup(broker.CloseAll)
	return broker
}
