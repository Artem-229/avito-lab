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

func TestPositionHTTP(t *testing.T) {
	id := uuid.New()
	at := time.Now().UTC().Truncate(time.Second)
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
		method     string
		body       string
		usecaseErr error
		status     int
		contains   string
	}{
		{
			name:     "create",
			method:   http.MethodPost,
			body:     body,
			status:   http.StatusCreated,
			contains: `"id":42`,
		},
		{
			name:     "trailing JSON",
			method:   http.MethodPost,
			body:     body + " {}",
			status:   http.StatusBadRequest,
			contains: `"code":"invalid_request"`,
		},
		{
			name:       "completed",
			method:     http.MethodPost,
			body:       body,
			usecaseErr: domain.ErrTripCompleted,
			status:     http.StatusConflict,
			contains:   `"code":"trip_completed"`,
		},
		{
			name:     "empty route",
			method:   http.MethodGet,
			status:   http.StatusOK,
			contains: `{"positions":[]}`,
		},
		{
			name:       "missing route",
			method:     http.MethodGet,
			usecaseErr: domain.ErrTripNotFound,
			status:     http.StatusNotFound,
			contains:   `"code":"trip_not_found"`,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			u := NewMockusecase(gomock.NewController(t))
			h := New(u)
			r := httptest.NewRequest(tt.method, "/", strings.NewReader(tt.body))
			w := httptest.NewRecorder()

			if tt.method == http.MethodGet {
				u.EXPECT().List(gomock.Any(), id).Return(nil, tt.usecaseErr)
				h.ListTripPositions(w, r, id)
			} else {
				if tt.status != http.StatusBadRequest {
					u.EXPECT().Save(gomock.Any(), point).Return(saved, tt.usecaseErr)
				}
				h.CreateTripPosition(w, r, id)
			}

			if w.Code != tt.status || !strings.Contains(w.Body.String(), tt.contains) {
				t.Fatalf("response = %d %s, want %d with %q", w.Code, w.Body.String(), tt.status, tt.contains)
			}
		})
	}
}
