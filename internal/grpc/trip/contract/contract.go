package contract

import (
	"context"

	"github.com/google/uuid"

	domain "github.com/Artem-229/avito-lab/internal/domain/trip"
)

type Creator interface {
	CreateTrip(context.Context, *domain.Trip, *uuid.UUID) (*domain.Trip, bool, error)
}
type Getter interface {
	GetTrip(context.Context, uuid.UUID) (*domain.Trip, error)
}
type Finisher interface {
	FinishTrip(context.Context, uuid.UUID) (*domain.Trip, error)
}
type Positions interface {
	Save(context.Context, domain.Position) (domain.Position, error)
	List(context.Context, uuid.UUID) ([]domain.Position, error)
}
