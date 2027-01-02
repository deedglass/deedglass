// Package streamhttp opens bounded HTTP / Kafka-REST NDJSON change streams through Deedglass's
// single network egress policy (internal/connector/egress).
package streamhttp

import (
	"context"
	"fmt"
	"io"
	"net/http"

	"github.com/deedglass/deedglass/internal/connector/egress"
	"github.com/deedglass/deedglass/internal/witness/feed/debezium"
)

// Open validates rawURL against pol (HTTPS required outside dev, blocking loopback/private/metadata
// IPs unless explicitly permitted) and returns a bounded streaming response body.
func Open(ctx context.Context, pol *egress.Policy, rawURL string) (io.ReadCloser, error) {
	if pol == nil {
		pol = &egress.Policy{Env: egress.EnvProd}
	}
	if _, err := pol.CheckURL(ctx, rawURL); err != nil {
		return nil, err
	}
	client := pol.Client(egress.ClientOptions{
		MaxResponseBytes: debezium.MaxInput,
		Redirects:        egress.RedirectNone,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/x-ndjson, application/json")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		_ = resp.Body.Close()
		return nil, fmt.Errorf("streamhttp: upstream returned HTTP %d", resp.StatusCode)
	}
	return resp.Body, nil
}
