package middleware_test

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"go.opentelemetry.io/otel/metric/noop"
	tracenoop "go.opentelemetry.io/otel/trace/noop"

	"github.com/Artem-229/avito-lab/internal/http/middleware"
)

const (
	tripPath  = "/trips/123"
	tripRoute = "/trips/{id}"
)

func TestRequestLifecycle(t *testing.T) {
	for _, tc := range []struct {
		name          string
		path          string
		handlerStatus int
		panicDetail   string
		wantStatus    int
		wantRoute     string
		wantLevel     slog.Level
		wantCode      string
		wantPanicLogs int
	}{
		{
			name:          "success",
			path:          tripPath,
			handlerStatus: http.StatusCreated,
			wantStatus:    http.StatusCreated,
			wantRoute:     tripRoute,
			wantLevel:     slog.LevelInfo,
		},
		{
			name:          "client error",
			path:          tripPath,
			handlerStatus: http.StatusConflict,
			wantStatus:    http.StatusConflict,
			wantRoute:     tripRoute,
			wantLevel:     slog.LevelInfo,
		},
		{
			name:          "server error",
			path:          tripPath,
			handlerStatus: http.StatusServiceUnavailable,
			wantStatus:    http.StatusServiceUnavailable,
			wantRoute:     tripRoute,
			wantLevel:     slog.LevelError,
		},
		{
			name:          "panic",
			path:          tripPath,
			panicDetail:   "private panic detail",
			wantCode:      "internal_error",
			wantPanicLogs: 1,
			wantStatus:    http.StatusInternalServerError,
			wantRoute:     tripRoute,
			wantLevel:     slog.LevelError,
		},
		{
			name:       "not found",
			path:       "/missing/123",
			wantStatus: http.StatusNotFound,
			wantLevel:  slog.LevelInfo,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var output bytes.Buffer
			logger := slog.New(slog.NewJSONHandler(&output, nil))
			router := chi.NewRouter()
			router.Get(tripRoute, func(w http.ResponseWriter, _ *http.Request) {
				if tc.panicDetail != "" {
					panic(tc.panicDetail)
				}
				w.WriteHeader(tc.handlerStatus)
			})

			chain, err := middleware.New(logger, tracenoop.NewTracerProvider().Tracer("test"), noop.NewMeterProvider().Meter("test"), func(r *http.Request) string {
				ctx := chi.NewRouteContext()
				if router.Match(ctx, r.Method, r.URL.Path) {
					return ctx.RoutePattern()
				}
				return ""
			})
			if err != nil {
				t.Fatal(err)
			}

			req := httptest.NewRequest(http.MethodGet, tc.path, nil)
			req.Header.Set("traceparent", "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01")
			rec := httptest.NewRecorder()
			chain(router).ServeHTTP(rec, req)
			if rec.Code != tc.wantStatus {
				t.Fatalf("status=%d, want %d", rec.Code, tc.wantStatus)
			}
			if tc.wantCode != "" {
				var body struct {
					Code string `json:"code"`
				}
				if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
					t.Fatal(err)
				}
				if body.Code != tc.wantCode || strings.Contains(rec.Body.String(), "private") {
					t.Fatalf("panic response=%s", rec.Body.String())
				}
			}

			decoder := json.NewDecoder(&output)
			accessLogs, panicLogs := 0, 0
			for {
				var entry map[string]any
				err := decoder.Decode(&entry)
				if err == io.EOF {
					break
				}
				if err != nil {
					t.Fatal(err)
				}
				if entry["msg"] == "request panic" {
					panicLogs++
					if entry["stack"] == "" || entry["stack"] == nil {
						t.Fatal("missing panic stack")
					}
				}
				if entry["msg"] != "request handled" {
					continue
				}
				accessLogs++
				if entry["status"] != float64(tc.wantStatus) || entry["route"] != tc.wantRoute || entry["level"] != tc.wantLevel.String() {
					t.Fatalf("access log=%v", entry)
				}
				if entry["trace_id"] != "4bf92f3577b34da6a3ce929d0e0e4736" {
					t.Fatalf("trace correlation=%v", entry)
				}
			}

			if accessLogs != 1 {
				t.Fatalf("access logs=%d, want 1", accessLogs)
			}
			if panicLogs != tc.wantPanicLogs {
				t.Fatalf("panic logs=%d, want %d", panicLogs, tc.wantPanicLogs)
			}
		})
	}
}

func TestRecoverAfterResponseStarted(t *testing.T) {
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	handler := middleware.Recover(logger)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusAccepted)
		if _, err := io.WriteString(w, "partial response"); err != nil {
			t.Fatal(err)
		}
		panic("failure after headers were sent")
	}))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusAccepted || rec.Body.String() != "partial response" {
		t.Fatalf("committed response was overwritten: status=%d, body=%q", rec.Code, rec.Body.String())
	}
}
