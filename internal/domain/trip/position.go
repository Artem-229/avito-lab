package trip

import (
	"time"

	"github.com/google/uuid"
)

type Position struct {
	ID          int64
	TripID      uuid.UUID
	Coordinates Point
	RecordedAt  time.Time
}

type PositionRequest struct {
	TripID      uuid.UUID
	DriverID    uuid.UUID
	FreshnessAt time.Time
}

type PositionCursor struct {
	FreshnessAt time.Time
	TripID      uuid.UUID
}

func (p Position) Validate(now time.Time) error {
	if err := p.Coordinates.validate("coordinates"); err != nil {
		return err
	}
	if p.RecordedAt.IsZero() || p.RecordedAt.After(now.Add(time.Minute)) {
		return &ValidationError{
			Field:   "recorded_at",
			Message: "must be present and at most one minute in the future",
		}
	}
	return nil
}
