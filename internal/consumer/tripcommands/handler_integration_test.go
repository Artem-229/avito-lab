//go:build integration

package tripcommands

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kgo"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	tracenoop "go.opentelemetry.io/otel/trace/noop"

	"github.com/Artem-229/avito-lab/internal/infra/kafka"
	"github.com/Artem-229/avito-lab/internal/infra/postgres/transaction"
	"github.com/Artem-229/avito-lab/internal/repository/processedcommand"
	triprepo "github.com/Artem-229/avito-lab/internal/repository/trip"
	"github.com/Artem-229/avito-lab/internal/repository/triphistory"
	"github.com/Artem-229/avito-lab/internal/usecase/trip/create"
)

func TestKafkaCommandsReachPostgres(t *testing.T) {
	dbURL, brokerEnv := os.Getenv("TEST_DATABASE_URL"), os.Getenv("TEST_BROKER_BROKERS")
	if dbURL == "" || brokerEnv == "" {
		t.Fatal("TEST_DATABASE_URL and TEST_BROKER_BROKERS are required for Kafka integration")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	brokers := strings.Split(brokerEnv, ",")
	db, err := pgxpool.New(ctx, dbURL)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	client, err := kgo.NewClient(kgo.SeedBrokers(brokers...))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	suffix := uuid.NewString()
	commandsTopic, dlq, group := "test.trip.commands."+suffix, "test.trip.dlq."+suffix, "test-trip-service-"+suffix
	admin := kadm.NewClient(client)
	topics, err := admin.CreateTopics(ctx, 2, 1, nil, commandsTopic, dlq)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer stop()
		results, err := admin.DeleteTopics(cleanup, commandsTopic, dlq)
		if err != nil {
			t.Errorf("delete integration topics: %v", err)
			return
		}
		if err := results.Error(); err != nil {
			t.Errorf("delete integration topics: %v", err)
		}
	}()
	if err := topics.Error(); err != nil {
		t.Fatal(err)
	}

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	tracer, meter := tracenoop.NewTracerProvider().Tracer("test"), metricnoop.NewMeterProvider().Meter("test")
	publisher, err := kafka.NewPublisher(brokers, "unused.events", commandsTopic, group, 5*time.Second, logger, tracer, meter)
	if err != nil {
		t.Fatal(err)
	}
	defer publisher.Close()

	uc := create.New(&create.Deps{
		TxManager: transaction.NewTxManager(db, 5*time.Second),
		Trips:     triprepo.NewTripsRepository(db), TripsHistory: triphistory.NewTripsHistoryRepository(db),
		Commands: processedcommand.New(db),
	})
	handler, err := New(uc, publisher, dlq, 5*time.Second, logger, tracer, meter)
	if err != nil {
		t.Fatal(err)
	}
	consumer := kafka.Consumer{Brokers: brokers, Topic: commandsTopic, Group: group, Workers: 2, Timeout: 5 * time.Second, Logger: logger, Handle: handler.Handle}

	command1, command2, userID, driver1, driver2 := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	defer func() {
		cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer stop()
		if _, err := db.Exec(cleanup, "DELETE FROM trips WHERE user_id = $1", userID); err != nil {
			t.Error(err)
		}
	}()

	pollCtx, stopPoll := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- consumer.Run(pollCtx, ctx) }()
	defer func() {
		stopPoll()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(5 * time.Second):
			t.Error("Kafka consumer did not stop")
		}
	}()

	body := func(id, driver uuid.UUID) []byte {
		return []byte(fmt.Sprintf(`{"command_id":%q,"user_id":%q,"driver_id":%q,"start_point":{"latitude":1,"longitude":2},"end_point":{"latitude":3,"longitude":4},"price":15,"issued_at":"2026-01-02T03:04:05Z"}`, id, userID, driver))
	}

	if err := client.ProduceSync(ctx,
		&kgo.Record{Topic: commandsTopic, Key: []byte(driver1.String()), Value: body(command1, driver1)},
		&kgo.Record{Topic: commandsTopic, Key: []byte(driver1.String()), Value: body(command1, driver1)},
		&kgo.Record{Topic: commandsTopic, Key: []byte(driver2.String()), Value: []byte("{")},
		&kgo.Record{Topic: commandsTopic, Key: []byte(driver2.String()), Value: body(command2, driver2)},
	).FirstErr(); err != nil {
		t.Fatal(err)
	}

	assertMalformedCommandReachedDLQ(t, ctx, brokers, dlq, commandsTopic)

	ticker := time.NewTicker(150 * time.Millisecond)
	defer ticker.Stop()
	for {
		var trips, inbox int
		if err := db.QueryRow(ctx, "SELECT (SELECT count(*) FROM trips WHERE user_id = $1), (SELECT count(*) FROM processed_commands WHERE command_id IN ($2, $3))", userID, command1, command2).Scan(&trips, &inbox); err != nil {
			t.Fatal(err)
		}
		groups, err := admin.Lag(ctx, group)
		groupLag := groups[group]
		if err == nil && groupLag.Error() == nil && groupLag.Lag[commandsTopic] != nil &&
			groupLag.Lag.Total() == 0 && trips == 2 && inbox == 2 {
			return
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
			t.Fatalf("commands failed to drain: trips=%d inbox=%d lag=%v: %v", trips, inbox, groupLag.Lag, ctx.Err())
		}
	}
}

func assertMalformedCommandReachedDLQ(t *testing.T, ctx context.Context, brokers []string, dlq, commandsTopic string) {
	t.Helper()
	reader, err := kgo.NewClient(kgo.SeedBrokers(brokers...), kgo.ConsumeTopics(dlq))
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	fetched := reader.PollRecords(ctx, 1)
	if err := fetched.Err(); err != nil {
		t.Fatal(err)
	}
	records := fetched.Records()
	if len(records) != 1 || string(records[0].Value) != "{" {
		t.Fatalf("DLQ records = %v", records)
	}
	headers := make(map[string]string, len(records[0].Headers))
	for _, h := range records[0].Headers {
		headers[h.Key] = string(h.Value)
	}
	if headers["dlq.original_topic"] != commandsTopic || headers["dlq.reason"] != "invalid_json" {
		t.Fatalf("DLQ headers = %v", headers)
	}
}
