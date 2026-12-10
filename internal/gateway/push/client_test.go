package push

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel/trace/noop"
)

func TestRequestPosition(t *testing.T) {
	for _, tt := range []struct {
		name    string
		status  int
		wantErr string
	}{
		{
			name:   "Accepted",
			status: http.StatusAccepted,
		},
		{
			name:    "Temporary Redirect",
			status:  http.StatusTemporaryRedirect,
			wantErr: "push returned HTTP 307",
		},
		{
			name:    "Too Many Requests",
			status:  http.StatusTooManyRequests,
			wantErr: "push returned HTTP 429",
		},
		{
			name:    "Service Unavailable",
			status:  http.StatusServiceUnavailable,
			wantErr: "push returned HTTP 503",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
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
				w.WriteHeader(tt.status)
			}))
			defer server.Close()
			client, err := New(server.URL, time.Second, noop.NewTracerProvider().Tracer("test"))
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()
			err = client.RequestPosition(t.Context(), driver, trip)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("RequestPosition error = %v, want nil", err)
				}
			} else if err == nil || err.Error() != tt.wantErr {
				t.Fatalf("RequestPosition error = %v, want %q", err, tt.wantErr)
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
