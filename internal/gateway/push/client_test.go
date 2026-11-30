package push

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel/trace/noop"
)

func TestRequestPosition(t *testing.T) {
	for _, code := range []int{http.StatusAccepted, http.StatusTemporaryRedirect, http.StatusTooManyRequests, http.StatusServiceUnavailable} {
		t.Run(http.StatusText(code), func(t *testing.T) {
			driver, trip := uuid.New(), uuid.New()
			received := make(chan request, 2)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != "/api/v1/push" || r.Header.Get("Content-Type") != "application/json" {
					t.Errorf("wrong push request: %s %s", r.Method, r.URL.Path)
				}
				var body request
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
				}
				received <- body
				w.Header().Set("Location", "/redirect")
				w.WriteHeader(code)
			}))
			defer server.Close()
			client, err := New(server.URL, time.Second, noop.NewTracerProvider().Tracer("test"))
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()
			err = client.RequestPosition(context.Background(), driver, trip)
			if code == http.StatusAccepted {
				if err != nil {
					t.Fatal(err)
				}
			} else {
				if want := fmt.Sprintf("push returned HTTP %d", code); err == nil || err.Error() != want {
					t.Fatalf("error = %v, want HTTP %d", err, code)
				}
			}
			if len(received) != 1 {
				t.Fatalf("received %d requests, want one", len(received))
			}
			body := <-received
			if body.ID == uuid.Nil || body.RecipientID != driver || body.Kind != "REQUEST_POSITION" || body.Data["trip_id"] != trip.String() {
				t.Errorf("body = %+v", body)
			}
		})
	}
}
