package domainerror_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	domain "github.com/Artem-229/avito-lab/internal/domain/trip"
	api "github.com/Artem-229/avito-lab/internal/generated"
	"github.com/Artem-229/avito-lab/internal/http/domainerror"
)

func TestWriteError(t *testing.T) {
	for _, tc := range []struct {
		name       string
		err        error
		wantStatus int
		wantCode   string
		hiddenText string
	}{
		{
			name: "validation_error",
			err: &domain.ValidationError{
				Field:   "price",
				Message: "must be >= 0",
			},
			wantStatus: http.StatusBadRequest,
			wantCode:   "invalid_request",
		},
		{
			name:       "trip_not_found",
			err:        domain.ErrTripNotFound,
			wantStatus: http.StatusNotFound,
			wantCode:   "trip_not_found",
		},
		{
			name:       "trip_completed",
			err:        domain.ErrTripCompleted,
			wantStatus: http.StatusConflict,
			wantCode:   "trip_completed",
		},
		{
			name:       "driver_busy",
			err:        domain.ErrDriverBusy,
			wantStatus: http.StatusConflict,
			wantCode:   "driver_busy",
		},
		{
			name:       "idempotency_conflict",
			err:        domain.ErrIdempotencyConflict,
			wantStatus: http.StatusConflict,
			wantCode:   "idempotency_conflict",
		},
		{
			name:       "invalid_request",
			err:        domainerror.ErrInvalidRequest,
			wantStatus: http.StatusBadRequest,
			wantCode:   "invalid_request",
		},
		{
			name:       "internal_error",
			err:        errors.New("secret database password"),
			wantStatus: http.StatusInternalServerError,
			wantCode:   "internal_error",
			hiddenText: "secret",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			r := httptest.NewRequest(http.MethodGet, "/api/v1/trips/test", nil)
			domainerror.WriteError(w, r, fmt.Errorf("operation failed: %w", tc.err))
			var body api.Problem
			if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if w.Code != tc.wantStatus || int(body.Status) != tc.wantStatus || body.Code != tc.wantCode || w.Header().Get("Content-Type") != "application/problem+json" || body.Instance == nil || *body.Instance != r.URL.Path {
				t.Fatalf("unexpected response: %d %+v", w.Code, body)
			}
			if tc.hiddenText != "" && strings.Contains(w.Body.String(), tc.hiddenText) {
				t.Fatal("internal error leaked into response")
			}
		})
	}
}
