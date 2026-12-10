package trip_test

import (
	"errors"
	"math"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/Artem-229/avito-lab/internal/domain/trip"
)

func TestValidate(t *testing.T) {
	finishedAt := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	for _, tc := range []struct {
		name      string
		edit      func(*trip.Trip)
		wantField string
	}{
		{
			name: "valid",
		},
		{
			name:      "missing user",
			edit:      func(v *trip.Trip) { v.UserID = uuid.Nil },
			wantField: "user_id",
		},
		{
			name:      "missing driver",
			edit:      func(v *trip.Trip) { v.DriverID = uuid.Nil },
			wantField: "driver_id",
		},
		{
			name:      "negative price",
			edit:      func(v *trip.Trip) { v.Price = -1 },
			wantField: "price",
		},
		{
			name:      "low latitude",
			edit:      func(v *trip.Trip) { v.Start.Latitude = -90.01 },
			wantField: "start_point.latitude",
		},
		{
			name:      "high latitude",
			edit:      func(v *trip.Trip) { v.End.Latitude = 90.01 },
			wantField: "end_point.latitude",
		},
		{
			name:      "low longitude",
			edit:      func(v *trip.Trip) { v.Start.Longitude = -180.01 },
			wantField: "start_point.longitude",
		},
		{
			name:      "high longitude",
			edit:      func(v *trip.Trip) { v.End.Longitude = 180.01 },
			wantField: "end_point.longitude",
		},
		{
			name:      "nan",
			edit:      func(v *trip.Trip) { v.Start.Latitude = math.NaN() },
			wantField: "start_point.latitude",
		},
		{
			name:      "infinity",
			edit:      func(v *trip.Trip) { v.End.Longitude = math.Inf(1) },
			wantField: "end_point.longitude",
		},
		{
			name:      "active with finish",
			edit:      func(v *trip.Trip) { v.FinishedAt = &finishedAt },
			wantField: "finished_at",
		},
		{
			name:      "completed without finish",
			edit:      func(v *trip.Trip) { v.Status = trip.StatusCompleted },
			wantField: "finished_at",
		},
		{
			name:      "unknown status",
			edit:      func(v *trip.Trip) { v.Status = "unknown" },
			wantField: "status",
		},
		{
			name: "boundaries",
			edit: func(v *trip.Trip) {
				v.Start = trip.Point{
					Latitude:  -90,
					Longitude: -180,
				}
				v.End = trip.Point{
					Latitude:  90,
					Longitude: 180,
				}
			},
		},
		{
			name: "completed",
			edit: func(v *trip.Trip) {
				v.Status = trip.StatusCompleted
				v.FinishedAt = &finishedAt
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			model := trip.Trip{
				UserID:   uuid.New(),
				DriverID: uuid.New(),
				Status:   trip.StatusActive,
			}
			if tc.edit != nil {
				tc.edit(&model)
			}
			err := model.Validate()
			if tc.wantField == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			var validation *trip.ValidationError
			if !errors.As(err, &validation) || validation.Field != tc.wantField || validation.Message == "" {
				t.Fatalf("validation=%v, want field %s", err, tc.wantField)
			}
		})
	}
}
