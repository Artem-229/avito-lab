package get_test

import (
	"errors"
	"testing"

	"github.com/google/uuid"
	"go.uber.org/mock/gomock"

	domain "github.com/Artem-229/avito-lab/internal/domain/trip"
	"github.com/Artem-229/avito-lab/internal/usecase/trip/get"
)

func TestGetTrip(t *testing.T) {
	tripID := uuid.New()
	for _, tt := range []struct {
		name    string
		want    *domain.Trip
		wantErr error
	}{
		{
			name: "success",
			want: &domain.Trip{
				ID: tripID,
			},
		},
		{
			name:    "not_found",
			wantErr: domain.ErrTripNotFound,
		},
		{
			name:    "repository_failure",
			wantErr: errors.New("database unavailable"),
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			repo := NewMocktripsRepository(gomock.NewController(t))
			ctx := t.Context()
			repo.EXPECT().GetTrip(ctx, tripID).Return(tt.want, tt.wantErr)

			got, err := get.New(&get.Deps{Trips: repo}).GetTrip(ctx, tripID)
			if !errors.Is(err, tt.wantErr) || got != tt.want {
				t.Fatalf("got (%v, %v), want (%v, %v)", got, err, tt.want, tt.wantErr)
			}
		})
	}
}
