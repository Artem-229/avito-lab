package codec

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	domain "github.com/Artem-229/avito-lab/internal/domain/trip"
	tripv1 "github.com/Artem-229/avito-lab/internal/generated/trip/v1"
)

func ParseID(field, input string) (uuid.UUID, error) {
	id, err := uuid.Parse(input)
	if err != nil || id == uuid.Nil {
		return uuid.Nil, status.Error(codes.InvalidArgument, fmt.Sprintf("%s must be a nonzero UUID", field))
	}
	return id, nil
}

func RPCError(err error) error {
	var validation *domain.ValidationError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &validation):
		return status.Error(codes.InvalidArgument, validation.Error())
	case errors.Is(err, domain.ErrTripNotFound):
		return status.Error(codes.NotFound, "trip not found")
	case errors.Is(err, domain.ErrTripCompleted):
		return status.Error(codes.FailedPrecondition, "trip already completed")
	case errors.Is(err, domain.ErrDriverBusy):
		return status.Error(codes.AlreadyExists, "driver is busy")
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return status.FromContextError(err).Err()
	default:
		return status.Error(codes.Internal, "internal error")
	}
}

func FromCoordinates(p *tripv1.Coordinates) domain.Point {
	return domain.Point{Latitude: p.GetLatitude(), Longitude: p.GetLongitude()}
}

func toCoordinates(p domain.Point) *tripv1.Coordinates {
	return &tripv1.Coordinates{Latitude: p.Latitude, Longitude: p.Longitude}
}

func timestamp(t *time.Time) *timestamppb.Timestamp {
	if t == nil || t.IsZero() {
		return nil
	}
	return timestamppb.New(*t)
}

func ToTrip(t *domain.Trip) *tripv1.Trip {
	if t == nil {
		return nil
	}
	var state tripv1.TripStatus
	switch t.Status {
	case domain.StatusActive:
		state = tripv1.TripStatus_TRIP_STATUS_ACTIVE
	case domain.StatusCompleted:
		state = tripv1.TripStatus_TRIP_STATUS_COMPLETED
	}
	return &tripv1.Trip{
		Id: t.ID.String(), UserId: t.UserID.String(), DriverId: t.DriverID.String(),
		StartPoint: toCoordinates(t.Start), EndPoint: toCoordinates(t.End), Price: t.Price, Status: state,
		StartedAt: timestamp(&t.StartedAt), FinishedAt: timestamp(t.FinishedAt), LastPositionAt: timestamp(t.LastPositionAt),
	}
}

func ToPosition(p domain.Position) *tripv1.Position {
	return &tripv1.Position{Id: p.ID, TripId: p.TripID.String(), Coordinates: toCoordinates(p.Coordinates), RecordedAt: timestamp(&p.RecordedAt)}
}
