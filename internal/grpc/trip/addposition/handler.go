package addposition

import (
	"context"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	domain "github.com/Artem-229/avito-lab/internal/domain/trip"
	tripv1 "github.com/Artem-229/avito-lab/internal/generated/trip/v1"
	"github.com/Artem-229/avito-lab/internal/grpc/trip/codec"
	"github.com/Artem-229/avito-lab/internal/grpc/trip/contract"
)

type Handler struct {
	Usecase contract.Positions
}

func (h Handler) AddPosition(ctx context.Context, req *tripv1.AddPositionRequest) (*tripv1.Position, error) {
	id, err := codec.ParseID("trip_id", req.GetTripId())
	if err != nil {
		return nil, err
	}
	if req.GetCoordinates() == nil {
		return nil, status.Error(codes.InvalidArgument, "coordinates are required")
	}
	at := req.GetRecordedAt()
	if err := at.CheckValid(); err != nil {
		return nil, status.Error(codes.InvalidArgument, "recorded_at must be a valid timestamp")
	}
	p, err := h.Usecase.Save(ctx, domain.Position{
		TripID: id, Coordinates: codec.FromCoordinates(req.GetCoordinates()), RecordedAt: at.AsTime(),
	})
	if err != nil {
		return nil, codec.RPCError(err)
	}
	return codec.ToPosition(p), nil
}
