package streamhttp

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/deedglass/deedglass/internal/connector/egress"
)

func TestOpenKafkaRESTStreamWithEgress(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-ndjson")
		_, _ = io.WriteString(w, `{"status":"BEGIN","id":"k-1"}`+"\n")
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
		_, _ = io.WriteString(w, `{"status":"END","id":"k-1","event_count":0}`+"\n")
	}))
	defer srv.Close()

	// Prod policy must refuse plain http loopback URL via connector/egress.
	if _, err := Open(context.Background(), &egress.Policy{Env: egress.EnvProd}, srv.URL+"/topics/orders"); err == nil {
		t.Fatal("expected prod egress refusal for loopback http stream")
	}

	// Dev policy with AllowPrivate streams cleanly.
	rc, err := Open(context.Background(), &egress.Policy{Env: egress.EnvDev, AllowPrivate: true}, srv.URL+"/topics/orders")
	if err != nil {
		t.Fatalf("dev Open failed: %v", err)
	}
	defer rc.Close()
	body, err := io.ReadAll(rc)
	if err != nil {
		t.Fatalf("read failed: %v", err)
	}
	if len(body) == 0 {
		t.Fatal("empty stream body")
	}
}
