package finish

import (
	"context"

	tripv1 "github.com/Artem-229/avito-lab/internal/generated/trip/v1"
	"github.com/Artem-229/avito-lab/internal/grpc/trip/codec"
	"github.com/Artem-229/avito-lab/internal/grpc/trip/contract"
)

type Handler struct {
	Usecase contract.Finisher
}

func (h Handler) FinishTrip(ctx context.Context, req *tripv1.FinishTripRequest) (*tripv1.Trip, error) {
	id, err := codec.ParseID("trip_id", req.GetTripId())
	if err != nil {
		return nil, err
	}
	t, err := h.Usecase.FinishTrip(ctx, id)
	if err != nil {
		return nil, codec.RPCError(err)
	}
	return codec.ToTrip(t), nil
}
