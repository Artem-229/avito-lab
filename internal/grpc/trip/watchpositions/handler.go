package watchpositions

import (
	"context"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	domain "github.com/Artem-229/avito-lab/internal/domain/trip"
	tripv1 "github.com/Artem-229/avito-lab/internal/generated/trip/v1"
	"github.com/Artem-229/avito-lab/internal/grpc/trip/codec"
	"github.com/Artem-229/avito-lab/internal/grpc/trip/contract"
	"github.com/Artem-229/avito-lab/internal/usecase/trip/positionfeed"
)

type Handler struct {
	Usecase      contract.Getter
	Feed         *positionfeed.Feed
	QueryTimeout time.Duration
}

func (h Handler) WatchTripPositions(req *tripv1.WatchTripPositionsRequest, stream tripv1.TripService_WatchTripPositionsServer) error {
	id, err := codec.ParseID("trip_id", req.GetTripId())
	if err != nil {
		return err
	}

	sub, unsubscribe := h.Feed.Subscribe(id)
	defer unsubscribe()

	ctx, cancel := context.WithTimeout(stream.Context(), h.QueryTimeout)
	t, err := h.Usecase.GetTrip(ctx, id)
	cancel()
	if err != nil {
		return codec.RPCError(err)
	}
	if t.Status != domain.StatusActive {
		return codec.RPCError(domain.ErrTripCompleted)
	}

	sent := make(chan error, 1)
	sendCtx, stopSend := context.WithCancel(stream.Context())
	defer stopSend()

	go func() {
		for p := range sub.Positions {
			if err := sendCtx.Err(); err != nil {
				sent <- err
				return
			}
			if err := stream.Send(codec.ToPosition(p)); err != nil {
				sent <- err
				return
			}
		}
		sent <- nil
	}()

	select {
	case err := <-sent:
		if err != nil {
			return err
		}
		if sub.Slow() {
			return status.Error(codes.ResourceExhausted, "subscriber is too slow")
		}
		return nil
	case <-sub.Done:
		if sub.Slow() {
			return status.Error(codes.ResourceExhausted, "subscriber is too slow")
		}

		// Allow buffered positions to finish without making shutdown wait for a stuck client.
		drain := time.NewTimer(h.QueryTimeout)
		defer drain.Stop()
		select {
		case err := <-sent:
			return err
		case <-drain.C:
			return status.Error(codes.DeadlineExceeded, "subscriber drain timed out")
		case <-stream.Context().Done():
			return status.FromContextError(stream.Context().Err()).Err()
		}
	case <-stream.Context().Done():
		return status.FromContextError(stream.Context().Err()).Err()
	}
}
