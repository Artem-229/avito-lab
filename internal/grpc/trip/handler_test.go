package trip

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"go.uber.org/goleak"
	"go.uber.org/mock/gomock"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	domain "github.com/Artem-229/avito-lab/internal/domain/trip"
	tripv1 "github.com/Artem-229/avito-lab/internal/generated/trip/v1"
	"github.com/Artem-229/avito-lab/internal/grpc/trip/codec"
	"github.com/Artem-229/avito-lab/internal/usecase/trip/positionfeed"
)

func TestMain(m *testing.M) { goleak.VerifyTestMain(m) }

func TestUnaryMethods(t *testing.T) {
	id := uuid.New()
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	storedTrip := &domain.Trip{ID: id, Status: domain.StatusActive, StartedAt: at}
	coords := &tripv1.Coordinates{Latitude: 1, Longitude: 2}
	position := domain.Position{TripID: id, Coordinates: domain.Point{Latitude: 1, Longitude: 2}, RecordedAt: at}
	for _, tt := range []struct {
		name string
		err  error
		want codes.Code
	}{
		{
			name: "ok",
			want: codes.OK,
		},
		{
			name: "validation",
			err:  &domain.ValidationError{Field: "price", Message: "must be nonnegative"},
			want: codes.InvalidArgument,
		},
		{
			name: "missing",
			err:  domain.ErrTripNotFound,
			want: codes.NotFound,
		},
		{
			name: "completed",
			err:  domain.ErrTripCompleted,
			want: codes.FailedPrecondition,
		},
		{
			name: "busy",
			err:  domain.ErrDriverBusy,
			want: codes.AlreadyExists,
		},
		{
			name: "internal",
			err:  errors.New("private database detail"),
			want: codes.Internal,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx := t.Context()
			ctrl := gomock.NewController(t)
			creator := NewMockCreator(ctrl)
			getter := NewMockGetter(ctrl)
			finisher := NewMockFinisher(ctrl)
			positions := NewMockPositions(ctrl)
			h := New(creator, getter, finisher, positions, nil, time.Second)

			creator.EXPECT().CreateTrip(ctx, &domain.Trip{
				UserID: id, DriverID: id, Start: position.Coordinates, End: position.Coordinates,
			}, (*uuid.UUID)(nil)).Return(storedTrip, true, tt.err)
			getter.EXPECT().GetTrip(ctx, id).Return(storedTrip, tt.err)
			finisher.EXPECT().FinishTrip(ctx, id).Return(storedTrip, tt.err)
			positions.EXPECT().Save(ctx, position).Return(position, tt.err)
			positions.EXPECT().List(ctx, id).Return([]domain.Position{position}, tt.err)

			created, createErr := h.CreateTrip(ctx, &tripv1.CreateTripRequest{UserId: id.String(), DriverId: id.String(), StartPoint: coords, EndPoint: coords})
			got, getErr := h.GetTrip(ctx, &tripv1.GetTripRequest{TripId: id.String()})
			finished, finishErr := h.FinishTrip(ctx, &tripv1.FinishTripRequest{TripId: id.String()})
			added, addErr := h.AddPosition(ctx, &tripv1.AddPositionRequest{TripId: id.String(), Coordinates: coords, RecordedAt: timestamppb.New(at)})
			listed, listErr := h.ListPositions(ctx, &tripv1.ListPositionsRequest{TripId: id.String()})

			for method, err := range map[string]error{
				"CreateTrip":    createErr,
				"GetTrip":       getErr,
				"FinishTrip":    finishErr,
				"AddPosition":   addErr,
				"ListPositions": listErr,
			} {
				if status.Code(err) != tt.want {
					t.Errorf("%s code = %s, want %s: %v", method, status.Code(err), tt.want, err)
				}
				if tt.want == codes.Internal && status.Convert(err).Message() != "internal error" {
					t.Errorf("%s leaked the internal error: %v", method, err)
				}
			}

			if tt.want == codes.OK {
				for _, result := range []*tripv1.Trip{created, got, finished} {
					if result.GetId() != id.String() || result.GetStatus() != tripv1.TripStatus_TRIP_STATUS_ACTIVE ||
						!result.GetStartedAt().AsTime().Equal(at) || result.GetFinishedAt() != nil || result.GetLastPositionAt() != nil {
						t.Errorf("trip response = %v", result)
					}
				}
				if added.GetTripId() != id.String() || !added.GetRecordedAt().AsTime().Equal(at) ||
					len(listed.GetPositions()) != 1 || listed.GetPositions()[0].GetTripId() != id.String() {
					t.Errorf("position responses = %v, %v", added, listed)
				}
			}
		})
	}
}

func TestMissingAndZeroTimes(t *testing.T) {
	if got := codec.ToTrip(nil); got != nil {
		t.Errorf("nil trip converted to %v", got)
	}
	zero := time.Time{}
	got := codec.ToTrip(&domain.Trip{FinishedAt: &zero, LastPositionAt: &zero})
	if got.GetStartedAt() != nil || got.GetFinishedAt() != nil || got.GetLastPositionAt() != nil {
		t.Fatalf("zero time must be absent: %v", got)
	}

	handler := New(nil, nil, nil, nil, nil, time.Second)
	_, err := handler.AddPosition(t.Context(), &tripv1.AddPositionRequest{TripId: uuid.NewString(), Coordinates: &tripv1.Coordinates{}})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("missing timestamp error = %v", err)
	}
}

type testPositionStream struct {
	grpc.ServerStream
	ctx  context.Context
	send func(*tripv1.Position) error
}

func (s testPositionStream) Context() context.Context      { return s.ctx }
func (s testPositionStream) Send(p *tripv1.Position) error { return s.send(p) }

func TestWatchTripPositions(t *testing.T) {
	for _, tt := range []struct {
		name    string
		blocked bool
		want    codes.Code
	}{
		{
			name: "finish_drains_saved_position",
			want: codes.OK,
		},
		{
			name:    "slow_subscriber_disconnects",
			blocked: true,
			want:    codes.ResourceExhausted,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			ctrl := gomock.NewController(t)
			getter := NewMockGetter(ctrl)
			id := uuid.New()
			ready := make(chan struct{})
			getter.EXPECT().GetTrip(gomock.Any(), id).DoAndReturn(func(context.Context, uuid.UUID) (*domain.Trip, error) {
				close(ready)
				return &domain.Trip{ID: id, Status: domain.StatusActive}, nil
			})

			feed := positionfeed.New(1)
			h := New(nil, getter, nil, nil, feed, time.Second)
			sending := make(chan struct{})
			received := make(chan *tripv1.Position, 1)
			stream := testPositionStream{ctx: ctx, send: func(p *tripv1.Position) error {
				if tt.blocked {
					close(sending)
					<-ctx.Done()
					return ctx.Err()
				}
				received <- p
				return nil
			}}

			done := make(chan error, 1)
			go func() { done <- h.WatchTripPositions(&tripv1.WatchTripPositionsRequest{TripId: id.String()}, stream) }()
			select {
			case <-ready:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}

			feed.Publish(domain.Position{ID: 1, TripID: id})
			if tt.blocked {
				select {
				case <-sending:
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
				feed.Publish(domain.Position{ID: 2, TripID: id})
				feed.Publish(domain.Position{ID: 3, TripID: id})
			} else {
				feed.Finish(id)
			}
			select {
			case err := <-done:
				if status.Code(err) != tt.want {
					t.Fatalf("watch code = %s, want %s: %v", status.Code(err), tt.want, err)
				}
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			if !tt.blocked {
				select {
				case p := <-received:
					if p.GetId() != 1 {
						t.Errorf("position id = %d, want 1", p.GetId())
					}
				default:
					t.Error("stream closed before delivering the position")
				}
			}
		})
	}
}
