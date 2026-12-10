package positions

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"go.uber.org/mock/gomock"

	domain "github.com/Artem-229/avito-lab/internal/domain/trip"
)

func TestCreateTripPosition(t *testing.T) {
	id := uuid.New()
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	point := domain.Position{
		TripID:     id,
		RecordedAt: at,
		Coordinates: domain.Point{
			Latitude:  59.9,
			Longitude: 30.3,
		},
	}
	saved := point
	saved.ID = 42
	body := `{"coordinates":{"latitude":59.9,"longitude":30.3},"recorded_at":"` + at.Format(time.RFC3339) + `"}`

	for _, tt := range []struct {
		name       string
		body       string
		input      *domain.Position
		saved      domain.Position
		usecaseErr error
		wantStatus int
		wantBody   string
	}{
		{
			name:       "create",
			body:       body,
			input:      &point,
			saved:      saved,
			wantStatus: http.StatusCreated,
			wantBody:   `"id":42`,
		},
		{
			name:       "trailing JSON",
			body:       body + " {}",
			wantStatus: http.StatusBadRequest,
			wantBody:   `"code":"invalid_request"`,
		},
		{
			name:       "completed",
			body:       body,
			input:      &point,
			usecaseErr: domain.ErrTripCompleted,
			wantStatus: http.StatusConflict,
			wantBody:   `"code":"trip_completed"`,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			uc := NewMockusecase(gomock.NewController(t))
			req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(tt.body))
			rec := httptest.NewRecorder()
			if tt.input != nil {
				uc.EXPECT().Save(req.Context(), *tt.input).Return(tt.saved, tt.usecaseErr)
			}

			New(uc).CreateTripPosition(rec, req, id)
			if rec.Code != tt.wantStatus || !strings.Contains(rec.Body.String(), tt.wantBody) {
				t.Fatalf("response = %d %s, want %d with %q", rec.Code, rec.Body.String(), tt.wantStatus, tt.wantBody)
			}
		})
	}
}

func TestListTripPositions(t *testing.T) {
	id := uuid.New()
	for _, tt := range []struct {
		name       string
		usecaseErr error
		wantStatus int
		wantBody   string
	}{
		{
			name:       "empty route",
			wantStatus: http.StatusOK,
			wantBody:   `{"positions":[]}`,
		},
		{
			name:       "missing route",
			usecaseErr: domain.ErrTripNotFound,
			wantStatus: http.StatusNotFound,
			wantBody:   `"code":"trip_not_found"`,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			uc := NewMockusecase(gomock.NewController(t))
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			rec := httptest.NewRecorder()
			uc.EXPECT().List(req.Context(), id).Return(nil, tt.usecaseErr)

			New(uc).ListTripPositions(rec, req, id)
			if rec.Code != tt.wantStatus || !strings.Contains(rec.Body.String(), tt.wantBody) {
				t.Fatalf("response = %d %s, want %d with %q", rec.Code, rec.Body.String(), tt.wantStatus, tt.wantBody)
			}
		})
	}
}
