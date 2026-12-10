package create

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
	Usecase contract.Creator
}

func (h Handler) CreateTrip(ctx context.Context, req *tripv1.CreateTripRequest) (*tripv1.Trip, error) {
	user, err := codec.ParseID("user_id", req.GetUserId())
	if err != nil {
		return nil, err
	}
	driver, err := codec.ParseID("driver_id", req.GetDriverId())
	if err != nil {
		return nil, err
	}
	if req.GetStartPoint() == nil || req.GetEndPoint() == nil {
		return nil, status.Error(codes.InvalidArgument, "start_point and end_point are required")
	}
	t, _, err := h.Usecase.CreateTrip(ctx, &domain.Trip{
		UserID: user, DriverID: driver, Start: codec.FromCoordinates(req.GetStartPoint()), End: codec.FromCoordinates(req.GetEndPoint()), Price: req.GetPrice(),
	}, nil)
	if err != nil {
		return nil, codec.RPCError(err)
	}
	return codec.ToTrip(t), nil
}
