package trip_test

import (
	"errors"
	"testing"
	"time"

	"github.com/Artem-229/avito-lab/internal/domain/trip"
)

func TestFinish(t *testing.T) {
	at := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	previous := at.Add(-time.Hour)
	for _, tt := range []struct {
		name           string
		input          trip.Trip
		wantStatus     trip.Status
		wantFinishedAt *time.Time
		wantErr        error
	}{
		{
			name: "active",
			input: trip.Trip{
				Status: trip.StatusActive,
			},
			wantStatus:     trip.StatusCompleted,
			wantFinishedAt: &at,
		},
		{
			name: "completed",
			input: trip.Trip{
				Status:     trip.StatusCompleted,
				FinishedAt: &previous,
			},
			wantStatus:     trip.StatusCompleted,
			wantFinishedAt: &previous,
			wantErr:        trip.ErrTripCompleted,
		},
		{
			name: "unknown",
			input: trip.Trip{
				Status: "unknown",
			},
			wantStatus: "unknown",
			wantErr:    trip.ErrTripCompleted,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			model := tt.input
			err := model.Finish(at)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("Finish error = %v, want %v", err, tt.wantErr)
			}
			if tt.wantErr != nil && model != tt.input {
				t.Errorf("rejected transition changed trip from %+v to %+v", tt.input, model)
			}
			if model.Status != tt.wantStatus {
				t.Errorf("status = %v, want %v", model.Status, tt.wantStatus)
			}
			if (model.FinishedAt == nil) != (tt.wantFinishedAt == nil) ||
				model.FinishedAt != nil && !model.FinishedAt.Equal(*tt.wantFinishedAt) {
				t.Errorf("finished_at = %v, want %v", model.FinishedAt, tt.wantFinishedAt)
			}
		})
	}
}
