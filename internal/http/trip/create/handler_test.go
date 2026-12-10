package create_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"go.uber.org/mock/gomock"

	domain "github.com/Artem-229/avito-lab/internal/domain/trip"
	api "github.com/Artem-229/avito-lab/internal/generated"
	"github.com/Artem-229/avito-lab/internal/http/trip/create"
)

func TestCreateTripHandler(t *testing.T) {
	userID, driverID, tripID := uuid.New(), uuid.New(), uuid.New()
	validBody := `{"user_id":"` + userID.String() + `","driver_id":"` + driverID.String() + `","start_point":{"latitude":59.9,"longitude":30.3},"end_point":{"latitude":59.8,"longitude":30.2},"price":1450}`
	input := &domain.Trip{
		UserID:   userID,
		DriverID: driverID,
		Start: domain.Point{
			Latitude:  59.9,
			Longitude: 30.3,
		},
		End: domain.Point{
			Latitude:  59.8,
			Longitude: 30.2,
		},
		Price: 1450,
	}
	dbErr := errors.New("secret database details")

	tests := []struct {
		name         string
		body         string
		input        *domain.Trip
		trip         *domain.Trip
		created      bool
		usecaseErr   error
		wantStatus   int
		wantCode     string
		wantTripID   uuid.UUID
		wantLocation string
		hiddenText   string
	}{
		{
			name:  "created",
			body:  validBody,
			input: input,
			trip: &domain.Trip{
				ID:       tripID,
				UserID:   userID,
				DriverID: driverID,
			},
			created:      true,
			wantStatus:   http.StatusCreated,
			wantTripID:   tripID,
			wantLocation: "/api/v1/trips/" + tripID.String(),
		},
		{
			name:       "driver busy",
			body:       validBody,
			input:      input,
			usecaseErr: domain.ErrDriverBusy,
			wantStatus: http.StatusConflict,
			wantCode:   "driver_busy",
		},
		{
			name:       "invalid JSON",
			body:       `{"user_id":`,
			wantStatus: http.StatusBadRequest,
			wantCode:   "invalid_request",
		},
		{
			name:       "internal error",
			body:       validBody,
			input:      input,
			usecaseErr: dbErr,
			wantStatus: http.StatusInternalServerError,
			wantCode:   "internal_error",
			hiddenText: "secret",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			uc := NewMocktripUsecase(gomock.NewController(t))
			req := httptest.NewRequest(http.MethodPost, "/api/v1/trips", strings.NewReader(tt.body))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()

			if tt.input != nil {
				uc.EXPECT().CreateTrip(req.Context(), tt.input, (*uuid.UUID)(nil)).
					Return(tt.trip, tt.created, tt.usecaseErr)
			}

			create.New(uc).CreateTrip(rec, req, api.CreateTripParams{})
			if rec.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d", rec.Code, tt.wantStatus)
			}
			if got := rec.Header().Get("Location"); got != tt.wantLocation {
				t.Fatalf("Location = %q, want %q", got, tt.wantLocation)
			}
			if tt.wantCode == "" {
				var got api.Trip
				if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
					t.Fatal(err)
				}
				if got.Id != tt.wantTripID {
					t.Fatalf("trip id = %v, want %v", got.Id, tt.wantTripID)
				}
				return
			}

			var got api.Problem
			if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			if got.Code != tt.wantCode {
				t.Fatalf("problem code = %q, want %q", got.Code, tt.wantCode)
			}
			if tt.hiddenText != "" && strings.Contains(rec.Body.String(), tt.hiddenText) {
				t.Fatal("internal error leaked into response")
			}
		})
	}
}
