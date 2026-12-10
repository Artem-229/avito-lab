package kafka

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"

	domain "github.com/Artem-229/avito-lab/internal/domain/trip"
)

func TestCompletedRecord(t *testing.T) {
	started := time.Date(2026, 1, 2, 3, 4, 5, 0, time.FixedZone("MSK", 3*3600))
	finished := started.Add(time.Minute)
	now := finished.Add(time.Second)
	trip := &domain.Trip{
		ID: uuid.New(), UserID: uuid.New(), DriverID: uuid.New(), Price: 123, StartedAt: started, FinishedAt: &finished,
	}
	rec, err := completedRecord("trip.events.v1", trip, now)
	if err != nil {
		t.Fatal(err)
	}
	var event tripCompletedEvent
	if err := json.Unmarshal(rec.Value, &event); err != nil {
		t.Fatal(err)
	}
	if rec.Topic != "trip.events.v1" || string(rec.Key) != trip.ID.String() || event.EventID == uuid.Nil ||
		event.EventType != "trip.completed" || event.TripID != trip.ID || event.UserID != trip.UserID ||
		event.DriverID != trip.DriverID || event.Price != trip.Price || event.StartedAt != started.UTC() ||
		event.FinishedAt != finished.UTC() || event.OccurredAt != now.UTC() {
		t.Fatalf("unexpected record: %+v event=%+v", rec, event)
	}
	headers := map[string]string{}
	for _, h := range rec.Headers {
		headers[h.Key] = string(h.Value)
	}
	if headers["event_type"] != "trip.completed" || headers["event_id"] != event.EventID.String() || headers["content-type"] != "application/json" {
		t.Fatalf("headers = %v", headers)
	}
}
