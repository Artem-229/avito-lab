package positions

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"

	"github.com/google/uuid"

	domain "github.com/Artem-229/avito-lab/internal/domain/trip"
	api "github.com/Artem-229/avito-lab/internal/generated"
	"github.com/Artem-229/avito-lab/internal/http/domainerror"
	"github.com/Artem-229/avito-lab/internal/http/response"
)

//go:generate go tool mockgen -source=handler.go -destination=mocks_test.go -package=positions

type usecase interface {
	Save(context.Context, domain.Position) (domain.Position, error)
	List(context.Context, uuid.UUID) ([]domain.Position, error)
}

type Handler struct {
	usecase usecase
}

func New(u usecase) *Handler { return &Handler{usecase: u} }

func (h *Handler) CreateTripPosition(w http.ResponseWriter, r *http.Request, tripID api.TripId) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil {
		domainerror.WriteParamError(w, r, fmt.Errorf("read position: %w", err))
		return
	}

	var req api.CreateTripPositionJSONRequestBody
	if err := json.Unmarshal(body, &req); err != nil {
		domainerror.WriteParamError(w, r, fmt.Errorf("decode position: %w", err))
		return
	}

	point, err := h.usecase.Save(r.Context(), domain.Position{
		TripID:     tripID,
		RecordedAt: req.RecordedAt,
		Coordinates: domain.Point{
			Latitude:  req.Coordinates.Latitude,
			Longitude: req.Coordinates.Longitude,
		},
	})
	if err != nil {
		domainerror.WriteError(w, r, err)
		return
	}
	response.WriteJSON(r.Context(), w, http.StatusCreated, toAPIPosition(point))
}

func (h *Handler) ListTripPositions(w http.ResponseWriter, r *http.Request, tripID api.TripId) {
	points, err := h.usecase.List(r.Context(), tripID)
	if err != nil {
		domainerror.WriteError(w, r, err)
		return
	}
	positions := make([]api.TripPosition, len(points))
	for i, point := range points {
		positions[i] = toAPIPosition(point)
	}
	response.WriteJSON(r.Context(), w, http.StatusOK, api.TripPositionsResponse{Positions: positions})
}

func toAPIPosition(point domain.Position) api.TripPosition {
	return api.TripPosition{
		Id:         point.ID,
		TripId:     point.TripID,
		RecordedAt: point.RecordedAt.UTC(),
		Coordinates: api.Coordinates{
			Latitude:  point.Coordinates.Latitude,
			Longitude: point.Coordinates.Longitude,
		},
	}
}
