package kafka

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"
)

type Consumer struct {
	Brokers []string
	Topic   string
	Group   string
	Workers int
	Timeout time.Duration
	Logger  *slog.Logger
	Handle  func(context.Context, *kgo.Record) error
}

func (c Consumer) Run(ctx, workCtx context.Context) error {
	c.Logger.InfoContext(ctx, "Kafka consumer started", "topic", c.Topic, "group", c.Group)
	defer c.Logger.InfoContext(ctx, "Kafka consumer stopped", "topic", c.Topic, "group", c.Group)

	for ctx.Err() == nil && workCtx.Err() == nil {
		client, err := kgo.NewClient(kgo.SeedBrokers(c.Brokers...), kgo.ConsumerGroup(c.Group),
			kgo.ConsumeTopics(c.Topic), kgo.DisableAutoCommit(), kgo.BlockRebalanceOnPoll(),
			kgo.DialTimeout(c.Timeout), kgo.RequestTimeoutOverhead(c.Timeout))
		if err != nil {
			return fmt.Errorf("create Kafka consumer: %w", err)
		}

		err = c.consume(ctx, workCtx, client)
		client.CloseAllowingRebalance()
		if err != nil {
			c.Logger.ErrorContext(ctx, "leaving Kafka group after failed delivery or commit", "err", err)
		}
	}
	return nil
}

func (c Consumer) consume(ctx, workCtx context.Context, client *kgo.Client) error {
	for ctx.Err() == nil && workCtx.Err() == nil {
		fetched := client.PollRecords(ctx, c.Workers)
		if err := fetched.Err(); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			if fetched.IsClientClosed() {
				return err
			}
			c.Logger.WarnContext(ctx, "Kafka fetch failed", "err", err)
		}

		var wg sync.WaitGroup
		failures := make(chan error, c.Workers)
		fetched.EachPartition(func(p kgo.FetchTopicPartition) {
			if len(p.Records) == 0 {
				return
			}

			wg.Go(func() {
				for _, rec := range p.Records {
					if ctx.Err() != nil || workCtx.Err() != nil {
						return
					}
					if err := c.Handle(workCtx, rec); err != nil {
						failures <- fmt.Errorf("handle partition %d offset %d: %w", p.Partition, rec.Offset, err)
						return
					}

					commitCtx, cancel := context.WithTimeout(workCtx, c.Timeout)
					err := client.CommitRecords(commitCtx, rec)
					cancel()
					if err != nil {
						failures <- fmt.Errorf("commit partition %d offset %d: %w", p.Partition, rec.Offset, err)
						return
					}
				}
			})
		})

		wg.Wait()
		close(failures)

		var failed error
		for err := range failures {
			failed = errors.Join(failed, err)
		}
		if failed != nil {
			return failed
		}
		client.AllowRebalance()
	}
	return nil
}
