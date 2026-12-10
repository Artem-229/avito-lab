package positionfeed

import (
	"testing"

	"github.com/google/uuid"

	domain "github.com/Artem-229/avito-lab/internal/domain/trip"
)

func TestBroadcastAndClose(t *testing.T) {
	f := New(1)
	id := uuid.New()
	fast, stopFast := f.Subscribe(id)
	defer stopFast()
	slow, stopSlow := f.Subscribe(id)
	defer stopSlow()
	other, stopOther := f.Subscribe(uuid.New())
	defer stopOther()

	for _, positionID := range []int64{1, 2} {
		f.Publish(domain.Position{ID: positionID, TripID: id})
		select {
		case p := <-fast.Positions:
			if p.ID != positionID {
				t.Errorf("position ID = %d, want %d", p.ID, positionID)
			}
		default:
			t.Fatal("position not broadcast")
		}
	}

	select {
	case <-slow.Done:
		if !slow.Slow() {
			t.Error("overflow should mark the subscriber as slow")
		}
	default:
		t.Fatal("slow subscriber was not disconnected")
	}
	select {
	case p := <-other.Positions:
		t.Fatalf("unrelated position received: %v", p)
	default:
	}

	f.Finish(id)
	select {
	case <-fast.Done:
		if fast.Slow() {
			t.Error("normal finish marked subscriber as slow")
		}
	default:
		t.Fatal("completed trip stream did not close")
	}

	f.Close()
	select {
	case <-other.Done:
	default:
		t.Fatal("shutdown left a subscription active")
	}
}
