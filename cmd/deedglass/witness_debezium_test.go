package main

import (
	"compress/gzip"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/deedglass/deedglass/internal/connector/egress"
)

// The recorded feeds of internal/witness/feed/debezium (make debezium-it RECORD=1).
var debeziumFixtures = filepath.Join("..", "..", "internal", "witness", "feed", "debezium", "testdata")

func TestWitnessDebeziumGoldens(t *testing.T) {
	trigger := filepath.Join(debeziumFixtures, "mysql-trigger.jsonl.gz")
	resumed := filepath.Join(debeziumFixtures, "mysql-resumed.jsonl.gz")
	pk := []string{"--schema", "shop", "--pk", "shop.orders=id", "--pk", "shop.shipments=order_id"}
	plain := map[string]string{"NO_COLOR": "1"}
	cases := []struct {
		name string
		args []string
		code int
	}{
		{"witness/debezium_bound", append([]string{"witness", "debezium", "--events", trigger, "--reported", "1",
			"--sql", "UPDATE orders SET status = 'shipped' WHERE id = 42", "--action", "act_01k82m4v9q5n3d7f8g2h6j0kxp"}, pk...), 1},
		{"witness/debezium_any_writer", append([]string{"witness", "debezium", "--events", trigger, "--reported", "1",
			"--sql", "UPDATE orders SET status = 'shipped' WHERE id = 43"}, pk...), 1},
		{"witness/debezium_matches", append([]string{"witness", "debezium", "--events", trigger, "--reported", "1",
			"--sql", "UPDATE orders SET total_cents = 2000 WHERE id = 7", "--action", "act_01k82m4v9q5n3d7f8g2h6j0kxq"}, pk...), 0},
		{"witness/debezium_resumed", append([]string{"witness", "debezium", "--events", resumed, "--reported", "1",
			"--sql", "UPDATE orders SET status = 'shipped' WHERE id = 42", "--tx", "268a5cb3-cd2a-11f1-a3c7-cebe93e39bd1:16"}, pk...), 2},
		{"witness/debezium_no_events", []string{"witness", "debezium", "--sql", "UPDATE orders SET status = 'x' WHERE id = 1"}, 2},
		{"witness/debezium_bad_pk", []string{"witness", "debezium", "--events", trigger, "--sql", "UPDATE orders SET status = 'x' WHERE id = 1", "--pk", "orders"}, 2},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := cliIn(t, nil, plain, false, c.args...)
			if r.code != c.code {
				t.Fatalf("exit %d, want %d\n%s%s", r.code, c.code, r.stdout, r.stderr)
			}
			golden(t, c.name, r)
		})
	}

	// stdin, and --json: the foreign_witness object with the witness_detail inside.
	fh, err := os.Open(trigger)
	if err != nil {
		t.Fatal(err)
	}
	zr, err := gzip.NewReader(fh)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(zr)
	fh.Close()
	if err != nil {
		t.Fatal(err)
	}
	if r := cliIn(t, raw, plain, false, append([]string{"witness", "debezium", "--events", "-", "--reported", "1",
		"--sql", "UPDATE orders SET total_cents = 2000 WHERE id = 7", "--action", "act_01k82m4v9q5n3d7f8g2h6j0kxq"}, pk...)...); r.code != 0 {
		t.Fatalf("stdin: exit %d\n%s%s", r.code, r.stdout, r.stderr)
	}
	r := cliIn(t, nil, plain, false, append([]string{"witness", "debezium", "--events", trigger, "--json", "--reported", "1",
		"--sql", "UPDATE orders SET status = 'shipped' WHERE id = 42", "--action", "act_01k82m4v9q5n3d7f8g2h6j0kxp"}, pk...)...)
	var out struct {
		Object      string   `json:"object"`
		Label       string   `json:"label"`
		Attribution string   `json:"attribution"`
		Verdict     string   `json:"verdict"`
		Level       string   `json:"level"`
		Codes       []string `json:"reason_codes"`
		Digest      string   `json:"detail_digest"`
		Compared    []struct {
			Rows     int  `json:"rows"`
			Complete bool `json:"complete"`
		} `json:"compared"`
		Detail struct {
			Claim struct {
				Method string `json:"method"`
			} `json:"claim"`
		} `json:"detail"`
	}
	if err := json.Unmarshal([]byte(r.stdout), &out); err != nil || r.code != 1 {
		t.Fatalf("%v %d %s", err, r.code, r.stdout)
	}
	if out.Object != "foreign_witness" || out.Label != "Proven · via Debezium (MySQL)" || out.Attribution != "action" ||
		out.Verdict != "MISMATCH" || out.Level != "L2" || !slices.Contains(out.Codes, "unexpected_table") ||
		len(out.Compared) != 1 || out.Compared[0].Rows != 301 || !out.Compared[0].Complete || out.Detail.Claim.Method != "debezium.mysql" || out.Digest == "" {
		t.Fatalf("%+v", out)
	}
	// The input's digest is of the events as read, after gunzip (audit L-17).
	var in struct {
		Feed struct {
			Bytes  int64  `json:"input_bytes"`
			SHA256 string `json:"input_sha256"`
		} `json:"feed"`
	}
	_ = json.Unmarshal([]byte(r.stdout), &in)
	if in.Feed.SHA256 == "" || in.Feed.Bytes <= 0 {
		t.Fatalf("no input digest: %s", r.stdout)
	}
	// A feed larger than the cap is refused, not read to the end (audit L-17, attack case T08).
	defer func(n int64) { debeziumMaxInput = n }(debeziumMaxInput)
	debeziumMaxInput = int64(len(raw) / 2)
	big := cliIn(t, raw, plain, false, append([]string{"witness", "debezium", "--events", "-", "--reported", "1",
		"--sql", "UPDATE orders SET total_cents = 2000 WHERE id = 7"}, pk...)...)
	if big.code != 2 || !strings.Contains(big.stderr, "larger than") {
		t.Fatalf("over the cap: exit %d\n%s%s", big.code, big.stdout, big.stderr)
	}
}

func TestWitnessDebeziumStreamCLI(t *testing.T) {
	trigger := filepath.Join(debeziumFixtures, "mysql-trigger.jsonl.gz")
	fh, err := os.Open(trigger)
	if err != nil {
		t.Fatal(err)
	}
	zr, err := gzip.NewReader(fh)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(zr)
	_ = zr.Close()
	_ = fh.Close()
	if err != nil {
		t.Fatal(err)
	}
	pk := []string{"--schema", "shop", "--pk", "shop.orders=id", "--pk", "shop.shipments=order_id"}
	r := cliIn(t, raw, map[string]string{"NO_COLOR": "1"}, false,
		append([]string{"witness", "debezium", "--stream", "--json", "--events", "-", "--reported", "1",
			"--sql", "UPDATE orders SET status = 'shipped' WHERE id = 42", "--action", "act_01k82m4v9q5n3d7f8g2h6j0kxp"}, pk...)...)
	if r.code != 1 || !strings.Contains(r.stdout, `"object":"foreign_witness_tx"`) || !strings.Contains(r.stdout, `"unexpected_table"`) {
		t.Fatalf("stream CLI mismatch test: code=%d out=%s err=%s", r.code, r.stdout, r.stderr)
	}

	// Hermetic HTTP Kafka-REST chunked NDJSON stream via connector/egress.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/x-ndjson")
		_, _ = io.WriteString(w, `{"status":"BEGIN","id":"k-1"}`+"\n"+
			`{"before":{"id":7,"total_cents":100},"after":{"id":7,"total_cents":2000},"source":{"connector":"mysql","db":"shop","table":"orders","ts_ms":1000,"file":"bin.1","pos":10,"row":0,"gtid":"k-1"},"op":"u","transaction":{"id":"k-1","total_order":1,"data_collection_order":1}}`+"\n"+
			`{"status":"END","id":"k-1","event_count":1,"data_collections":[{"data_collection":"shop.orders","event_count":1}]}`+"\n")
	}))
	defer srv.Close()

	// Prod policy rejects http:// loopback before dialing.
	blocked := cliIn(t, nil, map[string]string{"NO_COLOR": "1"}, false,
		append([]string{"witness", "debezium", "--stream", "--events", srv.URL + "/topics/orders", "--reported", "1",
			"--sql", "UPDATE orders SET total_cents = 2000 WHERE id = 7"}, pk...)...)
	if blocked.code != 2 {
		t.Fatalf("expected prod egress block on http stream URL, got code=%d out=%s err=%s", blocked.code, blocked.stdout, blocked.stderr)
	}

	prev := debeziumStreamPolicy
	debeziumStreamPolicy = func(*Env) *egress.Policy { return &egress.Policy{Env: egress.EnvDev, AllowPrivate: true} }
	defer func() { debeziumStreamPolicy = prev }()
	okRes := cliIn(t, nil, map[string]string{"NO_COLOR": "1"}, false,
		append([]string{"witness", "debezium", "--stream", "--json", "--events", srv.URL + "/topics/orders", "--reported", "1",
			"--sql", "UPDATE orders SET total_cents = 2000 WHERE id = 7"}, pk...)...)
	if okRes.code != 0 || !strings.Contains(okRes.stdout, `"verdict":"VERIFIED"`) {
		t.Fatalf("HTTP stream verify test: code=%d out=%s err=%s", okRes.code, okRes.stdout, okRes.stderr)
	}
}
