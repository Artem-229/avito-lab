package listpositions

import (
	"context"

	tripv1 "github.com/Artem-229/avito-lab/internal/generated/trip/v1"
	"github.com/Artem-229/avito-lab/internal/grpc/trip/codec"
	"github.com/Artem-229/avito-lab/internal/grpc/trip/contract"
)

type Handler struct {
	Usecase contract.Positions
}

func (h Handler) ListPositions(ctx context.Context, req *tripv1.ListPositionsRequest) (*tripv1.ListPositionsResponse, error) {
	id, err := codec.ParseID("trip_id", req.GetTripId())
	if err != nil {
		return nil, err
	}
	points, err := h.Usecase.List(ctx, id)
	if err != nil {
		return nil, codec.RPCError(err)
	}
	result := make([]*tripv1.Position, 0, len(points))
	for _, p := range points {
		result = append(result, codec.ToPosition(p))
	}
	return &tripv1.ListPositionsResponse{Positions: result}, nil
}
